package openaiforward

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// responses_converted_ports.go defines the client-protocol-parameterized ports
// consumed by RunConvertedResponses when UseIRConversion is enabled.
// Merging Messages-to-Responses and Chat-to-Responses execution behind a single
// conversion runner keeps dialect resolution, lossless prompt-cache seeding,
// Codex OAuth adaptation, Grok cache routing, and merged response reading on
// one interface without coupling to legacy subset request structs.

// ConvertedResponsesPorts supplies provider preparation, IR dialect resolution,
// transport execution, and merged response-reading callbacks for one attempt.
type ConvertedResponsesPorts interface {
	// PrepareMessages resolves a Messages attempt profile and dispatch target.
	PrepareMessages(context.Context) (MessagesProfile, Dispatch, error)
	// DispatchMessages delegates non-Responses Messages routes with raw client bytes.
	DispatchMessages(context.Context, Dispatch, []byte, string, string) (*Result, error)
	// PrepareChat resolves a Chat attempt profile and resets attempt observations.
	PrepareChat(context.Context) (ChatProfile, error)
	// DispatchChat delegates non-Responses Chat routes with prepared request bytes.
	DispatchChat(context.Context, Dispatch, []byte, string, string) (*Result, error)
	// DefaultChat reports whether dynamic Chat attempt policy selects raw Chat.
	DefaultChat() bool
	// ClientAllowed evaluates Codex official-client restrictions on Chat ingress.
	ClientAllowed(ctx context.Context, body []byte) bool
	// PolicyDenied records local business-policy denial telemetry in Ops.
	PolicyDenied()
	// Reject writes an uncommitted OpenAI rejection response on Chat ingress.
	Reject(status int, kind, message string)
	// SourceError commits response state and writes a local client-protocol error.
	SourceError(source protocol.ProtocolID, status int, kind, message string)

	// BillingModel resolves the billing model from requested and group-mapped names.
	BillingModel(model, fallback string) string
	// UpstreamModel normalizes the billing model for the selected upstream provider.
	UpstreamModel(model string) string
	// APIKeyID returns the authenticated downstream API key identifier.
	APIKeyID() int64
	// IsolateCacheKey namespaces a derived Chat prompt-cache key by API key ID.
	IsolateCacheKey(key string) string
	// ClaudeSession extracts Claude Code session identity from headers or body.
	ClaudeSession(body []byte) string
	// FindDigestKey looks up a reusable prompt-cache key by Anthropic digest prefix.
	FindDigestKey(key int64, chain string) (string, string)
	// ContinuationEnabled reports whether automatic previous_response_id reuse is active.
	ContinuationEnabled(model string) bool
	// ResponseID reads any saved previous_response_id for promptCacheKey.
	ResponseID(ctx context.Context, key string) string
	// ContinuationDisabled reports whether previous_response_id was disabled for key.
	ContinuationDisabled(ctx context.Context, key string) bool

	// ResolveResponsesDialect resolves model capabilities and builds convert.Dialect
	// for the selected provider and target Responses upstream.
	ResolveResponsesDialect(model string, body []byte) (convert.Dialect, error)
	// ConversionRuntime returns the clock and random ID source for convert.Exchange.
	ConversionRuntime() convert.Runtime
	// ConvertCursorResponsesToChat converts an input-shaped Cursor Chat request
	// into Chat Completions JSON bytes via convert.NewExchange when targeting a
	// non-Responses route.
	ConvertCursorResponsesToChat(body []byte) ([]byte, error)

	// BetaFast reports whether inbound Anthropic beta headers requested fast mode.
	BetaFast() bool
	// MessagesEffortValue reconciles explicit Messages max effort with catalog support.
	MessagesEffortValue(clientEffort, model, convertedEffort string) string
	// ToolNameReverse publishes reverse Codex tool aliases for response restoration.
	ToolNameReverse(value map[string]string)
	// ForcedTemplate returns the configured Messages-to-Codex instruction template.
	ForcedTemplate() string
	// ForcedInstructions renders forced Codex instructions into a writable request map.
	ForcedInstructions(body map[string]any, text string, data TemplateData) (bool, error)
	// ProviderIdentity injects Codex provider namespace metadata into a request map.
	ProviderIdentity(body map[string]any, key int64)
	// TurnState reads saved opaque x-codex-turn-state metadata for key.
	TurnState(ctx context.Context, key string) string
	// ApplyEffort applies admitted group reasoning-effort caps on Messages routes.
	ApplyEffort(ctx context.Context, body []byte) ([]byte, bool, error)
	// ApplyFast applies provider fast-tier policy on Messages routes.
	ApplyFast(ctx context.Context, model string, body []byte) ([]byte, error)
	// ApplyChatFast applies provider fast-tier policy on Chat routes.
	ApplyChatFast(ctx context.Context, model string, body []byte) ([]byte, error)
	// ResolvedServiceTier resolves the final completion service tier pointer.
	ResolvedServiceTier(tier *string) *string

	// GrokCacheIdentity derives scoped Grok prompt-cache identity for Messages bridges.
	GrokCacheIdentity(body []byte, key, model string) string
	// PatchGrokBody applies Grok model-specific Responses request adjustments.
	PatchGrokBody(body []byte, model string) ([]byte, error)
	// GrokFreeToolRoute applies Free-tier Grok native search companion cache routing.
	GrokFreeToolRoute(body, intent []byte, key string) ([]byte, error)

	// Credential resolves upstream authentication for Messages attempts.
	Credential(ctx context.Context) (string, error)
	// AccessToken resolves upstream authentication for Chat attempts.
	AccessToken(ctx context.Context) (string, error)
	// BindMessagesBridge marks request context as an active Messages-to-Codex bridge.
	BindMessagesBridge(v bool)
	// Build constructs the outgoing Responses HTTP request for Messages attempts.
	Build(_ context.Context, ctx context.Context, body []byte, token string, stream bool, key, grokIdentity string) (*http.Request, error)
	// BuildChat constructs the outgoing Responses HTTP request for Chat attempts.
	BuildChat(ctx context.Context, body []byte, token, key string) (*http.Request, error)
	// IsolatedSessionID formats a deterministic UUID session_id header for Messages.
	IsolatedSessionID(key int64, cache string) string
	// UpstreamSessionKey formats the isolated session seed hashed for Chat session_id.
	UpstreamSessionKey(id int64, key string) string
	// Header reads an inbound client HTTP header value by name.
	Header(key string) string

	// PrepareTransport initializes proxy routing for the selected provider attempt.
	PrepareTransport()
	// Send executes the prepared upstream HTTP request.
	Send(r *http.Request) (*http.Response, error)
	// TransportError classifies network transport errors for retry or presentation.
	TransportError(ctx context.Context, err error) error
	// ReadErrorBody reads bounded upstream error bytes without replacing resp.Body.
	ReadErrorBody(r *http.Response) []byte
	// ReadUpstreamError reads bounded upstream error bytes and installs a replay reader.
	ReadUpstreamError(r *http.Response) ([]byte, string)
	// IsAgentIdentity reports whether the provider uses recoverable Agent Identity tasks.
	IsAgentIdentity(ctx context.Context) bool
	// RecoverAgentTask refreshes an invalid Agent Identity task before retry.
	RecoverAgentTask(ctx context.Context) error
	// RedactErrorBody scrubs sensitive provider identifiers from upstream error bytes.
	RedactErrorBody(ctx context.Context, body []byte) []byte
	// DisableContinuation disables automatic previous_response_id reuse for key.
	DisableContinuation(ctx context.Context, key string)
	// DeleteResponseID deletes a stale previous_response_id entry for key.
	DeleteResponseID(ctx context.Context, key string)
	// FailoverHTTP evaluates provider failover policy on HTTP >= 400 responses.
	FailoverHTTP(ctx context.Context, r *http.Response, body []byte, msg, model string) error
	// SourceErrorResponse formats terminal HTTP >= 400 upstream errors for source.
	SourceErrorResponse(source protocol.ProtocolID, r *http.Response, model string) (*Result, error)

	// UpdateGrokUsage records Grok OAuth quota headers on HTTP 2xx responses.
	UpdateGrokUsage(ctx context.Context, model string, h http.Header, status int)
	// BindTurnState persists x-codex-turn-state response headers for key.
	BindTurnState(ctx context.Context, key, state string)
	// Sink returns the synchronous downstream OutputSink for response writing.
	Sink() upstream.OutputSink
	// ConvertedResponseOptions builds merged streaming/buffered reader callbacks.
	ConvertedResponseOptions(r *http.Response, source protocol.ProtocolID, original, billing, model string, requestBodyLen int) openai.ConvertedResponseOptions
	// CyberPolicy reports whether upstream cyber-policy rejection was recorded.
	CyberPolicy() bool
	// BindResponseID saves a completed response ID for subsequent continuation turns.
	BindResponseID(ctx context.Context, key, id string)
	// BindDigestKey binds an Anthropic digest prefix chain to promptCacheKey.
	BindDigestKey(id int64, chain, key, matched string)
	// UpdateCodexUsage records Codex OAuth rate-limit headers after completion.
	UpdateCodexUsage(ctx context.Context, h http.Header)
}

// ConvertedResponsesCarrier allows MessagesPorts or ChatPorts implementations
// to opt into RunConvertedResponses when UseIRConversion is enabled while
// keeping legacy port interfaces and callers unchanged.
type ConvertedResponsesCarrier interface {
	// IRConvertedPorts returns the active ConvertedResponsesPorts when IR
	// conversion is enabled on the adapter, or false to run the legacy path.
	IRConvertedPorts() (ConvertedResponsesPorts, bool)
}
