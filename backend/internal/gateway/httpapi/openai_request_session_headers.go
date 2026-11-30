package httpapi

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"unsafe"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"golang.org/x/net/http/httpguts"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_request_session_headers.go supplies inbound headers for provider
// identity finalization and rebuilds Codex model routing hints.
// Codex routing hints describe the final model and service tier sent by an
// OAuth attempt. Provider overrides and model rewrites can otherwise leave
// headers referring to a different routing choice, while conversation and
// authentication finalization belongs to gatewayprovider.FinalizeRequestHeaders.
//
// Routing hints are rebuilt after deleting all casing variants from the
// outgoing map. The encoded model rejects delimiter characters, and the tier is
// reduced to the recognized Codex values before header validation. API-key
// attempts therefore clear inherited Codex hints, while diagnostics describe
// the final body and the header actually produced for the current provider.

// OpenAICodexRoutingHintHeader names the final OAuth model/tier hint inspected
// by request construction and routing diagnostics.
const OpenAICodexRoutingHintHeader = "x-codex-routing-hint"

// openAIHTTPRoutingMemo caches one final-body model and service_tier extraction
// across the paired RoutingHint and Diagnostics callbacks of a single HTTP build.
type openAIHTTPRoutingMemo struct {
	ctx        context.Context                    // request logging context for routing diagnostics
	provider   *gatewayprovider.ExecutionProvider // selected execution provider for this attempt
	transport  string                             // diagnostic transport label ("http" or "http_passthrough")
	hasCached  bool                               // whether cachedData and cachedLen hold a valid scan
	cachedData *byte                              // backing slice pointer of the last scanned body
	cachedLen  int                                // byte length of the last scanned body
	model      string                             // cloned top-level model string from the cached body
	tier       string                             // cloned top-level service_tier string from the cached body
}

// clientHeaderReader returns the inbound header reader used to finalize
// provider identity, or nil when the context carries no HTTP request.
func clientHeaderReader(c *gin.Context) func(string) string {
	if c == nil || c.Request == nil {
		return nil
	}
	return c.GetHeader
}

// ResolveOpenAIUpstreamOriginator resolves the outbound identity from HTTP
// originator and routing. A nil Gin context supplies an empty originator. The
// upstream resolver evaluates the official-client flag and the first optional
// TLS-router match.
func ResolveOpenAIUpstreamOriginator(c *gin.Context, isOfficialClient bool, routerMatch ...egress.TLSFingerprintRouterMatchResult) string {
	return ResolveOpenAIUpstreamOriginatorForClient(func() string {
		if c == nil {
			return ""
		}
		return c.GetHeader("originator")
	}, isOfficialClient, routerMatch...)
}

// ResolveOpenAIUpstreamOriginatorForClient delegates identity selection using
// the first optional router match. Callers provide an originator reader and
// official-client decision; the upstream resolver decides whether the client,
// router, or canonical identity supplies the value.
func ResolveOpenAIUpstreamOriginatorForClient(read func() string, official bool, matches ...egress.TLSFingerprintRouterMatchResult) string {
	var match egress.TLSFingerprintRouterMatchResult
	if len(matches) > 0 {
		match = matches[0]
	}
	return openai.ResolveUpstreamOriginator(read, official, match.Matched, match.UpstreamOriginator)
}

// SetOpenAICodexRoutingHint rebuilds the OAuth hint from final model and tier
// values. Callers supply values after request rewrites and tier filtering.
// Existing casing variants are removed before checking provider eligibility or
// validating the new hint.
//
// Only nonblank models without hint delimiters can be encoded. Recognized
// priority, flex, and ultrafast tiers are included after normalization; other
// values produce a model-only hint. Invalid HTTP header values leave the old
// hint cleared rather than advertising stale routing data.
func SetOpenAICodexRoutingHint(headers http.Header, provider *gatewayprovider.ExecutionProvider, model string, serviceTier string) {
	if headers == nil {
		return
	}

	// A previous attempt or override may have supplied noncanonical keys.
	// Delete them before eligibility checks so another provider cannot
	// inherit the hint.
	DeleteOpenAIHeaderEqualFold(headers, OpenAICodexRoutingHintHeader)
	if provider == nil || !provider.View().IsOpenAIOAuthLike() {
		return
	}

	model = strings.TrimSpace(model)
	if model == "" || strings.ContainsAny(model, ";=") {
		return
	}

	// Normalize the protocol's fast alias to priority before encoding it in
	// the Codex hint; tier filtering below leaves unsupported values
	// model-only.
	canonicalTier := protocolopenai.ServiceTierValue(serviceTier)
	// The hint encodes the recognized Codex routing tiers. Empty, default,
	// and other compatibility values omit tier metadata while retaining the
	// final model.
	switch canonicalTier {
	case tierpolicy.OpenAIFastTierPriority, tierpolicy.OpenAIFastTierFlex, tierpolicy.OpenAIFastTierUltrafast:
	default:
		canonicalTier = ""
	}

	hint := "model=" + model
	if canonicalTier != "" {
		hint += ";tier=" + canonicalTier
	}
	if !httpguts.ValidHeaderFieldValue(hint) {
		return
	}
	headers.Set(OpenAICodexRoutingHintHeader, hint)
}

// DeleteOpenAIHeaderEqualFold removes every outgoing key matching the trimmed
// header name. It trims keys as well as comparing case-insensitively, covering
// directly constructed header maps. A nil map needs no mutation.
func DeleteOpenAIHeaderEqualFold(headers http.Header, name string) {
	if headers == nil {
		return
	}
	name = strings.TrimSpace(name)
	for key := range headers {
		if strings.EqualFold(strings.TrimSpace(key), name) {
			delete(headers, key)
		}
	}
}

// SetOpenAICodexRoutingHintFromBody clears stale routing hints and, for OAuth-like
// providers, extracts final model and service_tier values from body without
// unescaping unrelated payload fields. Non-OAuth providers delete inherited hints
// without scanning body, while missing or null fields render empty before
// SetOpenAICodexRoutingHint validates them.
func SetOpenAICodexRoutingHintFromBody(headers http.Header, provider *gatewayprovider.ExecutionProvider, body []byte) {
	if headers == nil {
		return
	}
	DeleteOpenAIHeaderEqualFold(headers, OpenAICodexRoutingHintHeader)
	if provider == nil || !provider.View().IsOpenAIOAuthLike() {
		return
	}
	model, serviceTier := readOpenAIRoutingBodyFields(body)
	SetOpenAICodexRoutingHint(headers, provider, model, serviceTier)
}

// BindOpenAIHTTPRoutingCallbacks returns paired RoutingHint and Diagnostics
// callbacks for one HTTP request build. Callers must keep each body slice
// immutable across the paired invocations and pass a distinct slice when rewriting
// payload bytes; model and service_tier are extracted at most once per slice while
// non-OAuth providers still clear stale routing hints before skipping hint encoding.
func BindOpenAIHTTPRoutingCallbacks(
	ctx context.Context,
	provider *gatewayprovider.ExecutionProvider,
	transport string,
) (func(http.Header, []byte), func(http.Header, []byte)) {
	memo := &openAIHTTPRoutingMemo{
		ctx:       ctx,
		provider:  provider,
		transport: transport,
	}
	return memo.routingHint, memo.diagnostics
}

// fields returns the cached (model, service_tier) pair when body points to the
// same immutable backing slice and length, or extracts and caches a fresh pair
// when a distinct slice is supplied. Callers must not mutate a previously passed
// body slice in place between paired RoutingHint and Diagnostics calls.
func (m *openAIHTTPRoutingMemo) fields(body []byte) (string, string) {
	if m.hasCached && m.cachedLen == len(body) && (len(body) == 0 || unsafe.SliceData(body) == m.cachedData) {
		return m.model, m.tier
	}
	m.model, m.tier = readOpenAIRoutingBodyFields(body)
	m.cachedLen = len(body)
	if len(body) > 0 {
		m.cachedData = unsafe.SliceData(body)
	} else {
		m.cachedData = nil
	}
	m.hasCached = true
	return m.model, m.tier
}

// routingHint deletes inherited routing hint headers and encodes a fresh hint
// only when m.provider uses OpenAI OAuth-like routing.
func (m *openAIHTTPRoutingMemo) routingHint(headers http.Header, body []byte) {
	if headers == nil {
		return
	}
	DeleteOpenAIHeaderEqualFold(headers, OpenAICodexRoutingHintHeader)
	if m.provider == nil || !m.provider.View().IsOpenAIOAuthLike() {
		return
	}
	model, serviceTier := m.fields(body)
	SetOpenAICodexRoutingHint(headers, m.provider, model, serviceTier)
}

// diagnostics emits the final routing decision log using cached or freshly
// extracted body fields alongside the current outgoing routing hint state.
func (m *openAIHTTPRoutingMemo) diagnostics(headers http.Header, body []byte) {
	model, serviceTier := m.fields(body)
	LogOpenAIRoutingDiagnostics(
		m.ctx,
		m.provider,
		m.transport,
		model,
		serviceTier,
		strings.TrimSpace(headers.Get(OpenAICodexRoutingHintHeader)) != "",
		"not_applicable",
	)
}

// readOpenAIRoutingBodyFields extracts top-level model and service_tier string
// renderings from a borrowed ParseView of body. Direct path lookups skip
// non-matching root fields by raw bytes without unescaping large escaped scalar
// strings, and matched values are cloned so neither headers nor logs retain body.
func readOpenAIRoutingBodyFields(body []byte) (string, string) {
	root := wirejson.ParseView(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	if !root.IsObject() {
		return "", ""
	}
	return strings.Clone(root.Get("model").String()), strings.Clone(root.Get("service_tier").String())
}

// LogOpenAIRoutingDiagnostics logs final routing metadata for one transport
// decision. A nil context uses background logging and a nil provider uses ID
// zero. String values are trimmed, and the service tier uses protocol
// normalization.
func LogOpenAIRoutingDiagnostics(
	ctx context.Context,
	provider *gatewayprovider.ExecutionProvider,
	transport string,
	model string,
	serviceTier string,
	hintGenerated bool,
	wsAffinityDecision string,
) {
	if ctx == nil {
		ctx = context.Background()
	}
	providerID := int64(0)
	if provider != nil {
		providerID = provider.Record.ID
	}

	logging.FromContext(ctx).Debug("openai routing decision",
		zap.String("component", "service.openai_routing"),
		zap.String("transport", strings.TrimSpace(transport)),
		zap.Int64("provider_id", providerID),
		zap.String("final_model", strings.TrimSpace(model)),
		zap.String("final_service_tier", protocolopenai.ServiceTierValue(serviceTier)),
		zap.Bool("routing_hint_generated", hintGenerated),
		zap.String("ws_affinity_decision", strings.TrimSpace(wsAffinityDecision)),
	)
}

// LogOpenAIRoutingDiagnosticsFromBody logs route values from the final outgoing
// payload. It derives hint presence from the outgoing header map and passes the
// transport and WebSocket affinity decision to the shared diagnostic logger.
func LogOpenAIRoutingDiagnosticsFromBody(
	ctx context.Context,
	provider *gatewayprovider.ExecutionProvider,
	transport string,
	headers http.Header,
	body []byte,
	wsAffinityDecision string,
) {
	model, serviceTier := readOpenAIRoutingBodyFields(body)
	LogOpenAIRoutingDiagnostics(
		ctx,
		provider,
		transport,
		model,
		serviceTier,
		strings.TrimSpace(headers.Get(OpenAICodexRoutingHintHeader)) != "",
		wsAffinityDecision,
	)
}
