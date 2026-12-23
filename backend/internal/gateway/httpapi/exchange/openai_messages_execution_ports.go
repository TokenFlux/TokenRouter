package exchange

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewayresponses "github.com/TokenFlux/TokenRouter/internal/gateway/provider/responses"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// openai_messages_execution_ports.go binds Messages and Chat conversion
// runners to request preparation and response services.
// Messages conversion needs prompt-cache and turn-state identities that follow
// the selected provider and downstream key across turns. The adapter binds
// those identities to the same HTTP request used for model and error
// observation, while the shared Messages runner owns conversion, response
// resources and recovery ordering.
//
// The process-local turn-state store retains opaque Codex turn state under a
// TTL deadline keyed by provider, API Key and prompt identity. Digest history
// is published through AnthropicPromptCache with ordered prefix replacement.
// Fresh adapter transport state belongs to one attempt, while the services and
// session stores are shared across calls so body rewrites, stored cache keys
// and observed output stay attached to their intended request.

// OpenAICompatMessagesBridgeContextKey identifies the enabled request hint consumed by
// Codex compatibility handling after Messages input has been converted into Responses.
const OpenAICompatMessagesBridgeContextKey = "openai_compat_messages_bridge"

// openAIMessagesExecutionAdapter binds one text attempt to provider, HTTP and
// session services.
type openAIMessagesExecutionAdapter struct {
	proxyURL string // proxy selected for native Messages dispatch only
	// s, c, provider and tls are borrowed for one synchronous attempt. Services
	// remain shared across calls, while Prepare can replace provider before
	// credential, request and output callbacks consume that attempt state.
	s *OpenAITextExecutor // shared text execution services
	c *gin.Context        // active HTTP request context
	// selected protocol attempt provider
	provider *gatewayprovider.ExecutionProvider
	// tls carries supplied routing matches through request construction. Its
	// storage is borrowed, so callers keep it stable until forwarding finishes.
	tls []egress.TLSFingerprintRouterMatchResult
}

// compatResponseKey namespaces a trimmed prompt-cache identity by provider and
// authenticated API-key ID. Missing provider or blank key returns empty;
// missing HTTP context supplies key ID zero, and the session helper constructs
// the shared storage key.
func compatResponseKey(c *gin.Context, provider *gatewayprovider.ExecutionProvider, promptCacheKey string) string {
	key := strings.TrimSpace(promptCacheKey)
	if provider == nil || key == "" {
		return ""
	}
	apiKeyID := int64(0)
	if c != nil {
		apiKeyID = gatewayhttp.APIKeyIDFromContext(c)
	}
	return session.CompatResponseKey(provider.Record.ID, apiKeyID, key)
}

// SetOpenAICompatMessagesBridgeContext records enabled Messages-bridge state
// in the request. Nil contexts and false values are ignored, so passing false
// does not clear a true marker left by another preparation on this same
// context.
func SetOpenAICompatMessagesBridgeContext(c *gin.Context, enabled bool) {
	if c == nil || !enabled {
		return
	}
	c.Set(OpenAICompatMessagesBridgeContextKey, true)
}

// IsOpenAICompatMessagesBridgeContext reports a correctly typed true
// Messages-bridge marker. Missing context, absent entry or a differently typed
// value returns false; the marker is a request hint consumed by compatibility
// handling.
func IsOpenAICompatMessagesBridgeContext(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(OpenAICompatMessagesBridgeContextKey)
	if !ok {
		return false
	}
	enabled, ok := value.(bool)
	return ok && enabled
}

// PrepareMessages resolves this attempt's provider and resets model, endpoint and
// reverse-tool observations before preparing identity. It replaces provider
// state on successful route resolution even if later identity preparation
// fails. The returned profile carries platform and credential state.
//
// Native Anthropic and adaptive protocol routes choose NativeMessages
// dispatch, while raw-Chat model policy or a resolved other-platform Chat preference
// selects Chat conversion. The remaining route uses Responses conversion.
// The outer request retains the same target throughout local recovery.
func (p *openAIMessagesExecutionAdapter) PrepareMessages(ctx context.Context) (gatewayprovider.MessagesProfile, error) {
	provider, err := gatewayprovider.TextDispatchTarget(ctx, p.provider)
	if err != nil {
		return gatewayprovider.MessagesProfile{}, err
	}
	p.provider = provider
	gatewayhttp.BeginUpstreamResponseModelObservation(p.c)
	gatewayhttp.ClearActualOpenAIUpstreamEndpoint(p.c)
	if gatewayprovider.ExecutionModelPolicy(provider).RawChat() {
		gatewayhttp.SetActualOpenAIUpstreamEndpoint(p.c, "/v1/chat/completions")
	}
	gatewayhttp.SetCodexToolNameReverse(p.c, nil)
	gatewayhttp.PrepareCodexIdentity(p.c, provider)
	profile := gatewayprovider.MessagesProfile{Profile: openAIForwardProfile(provider), ID: provider.Record.ID, GrokOAuth: provider.View().IsGrokOAuth()}
	route := provider.Route.Protocol()
	if route == "" {
		switch {
		case profile.Upstream == protocol.ProtocolAnthropicMessages || gatewayprovider.ExecutionProtocolTarget(provider).IsAdaptiveAPIProtocol():
			route = protocol.ProtocolAnthropicMessages
		case profile.Upstream == protocol.ProtocolOpenAIChatCompletions || !provider.View().HasProtocolEndpointDefaults() && gatewayhttp.ResolveOpenAITextProtocolForAttempt(p.c, provider, protocolopenai.TextProtocolResponses) == protocolopenai.TextProtocolChatCompletions:
			route = protocol.ProtocolOpenAIChatCompletions
		default:
			route = protocol.ProtocolOpenAIResponses
		}
	}
	profile.Upstream = route
	return profile, nil
}

// DispatchMessages handles the selected Messages or Chat endpoint using
// the same attempt credentials, model snapshot and transport settings.
func (p *openAIMessagesExecutionAdapter) DispatchMessages(ctx context.Context, route protocol.ProtocolID, body []byte, model string) (*gatewayexecution.Observation, error) {
	var r *gatewayexecution.Observation
	var err error
	if route == protocol.ProtocolAnthropicMessages {
		r, err = p.s.NativeMessages(ctx, p.c, p.provider, body, model)
	} else {
		r, err = p.s.MessagesViaRawChat(ctx, p.c, p.provider, body, model, p.tls...)
	}
	return r.DetachUsage(), err
}

// Error marks semantic commitment and writes the current request's rejection in
// Anthropic format. When event-stream framing is already committed, it emits a
// terminal Anthropic SSE error event and records Ops stream status instead of
// appending raw JSON.
func (p *openAIMessagesExecutionAdapter) Error(status int, kind, message string) {
	gatewayhttp.MarkResponseCommitted(p.c)
	if gatewayhttp.CommittedSSE(p.c) {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(p.c, status, kind, message, true)
		return
	}
	gatewayhttp.WriteAnthropicError(p.c, status, kind, "", message)
}

// ClaudeSession extracts the supported Claude Code session seed from headers
// or body.
func (p *openAIMessagesExecutionAdapter) ClaudeSession(body []byte) string {
	return ExtractClaudeCodeSessionID(p.c, body)
}

// FindDigestKey searches the shared prompt cache by provider, key ID and
// digest chain. A missing provider supplies ID zero to the cache; the returned
// key and matched chain guide later history binding in RunConvertedResponses.
func (p *openAIMessagesExecutionAdapter) FindDigestKey(key int64, chain string) (string, string) {
	var id int64
	if p.provider != nil {
		id = p.provider.Record.ID
	}
	return p.s.PromptCache.Find(id, key, chain)
}

// Debug writes supplied structured execution diagnostics through the shared
// logger.
func (p *openAIMessagesExecutionAdapter) Debug(msg string, fields ...zap.Field) {
	logging.L().Debug(msg, fields...)
}

// ToolNameReverse installs this attempt's Codex reverse-tool names in request
// state.
func (p *openAIMessagesExecutionAdapter) ToolNameReverse(value map[string]string) {
	gatewayhttp.SetCodexToolNameReverse(p.c, value)
}

// ForcedInstructions delegates template rendering using the writable request
// map and supplied template data. The returned change flag identifies
// installed instructions, and a render error stops RunConvertedResponses before outgoing
// request serialization.
func (p *openAIMessagesExecutionAdapter) ForcedInstructions(body map[string]any, text string, data gatewayresponses.TemplateData) (bool, error) {
	return applyForcedCodexInstructionsTemplate(body, text, forcedCodexInstructionsTemplateData(data))
}

// TurnState reads opaque process-local state for this provider/key/prompt
// identity. Expiry and same-key update coordination follow CompatResponses
// rather than the unused context argument.
func (p *openAIMessagesExecutionAdapter) TurnState(ctx context.Context, key string) string {
	return p.s.Continuation.TurnState(compatResponseKey(p.c, p.provider, key))
}

// ApplyFast applies current provider fast-tier policy to the prepared
// Responses body. A BlockedError marks local policy limitation and writes
// Anthropic forbidden output; RunConvertedResponses returns that preparation error
// before acquiring upstream request resources.
func (p *openAIMessagesExecutionAdapter) ApplyFast(ctx context.Context, model string, body []byte) ([]byte, error) {
	updated, err := tierpolicy.ApplyBody(body, p.s.FastPolicy.Input(ctx, p.provider, model))
	if blocked, ok := errors.AsType[*tierpolicy.BlockedError](err); ok {
		gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		p.Error(403, "forbidden_error", blocked.Message)
	}
	return updated, err
}

// ResolvedServiceTier combines observed request tier with the supplied
// outgoing tier for result attribution.
func (p *openAIMessagesExecutionAdapter) ResolvedServiceTier(tier *string) *string {
	return gatewayhttp.ResolvedOpenAIUpstreamServiceTier(p.c, tier)
}

// ReadErrorBody delegates bounded upstream error capture while retaining
// available partial bytes. The shared reader suppresses read errors and leaves
// body cleanup with the caller, which can replace the capture for later
// protocol handling.
func (p *openAIMessagesExecutionAdapter) ReadErrorBody(r *http.Response) []byte {
	return p.s.Output.ReadErrorBody(r)
}

// IsAgentIdentity reports whether this selected provider uses Agent Identity
// execution credentials.
func (p *openAIMessagesExecutionAdapter) IsAgentIdentity(ctx context.Context) bool {
	return p.s.Requests.Identity.UsesAgentIdentity(ctx, p.provider)
}

// RecoverAgentTask delegates recovery using the selected provider's current
// task ID. The identity service owns the exchange and credential update;
// RunConvertedResponses controls whether this request has already consumed its recovery
// attempt.
func (p *openAIMessagesExecutionAdapter) RecoverAgentTask(ctx context.Context) error {
	return p.s.Requests.Identity.Recover(ctx, p.provider, p.provider.View().GetCredential("task_id"))
}

// RedactErrorBody delegates captured error cleanup using this provider's
// execution identity. Callers retain the returned bytes for health and
// protocol handling; the identity service decides whether it can replace
// sensitive provider fields.
func (p *openAIMessagesExecutionAdapter) RedactErrorBody(ctx context.Context, body []byte) []byte {
	return p.s.Requests.Identity.Redact(ctx, p.provider, body)
}

// FailoverHTTP delegates text HTTP recovery classification for the selected
// provider. A nil concrete failure returns a nil error interface; a classified
// failure reaches the runner before final protocol writing, with output-window
// enforcement left to outer execution.
func (p *openAIMessagesExecutionAdapter) FailoverHTTP(ctx context.Context, r *http.Response, body []byte, msg, model string) error {
	failure := p.s.httpFailover(ctx, p.c, p.provider, r, body, msg, model)
	// A nil concrete pointer is an absent recovery proposal. Return nil as an
	// error interface so the runner continues to its final Messages rejection path.
	if failure == nil {
		return nil
	}
	return failure
}

// ErrorResponse handles the captured upstream rejection through the Messages
// error formatter. It returns the handler error and no result; the runner has
// prepared a replayable body and retains its overall response cleanup.
func (p *openAIMessagesExecutionAdapter) ErrorResponse(r *http.Response, model string) (*gatewayexecution.Observation, error) {
	_, err := p.s.messagesError(r, p.c, p.provider, model)
	return nil, err
}

// UpdateGrokUsage delegates Grok quota-header observation for this response
// and model.
func (p *openAIMessagesExecutionAdapter) UpdateGrokUsage(ctx context.Context, model string, h http.Header, status int) {
	p.s.Grok.Health.ObserveResponse(ctx, p.provider.View(), h, status, model)
}

// BindTurnState stores opaque state for the selected provider/key/prompt
// identity and renews its expiration deadline in process-local storage.
func (p *openAIMessagesExecutionAdapter) BindTurnState(ctx context.Context, key, state string) {
	p.s.Continuation.BindTurnState(compatResponseKey(p.c, p.provider, key), state)
}

// Sink binds synchronous upstream output to this HTTP request's response
// writer.
func (p *openAIMessagesExecutionAdapter) Sink() upstream.OutputSink {
	return gatewayhttp.NewResponseSink(p.c)
}

// CyberPolicy reports whether this request holds observed OpenAI cyber-policy
// evidence.
func (p *openAIMessagesExecutionAdapter) CyberPolicy() bool {
	return gatewayhttp.GetOpsCyberPolicy(p.c) != nil
}

// BindDigestKey publishes the Anthropic digest-chain cache binding for this
// provider and downstream key. Missing executor or provider is ignored;
// callers supply ResponseTTL when both are present. Nil PromptCache is handled
// by its binder, which owns ordered prefix publication and expiry.
func (p *openAIMessagesExecutionAdapter) BindDigestKey(id int64, chain, key, matched string) {
	if p.s == nil || p.provider == nil {
		return
	}
	p.s.PromptCache.Bind(p.provider.Record.ID, id, chain, key, matched, p.s.ResponseTTL())
}

// UpdateCodexUsage parses response quota headers and passes any snapshot to
// the shared Codex observer. Missing snapshot causes no observation; the
// observer handles nil service/storage, throttling and asynchronous
// persistence under its own lifecycle rules.
func (p *openAIMessagesExecutionAdapter) UpdateCodexUsage(ctx context.Context, h http.Header) {
	if snapshot := openai.ParseCodexRateLimitHeaders(h); snapshot != nil {
		p.s.CodexUsage.Observe(ctx, p.provider.Record.ID, snapshot)
	}
}

// DispatchResponses performs one HTTP exchange. Pass-through observes latency
// and requires an attached proxy ID. Conversion uses any loaded proxy.
func (p *openAIMessagesExecutionAdapter) DispatchResponses(ctx context.Context, r *http.Request, passthrough bool) (*http.Response, error) {
	record := p.provider.View()
	proxy := ""
	if record.Proxy != nil && (!passthrough || record.ProxyID != nil) {
		proxy = record.Proxy.URL()
	}
	var started time.Time
	if passthrough {
		started = time.Now()
	}
	gatewayhttp.ResetResponseModel(p.c)
	resp, err := p.s.Requests.Transport.DoWithTLS(r, proxy, record.ID, record.Concurrency, p.s.Requests.TLSProfile(p.provider, p.tls...))
	if passthrough {
		gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	}
	if err != nil {
		return nil, p.s.Requests.Failure.Handle(ctx, p.c, p.provider, err, passthrough)
	}
	return resp, nil
}

// BillingModel applies effort-aware provider model policy to the requested and
// group-fallback model.
func (p *openAIMessagesExecutionAdapter) BillingModel(model, fallback string) string {
	policy := gatewayprovider.ExecutionModelPolicy(p.provider)
	if p.c != nil && p.c.Request != nil {
		policy = policy.WithContext(p.c.Request.Context())
	}
	return policy.ForwardModel(model, fallback)
}

// UpstreamModel normalizes the billing model for this provider's
// OpenAI-compatible upstream.
func (p *openAIMessagesExecutionAdapter) UpstreamModel(model string) string {
	return gatewayprovider.ExecutionModelPolicy(p.provider).NormalizeOpenAI(model)
}

// GrokCacheIdentity resolves the request's isolated Grok cache identity from
// body, key and model.
func (p *openAIMessagesExecutionAdapter) GrokCacheIdentity(body []byte, key, model string) string {
	return ResolveGrokCacheIdentity(p.c, body, key, model)
}

// PrepareTransport refreshes the selected proxy for native Messages only.
func (p *openAIMessagesExecutionAdapter) PrepareTransport() {
	p.proxyURL = ""
	if p.provider.Record.Proxy != nil {
		p.proxyURL = p.provider.Record.Proxy.URL()
	}
}

// ReadUpstreamError delegates bounded capture, original-body closure and
// replay-body replacement. Callers supply a live response/body; the returned
// message is query-sanitized while returned bytes are the captured content for
// subsequent identity redaction and classification.
func (p *openAIMessagesExecutionAdapter) ReadUpstreamError(r *http.Response) ([]byte, string) {
	return p.s.Output.ReadReplayableError(r)
}
