package openaiforward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/compact"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// http.go executes Responses HTTP exchanges and manages repairs within the
// selected provider attempt.
// An OpenAI HTTP attempt can recover an invalid agent task, rejected
// ciphertext, unsupported fields, or a Compact-model failure before final error
// output. Those mechanisms have separate retry state so one repair does not
// consume another repair's opportunity, and rejected-field state tracks adopted
// payloads to prevent repeated normalization of the same body. Compact recovery
// carries the generated prompt separately from caller text so changing models
// can refresh the prompt without replaying request preparation.
//
// Error responses are read and their network bodies closed before replay or
// presentation. Successful response bodies stay owned by the runner while
// stream or buffered readers use them; Compact signals can close a failed
// reader body before selecting another exchange. Response ownership publishes
// once before client output exposes response.id, and completion metadata is
// assembled after reading succeeds with the final exchanged model and image usage.

// HTTPInput contains the request snapshot after group and provider processing.
type HTTPInput struct {
	// Body and LineageEntryBody refer to distinct preparation stages: exchange
	// repairs replace Body, while ciphertext rejection marks the entry bytes
	// retained in LineageEntryBody.
	Body, LineageEntryBody []byte // Body is exchange bytes; LineageEntryBody is rejected-lineage evidence
	ProviderID             int64  // selected provider identifier
	// ProviderName is the configured name; Platform is the provider platform.
	ProviderName, Platform string
	// RequestedModel is the pre-mapping request model; OriginalModel is the
	// response model; BillingModel is the charge model; UpstreamModel is the
	// exchange model.
	RequestedModel, OriginalModel, BillingModel, UpstreamModel string
	ReasoningEffort                                            *string // reported reasoning effort
	ReasoningEffortValue                                       string  // response-reader effort hint
	// ImageBillingModel is the image charge model; ImageSizeTier is the output
	// tier; ImageInputSize is the input-image tier.
	ImageBillingModel, ImageSizeTier, ImageInputSize string
	// ImageMainModelAdapted permits terminal configuration errors for an automatically
	// selected image driver; explicit client text models retain ordinary failover.
	ImageMainModelAdapted bool
	// DefaultInstructions identifies the gateway prompt prepared for the initial
	// model. Compact recovery uses it to retain any client and tool guidance.
	DefaultInstructions string
	// OAuth enables usage snapshots. Grok selects platform handling.
	Stream, OAuth, Grok bool
	StartedAt           time.Time // forwarding duration origin
}

// Result contains output observations passed to gateway completion processing.
// Pointer, header-map, map, and slice fields retain the storage supplied by
// readers or adapters; conversion callers copy mutable data before changing it.
type Result struct {
	// UpstreamResponseModel records the upstream declaration before client model
	// restoration; it stays empty when the reader observes no vendor model.
	UpstreamResponseModel    string
	UpstreamEndpoint         string      // actual request endpoint
	RequestedReasoningEffort *string     // captured requested effort
	OpenAIWSMode             bool        // WebSocket execution indicator
	UpstreamTerminalEvent    string      // observed terminal event
	ResponseHeaders          http.Header // completion response headers
	// ImageOutputSize is the observed output tier; ImageSizeSource is its
	// resolution source.
	ImageOutputSize, ImageSizeSource string
	ImageSizeBreakdown               map[string]int               // image counts by size
	UpstreamWarning                  *forwardcore.UpstreamWarning // observed upstream warning
	VideoCount                       int                          // observed generated videos
	VideoResolution                  string                       // generated video resolution
	// VideoDurationSeconds is generated video duration in seconds; WebSearchCalls
	// is the billable search-call count.
	VideoDurationSeconds, WebSearchCalls int
	AudioUsage                           *protocol.AudioUsage // protocol audio usage

	ClientDisconnect bool // observed client disconnect
	SearchCount      int  // observed search operations
	// DeepSeekSearchCalls, DeepSeekFetchCalls, and DeepSeekToolStandalone carry
	// DeepSeek search/fetch counts and standalone-tool classification into completion.
	DeepSeekSearchCalls    int  // billable DeepSeek search operations
	DeepSeekFetchCalls     int  // billable DeepSeek fetch operations
	DeepSeekToolStandalone bool // true for standalone DeepSeek tool or Alpha Search calls
	// RequestID is the vendor request identifier; ResponseID is the generated
	// response identifier.
	RequestID, ResponseID string
	Headers               http.Header       // borrowed upstream response headers
	Usage                 wire.ForwardUsage // inclusive OpenAI token quantities
	// NativeUsage holds normalized uncached input and cache buckets from Messages.
	// Completion prefers these complete observations, including cache TTL and speed.
	NativeUsage *protocol.TokenUsage
	// Model is the client response model; BillingModel is the charge model;
	// UpstreamModel is the request model; UpstreamResponseServiceTier is the
	// vendor-observed tier.
	Model, BillingModel, UpstreamModel, UpstreamResponseServiceTier string
	// ServiceTier is the resolved charge tier; ReasoningEffort is the effective
	// reasoning effort.
	ServiceTier, ReasoningEffort *string
	Stream                       bool          // client streaming choice
	Duration                     time.Duration // elapsed request duration
	// Timings is captured from the shared observer after response processing.
	// Callers retain this immutable exchange snapshot until completion copies it for persistence.
	Timings            *timing.Performance
	ProtocolConversion *telemetry.ProtocolConversion // bounded protocol transformation diagnostics
	ImageCount         int                           // observed generated images
	ImageFrameCount    int                           // encoded output frame billing units
	// ImageSize is the generated-image tier; ImageInputSize is the input-image
	// tier.
	ImageSize, ImageInputSize string
	ImageOutputSizes          []string // observed image size list
}

// CompactFailure holds a compaction recovery signal from a response reader.
type CompactFailure struct {
	Message string // reported Compact failure
	Payload []byte // captured Compact error bytes
}

// HTTPOptions supplies exchange and response operations; RunHTTP owns retry order and recovery budgets.
type HTTPOptions struct {
	Exchange openai.HTTPExchangeOptions // authenticated HTTP exchange callbacks
	Sink     upstream.OutputSink        // synchronous client output destination
	// StreamOptions supplies reader policy when Stream is true; the runner calls
	// it for the response accepted by each iteration.
	StreamOptions func() openai.StreamOptions
	// NonStreamOptions supplies buffered-reader policy when Stream is false; the
	// runner calls it for the response accepted by each iteration.
	NonStreamOptions func() openai.NonStreamOptions
	// ReadErrorBody retains bounded failure bytes, including partial captures when
	// reading fails; RunHTTP closes and replaces the consumed body before recovery
	// checks.
	ReadErrorBody    func(*http.Response) []byte
	IsAgentIdentity  func(context.Context) bool           // agent credential classification callback
	InvalidAgentTask func(int, []byte) bool               // optional invalid agent-task classifier override
	RecoverAgentTask func(context.Context) error          // provider task-recovery callback
	RedactErrorBody  func(context.Context, []byte) []byte // provider-specific error-body redactor
	ErrorDetails     func([]byte) (string, string)        // optional vendor message and code extractor override
	RetryEncrypted   func([]byte) ([]byte, bool, error)   // ciphertext-removal repair callback
	// MarkInvalidLineage receives LineageEntryBody after a ciphertext repair is
	// adopted; it records the rejected history for later requests.
	MarkInvalidLineage func([]byte)
	// CompactRetry receives the current body, rejection evidence, and spent
	// Compact budget; a true result adopts its body and model for another
	// exchange.
	CompactRetry         func([]byte, int, string, []byte, bool) ([]byte, string, bool)
	CompactRetryObserved func(*http.Response, []byte, string) // Compact recovery diagnostic callback
	CompactSignal        func(error) (CompactFailure, bool)   // optional reader-error Compact signal decoder override
	// Compact error response constructor
	CompactErrorResponse func(*http.Response, CompactFailure) (*http.Response, []byte)
	ShouldFailover       func(int, string, []byte) bool // HTTP provider-switch classifier
	// HTTPFailover applies health handling for a candidate HTTP failure; nil
	// continues final presentation, while a nonnil error returns to the caller.
	HTTPFailover func(*http.Response, []byte, string, string) error
	// Compact provider-switch error constructor
	CompactFailover func(*http.Response, []byte, string, string) error
	ErrorResponse   func(*http.Response, []byte, string) error // final HTTP failure presenter
	// WrapResponseBody may replace a successful response body before reading; its
	// wrapper retains body closure for the runner's per-attempt cleanup.
	WrapResponseBody func(*http.Response)
	// ReleaseDecodedRequest drops the prepared decoder reference after successful
	// headers and before response reading; repair callbacks retain their own
	// required state.
	ReleaseDecodedRequest func()
	BindResponseOwner     func(context.Context, string)      // response ownership and affinity binder
	UpdateUsageSnapshot   func(context.Context, http.Header) // OAuth rate-limit snapshot observer
	ObserveUpstreamModel  func(string)                       // adopted recovery model observer
	ObservedServiceTier   func() string                      // vendor declared tier reader
	ResolvedServiceTier   func(*string) *string              // effective charge tier resolver
	Log                   func(string, ...any)               // optional provider recovery diagnostic writer override
}

// httpAttemptReadOutcome captures one 2xx response-reading attempt so body
// closure runs per iteration rather than accumulating deferred closes across
// retries.
type httpAttemptReadOutcome struct {
	result           *Result // assembled completion observations when retry is false
	err              error   // terminal or delivery error when retry is false
	retryBody        []byte  // adopted replacement payload when retry is true
	retryModel       string  // adopted replacement model when retry is true
	retryCompactOnce bool    // requests another exchange iteration with spent Compact budget
}

// readHTTPAttemptResponse wraps, reads, and closes one successful HTTP response
// body within a single exchange iteration. Both streaming and buffered Compact
// reader failures share the same recovery, diagnostic, failover, and terminal
// error classification sequence before closing the iteration body on return.
func readHTTPAttemptResponse(ctx context.Context, resp *http.Response, body []byte, upstreamModel string, compactRetried bool, input HTTPInput, o HTTPOptions) httpAttemptReadOutcome {
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	if o.WrapResponseBody != nil {
		o.WrapResponseBody(resp)
	}
	tier := requeststate.ExtractOpenAIServiceTierFromBody(body)
	if o.ReleaseDecodedRequest != nil {
		o.ReleaseDecodedRequest()
	}

	var (
		usage               *wire.ForwardUsage
		responseID          string
		imageCount          int
		imageFrameCount     int
		imageSizes          []string
		readErr             error
		performance         *timing.Performance
		streamOutputExposed bool
	)
	boundResponseID := ""
	bindResponseOnce := func(id string) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" || trimmed == boundResponseID || o.BindResponseOwner == nil {
			return
		}
		boundResponseID = trimmed
		o.BindResponseOwner(ctx, trimmed)
	}
	if input.Stream {
		streamOpts := o.StreamOptions()
		priorOnResponseID := streamOpts.OnResponseID
		streamOpts.OnResponseID = func(id string) {
			if priorOnResponseID != nil {
				priorOnResponseID(id)
			}
			bindResponseOnce(id)
		}
		streamResult, err := openai.ReadStreamingResponse(ctx, resp, upstream.NewOutputContext(o.Sink), streamOpts, input.StartedAt, input.OriginalModel, upstreamModel, input.ReasoningEffortValue)
		readErr = err
		performance = timing.PerformanceFromContext(ctx)
		if streamResult != nil {
			usage = streamResult.Usage
			responseID = strings.TrimSpace(streamResult.ResponseID)
			imageCount = streamResult.ImageCount
			imageFrameCount = streamResult.ImageFrameCount
			imageSizes = streamResult.ImageOutputSizes
			streamOutputExposed = streamResult.HttpCommitted || streamResult.ClientDisconnected
		}
	} else {
		nonStreamOpts := o.NonStreamOptions()
		priorOnResponseID := nonStreamOpts.OnResponseID
		nonStreamOpts.OnResponseID = func(id string) {
			if priorOnResponseID != nil {
				priorOnResponseID(id)
			}
			bindResponseOnce(id)
		}
		nonStreamResult, err := openai.ReadNonStreamingResponse(ctx, resp, upstream.NewOutputContext(o.Sink), nonStreamOpts, input.OriginalModel, upstreamModel)
		readErr = err
		if nonStreamResult != nil {
			usage = nonStreamResult.Usage
			responseID = strings.TrimSpace(nonStreamResult.ResponseID)
			imageCount = nonStreamResult.ImageCount
			imageFrameCount = nonStreamResult.ImageFrameCount
			imageSizes = nonStreamResult.ImageOutputSizes
		}
	}
	if readErr != nil && !errors.Is(readErr, wire.ErrGIFResultInvalid) {
		// Streaming and buffered Compact failures carry the same structured signal.
		// Close the failed reader body immediately before model replay or synthetic
		// HTTP failover classification so open bodies cannot outlive this attempt.
		if signal, ok := extractCompactFailure(readErr, o.CompactSignal); ok {
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			if o.CompactRetry != nil {
				if retryBody, model, retry := o.CompactRetry(body, http.StatusBadRequest, signal.Message, signal.Payload, compactRetried); retry && upstream.TakeRepair(ctx, upstream.RepairCompact) {
					if o.CompactRetryObserved != nil {
						o.CompactRetryObserved(resp, signal.Payload, signal.Message)
					}
					if o.ObserveUpstreamModel != nil {
						o.ObserveUpstreamModel(model)
					}
					return httpAttemptReadOutcome{retryBody: retryBody, retryModel: model, retryCompactOnce: true}
				}
			}
			compactResp, compactBody := o.CompactErrorResponse(resp, signal)
			if o.ShouldFailover(compactResp.StatusCode, signal.Message, compactBody) {
				return httpAttemptReadOutcome{err: o.CompactFailover(compactResp, compactBody, signal.Message, upstreamModel)}
			}
			return httpAttemptReadOutcome{err: o.ErrorResponse(compactResp, body, gatewayprovider.ErrorSchedulingModel(input.BillingModel, upstreamModel))}
		}
		// Retain continuation bindings when downstream output already exposed
		// responseID before a mid-stream disconnect or missing-terminal error.
		if streamOutputExposed {
			bindResponseOnce(responseID)
		}
		return httpAttemptReadOutcome{err: readErr}
	}

	bindResponseOnce(responseID)
	if input.OAuth && o.UpdateUsageSnapshot != nil {
		o.UpdateUsageSnapshot(ctx, resp.Header)
	}
	// Readers may finish without token observations; supply an empty usage value
	// so completion receives a consistent result shape for that successful
	// response.
	if usage == nil {
		usage = &wire.ForwardUsage{}
	}
	var observedTier string
	if o.ObservedServiceTier != nil {
		observedTier = o.ObservedServiceTier()
	}
	var resolvedTier *string
	if o.ResolvedServiceTier != nil {
		resolvedTier = o.ResolvedServiceTier(tier)
	}
	result := &Result{
		RequestID: resp.Header.Get("x-request-id"), ResponseID: responseID, Headers: resp.Header,
		Usage: *usage, Model: input.OriginalModel, BillingModel: input.BillingModel, UpstreamModel: upstreamModel,
		UpstreamResponseServiceTier: observedTier, ServiceTier: resolvedTier, ReasoningEffort: input.ReasoningEffort,
		Stream: input.Stream, Duration: time.Since(input.StartedAt), Timings: performance,
	}
	// Observed generated images switch billing to the image identity and carry
	// size evidence, while text-only results retain the text billing model.
	if imageCount > 0 {
		result.ImageCount = imageCount
		result.ImageFrameCount = imageFrameCount
		result.ImageSize = input.ImageSizeTier
		result.ImageInputSize = input.ImageInputSize
		result.ImageOutputSizes = imageSizes
		result.BillingModel = input.ImageBillingModel
	}
	return httpAttemptReadOutcome{result: result, err: readErr}
}

// extractCompactFailure decodes a reader error using the optional override or
// the standard compact.AsFailure classifier.
func extractCompactFailure(err error, custom func(error) (CompactFailure, bool)) (CompactFailure, bool) {
	if custom != nil {
		return custom(err)
	}
	failure, ok := compact.AsFailure(err)
	if !ok {
		return CompactFailure{}, false
	}
	return CompactFailure{Message: failure.Message, Payload: failure.Payload}, true
}

// extractHTTPErrorDetails extracts a query-sanitized error message and upstream
// error code unless a caller-provided extractor overrides it.
func extractHTTPErrorDetails(payload []byte, custom func([]byte) (string, string)) (string, string) {
	if custom != nil {
		return custom(payload)
	}
	return logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(payload))), upstream.ExtractErrorCode(payload)
}

// isHTTPInvalidAgentTask checks for an invalid agent-task HTTP response unless
// overridden by a test callback.
func isHTTPInvalidAgentTask(status int, payload []byte, custom func(int, []byte) bool) bool {
	if custom != nil {
		return custom(status, payload)
	}
	return openai.IsAgentTaskInvalidHTTPResponse(status, payload)
}

// logHTTPRecovery writes diagnostic recovery logs through the optional callback
// or the default OpenAI gateway logger.
func logHTTPRecovery(custom func(string, ...any), format string, args ...any) {
	if custom != nil {
		custom(format, args...)
		return
	}
	logging.LegacyPrintf("service.openai_gateway", format, args...)
}

// RunHTTP executes HTTP exchanges and returns completion data after its
// response reader succeeds. Callbacks are required on the paths that use them,
// and each returned network body is closed by the runner. Agent recovery,
// ciphertext removal, rejected-field normalization, and Compact model recovery
// have separate state.
//
// Repairs adopt a new body before another exchange; ciphertext recovery also
// marks the entry lineage, and Compact recovery updates the effective upstream
// model and refreshes a synthesized prompt before sending the replacement.
// Rejected-field state prevents replay of a remembered payload. Health
// handling can decline an HTTP failover by returning nil, after which final
// presentation uses the current response. A reader error returns before
// ownership binding, usage snapshots, and successful result assembly unless its
// Compact signal selects a recovery exchange.
func RunHTTP(ctx context.Context, input HTTPInput, o HTTPOptions) (*Result, error) {
	body := input.Body
	upstreamModel := input.UpstreamModel
	defaultInstructions := input.DefaultInstructions
	encryptedRetried, compactRetried, agentRetried := false, false, false
	rejected := openai.NewOpenAIResponsesRejectedFieldRetryState(body)
	for {
		// A Compact recovery can come from an HTTP status or a response reader.
		// Both return here, where only the gateway's prompt is replaced once.
		if compactRetried && defaultInstructions != "" {
			retryBody, refreshErr := openai.RefreshCodexDefaultInstructions(body, defaultInstructions, upstreamModel)
			if refreshErr != nil {
				return nil, fmt.Errorf("refresh Compact default instructions: %w", refreshErr)
			}
			body = retryBody
			defaultInstructions = ""
		}
		resp, err := openai.ExchangeHTTP(ctx, body, o.Exchange)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			payload := o.ReadErrorBody(resp)
			// Close the consumed network body before any recovery exchange; the
			// replacement reader retains captured bytes for final error presentation.
			_ = resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(payload))
			// Agent-task rejection spends its own one-recovery budget before replay, so
			// repeated task failures reach ordinary error handling on the next response.
			if !agentRetried && o.IsAgentIdentity != nil && o.IsAgentIdentity(ctx) && isHTTPInvalidAgentTask(resp.StatusCode, payload, o.InvalidAgentTask) && upstream.TakeRepair(ctx, upstream.RepairCredentials) {
				agentRetried = true
				if err := o.RecoverAgentTask(ctx); err != nil {
					return nil, fmt.Errorf("agent identity task recovery failed: %w", err)
				}
				continue
			}
			if o.RedactErrorBody != nil {
				payload = o.RedactErrorBody(ctx, payload)
			}
			resp.Body = io.NopCloser(bytes.NewReader(payload))
			message, code := extractHTTPErrorDetails(payload, o.ErrorDetails)
			// An explicit ciphertext rejection permits one adopted removal; mark the
			// entry lineage only after changed bytes are available for replay.
			if !encryptedRetried && resp.StatusCode == http.StatusBadRequest && code == "invalid_encrypted_content" {
				retryBody, changed, retryErr := o.RetryEncrypted(body)
				if retryErr != nil {
					return nil, retryErr
				}
				if changed && upstream.TakeRepair(ctx, upstream.RepairEncrypted) {
					body = retryBody
					if o.MarkInvalidLineage != nil {
						o.MarkInvalidLineage(input.LineageEntryBody)
					}
					encryptedRetried = true
					rejected.Remember(body)
					logHTTPRecovery(o.Log, "[OpenAI] Retrying non-WSv2 request once after invalid_encrypted_content (provider: %s)", input.ProviderName)
					continue
				}
				logHTTPRecovery(o.Log, "[OpenAI] Skip non-WSv2 invalid_encrypted_content retry because encrypted state items are missing (provider: %s)", input.ProviderName)
			}
			// Rejected-field repair uses remembered payloads to bound repeated
			// normalization while retaining the independent ciphertext and Compact
			// recovery opportunities.
			if retryBody, reason, changed, retryErr := openai.NormalizeOpenAIResponsesRejectedFieldRetryBody(resp.StatusCode, body, payload); retryErr != nil {
				return nil, fmt.Errorf("normalize rejected Responses field retry body: %w", retryErr)
			} else if changed && rejected.Allow(retryBody) {
				body = retryBody
				logHTTPRecovery(o.Log, "[OpenAI] Retrying non-WSv2 request after %s (provider: %s)", reason, input.ProviderName)
				continue
			}
			// A Compact HTTP rejection can select a different upstream model once;
			// observe the replacement model before the next exchange and its
			// diagnostics.
			if o.CompactRetry != nil {
				if retryBody, model, retry := o.CompactRetry(body, resp.StatusCode, message, payload, compactRetried); retry && upstream.TakeRepair(ctx, upstream.RepairCompact) {
					if o.CompactRetryObserved != nil {
						o.CompactRetryObserved(resp, payload, message)
					}
					from := strings.TrimSpace(gjson.GetBytes(body, "model").String())
					body = retryBody
					upstreamModel = model
					compactRetried = true
					if o.ObserveUpstreamModel != nil {
						o.ObserveUpstreamModel(model)
					}
					logHTTPRecovery(o.Log, "[OpenAI] Retrying explicit compact request once with fallback model (provider: %s, from: %s, to: %s, upstream_code: %s)", input.ProviderName, from, model, code)
					continue
				}
			}
			if o.ShouldFailover(resp.StatusCode, message, payload) {
				// Health may request generic presentation even when the status is a
				// failover candidate; a nil callback result keeps that response for final
				// output.
				if err := o.HTTPFailover(resp, payload, message, upstreamModel); err != nil {
					return nil, err
				}
			}
			return nil, o.ErrorResponse(resp, body, input.BillingModel)
		}
		outcome := readHTTPAttemptResponse(ctx, resp, body, upstreamModel, compactRetried, input, o)
		if outcome.retryCompactOnce {
			body = outcome.retryBody
			upstreamModel = outcome.retryModel
			compactRetried = true
			continue
		}
		return outcome.result, outcome.err
	}
}
