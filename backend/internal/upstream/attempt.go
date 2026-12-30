package upstream

import (
	"context"
	"net/http"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// attempt.go defines platform execution inputs and the result observations
// returned to gateway callers.
// A platform attempt receives a selected target and reports the evidence
// observed during that one exchange. The gateway consumes output commitment
// and usage separately when deciding provider switching, request completion,
// and settlement after an execution error.
// Media executors attach the originating HTTP dispatch before
// reading the body. Finish can then record failures that return no billable
// result, while later completion can identify retries with absent response IDs.
//
// Diagnostic outcome and accounting evidence serve separate consumers. Finish
// closes the referenced exchange and freezes performance, while observed tokens,
// served output, and commitment flags remain available to gateway policy. Partial
// output can therefore retain its usage after an error, and a path without a
// performance collector still records its diagnostic terminal state.

// ExecutionTarget identifies a provider through the concrete target accepted
// by its executor.
type ExecutionTarget interface {
	// TargetID returns the selected provider identifier for this execution target.
	TargetID() int64
}

// AttemptInput supplies the protocol and selected platform target for one exchange.
type AttemptInput struct {
	Protocol protocol.ProtocolID // requested upstream protocol identifier
	// Body retains the supplied payload storage. Keep its bytes stable while
	// the executor or a retained request consumer reads them.
	Body          []byte // shared request payload bytes
	ResponseModel string // client-facing response model name
	Stream        bool   // requested streaming output mode
	// Target needs the concrete target type accepted by the chosen executor.
	// A matching provider ID alone does not configure its required callbacks.
	Target ExecutionTarget // selected platform execution target
}

// AttemptResult carries output, usage, and failure observations from a platform exchange.
// Executors can return partial evidence together with an error; the gateway
// interprets completion eligibility and retry policy for its request protocol.
type AttemptResult struct {
	// UsageState preserves wire validity independently of media completion.
	UsageState     protocol.UsageState
	RequestAttempt telemetry.RequestAttemptRef `json:"-"` // originating diagnostic dispatch reference
	// UpstreamResponseModel records the model declared before client-facing
	// conversion. Empty means this attempt supplied no retained model declaration.
	UpstreamResponseModel string // observed vendor model name
	// HTTPCommitted and RetryCommitted describe different output decisions.
	// A gateway keepalive may commit HTTP headers while leaving provider switching
	// available until an output event closes the attempt's retry window.
	// HTTPCommitted: HTTP output started. RetryCommitted: retry window closed.
	HTTPCommitted, RetryCommitted bool
	RequestID                     string // upstream request correlation identifier
	ResponseID                    string // upstream Responses object identifier
	// SearchCount: observed search operations. ImageInputTokens: image input tokens.
	ImageCacheReadTokens          int // explicit cached image token subset
	SearchCount, ImageInputTokens int
	// ImageOutputSizes retains per-image size evidence for completion pricing.
	// Some executors share the reader's slice, so copy before independent mutation.
	ImageOutputSizes []string // observed image size labels
	// UpstreamHeaders retains response headers from the platform exchange.
	// Some executors share the response map; copy before changing retained values.
	UpstreamHeaders http.Header // observed upstream response headers
	// Model and UpstreamModel retain the client-facing model and selected vendor
	// model respectively. UpstreamResponseModel separately records a declaration
	// found in response content and can differ from either requested name.
	// Model: client-facing model name. UpstreamModel: selected vendor model.
	Model, UpstreamModel string
	Usage                protocol.TokenUsage // extracted protocol token usage
	// HasUsage, Served, Stream, and ClientDisconnect retain independent evidence:
	// observed usage, served output, requested streaming, and a failed client write.
	// Completion rules interpret these flags alongside errors for the active protocol.
	// HasUsage: usage evidence present. Served: output served by executor.
	// Stream: streaming output requested. ClientDisconnect: client write failed.
	HasUsage, Served, Stream, ClientDisconnect bool
	// EstimatedTokenCount carries the local countTokens estimate when available.
	// Settlement consumes Usage separately and decides whether this estimate is usable.
	EstimatedTokenCount *int // optional local token estimate
	ImageFrameCount     int  // encoded output frame billing units
	// ObservedImages counts upstream image results before pricing defaults are applied.
	// Completion combines this observation with transport format and failure state.
	ObservedImages int // observed upstream image count
	// AudioUsage retains observed quantities for audio pricing and completion.
	// The pointed value can remain shared with the platform reader until completion.
	AudioUsage *protocol.AudioUsage // observed audio usage quantities
	// MediaBody retains bounded media JSON for output and completion inspection.
	// Treat the shared byte storage as immutable while either consumer reads it.
	MediaBody    []byte        // retained media response bytes
	FailureClass string        // platform failure classification label
	Cancelled    bool          // execution reported request cancellation
	Duration     time.Duration // elapsed attempt execution time

	// Timings carries the shared collector's observations for this exchange.
	// Nil means no collector was installed; completion clones recorded maps before asynchronous use.
	Timings *timing.Performance // frozen exchange performance observations
	// ProtocolConversion carries bounded protocol transformation diagnostics when
	// this exchange ran IR conversion, client-tool lowering, or trc1 carrier replay.
	ProtocolConversion *telemetry.ProtocolConversion
	// ServiceTier: recorded service tier. ReasoningEffort: recorded reasoning effort.
	ServiceTier, ReasoningEffort string
}

// Executor performs one selected provider exchange and reports its observed outcome.
// @project-doc docs/architecture/gateway_request_lifecycle.md#upstream_attempt_ownership
type Executor interface {
	// Execute consumes the target type required by its platform and emits through
	// the supplied sink. Inspect returned observations even on error because
	// output or usage can precede the failure.
	Execute(context.Context, AttemptInput, OutputSink) (AttemptResult, error)
}

// Finish finalizes the exchange's diagnostic outcome and freezes its performance.
// A conversion error makes final usage ineligible for throughput. A client
// disconnect can still retain complete upstream usage collected by bounded drain. Missing
// performance collectors remain absent; a captured dispatch still receives its
// terminal outcome. Call after body processing finishes, including error returns.
// Request lifecycle and billing ownership remain with their entrypoint and completion.
func (r *AttemptResult) Finish(ctx context.Context, failure error) {
	if r == nil {
		return
	}
	telemetry.ObserveRequestResult(ctx, r.RequestAttempt, failure)
	if r.ProtocolConversion == nil {
		r.ProtocolConversion = telemetry.ProtocolConversionFromContext(ctx)
	}
	r.Timings = timing.PerformanceFromContext(ctx)
	if r.Timings == nil {
		return
	}
	if failure != nil && !r.ClientDisconnect {
		r.Timings.UsageComplete = false
	}
	if !r.Timings.Stream {
		r.Timings.Complete = failure == nil
		r.Timings.UsageComplete = failure == nil && r.HasUsage
	}
}

// CaptureRequestAttempt attaches the response's immutable dispatch to this result.
// Call as soon as the transport returns, before body reading can fail. Missing
// response request metadata leaves the reference empty; Finish requires that
// fixed reference to close the same diagnostic exchange on success or failure.
func (r *AttemptResult) CaptureRequestAttempt(response *http.Response) {
	r.RequestAttempt = telemetry.RequestAttemptFromResponse(response)
}

// ExchangeConversion builds a normalized ir_converted diagnostic snapshot from
// ex's resolved route and cumulative request-and-response LossCounts. Nil
// exchanges return nil.
func ExchangeConversion(ex *convert.Exchange) *telemetry.ProtocolConversion {
	if ex == nil {
		return nil
	}
	route := ex.Route()
	return telemetry.NewProtocolConversion(
		telemetry.ConversionModeIRConverted,
		string(route.Client),
		string(route.Upstream),
		route.Dialect.Name,
		route.Dialect.ReplayScheme,
		ex.LossCounts(),
	)
}

// ObserveResponsesOperation records a specialized IR conversion to the
// Responses endpoint. Additional observations describe only new losses in
// this dispatch (for example, a field omitted from an image stream).
func ObserveResponsesOperation(ctx context.Context, client protocol.ProtocolID, dialect string, losses []ir.Loss) {
	telemetry.ObserveProtocolConversion(ctx, telemetry.NewProtocolConversion(
		telemetry.ConversionModeIRConverted, string(client), string(protocol.ProtocolOpenAIResponses), dialect, "", CountLosses(losses),
	))
}

// ObserveExchangeConversion records ex's initial request-side ir_converted
// snapshot on ctx so failed pre-response HTTP exchanges retain route and loss
// diagnostics in request_records.
func ObserveExchangeConversion(ctx context.Context, ex *convert.Exchange) *telemetry.ProtocolConversion {
	snap := ExchangeConversion(ex)
	if snap != nil {
		telemetry.ObserveProtocolConversion(ctx, snap)
	}
	return snap
}

// StageSignatureRetry records the wire losses of the replacement body before
// its HTTP dispatch. The rejected exchange keeps its original snapshot, and
// subsequent response finalization includes the same retry counts exactly once.
func StageSignatureRetry(ctx context.Context, ex *convert.Exchange, tokens, reasoning int) {
	if ex == nil {
		return
	}
	ex.SetSignatureRetryLosses(tokens, reasoning)
	telemetry.ReplaceProtocolConversion(ctx, ExchangeConversion(ex))
}

// FinalizeExchangeConversion replaces ctx's staged attempt conversion snapshot
// with ex's combined request-and-response diagnostics after stream, buffer, or
// unary response conversion finishes and returns that detached snapshot.
func FinalizeExchangeConversion(ctx context.Context, ex *convert.Exchange) *telemetry.ProtocolConversion {
	snap := ExchangeConversion(ex)
	if snap != nil {
		telemetry.ReplaceProtocolConversion(ctx, snap)
	}
	return snap
}

// ObserveToolAdaptedConversion records a tool_adapted diagnostic snapshot on ctx
// only when HasResponsesToolAdaptation confirms that client tools or namespaces
// were lowered rather than merely inherited as plain functions.
func ObserveToolAdaptedConversion(
	ctx context.Context,
	clientProto protocol.ProtocolID,
	upstreamProto protocol.ProtocolID,
	dialect ir.Dialect,
	tools *convert.ToolMap,
	losses []ir.Loss,
) *telemetry.ProtocolConversion {
	if !convert.HasResponsesToolAdaptation(tools, losses) {
		return nil
	}
	return ObserveToolConversionCounts(ctx, clientProto, upstreamProto, dialect, CountLosses(losses))
}

// ObserveToolConversionCounts stages a tool adaptation confirmed by a request
// transformer. Callers supply only edits applied to the outbound bytes so
// native replay and namespace lowering can share the attempt's diagnostic scope.
func ObserveToolConversionCounts(ctx context.Context, clientProto, upstreamProto protocol.ProtocolID, dialect ir.Dialect, counts map[string]int) *telemetry.ProtocolConversion {
	snap := telemetry.NewProtocolConversion(
		telemetry.ConversionModeToolAdapted,
		string(clientProto),
		string(upstreamProto),
		dialect.Name,
		dialect.ReplayScheme,
		counts,
	)
	if snap != nil {
		telemetry.ObserveProtocolConversion(ctx, snap)
	}
	return snap
}

// ObserveNativeReplayConversion records a native_replay diagnostic snapshot on
// ctx when PrepareNativeReplayWithStatus matched and unpacked or stripped at
// least one trc1 continuity envelope on protocol token paths.
func ObserveNativeReplayConversion(
	ctx context.Context,
	route convert.Route,
	losses []ir.Loss,
	applied bool,
) *telemetry.ProtocolConversion {
	if !applied {
		return nil
	}
	snap := telemetry.NewProtocolConversion(
		telemetry.ConversionModeNativeReplay,
		string(route.Client),
		string(route.Upstream),
		route.Dialect.Name,
		route.Dialect.ReplayScheme,
		CountLosses(losses),
	)
	if snap != nil {
		telemetry.ObserveProtocolConversion(ctx, snap)
	}
	return snap
}

// CountLosses aggregates losses into positive counts keyed by LossKind,
// returning nil when no valid LossKind entries are present.
func CountLosses(losses []ir.Loss) map[string]int {
	if len(losses) == 0 {
		return nil
	}
	var counts map[string]int
	for _, loss := range losses {
		if loss.Kind == "" {
			continue
		}
		if counts == nil {
			counts = make(map[string]int, min(len(losses), 8))
		}
		counts[string(loss.Kind)]++
	}
	return counts
}

// TokenState retains the reader's explicit validity when available. Native
// readers can also flag the presence of zero counters through HasUsage.
func (r *AttemptResult) TokenState() protocol.UsageState {
	if r.UsageState != protocol.UsageMissing {
		return r.UsageState
	}
	if r.HasUsage {
		return protocol.UsageValid
	}
	return protocol.UsageMissing
}
