package execution

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// result.go defines Messages forwarding results with separate request,
// upstream, and response model observations. Messages forwarding needs both the
// model requested for execution and any model declared in the upstream
// response. Results retain those observations separately with usage and timing
// so later protocol conversion can restore client metadata while completion
// resolves the configured billing model.

// ExecutionResult carries the final observed attempt and its selected provider
// evidence.
type ExecutionResult struct {
	// PlanProvided reports whether Plan carries adapter-obtained candidate evidence.
	PlanProvided bool

	Attempt  TextAttempt               // final executed attempt observations
	Provider provider.ProviderSnapshot // final selected provider snapshot
	Plan     routing.CandidatePlan     // final selected candidate route plan
	Attempts int                       // number of executed upstream attempts
}

// NativeResult holds forwarding observations passed between protocol adapters and completion.
type NativeResult struct {
	UsageState protocol.UsageState // validated token presence, including zero
	// UpstreamResponseModel records the upstream declaration before conversion.
	// An empty value means no usable declaration was captured for this attempt.
	UpstreamResponseModel string
	RequestID             string // upstream exchange request identifier
	// UpstreamHeaders retains the direct exchange's header map and slices.
	// NativeResult assignments share those collections, so mutable consumers clone both levels first.
	UpstreamHeaders map[string][]string
	Usage           protocol.TokenUsage // observed protocol token buckets
	// Model retains logical input, and UpstreamModel retains the producer's
	// selected upstream name. Gemini keeps its initial mapping after provider-local
	// model recovery. Completion applies its configured source, while the response
	// declaration remains independent evidence.

	Model, UpstreamModel string                        // logical request model; captured upstream model
	Stream               bool                          // client streaming output mode
	Duration             time.Duration                 // forwarding elapsed duration
	Timings              *timing.Performance           // frozen exchange performance observations
	ProtocolConversion   *telemetry.ProtocolConversion // bounded protocol transformation diagnostics
	ClientDisconnect     bool                          // observed client disconnect flag
	// ReasoningEffort records the producer's executed policy, while
	// RequestedReasoningEffort retains client input before compatibility mapping.
	// Completion records those separate observations when request preparation
	// changes the selected effort.
	// executed reasoning effort; requested reasoning effort
	ReasoningEffort, RequestedReasoningEffort *string
	UpstreamResponseServiceTier               string // captured upstream execution tier
	// ServiceTier carries the producer's execution tier when present. Completion
	// reconciles it with upstream evidence using the credential-specific pricing rules.
	ServiceTier *string
	// ImageCount is the producer's image quantity for completion billing. Some
	// producers count response objects; Gemini assigns one after a successful
	// Antigravity attempt for a selected image model. The quantity can therefore
	// be a model-derived billing estimate.
	ImageCount      int // producer image quantity
	ImageFrameCount int // encoded output frame billing units
	// billing image size hint; input image size hint; output image size hint
	ImageSize, ImageInputSize, ImageOutputSize string
	// ImageOutputSizes and ImageSizeBreakdown can share their producer's slice
	// and map storage through result conversions. Consumers that mutate those
	// collections need their own copy after the forwarding producer finishes.
	ImageOutputSizes   []string       // per-image output size hints
	ImageSizeSource    string         // image size evidence source
	ImageSizeBreakdown map[string]int // image counts by billing size
	SearchCount        int            // observed billable search calls
	// AudioUsage supplies mode-specific pricing quantities when audio was
	// observed. NativeResult copies retain this pointer, so mutation requires a caller-owned copy.
	AudioUsage *protocol.AudioUsage
}

// TextAttempt freezes the caller-visible evidence of a conversation. It
// never reconstitutes an upstream result from a client-compatible projection.
// The operation keeps its own full observation for scheduling and completion.
type TextAttempt struct {
	Model            string
	Usage            protocol.UsageEvidence
	ObservedImages   int
	ImageOutputSizes []string
	Timings          *timing.Performance
	UpstreamHeaders  map[string][]string
	Cancelled        bool
	Served           bool
}

// FromAttempt creates a NativeResult from a platform attempt's model,
// token usage, timing, and disconnect observations. Callers add media,
// and policy metadata separately; Timings retains the attempt's pointer
// rather than allocating an independent measurement.
func FromAttempt(result upstream.AttemptResult) *NativeResult {
	return &NativeResult{
		RequestID:             result.RequestID,
		UpstreamHeaders:       result.UpstreamHeaders,
		Model:                 result.Model,
		UpstreamModel:         result.UpstreamModel,
		UpstreamResponseModel: result.UpstreamResponseModel,
		Usage:                 result.Usage, UsageState: result.TokenState(),
		Stream:             result.Stream,
		Duration:           result.Duration,
		ClientDisconnect:   result.ClientDisconnect,
		Timings:            result.Timings,
		ProtocolConversion: result.ProtocolConversion,
	}
}

// HasReceipt includes an explicit zero even when no delivery closed replay.
func (a TextAttempt) HasReceipt() bool {
	return a.Served || a.Usage.State == protocol.UsageValid
}

// Snapshot copies the small subset retained after releasing the provider.
// Estimated images alone never confirm that a failed exchange was served.
func (r *Observation) Snapshot(err error) TextAttempt {
	a := TextAttempt{Cancelled: errors.Is(err, context.Canceled)}
	if r == nil {
		return a
	}
	a.Model = r.Model
	a.Usage = r.TokenEvidence()
	a.ObservedImages = r.ImageCount
	a.ImageOutputSizes = slices.Clone(r.ImageOutputSizes)
	a.Timings = r.Timings.Clone()
	a.UpstreamHeaders = maps.Clone(r.UpstreamHeaders)
	for key, values := range a.UpstreamHeaders {
		a.UpstreamHeaders[key] = slices.Clone(values)
	}
	a.Served = err == nil || a.Usage.Tokens.HasObservedTokens() || r.ImageReceipt || r.SearchCount > 0 || r.WebSearchCalls > 0 || r.AudioUsage != nil
	return a
}
