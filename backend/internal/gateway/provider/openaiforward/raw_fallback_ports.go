package openaiforward

import (
	"context"
	"encoding/json"
	"net/http"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// raw_fallback_ports.go defines conversion, model policy, transport, and
// output callbacks for Chat-only upstream attempts across legacy and merged IR
// execution paths. Chat-only targets need client request conversion before
// exchange and matching output conversion during response reading while
// keeping mapped billing models and provider credentials scoped to one attempt.
//
// Legacy RawFallbackPorts retains subset-struct conversions and saved plaintext
// reasoning callbacks, while ConvertedRawChatPorts and ConvertedRawChatCarrier
// parameterize dialect resolution, model-attribute preparation, fast-tier
// policies, error formatting, and merged response reading by client ProtocolID
// without coupling to subset structs or external reasoning caches.

// RawFallbackPorts supplies the selected attempt's Chat fallback and output operations.
type RawFallbackPorts interface {
	// AnthropicToChat resolves model capabilities and converts the supplied
	// Messages request to Chat. Capability publication can precede a later
	// conversion failure, and callers stop before exchange when conversion returns
	// an error.
	AnthropicToChat(*protocolanthropic.AnthropicRequest) (*protocolopenai.ChatCompletionsRequest, error)
	// Profile returns the selected provider's platform, credential, and protocol
	// capability snapshot.
	Profile() MessagesProfile
	// Error writes the selected client protocol's local request failure response.
	Error(int, string, string)
	// BillingModel selects the charge model using provider mapping and a caller
	// default.
	BillingModel(string, string) string
	// UpstreamModel normalizes the charge model for the selected upstream
	// provider.
	UpstreamModel(string) string
	// MessagesEffort resolves converted reasoning effort from Anthropic controls
	// and model attributes.
	MessagesEffort(*protocolanthropic.AnthropicRequest, string, string) string
	// PrepareModel applies selected-provider model attributes to the outgoing Chat
	// request bytes.
	PrepareModel(context.Context, []byte) ([]byte, error)
	// ApplyEffort applies group reasoning limits to converted outgoing request
	// bytes. Its changed result identifies adopted controls; a policy error writes
	// the bound client rejection and stops forwarding.
	ApplyEffort(context.Context, []byte) ([]byte, bool, error)
	// FastFallback applies provider fast-tier policy to the outgoing Chat request
	// bytes.
	FastFallback(context.Context, string, []byte) ([]byte, error)
	// Debug writes the supplied structured diagnostic fields through the execution
	// logger.
	Debug(string, ...zap.Field)
	// RecacheInput records plaintext reasoning from Responses history before Chat
	// conversion runs.
	RecacheInput(json.RawMessage)
	// ReasoningContent looks up saved reasoning text for an opaque response item
	// identifier.
	ReasoningContent(string) string
	// ObserveModel records the mapped upstream model for this request attempt.
	ObserveModel(string)
	// Target returns the Chat-compatible credential and endpoint for the selected
	// provider.
	Target(context.Context) (string, string, error)
	// Endpoint records the actual selected upstream request path in request
	// observations.
	Endpoint(string)
	// SendCC exchanges a converted Chat request using the provider and TLS state.
	// The runner closes a successful response body after client output or final
	// HTTP error handling finishes.
	SendCC(context.Context, string, []byte, bool, string) (*http.Response, error)
	// ReadUpstreamError captures bounded upstream error bytes and closes the
	// consumed network body. The installed adapter replaces the body for later
	// presentation and returns a query-sanitized explanation alongside captured
	// bytes.
	ReadUpstreamError(*http.Response) ([]byte, string)
	// FailoverHTTP applies provider failure policy before final client error
	// presentation. A nonnil result returns recovery guidance to the outer
	// provider loop; nil keeps the current response for its protocol presenter.
	FailoverHTTP(context.Context, *http.Response, []byte, string, string) error
	// AnthropicError presents HTTP failure through the Messages-compatible error
	// writer and returns its observation.
	AnthropicError(*http.Response, string) (*Result, error)
	// ResponsesError presents HTTP failure through Responses output using the
	// prepared body and model.
	ResponsesError(context.Context, *http.Response, []byte, string) (*Result, error)
	// Sink returns the synchronous client output destination for this provider
	// attempt.
	Sink() upstream.OutputSink
	// RawOptions binds response reading to this request and its client protocol.
	// The installed fallback adapter supplies no provider to the reader options,
	// so provider-specific raw transforms use that absent input.
	RawOptions(*http.Response, string, string, *string) openai.RawResponseOptions
}

// ConvertedRawChatPorts supplies client-protocol-parameterized dialect
// resolution, model preparation, transport execution, and merged response
// reading callbacks for RunConvertedRawChat when UseIRConversion is enabled.
type ConvertedRawChatPorts interface {
	// Profile returns the selected provider's platform, credential, and protocol
	// capability snapshot for this Chat attempt.
	Profile() MessagesProfile
	// SourceError marks response commitment and writes a local error in source's
	// client protocol envelope. Already committed SSE streams receive an untimed
	// terminal SSE error event instead of raw JSON.
	SourceError(source protocol.ProtocolID, status int, kind, message string)
	// BillingModel selects the charge model from requested and group-mapped names.
	// Non-empty group mappings or caller fallbacks override the client model when
	// no explicit provider billing override applies.
	BillingModel(model, fallback string) string
	// UpstreamModel normalizes the charge model for the selected upstream provider.
	UpstreamModel(model string) string
	// ResolveChatDialect resolves target Chat Completions model rules from body
	// and builds the convert.Dialect for the selected provider attempt. Successful
	// resolution publishes capabilities onto the attempt provider before returning.
	ResolveChatDialect(model string, body []byte) (convert.Dialect, error)
	// ConversionRuntime returns the wall-clock and random ID source for convert.Exchange.
	ConversionRuntime() convert.Runtime
	// MessagesEffortValue reconciles explicit Anthropic max client effort against
	// resolved catalog attributes on the selected provider, retaining "max" when
	// supported or unknown and downgrading converted "max" to "xhigh" when
	// explicitly unsupported. Other client effort values return convertedEffort
	// unchanged without inspecting catalog capabilities.
	MessagesEffortValue(clientEffort, model, convertedEffort string) string
	// PrepareModel applies selected-provider Chat model attributes to outgoing
	// request bytes before group effort or fast-tier policies run. Capability or
	// parameter errors return before target resolution or upstream HTTP exchange proceeds.
	PrepareModel(ctx context.Context, body []byte) ([]byte, error)
	// ApplyEffort applies admitted group reasoning-effort caps to converted
	// Messages-source Chat request bytes. Over-limit errors mark local policy
	// denial, write an Anthropic 403 rejection, and stop upstream forwarding.
	ApplyEffort(ctx context.Context, body []byte) ([]byte, bool, error)
	// ApplySourceFast applies provider fast-tier policy to outgoing Chat bytes and
	// formats any BlockedError in source's client protocol envelope. Callers stop
	// request preparation whenever a non-nil policy error is returned.
	ApplySourceFast(ctx context.Context, source protocol.ProtocolID, model string, body []byte) ([]byte, error)
	// Debug writes structured diagnostic fields through the execution logger.
	Debug(msg string, fields ...zap.Field)
	// ObserveModel records the mapped upstream model on request diagnostics.
	ObserveModel(model string)
	// Target resolves the Chat-compatible credential and validated endpoint URL
	// for the selected provider attempt. Credential or URL validation errors stop
	// request preparation before any upstream network exchange begins.
	Target(ctx context.Context) (string, string, error)
	// Endpoint records the actual upstream request path on request observations.
	Endpoint(endpoint string)
	// SendCC exchanges a prepared Chat request body using the provider transport
	// and TLS routing state. Callers close successful response bodies after
	// response reading or final HTTP error presentation completes.
	SendCC(ctx context.Context, targetURL string, body []byte, stream bool, apiKey string) (*http.Response, error)
	// ReadUpstreamError captures bounded upstream error bytes, closes the consumed
	// network body, and installs a replayable reader on resp. Returned message
	// strings sanitize query parameters before failure classification runs.
	ReadUpstreamError(resp *http.Response) ([]byte, string)
	// FailoverHTTP evaluates provider health policy on HTTP >= 400 upstream
	// responses. Non-nil errors return recovery guidance to the outer provider
	// loop, while nil keeps resp for terminal client error formatting.
	FailoverHTTP(ctx context.Context, resp *http.Response, body []byte, msg, model string) error
	// SourceErrorResponse formats terminal HTTP >= 400 upstream rejections in
	// source's client error envelope using the replayable body on resp. Callers
	// retain ownership of closing resp.Body after handling finishes.
	SourceErrorResponse(ctx context.Context, source protocol.ProtocolID, resp *http.Response, requestBody []byte, model string) (*Result, error)
	// UpdateGrokUsage records parsed Grok OAuth quota-header snapshots on HTTP 2xx
	// Chat responses and clears recoverable OAuth rate-limit state when quota
	// headers are absent. Nil executors, providers, or Grok health services return
	// safely without mutating account state.
	UpdateGrokUsage(ctx context.Context, model string, headers http.Header, status int)
	// Sink returns the synchronous downstream OutputSink for response writing.
	Sink() upstream.OutputSink
	// ConvertedRawOptions builds client-protocol-aware reader, observation, and
	// terminal error callbacks for ReadRawChatConvertedStreaming and
	// ReadRawChatConvertedBuffered on the live HTTP response. Callers keep request
	// state and resp alive until reading finishes and close resp.Body afterward.
	ConvertedRawOptions(resp *http.Response, source protocol.ProtocolID, original, billing, model string, serviceTier *string, requestBodyLen int) openai.ConvertedRawChatOptions
	// CyberPolicy reports whether upstream cyber-policy rejection was recorded on this attempt.
	CyberPolicy() bool
}

// ConvertedRawChatCarrier allows RawFallbackPorts implementations to opt into
// RunConvertedRawChat when UseIRConversion is enabled while keeping legacy
// fallback port interfaces and callers unchanged.
type ConvertedRawChatCarrier interface {
	// IRConvertedRawChatPorts returns the active ConvertedRawChatPorts and true
	// when IR conversion is enabled on the adapter. Disabled or nil adapters
	// return nil and false so callers execute legacy fallback runners unchanged.
	IRConvertedRawChatPorts() (ConvertedRawChatPorts, bool)
}
