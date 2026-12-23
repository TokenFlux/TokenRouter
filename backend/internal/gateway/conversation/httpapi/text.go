package httpapi

import (
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// text.go defines admitted text request state and transfers it to
// synchronous execution.
// Text HTTP admission uses several request identities for different consumers:
// provider affinity can include derived content, explicit isolation requires a
// client session, and upstream prompt caching needs its own raw seed.

// TextOptions carries text HTTP input limits and app assembly settings.
// App binding applies MaxSwitches to the execution loop, while the handler
// uses body size, Compact interval and force-client diagnostic values
// directly.
type TextOptions struct {
	// MaxBodyBytes bounds normalized lenient JSON bytes after reading and
	// decoding. A nonpositive value uses the normalizer's 64 MiB default.
	MaxBodyBytes int64
	MaxSwitches  int
	Observe      failover.Observe
	// CompactKeepaliveInterval selects the heartbeat duration for admitted
	// Compact streams; a nonpositive interval leaves that writer disabled.
	CompactKeepaliveInterval time.Duration
	// ForceCodexCLI records startup forced-client policy in Compact diagnostics;
	// the upstream request builders receive their execution policy separately.
	ForceCodexCLI bool
}

// TextHandler admits one request before entering the shared conversation loop.
type TextHandler struct {
	gatewayhttp.RequestLifetime
	Gemini   GeminiServices
	options  TextOptions
	bindings TextBindings
	prompt   gatewayhttp.MessagesPrompt
	attempts AttemptBindings
	run      func(*textSession)
}

// NewTextHandler binds application services once. Each invocation borrows
// the request writer and owns a distinct set of active attempt resources.
func NewTextHandler(options TextOptions, bindings TextBindings, prompt gatewayhttp.MessagesPrompt, attempts AttemptBindings) *TextHandler {
	if attempts.Support == nil {
		attempts.Support = &attemptsupport.Support{}
	}
	loop := conversation.Options{MaxSwitches: options.MaxSwitches, Observe: options.Observe}
	return &TextHandler{options: options, bindings: bindings, prompt: prompt, attempts: attempts, run: func(s *textSession) {
		_, _ = conversation.Run(loop, s)
	}}
}

// executeText finishes the request-local session on the live HTTP context.
// Leases, execution hints, routing state and cancellation remain attached
// to that same context through selection, exchange and completion.
func (h *TextHandler) executeText(c *gin.Context, in *textIngress, key *apikey.APIKey, log *zap.Logger, s *textSession) {
	s.c = c
	s.bindings = h.attempts
	s.source = in.source
	s.repairs = new(upstream.RepairBudget)
	s.reqLog = log
	s.apiKey = apikey.CopyAPIKey(key)
	s.subject = in.subject
	s.subscription, _ = gatewayhttp.SubscriptionFromContext(c)
	s.requestPlatform = gatewayhttp.EffectiveAPIKeyPlatform(c, key)
	s.streamStarted = &in.started
	s.acquireImage = in.acquireImage
	if s.forwardBody == nil {
		s.forwardBody = s.body
	}
	if s.forwardModel == "" {
		s.forwardModel = s.groupMapping.MappedModel
	}
	if s.source == protocol.ProtocolAnthropicMessages || s.source == protocol.ProtocolOpenAIChatCompletions {
		s.prepareForwardBody(s.forwardBody)
	}
	if s.forwardModel == "" {
		s.forwardModel = s.reqModel
	}
	h.run(s)
}
