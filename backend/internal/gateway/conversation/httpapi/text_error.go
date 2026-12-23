package httpapi

import (
	"errors"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
)

// text_error.go writes text-admission failures using the active
// protocol and output state.
// Text admission can fail before JSON output or after a wait/Compact stream
// has already committed a format. These handler bindings use the configured
// heartbeat-aware output for OpenAI routes and Anthropic-specific output for
// Messages, while panic recovery logs the captured state used to decide its
// final response.
//
// When a Compact or downstream idle heartbeat has committed an event stream,
// request-error writing stops Compact output, records the intended failure, and
// emits response.failed on Compact or Responses routes or event: error on other
// streams. JSON remains the fallback when a terminal frame cannot be written.
// Messages panic recovery writes a JSON 500 only before its shared started flag
// or downstream SSE commitment indicates streaming.

// errorResponse writes a heartbeat-aware OpenAI rejection.
func (h *TextHandler) errorResponse(c *gin.Context, status int, kind, message string) {
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
}

// handleStreamingAwareError writes the selected rejection using ordinary
// stream observation. It passes no separate code and disables SLA counting,
// while the output helper combines started state with any committed Compact
// heartbeat.
func (h *TextHandler) handleStreamingAwareError(c *gin.Context, status int, kind, message string, started bool) {
	gatewayhttp.DefaultOpenAIErrorOutput().StreamError(c, status, kind, message, started)
}

// anthropicErrorResponse writes this handler's rejection using the Anthropic
// JSON envelope.
func (h *TextHandler) anthropicErrorResponse(c *gin.Context, status int, kind, message string) {
	gatewayhttp.WriteAnthropicError(c, status, kind, "", message)
}

// handleOpenAISessionIsolationError writes a stream-aware rejection when
// isolation failed and reports true. Nil errors return false; session
// conflicts become permission 403, while other failures become unavailable 503
// with fixed client text.
func (h *TextHandler) handleOpenAISessionIsolationError(c *gin.Context, err error, started bool) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		h.handleStreamingAwareError(c, http.StatusForbidden, "permission_error", session.SessionIsolationConflictMessage, started)
	} else {
		h.handleStreamingAwareError(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable", started)
	}
	return true
}

// handleAnthropicSessionIsolationError writes the Messages-format rejection
// when isolation failed and reports true. Nil errors return false; session
// conflict selects permission 403, and other failures use unavailable 503
// under the current started state.
func (h *TextHandler) handleAnthropicSessionIsolationError(c *gin.Context, err error, started bool) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		h.anthropicStreamingAwareError(c, http.StatusForbidden, "permission_error", session.SessionIsolationConflictMessage, started)
	} else {
		h.anthropicStreamingAwareError(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable", started)
	}
	return true
}

// recoverResponsesPanic recovers a panic when deferred directly by a text
// handler. It uses the optional started pointer for heartbeat-aware fallback,
// then logs the panic, stack and whether output was invoked; normal return
// leaves the writer untouched.
func (h *TextHandler) recoverResponsesPanic(c *gin.Context, started *bool) {
	value := recover()
	if value == nil {
		return
	}
	// Panic recovery can occur after wait output. Let the backend inspect its
	// actual heartbeat/commit state before recording whether fallback output was invoked.
	wrote := gatewayhttp.DefaultOpenAIErrorOutput().EnsureFallback(c, started != nil && *started)
	gatewayhttp.RequestLogger(c, "handler.openai_gateway.responses").Error("openai.responses_panic_recovered", zap.Bool("fallback_error_response_written", wrote), zap.Any("panic", value), zap.ByteString("stack", debug.Stack()))
}

// recoverAnthropicMessagesPanic recovers a directly deferred Messages handler
// panic and logs started state and stack. Before output starts it writes JSON
// 500; after started output or an early SSE heartbeat it logs the failure and
// returns without appending raw JSON to the stream.
func (h *TextHandler) recoverAnthropicMessagesPanic(c *gin.Context, started *bool) {
	value := recover()
	if value == nil {
		return
	}
	stream := (started != nil && *started) || gatewayhttp.CommittedSSE(c)
	gatewayhttp.RequestLogger(c, "handler.openai_gateway.messages").Error("openai.messages_panic_recovered", zap.Bool("stream_started", stream), zap.Any("panic", value), zap.ByteString("stack", debug.Stack()))
	// Messages recovery writes JSON only before stream framing starts; committed
	// SSE output leaves the stream to close after logging rather than appending JSON.
	if !stream {
		h.anthropicErrorResponse(c, http.StatusInternalServerError, "api_error", "Internal server error")
	}
}

// anthropicStreamingAwareError delegates Anthropic error presentation under
// the supplied started state with this handler's stream observation callback.
// The shared compatibility writer appends an SSE error event after stream or
// heartbeat commitment and records its intended status through MarkStream.
func (h *TextHandler) anthropicStreamingAwareError(c *gin.Context, status int, kind, message string, started bool) {
	gatewayhttp.DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, status, kind, message, started)
}
