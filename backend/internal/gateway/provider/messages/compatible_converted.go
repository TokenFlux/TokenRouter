package messages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/compat"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// compatible_converted.go binds third-party Messages credentials, model
// preparation and HTTP failure policy to the common conversion exchange.
// Every build applies search cleanup and model attributes before cache policy.

// ConvertedAnthropicPorts supplies dialect resolution, lossless preparation,
// signature recovery, and merged reader bindings for ForwardConvertedAnthropic.
type ConvertedAnthropicPorts interface {
	// Profile returns the selected provider's platform, credential, and OAuth
	// capability snapshot for this attempt.
	Profile() gatewayprovider.MessagesProfile
	// BillingModel resolves the effective billing model from caller model and
	// fallback. Non-empty fallback values take precedence when group or key model
	// mapping applies, whereas empty fallbacks retain the caller's model name.
	BillingModel(model, fallback string) string
	// UpstreamModel normalizes the billing model into the wire model sent upstream.
	UpstreamModel(model string) string
	// ResolveAnthropicDialect resolves catalog attributes and model rules from
	// raw client bytes and returns the target convert.Dialect plus passback mode.
	// Attribute lookup errors stop execution before request conversion begins.
	ResolveAnthropicDialect(ctx context.Context, model string, body []byte) (ir.Dialect, bool, error)
	// ConversionRuntime returns the wall-clock and cryptographic ID runtime passed to convert.NewExchange.
	ConversionRuntime() ir.Runtime
	// SourceError writes a client-protocol rejection, promoting to an untimed
	// terminal SSE error when CommittedSSE is already true on the active stream.
	// Uncommitted responses mark semantic commitment before writing HTTP JSON.
	SourceError(source protocol.ProtocolID, status int, kind, message string)
	// Debug logs structured attempt diagnostics through the execution logger.
	Debug(msg string, fields ...zap.Field)
	// Mimic applies optional OAuth system, metadata, cache, and tool preparation
	// to converted Anthropic Messages bytes before cache breakpoint limiting.
	// Ineligible API-key routes return the supplied body slice unchanged.
	Mimic(ctx context.Context, body []byte, system json.RawMessage, model string) []byte
	// FilterSearch removes incompatible web-search history blocks for the target
	// model before cache-control limiting runs. Models supporting web-search
	// history return the supplied body slice unchanged.
	FilterSearch(body []byte, model string) []byte
	// PrepareModel applies selected-model attribute parameters to prepared
	// Anthropic Messages request bytes before group cache policy executes.
	// Returned errors abort the attempt before building or dispatching the HTTP request.
	PrepareModel(ctx context.Context, body []byte, model string) ([]byte, error)
	// CachePolicy applies group Anthropic prompt-cache breakpoint placement,
	// four-breakpoint limit enforcement, and ephemeral TTL rewriting for the
	// resolved upstream model.
	CachePolicy(ctx context.Context, body []byte, model string) []byte
	// ProtocolAPIKey returns the configured Anthropic-compatible API credential
	// for this attempt. Blank credentials abort ForwardConvertedAnthropic before
	// TargetURL validation or outbound network dispatch begins.
	ProtocolAPIKey() string
	// TargetURL resolves and URL-policy validates the provider's Anthropic
	// Messages endpoint URL. Validation errors abort the attempt before transport
	// setup or HTTP request construction runs.
	TargetURL() (string, error)
	// PrepareTransport resolves provider proxy configuration on the attempt state before request dispatch.
	PrepareTransport()
	// StreamContext detaches client cancellation for streaming upstream requests
	// and returns its release callback invoked right after request construction.
	// Non-streaming contexts remain attached to caller deadlines.
	StreamContext(ctx context.Context, stream bool) (context.Context, context.CancelFunc)
	// BuildConvertedNative constructs an authenticated Anthropic HTTP request and
	// returns its adopted sanitized wire body bytes alongside the request.
	// Construction errors stop forwarding before SendNative is called.
	BuildConvertedNative(ctx context.Context, body []byte, key, url string) (*http.Request, []byte, error)
	// SendNative dispatches req through the selected provider transport and proxy
	// pool. Transport errors return nil or closed bodies, while callers close the
	// returned response body after successful reading or HTTP error handling ends.
	SendNative(req *http.Request) (*http.Response, error)
	// TransportErrorNative classifies network transport failures into cancellation
	// or sanitized provider failover errors for outer retry handling.
	TransportErrorNative(ctx context.Context, err error) error
	// ReadUpstreamError reads bounded error bytes, closes the network body, and
	// installs a replayable reader for downstream health checks. It returns
	// captured bytes alongside a query-sanitized summary string.
	ReadUpstreamError(resp *http.Response) ([]byte, string)
	// IsSignatureError reports whether captured HTTP 400 bytes indicate a thinking
	// signature rejection eligible for one lossless signature-stripping retry.
	IsSignatureError(ctx context.Context, body []byte) bool
	// ObserveSignatureRetry records diagnostic telemetry before re-dispatching a
	// stripped-signature retry on the same provider.
	ObserveSignatureRetry(resp *http.Response, body []byte, msg string)
	// FailoverHTTP evaluates provider failure policy on HTTP >= 400 and returns
	// a non-nil failover error when outer provider switching is permitted. Nil
	// returns proceed to final client error presentation.
	FailoverHTTP(ctx context.Context, resp *http.Response, body []byte, msg, model string) error
	// WriteRejection applies display rules for a non-recoverable HTTP failure.
	WriteRejection(protocol.ProtocolID, int, []byte, string)
	// ResponsesEffort extracts normalized OpenAI Responses reasoning effort from
	// client bytes for the first recognized model candidate. Absent or disabled
	// effort controls return nil.
	ResponsesEffort(body []byte, models ...string) *string
	// ChatEffort extracts normalized OpenAI Chat Completions reasoning effort
	// from client bytes for the first recognized model candidate. Absent effort
	// fields return nil.
	ChatEffort(body []byte, models ...string) *string
	// ThinkingFallback derives display effort when model thinking is enabled on
	// body without an explicit recorded effort observation. Non-nil effort
	// pointers return unchanged, and disabled thinking leaves nil pointers nil.
	ThinkingFallback(effort *string, body []byte, model string) *string
	// Sink returns the synchronous OutputSink backing NewDeferredOutputContext on this attempt.
	Sink() upstream.OutputSink
	// ConvertedOutputOptions binds merged Anthropic reader callbacks, single-pass
	// stream failure policy, and untimed terminal SSE writers to this attempt.
	// Callers keep the HTTP context and response alive until reading finishes.
	ConvertedOutputOptions(resp *http.Response, source protocol.ProtocolID, original, billing, model string, requestBodyLen int) anthropic.ConvertedOutputOptions
}

// compatibleMessages owns the HTTP request and response of one attempt.
type compatibleMessages struct {
	ConvertedAnthropicPorts
	source                 protocol.ProtocolID
	billingModel, key, url string
	profile                gatewayprovider.MessagesProfile
	clientInfo             requeststate.ConvertedClientBodyInfo
	request                *http.Request
	response               *http.Response
	bodyLen                int
}

// ForwardConvertedAnthropic resolves a compatible endpoint before delegating
// conversion, signature recovery and response closure to the shared runner.
func ForwardConvertedAnthropic(
	ctx context.Context,
	source protocol.ProtocolID,
	body []byte,
	defaultMappedModel string,
	p ConvertedAnthropicPorts,
) (*gatewayexecution.Observation, error) {
	if source != protocol.ProtocolOpenAIResponses &&
		source != protocol.ProtocolOpenAIChatCompletions &&
		source != protocol.ProtocolGeminiGenerateContent {
		return nil, fmt.Errorf("unsupported converted anthropic source protocol %q", source)
	}

	profile := p.Profile()
	startTime := time.Now()

	if source == protocol.ProtocolOpenAIResponses {
		normalizedBody, normalized, err := compat.NormalizeOpenAIResponsesLegacyIngress(body)
		if err != nil {
			p.SourceError(source, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "Failed to parse request body").WithCause(err)
		}
		if normalized {
			body = normalizedBody
		}
	}

	clientInfo, ok := requeststate.InspectConvertedClientBody(body)
	if !ok {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		parseErr := fmt.Errorf("parse %s request: invalid JSON object", source)
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "Failed to parse request body").WithCause(parseErr)
	}

	originalModel := clientInfo.Model
	if source == protocol.ProtocolGeminiGenerateContent {
		if ctxModel := requeststate.ClientModelFromContext(ctx); ctxModel != "" {
			originalModel = ctxModel
		}
	} else if strings.TrimSpace(originalModel) == "" {
		originalModel = requeststate.ClientModelFromContext(ctx)
	}
	if strings.TrimSpace(originalModel) == "" {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "model is required")
	}

	var clientStreamPtr *bool
	if source == protocol.ProtocolGeminiGenerateContent {
		if hinted, hasHint := requeststate.ClientStreamFromContext(ctx); hasHint {
			clientStreamPtr = &hinted
		}
	} else if !clientInfo.HasStream {
		if hinted, hasHint := requeststate.ClientStreamFromContext(ctx); hasHint {
			clientStreamPtr = &hinted
		}
	}

	if err := requeststate.ValidateOpenAIReasoningEffort(body, originalModel); err != nil {
		p.SourceError(source, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(err)
	}

	billingModel := p.BillingModel(originalModel, defaultMappedModel)
	upstreamModel := p.UpstreamModel(billingModel)

	dialect, passback, err := p.ResolveAnthropicDialect(ctx, upstreamModel, body)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic dialect: %w", err)
	}

	target := &compatibleMessages{
		ConvertedAnthropicPorts: p, source: source, billingModel: billingModel, profile: profile,
		clientInfo: clientInfo, bodyLen: len(body),
	}
	result, err := conversation.RunMessagesConversion(ctx, conversation.MessagesConversion{
		Source: source, Body: body, ClientModel: originalModel, UpstreamModel: upstreamModel,
		ClientStream: clientStreamPtr, Dialect: dialect, Passback: passback, Mimic: profile.OAuth, StartedAt: startTime,
	}, target)
	if result == nil {
		return nil, err
	}
	return &gatewayexecution.Observation{
		RequestID:          result.RequestID,
		UpstreamHeaders:    result.UpstreamHeaders,
		ModelIdentity:      gatewayexecution.ModelIdentity{Model: originalModel, BillingModel: billingModel, UpstreamModel: upstreamModel, UpstreamResponseModel: result.UpstreamResponseModel},
		UpstreamEndpoint:   "/v1/messages",
		Stream:             result.Stream,
		ConversationResult: gatewayexecution.ConversationResult{ReasoningEffort: result.ReasoningEffort},
		Duration:           result.Duration,
		ClientDisconnect:   result.ClientDisconnect,
		ProtocolConversion: result.ProtocolConversion,
		Accounting:         protocol.InputDisjoint, UsageState: result.UsageState, NativeUsage: &result.Usage,
		Usage: AnthropicUsageToOpenAI(&result.Usage),
	}, err
}

func (p *compatibleMessages) WriteClientError(status int, kind, message string) {
	p.SourceError(p.source, status, kind, message)
}

func (p *compatibleMessages) Open(_ context.Context, in conversation.MessagesConversion, clientStream bool) error {
	p.Debug("forwarding via compatible Messages endpoint",
		zap.String("source", string(p.source)), zap.Int64("provider_id", p.profile.ID),
		zap.String("original_model", in.ClientModel), zap.String("billing_model", p.billingModel),
		zap.String("upstream_model", in.UpstreamModel), zap.Bool("client_stream", clientStream))
	p.key = strings.TrimSpace(p.ProtocolAPIKey())
	if p.key == "" {
		return failover.ProviderPreparationFailure(p.profile.Platform)
	}
	url, err := p.TargetURL()
	if err != nil {
		return err
	}
	p.url = url
	p.PrepareTransport()
	return nil
}

func (p *compatibleMessages) Prepare(ctx context.Context, body []byte, model string, _ bool) ([]byte, error) {
	body, err := p.PrepareModel(ctx, p.FilterSearch(body, model), model)
	if err != nil {
		return nil, err
	}
	body = p.CachePolicy(ctx, body, model)
	policy, err := modelinput.ApplyAnthropicOutboundPolicy(ctx, nil, nil, model, body, nil)
	if err != nil {
		return nil, err
	}
	body = policy.Body
	upstreamCtx, release := p.StreamContext(ctx, true)
	defer release()
	req, wire, err := p.BuildConvertedNative(upstreamCtx, body, p.key, p.url)
	p.request = req
	return wire, err
}

func (p *compatibleMessages) Send(ctx context.Context) (conversation.Response, error) {
	resp, err := p.SendNative(p.request)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return conversation.Response{}, p.TransportErrorNative(ctx, err)
	}
	p.response = resp
	return conversation.Response{StatusCode: resp.StatusCode, Close: func() { _ = resp.Body.Close() }}, nil
}

func (p *compatibleMessages) ReadRejection() ([]byte, string) {
	return p.ReadUpstreamError(p.response)
}

func (p *compatibleMessages) ObserveSignatureRetry(_ int, body []byte, message string) {
	p.ConvertedAnthropicPorts.ObserveSignatureRetry(p.response, body, message)
}

func (p *compatibleMessages) Reject(ctx context.Context, status int, model string, body []byte, message string) error {
	if err := p.FailoverHTTP(ctx, p.response, body, message, model); err != nil {
		return err
	}
	p.WriteRejection(p.source, status, body, message)
	return fmt.Errorf("upstream error: %d %s", status, message)
}

func (p *compatibleMessages) ClientEffort(body []byte, chat bool, upstreamModel, originalModel string) *string {
	if chat && (p.clientInfo.HasMessages || !p.clientInfo.HasInput) {
		return p.ChatEffort(body, upstreamModel, p.billingModel, originalModel)
	}
	return p.ResponsesEffort(body, upstreamModel, p.billingModel, originalModel)
}

func (p *compatibleMessages) ThinkingFallback(effort *string, body []byte, _ string) *string {
	return p.ConvertedAnthropicPorts.ThinkingFallback(effort, body, p.billingModel)
}

func (p *compatibleMessages) ReadConverted(ctx context.Context, exchange *convert.Exchange, _ bool, original, model string, effort *string, start time.Time) (*gatewayexecution.NativeResult, error) {
	output := upstream.NewDeferredOutputContext(p.Sink())
	opts := p.ConvertedOutputOptions(p.response, p.source, original, p.billingModel, model, p.bodyLen)
	return readConvertedOutput(ctx, p.response, output, exchange, opts, original, model, effort, start)
}
