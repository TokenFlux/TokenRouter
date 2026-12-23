package exchange

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewayqoder "github.com/TokenFlux/TokenRouter/internal/gateway/provider/qoder"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/qoder"
)

// unified_text_executor.go dispatches compatible text requests to platform
// executors and converts native results for completion.
// Compatible text entry points can execute providers whose native token
// accounting differs from OpenAI total input. Shared preparation checks pricing
// against the admitted route before dispatching the selected platform; conversion retains
// native usage alongside the common result so completion can apply the
// appropriate cache interpretation.
//
// Native Messages also needs local interception and serial message ownership
// before platform forwarding. Qoder credential recovery stays within the same
// target when its exchange returns nil result and leaves writer size unchanged.
// Header-only commitment without recorded heartbeats blocks recovery. Native result
// conversion copies token buckets but retains mutable metadata references, so
// completion capture creates its own recording input before later request state
// can change.

// UnifiedTextExecutor executes one exchange on the selected provider; the caller owns selection and failover.
type UnifiedTextExecutor struct {
	Images *ImageConversion // image-producing GenerateContent routes
	// Pricing optionally checks the effective billing model for every selected
	// text attempt. Nil skips this preflight, allowing execution to use the
	// configured platform binding directly.
	Pricing *admission.ModelPricing
	// CostGuard optionally enforces global single-request cost caps and acquires
	// per-request soft holds right after Pricing resolves the model price card.
	CostGuard *admission.APICostGuard
	// OpenAI-compatible single exchange executor
	OpenAI      *OpenAIResponsesExecutor
	Anthropic   *MessagesExecutor          // native Messages and conversion executor
	Gemini      *GeminiExecutor            // native Gemini and conversion executor
	Antigravity *AntigravityExecutor       // Antigravity text conversion executor
	Qoder       *gatewayqoder.QoderRuntime // native Qoder exchange runtime
	// QoderRefresh optionally recovers eligible credential failures when the first
	// exchange returns nil result and leaves writer size unchanged. Nil disables
	// recovery and retains the first forwarding error.
	QoderRefresh *provideradapter.QoderRequestRefresh
	// MessageQueue optionally serializes or spaces real user messages on eligible
	// Anthropic targets. Nil omits queue handling while native client detection
	// and compatibility still run.
	MessageQueue NativeMessageQueue
	// MessageQueueMode is the default when an eligible provider has no explicit
	// mode. A provider mode takes precedence, and unsupported modes perform no
	// queue action.
	MessageQueueMode string
	MessageQueueWait time.Duration // native message queue wait budget
}

// TextPreparationError retains local validation, routing, or pricing failures
// before platform dispatch, with an optional safe client-facing message. The
// client response may already have been committed.
type TextPreparationError struct {
	Cause   error
	Message string
}

// TextExchange describes one immutable, group-prepared client request.
// Native Gemini actions borrow a request-local callback for signature replay
// and session ownership. All other routes are resolved by the same dispatcher.
type TextExchange struct {
	Source                             protocol.ProtocolID
	Body                               []byte
	CacheKey, ClientModel, MappedModel string
	Stream                             bool
	TLS                                []egress.TLSFingerprintRouterMatchResult
	NativeGemini                       func(context.Context, *gatewayadapter.ExecutionProvider) (*gatewayexecution.NativeResult, error)
}

// EnforceClient installs the supplied execution context and checks
// OpenAI-compatible client policy. Other provider kinds proceed with no
// client-policy call here; callers provide the compatible request binding
// before eligible execution begins.
func (e *UnifiedTextExecutor) EnforceClient(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, body []byte, match egress.TLSFingerprintRouterMatchResult) error {
	c.Request = c.Request.WithContext(ctx)
	if target.View().IsOpenAICompatible() {
		return e.OpenAI.Requests.EnforceClient(ctx, c, target, body, match)
	}
	return nil
}

func (e *TextPreparationError) Error() string { return e.Cause.Error() }
func (e *TextPreparationError) Unwrap() error { return e.Cause }

// ClientMessage returns the safe caller-facing failure message for this
// preparation stage, falling back to a generic preparation error when unset.
func (e *TextPreparationError) ClientMessage() string {
	if e != nil && strings.TrimSpace(e.Message) != "" {
		return e.Message
	}
	return "Failed to prepare request"
}

// Exchange owns target preparation, pricing, timing and context restoration.
// An upstream failure must not leak a provider's endpoint or request changes
// into the next selection. Counts have a separate, unpriced entry.
func (e *UnifiedTextExecutor) Exchange(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, in TextExchange) (result *gatewayexecution.Observation, failure error) {
	if in.Source == protocol.ProtocolGeminiGenerateContent {
		ctx = requeststate.WithClientProtocol(ctx, in.Source)
		ctx = requeststate.WithClientModel(ctx, in.ClientModel)
		ctx = requeststate.WithMappedModel(ctx, in.MappedModel)
		ctx = requeststate.WithClientStream(ctx, in.Stream)
		if in.MappedModel == "" {
			in.MappedModel = in.ClientModel
		}
	}
	base := ctx
	defer func() {
		captureTextPerformance(c.Request.Context(), result, failure)
		if failure != nil {
			restoreFailedAttemptContext(c, base)
		}
	}()
	c.Request = c.Request.WithContext(ctx)
	if in.Source == protocol.ProtocolAnthropicMessages {
		c.Set(nativeMessageInterceptedKey, false)
	}
	target, err := e.prepare(c, target, in.Body, in.Source)
	if err != nil {
		return nil, err
	}
	ctx = c.Request.Context()
	if in.NativeGemini != nil {
		native, err := in.NativeGemini(ctx, target)
		return NativeTextResult(native, gatewayhttp.GetUpstreamEndpoint(c, target.Record.Platform)), err
	}
	if in.Source == protocol.ProtocolGeminiGenerateContent && gatewayadapter.IsImageAttempt(ctx, target) && target.Route.Protocol() != protocol.ProtocolGeminiGenerateContent {
		return e.Images.FromGemini(ctx, c, target, in.Body, in.ClientModel, in.Stream)
	}
	if !compatibleTextTarget(target) {
		result, failure = e.native(ctx, c, target, in.Body, in.Source)
	} else {
		switch in.Source {
		case protocol.ProtocolAnthropicMessages:
			result, failure = e.OpenAI.Text.Messages(ctx, c, target, in.Body, in.CacheKey, in.MappedModel, in.TLS...)
		case protocol.ProtocolOpenAIChatCompletions:
			result, failure = e.OpenAI.Text.Chat(ctx, c, target, in.Body, in.CacheKey, in.MappedModel, in.TLS...)
		case protocol.ProtocolOpenAIResponses:
			result, failure = e.OpenAI.Forward(ctx, c, target, in.Body)
		case protocol.ProtocolGeminiGenerateContent:
			result, failure = e.OpenAI.Text.GenerateContent(ctx, c, target, in.Body, in.CacheKey, in.MappedModel, in.TLS...)
		default:
			return nil, fmt.Errorf("unsupported client protocol %q", in.Source)
		}
	}
	if result != nil && in.Source == protocol.ProtocolGeminiGenerateContent && in.MappedModel != "" {
		// Retain the actual billing identity when the client model came from a URL.
		if strings.TrimSpace(result.BillingModel) == "" && target.View().IsOpenAICompatible() {
			result.BillingModel, _ = gatewayadapter.ExecutionModelPolicy(target).WithContext(ctx).ForwardMappedModels(in.MappedModel, false)
		}
		result.Model = in.MappedModel
	}
	return result, failure
}

// prepare revalidates a selected provider and its price against the admitted
// route. Retries and conversions must not reapply the group's effort mapping.
func (e *UnifiedTextExecutor) prepare(c *gin.Context, target *gatewayadapter.ExecutionProvider, body []byte, source protocol.ProtocolID) (*gatewayadapter.ExecutionProvider, error) {
	if target == nil {
		return nil, &TextPreparationError{Cause: fmt.Errorf("provider is nil"), Message: "Failed to prepare provider route"}
	}
	// Failover can move to a provider served by the other executor family.
	// Clear both observation slots so a failed attempt cannot attribute its
	// predecessor's endpoint to this provider.
	gatewayhttp.ClearActualOpenAIUpstreamEndpoint(c)
	gatewayhttp.SetActualUpstreamEndpoint(c, "")
	gatewayhttp.SetOpsSelectedProvider(c, target.Record.RoutingSnapshot())
	target, err := gatewayadapter.BindTextAttempt(c.Request.Context(), target)
	if err != nil {
		return nil, &TextPreparationError{Cause: err, Message: "Failed to prepare provider route"}
	}
	// @project-doc docs/domains/routing_and_billing.md#missing_model_pricing
	if err := e.checkPricing(c, target, body, source); err != nil {
		return nil, &TextPreparationError{Cause: err, Message: "Failed to check model pricing"}
	}
	return target, nil
}

// compatibleTextTarget selects a wire adapter before consulting platform
// credentials. Third-party Messages implementations retain their endpoint
// policy. The fallback is for callers without a protocol plan.
func compatibleTextTarget(target *gatewayadapter.ExecutionProvider) bool {
	switch target.Route.Protocol() {
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolResponsesCompact:
		return true
	case protocol.ProtocolAnthropicMessages:
		return target.Record.Platform != capability.PlatformAnthropic
	case protocol.ProtocolGeminiGenerateContent, protocol.ProtocolQoderChat:
		return false
	default:
		return target.View().IsOpenAICompatible()
	}
}

// native dispatches one native-platform exchange and converts its retained
// result for common completion. Native Messages first applies client detection,
// local interception, queue ownership and Bedrock compatibility, with returned
// cleanup deferred around execution.
//
// Platform adapters receive their specific protocol and session inputs; partial
// results remain available alongside errors. Qoder can refresh credentials and
// retry that same target once when the result is nil, writer size is unchanged
// and the error allows refresh. Header-only commitment without recorded
// heartbeats changes -1 to zero and prevents this retry. A successful refresh replaces the target record before
// retry; failed refresh leaves the first execution error. No provider selection
// is repeated by this function.
func (e *UnifiedTextExecutor) native(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, body []byte, source protocol.ProtocolID) (*gatewayexecution.Observation, error) {
	var result *gatewayexecution.NativeResult
	var err error
	// Clear the previous native endpoint before dispatch so a failed attempt
	// cannot retain attribution from a different platform or earlier exchange.
	gatewayhttp.SetActualUpstreamEndpoint(c, "")
	var parsed *requeststate.ParsedRequest
	if source == protocol.ProtocolAnthropicMessages {
		var release func()
		var intercepted bool
		parsed, release, intercepted, err = e.prepareNativeMessages(c, target, body)
		if release != nil {
			defer release()
		}
		if err != nil || intercepted {
			return nil, err
		}
		body = parsed.Body.Bytes()
		ctx = c.Request.Context()
	}
	switch target.Record.Platform {
	case capability.PlatformAnthropic:
		if source == protocol.ProtocolAnthropicMessages {
			result, err = e.Anthropic.Forward(ctx, c, target, parsed)
		} else {
			result, err = e.Anthropic.ForwardConverted(ctx, c, target, source, body)
		}
	case capability.PlatformGemini:
		result, err = e.forwardGemini(ctx, c, target, body, source)
	case capability.PlatformAntigravity:
		result, err = e.forwardAntigravity(ctx, c, target, body, source)
	case capability.PlatformQoder:
		result, err = e.forwardQoderConverted(ctx, c, target, body, source)
	default:
		// A compatible platform can route a model through Gemini encoding; that
		// route uses the Gemini executor regardless of the provider platform.
		if target.Route.Protocol() != protocol.ProtocolGeminiGenerateContent {
			return nil, fmt.Errorf("unsupported provider platform %q", target.Record.Platform)
		}
		result, err = e.forwardGemini(ctx, c, target, body, source)
	}
	return NativeTextResult(result, gatewayhttp.GetUpstreamEndpoint(c, target.Record.Platform)), err
}

// forwardGemini runs one Gemini-encoded exchange for the client source and
// records the Gemini endpoint before dispatching through ForwardConverted;
// partial results remain available alongside errors for caller conversion.
func (e *UnifiedTextExecutor) forwardGemini(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, body []byte, source protocol.ProtocolID) (*gatewayexecution.NativeResult, error) {
	gatewayhttp.SetActualUpstreamEndpoint(c, gatewayhttp.EndpointGeminiModels)
	return e.Gemini.ForwardConverted(ctx, c, target, source, body)
}

// forwardAntigravity runs one Antigravity OAuth exchange for source and records
// the Antigravity GenerateContent endpoint before dispatching through
// ForwardConverted with the caller's original protocol. The outer request
// loop handles any provider-switch error returned by this attempt.
func (e *UnifiedTextExecutor) forwardAntigravity(ctx context.Context, c *gin.Context, target *gatewayadapter.ExecutionProvider, body []byte, source protocol.ProtocolID) (*gatewayexecution.NativeResult, error) {
	gatewayhttp.SetActualUpstreamEndpoint(c, gatewayhttp.EndpointAntigravityGenerateContent)
	return e.Antigravity.ForwardConverted(ctx, c, target, source, body)
}

// forwardQoderConverted executes one Qoder exchange through protocol/convert
// while preserving same-target credential refresh, local RequestError 400
// rejection, and pre-semantic provider failover. Switchable upstream failures
// observed before any non-heartbeat client bytes are written return an
// UpstreamFailoverError so outer attempt loops advance to the next provider.
//
// When a waiting keepalive heartbeat has already committed HTTP 200 SSE headers,
// unrecoverable local or upstream failures emit an untimed client-protocol
// terminal SSE error frame instead of trailing JSON. Retryable pre-output
// errors remain unwritten during that initial attempt so credential refresh or
// provider failover can still take over the open event stream.
func (e *UnifiedTextExecutor) forwardQoderConverted(
	ctx context.Context,
	c *gin.Context,
	target *gatewayadapter.ExecutionProvider,
	body []byte,
	source protocol.ProtocolID,
) (*gatewayexecution.NativeResult, error) {
	before := gatewayhttp.HeartbeatAdjustedWrittenSize(c)
	result, err := forwardQoderAttempt(ctx, c, e.Qoder, &target.Record, body, source, true)
	// Retry once on the same Qoder provider when credentials can refresh and no
	// non-heartbeat client bytes were written during the initial attempt.
	if err != nil && result == nil && gatewayhttp.HeartbeatAdjustedWrittenSize(c) == before && qoder.MayRefreshAttempt(err) && e.QoderRefresh != nil && upstream.TakeRepair(ctx, upstream.RepairCredentials) {
		fresh, refreshErr := e.QoderRefresh.RefreshProviderSession(ctx, &target.Record)
		if refreshErr == nil && fresh != nil {
			target.Record = *fresh
			// The refreshed credential sends a newly converted request. Give that
			// dispatch its own counters while retaining the original request recorder.
			retryCtx := telemetry.WithProtocolConversionScope(ctx)
			result, err = forwardQoderAttempt(retryCtx, c, e.Qoder, &target.Record, body, source, true)
		}
	}
	if local, ok := errors.AsType[*qoder.RequestError](err); ok {
		// Map client request validation and model capability rejections to local
		// HTTP 400 MODEL_CAPABILITY_UNSUPPORTED so outer scheduling skips failover.
		failure := apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", local.Message).WithCause(err)
		if gatewayhttp.CommittedSSE(c) {
			model, _ := qoder.ExtractTopLevelModelJSON(body)
			writeQoderCommittedTerminalError(c, source, http.StatusBadRequest, "invalid_request_error", local.Code, failure.Message, model)
			gatewayhttp.MarkOpsClientBusinessLimited(c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		} else {
			writeLocalTextError(c, source, failure, local.Code)
		}
		return nil, failure
	}
	if err == nil || result != nil {
		return result, err
	}
	// Promote switchable pre-output upstream errors into UpstreamFailoverError so
	// compatible text attempt loops fail over to the next candidate provider.
	if gatewayhttp.HeartbeatAdjustedWrittenSize(c) == before && ctx.Err() == nil && qoder.MaySwitchAttempt(err) {
		return nil, buildQoderFailoverError(err)
	}
	if !gatewayhttp.IsResponseCommitted(c) && !gatewayhttp.TerminalSSEDelivered(c) {
		model, _ := qoder.ExtractTopLevelModelJSON(body)
		if view := gatewayqoder.DescribeQoderError(err); view.Recognized {
			gatewayhttp.SetOpsUpstreamError(c, view.SourceStatus, view.Message, "")
			if view.SourceStatus >= 400 && view.SourceStatus != http.StatusUnauthorized && !qoder.MayRefreshAttempt(err) {
				out := gatewayhttp.ResolveUpstreamResponse(c, target.Record.Platform, view.SourceStatus, []byte(view.Body), errorpolicy.Response{Status: view.Status, Type: view.Kind, Message: view.Message})
				view.Status, view.Kind, view.Message = out.Status, out.Type, out.Message
			}
			switch {
			case source == protocol.ProtocolGeminiGenerateContent:
				gatewayhttp.WriteGoogleError(c, view.Status, view.Message)
			case gatewayhttp.CommittedSSE(c) || c.Writer.Written():
				writeQoderCommittedTerminalError(c, source, view.Status, view.Kind, "", view.Message, model)
			case source == protocol.ProtocolAnthropicMessages:
				gatewayhttp.WriteAnthropicError(c, view.Status, view.Kind, "", view.Message)
				gatewayhttp.MarkResponseCommitted(c)
			default:
				gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, view.Status, view.Kind, view.Message)
				gatewayhttp.MarkResponseCommitted(c)
			}
		} else if gatewayhttp.CommittedSSE(c) && ctx.Err() == nil {
			writeQoderCommittedTerminalError(c, source, http.StatusBadGateway, "upstream_error", "", "Upstream request failed", model)
		}
	}
	return nil, err
}

// buildQoderFailoverError wraps a pre-semantic switchable Qoder error into an
// UpstreamFailoverError carrying classified source and client HTTP metadata.
// Unrecognized transport failures default to HTTP 502 Bad Gateway under the
// provider inference scope.
func buildQoderFailoverError(err error) *failover.UpstreamFailoverError {
	view := gatewayqoder.DescribeQoderError(err)
	statusCode := http.StatusBadGateway

	var respBody []byte
	if apiErr, ok := errors.AsType[*qoder.APIError](err); ok {
		if apiErr.StatusCode > 0 {
			statusCode = apiErr.StatusCode
		}
		if apiErr.Body != "" {
			respBody = []byte(apiErr.Body)
		}
	}
	if view.Recognized {
		if view.SourceStatus > 0 {
			statusCode = view.SourceStatus
		}
	}
	return &failover.UpstreamFailoverError{
		Platform:       capability.PlatformQoder,
		StatusCode:     statusCode,
		ResponseBody:   respBody,
		Stage:          failover.GatewayFailureStageInference,
		Scope:          failover.GatewayFailureScopeProvider,
		PlatformStatus: view.Status,
	}
}

// NativeTextResult converts retained native observations into the common text
// result while copying its token usage value. Nil input returns nil. Headers,
// image collections and optional timing, effort, tier and audio pointers remain
// shared with the supplied result.
//
// NativeUsage retains the complete native buckets and processing speed
// separately from the OpenAI-shaped numeric view. Completion uses that native
// flag to interpret input and cache tokens according to their source protocol,
// preventing subtraction intended for OpenAI total-input counts from changing
// native billed input. Callers capture the result before mutating shared
// metadata or handing work to an asynchronous recorder.
func NativeTextResult(value *gatewayexecution.NativeResult, endpoint string) *gatewayexecution.Observation {
	if value == nil {
		return nil
	}
	// Copy the native token buckets before constructing the common view, retaining
	// their source interpretation for completion while other metadata references
	// remain shared.
	usage := value.Usage
	return &gatewayexecution.Observation{
		RequestID:        value.RequestID,
		UpstreamHeaders:  value.UpstreamHeaders,
		ModelIdentity:    gatewayexecution.ModelIdentity{Model: value.Model, UpstreamModel: value.UpstreamModel, UpstreamResponseModel: value.UpstreamResponseModel},
		UpstreamEndpoint: endpoint,
		Accounting:       protocol.InputDisjoint, UsageState: value.UsageState, NativeUsage: &usage,
		Usage:              openaiwire.ForwardUsage{InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, CacheCreationInputTokens: usage.CacheCreationInputTokens, CacheReadInputTokens: usage.CacheReadInputTokens, ImageInputTokens: usage.ImageInputTokens, ImageCacheReadTokens: usage.ImageCacheReadTokens, ImageOutputTokens: usage.ImageOutputTokens},
		Stream:             value.Stream,
		Duration:           value.Duration,
		Timings:            value.Timings,
		ProtocolConversion: value.ProtocolConversion,
		ClientDisconnect:   value.ClientDisconnect,
		ConversationResult: gatewayexecution.ConversationResult{ReasoningEffort: value.ReasoningEffort, RequestedReasoningEffort: value.RequestedReasoningEffort, ServiceTier: value.ServiceTier, UpstreamResponseServiceTier: value.UpstreamResponseServiceTier},
		ImageResult:        gatewayexecution.ImageResult{ImageCount: value.ImageCount, ImageFrameCount: value.ImageFrameCount, ImageSize: value.ImageSize, ImageInputSize: value.ImageInputSize, ImageOutputSize: value.ImageOutputSize, ImageOutputSizes: value.ImageOutputSizes, ImageSizeSource: value.ImageSizeSource, ImageSizeBreakdown: value.ImageSizeBreakdown},
		ToolResult:         gatewayexecution.ToolResult{SearchCount: value.SearchCount},
		AudioResult:        gatewayexecution.AudioResult{AudioUsage: value.AudioUsage},
	}
}

// captureTextPerformance freezes transport and downstream observations after forwarding.
// Platform executors can additionally confirm buffered usage; that evidence survives
// the final snapshot refresh. A conversion failure invalidates throughput eligibility
// while retaining the upstream observations available for diagnostics.
//
// The refresh runs after the adapter's final writes so delivery observations are
// present before asynchronous capture. A completed disconnect drain keeps its
// upstream completeness evidence; ordinary execution errors can retain partial
// usage for accounting while leaving throughput unavailable.
func captureTextPerformance(ctx context.Context, result *gatewayexecution.Observation, failure error) {
	if result == nil {
		return
	}
	p := timing.PerformanceFromContext(ctx)
	if p == nil {
		return
	}
	if !p.Stream {
		p.Complete = failure == nil
		p.UsageComplete = result.Timings != nil && result.Timings.UsageComplete
	}
	if failure != nil && !result.ClientDisconnect {
		p.UsageComplete = false
	}
	result.Timings = p
}

// restoreFailedAttemptContext discards failed provider observations while
// retaining the admitted route, effective effort and client attribution.
func restoreFailedAttemptContext(c *gin.Context, baseCtx context.Context) {
	c.Request = c.Request.WithContext(baseCtx)
}
