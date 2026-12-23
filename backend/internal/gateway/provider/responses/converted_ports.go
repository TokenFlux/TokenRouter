package responses

import (
	"context"
	"net/http"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// converted_ports.go defines request building, observation and response
// services for one selected Responses upstream. The ingress owns target
// selection and is re-entered only for explicitly permitted local repairs.

// TemplateData supplies current instructions and model identities to forced template rendering.
type TemplateData struct {
	// ExistingInstructions is the current instruction text; OriginalModel is the
	// client model; NormalizedModel is the pre-mapping Messages model;
	// BillingModel is the charge model; UpstreamModel is the vendor model.
	ExistingInstructions, OriginalModel, NormalizedModel, BillingModel, UpstreamModel string
}

// ConversionPlan freezes identity at the point the upstream model is resolved.
// Body transformation and header construction must isolate a key identically.
type ConversionPlan struct {
	BillingModel, UpstreamModel string
	APIKeyID                    int64
	IdentityNamespace           string
	ForcedTemplate              string
	BetaFast, HasConversationID bool
}

// ResponsesExchange is the common transport and observation boundary for both
// Responses adapters. The caller owns the request, repair budget and response body.
type ResponsesExchange interface {
	ReadErrorBody(*http.Response) []byte
	IsAgentIdentity(context.Context) bool
	RecoverAgentTask(context.Context) error
	Sink() upstream.OutputSink
	ResolvedServiceTier(*string) *string
	UpdateCodexUsage(context.Context, http.Header)
	DispatchResponses(context.Context, *http.Request, bool) (*http.Response, error)
}

// ConvertedResponsesPorts binds conversion-specific policy, re-entry and source
// delivery to one selected attempt. Conversion owns the exchange and its body.
type ConvertedResponsesPorts interface {
	ResponsesExchange
	ConversionPlan(model, fallback string) ConversionPlan
	ApplyConvertedTier(context.Context, protocol.ProtocolID, string, []byte) ([]byte, error)
	PrepareGrok(body []byte, key, model string, oauth bool) ([]byte, string, error)
	ConvertedCredential(ctx context.Context, source protocol.ProtocolID, bridge bool) (string, error)
	BuildConverted(ctx context.Context, body []byte, token, key, grokIdentity string, grokMessages bool) (*http.Request, error)

	// Rebuild repeats source preparation on this same target after an
	// admitted repair. It does not select a provider or acquire a new slot.
	Rebuild(context.Context, compat.TextInput) (*gatewayexecution.Observation, error)
	// Reject writes an uncommitted OpenAI rejection response on Chat ingress.
	Reject(status int, kind, message string)
	// SourceError marks response commitment and writes a local error in source's
	// client protocol envelope. Already committed SSE streams receive an untimed
	// terminal SSE error event instead of raw JSON.
	SourceError(source protocol.ProtocolID, status int, kind, message string)

	// ClaudeSession extracts Claude Code session identity from request headers or body.
	ClaudeSession(body []byte) string
	// FindDigestKey looks up a reusable prompt-cache key by Anthropic digest prefix.
	FindDigestKey(key int64, chain string) (string, string)

	// ResolveResponsesDialect resolves model capabilities from body and builds the
	// target convert.Dialect for the selected provider and Responses upstream.
	// Successful capability lookup updates attempt provider state before returning.
	ResolveResponsesDialect(model string, body []byte) (ir.Dialect, error)
	// MessagesEffortValue reconciles explicit Messages max effort with catalog support.
	MessagesEffortValue(clientEffort, model, convertedEffort string) string
	// ToolNameReverse publishes copied reverse Codex tool aliases into request
	// state for response restoration and clears stale session entries. Callers
	// keep value immutable while copying completes.
	ToolNameReverse(value map[string]string)
	// ForcedInstructions renders forced Codex instructions into a writable request
	// map and reports whether text was installed. Template rendering errors abort
	// request preparation before outgoing serialization.
	ForcedInstructions(body map[string]any, text string, data TemplateData) (bool, error)
	// TurnState reads saved opaque x-codex-turn-state metadata for key from session state.
	TurnState(ctx context.Context, key string) string

	// RedactErrorBody scrubs sensitive provider identifiers from captured upstream error bytes.
	RedactErrorBody(ctx context.Context, body []byte) []byte
	// FailoverHTTP evaluates provider health policy on HTTP >= 400 upstream
	// responses. Non-nil errors request provider switching in the outer loop,
	// while nil keeps the response for terminal client error formatting.
	FailoverHTTP(ctx context.Context, r *http.Response, body []byte, msg, model string) error
	// SourceErrorResponse presents terminal HTTP >= 400 upstream rejections in
	// source's client error format using the replayable body on r. Callers keep
	// ownership of closing r.Body after handling finishes.
	SourceErrorResponse(source protocol.ProtocolID, r *http.Response, model string) (*gatewayexecution.Observation, error)

	// UpdateGrokUsage records Grok OAuth quota headers on HTTP 2xx responses.
	UpdateGrokUsage(ctx context.Context, model string, h http.Header, status int)
	// BindTurnState stores non-blank opaque x-codex-turn-state header text for
	// key in process-local continuation storage and renews its expiration window.
	// Blank state values are ignored by the caller before binding.
	BindTurnState(ctx context.Context, key, state string)
	// ConvertedResponseOptions builds client-protocol-aware callbacks for
	// ReadConvertedStreaming and ReadConvertedBuffered on the live HTTP response.
	// Callers retain request state and close r.Body after reading returns.
	ConvertedResponseOptions(r *http.Response, source protocol.ProtocolID, original, billing, model string, requestBodyLen int) openai.ConvertedResponseOptions
	// CyberPolicy reports whether upstream cyber-policy rejection was recorded on this attempt.
	CyberPolicy() bool
	// BindDigestKey binds an Anthropic digest prefix chain to promptCacheKey in cache storage.
	BindDigestKey(id int64, chain, key, matched string)
}
