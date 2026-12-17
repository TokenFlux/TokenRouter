package ws

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// openai_session_contract.go defines OpenAI turn hooks shared by HTTP execution
// adapters. HTTP execution adapters retain per-turn request identity while
// exposing TurnCapture outcomes directly to their callers. OpenAIIngressHooks
// carries the group policy and callback inputs shared by bridge, pooled, and
// dedicated forwarding; each adapter chooses callback timing and reports its
// captured TurnCapture directly without copying the underlying result.

// OpenAIIngressHooks carries HTTP-adapter turn policy, logical request context,
// and lifecycle callbacks.
type OpenAIIngressHooks struct {
	Chain *ResponseChain // connection-scoped continuation and reasoning state
	// ContextForTurn optionally attaches the logical turn's telemetry and model
	// attributes to execution. Entry supplies it so provider retries share one
	// child request identity.
	ContextForTurn func(int) context.Context // logical request context resolver
	// ClientLifecycleContext optionally supplies pooled downstream writes with the
	// client lifetime before ingress-lease cancellation is attached. Those writes
	// retain client cancellation and their own timeout while lease-loss handling
	// chooses closure separately.
	ClientLifecycleContext context.Context // client lifetime before lease
	// InitialRequestModel is the public client identity. Omitted models
	// must pass through the same one-hop Key mapping as explicit frames.
	InitialRequestModel string // initial client model
	// InitialTurnStartedAt supplies dedicated passthrough with a first-frame
	// acceptance time when nonzero. Zero lets that path capture its own clock;
	// sequential ingress determines its loop timing separately.
	InitialTurnStartedAt time.Time                     // first frame acceptance time
	EffortPolicy         routing.ReasoningEffortPolicy // group controls for explicit frame choices
	EffortModel          func(string) string           // scope after Key and group mapping
	// ResolveRoutingModel maps the client identifier to eligible routing model
	// using this turn's payload intent. Its error prevents that frame from being
	// forwarded to the selected provider.
	ResolveRoutingModel func(turn int, requestedModel string, payload []byte) (string, error) // per-turn eligible model resolver
	// ResolveFastModePolicy optionally reads the current per-Key Fast policy for a
	// turn. Entry's binding keeps its last usable value after a refresh failure.
	ResolveFastModePolicy func(turn int) string // current API Key policy reader
	// TurnStarted, BeforeTurn, BeforeRequest, OnUpstreamError, and AfterTurn are
	// optional synchronous callbacks. Execution paths call them at their own
	// accepted-turn, admission, warning, and completion points; local pooled
	// retries skip repeated admission.
	TurnStarted     func(turn int, startedAt time.Time)                                                       // turn acceptance observation callback
	BeforeTurn      func(turn int) error                                                                      // per-turn admission validation callback
	BeforeRequest   func(turn int, payload []byte, originalModel, previousResponseID string) ([]byte, error)  // later payload validation callback
	OnUpstreamError func(turn int, originalModel string, statusCode int, responseBody []byte, message string) // upstream risk warning observer
	// AfterTurn supplies observed result and error with the captured request.
	// Consumers finish capture before mutating shared input or result references
	// used by completion processing.
	AfterTurn func(capture TurnCapture) // captured turn outcome callback
}

// UsageDecoder returns the shared continuation decoder when entry installed
// one. Standalone relay callers can omit hooks and still use their own
// handshake identity for request-local Codex reasoning recognition.
func (h *OpenAIIngressHooks) UsageDecoder(codex bool) RequestUsageDecoder {
	if h == nil || h.Chain == nil {
		return RequestUsageDecoder{Codex: codex}
	}
	return RequestUsageDecoder{
		Codex: h.Chain.Codex() || codex,
		Chain: h.Chain,
	}
}
