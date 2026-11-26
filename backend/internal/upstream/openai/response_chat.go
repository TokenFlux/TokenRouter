package openai

import (
	"net/http"
	"time"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// response_chat.go defines shared compatibility response result records,
// failure classifications, and serialized SSE header commitment closures used
// by OpenAI converted and raw Chat response readers. Streaming and buffered
// readers populate CompatResponseResult and ChatFailure consistently while
// commitCompatibilitySSEStream applies response headers once before the first
// flushed SSE chunk.

// CompatResponseResult carries reader-specific usage and upstream/request
// metadata for inbound result adaptation.
type CompatResponseResult struct {
	// ReasoningEffort is the optional request reasoning level. ResolvedTier is the
	// optional request tier. Both can share caller-owned string storage; readers
	// lacking these annotations leave them nil, and consumers keep pointed-to values stable.
	ReasoningEffort, ResolvedTier *string
	// ResponseID is a Responses turn ID when the selected reader records it;
	// readers omitting turn identity leave this field empty.
	ResponseID string
	// ClientDisconnect is populated by stream readers when downstream delivery
	// fails or policy forces output halt, while buffered readers leave it zero.
	ClientDisconnect bool
	// RequestID is the upstream HTTP request identity. Model is the client model.
	// UpstreamModel is the selected upstream request model. UpstreamResponseModel
	// is the raw model echoed by the upstream response before client rewriting.
	// ServiceTier is the observed upstream response tier. These describe the same
	// attempt independently of ResponseID and the inbound handler's separately
	// selected billing model.
	RequestID, Model, UpstreamModel, UpstreamResponseModel, ServiceTier string
	// UpstreamHeaders shares the response header map with the executor; callers
	// clone it before edits that would alter another consumer's observation.
	UpstreamHeaders http.Header
	Usage           wire.ForwardUsage // observed upstream billing usage
	Stream          bool              // client streaming response mode
	Duration        time.Duration     // total response handling duration

	SearchCount int // observed native search calls
}

// ChatFailure selects pre-output recovery or client error presentation for
// compatibility response readers.
type ChatFailure struct {
	// Failover takes precedence over client error fields when nonnil; readers
	// return it through their output-state and observed-usage handling.
	Failover error
	// Status supplies the HTTP status passed to WriteError when Failover is nil and
	// the client error needs presentation before output.
	Status int
	// Type is the client error category. Message is the client error description.
	// They accompany Status only when Failover is nil; the policy callback supplies
	// their protocol spelling and redaction before a reader invokes client output.
	Type, Message string
}

// NewCompatStreamHeaderWriter returns a closure that commits filtered HTTP 200
// SSE headers on its first invocation. Construction retains headers and the
// required filter without writing. Serialize closure calls: its ordinary
// boolean is set before filtering/writing, and repeated calls perform no
// further header work.
func NewCompatStreamHeaderWriter(c *upstream.OutputContext, headers http.Header, filter func(http.Header, http.Header)) func() {
	written := false
	return func() {
		if written {
			return
		}
		// Claim this serialized closure before filtering and committing headers,
		// so later conversion chunks cannot repeat the first-output header side effects.
		written = true
		filter(c.Writer.Header(), headers)
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("Connection", "keep-alive")
		c.Header("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(http.StatusOK)
	}
}
