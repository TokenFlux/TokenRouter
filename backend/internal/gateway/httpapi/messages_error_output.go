package httpapi

import (
	"github.com/gin-gonic/gin"
)

// messages_error_output.go frames upstream passthrough responses.
// AnthropicForwardErrorOutput writes Messages errors. Callers manage commit and stream state.
type AnthropicForwardErrorOutput struct {
	// Context supplies the active writer. Callers manage semantic commitment and
	// stream state before invoking these error output methods.
	Context *gin.Context
}

// Message writes the supplied Anthropic error envelope as JSON, or as an SSE
// error event when the response has already committed event-stream framing.
// Callers supply a usable context and manage semantic commitment separately.
func (o AnthropicForwardErrorOutput) Message(status int, kind, message string) {
	if CommittedSSE(o.Context) {
		WriteAnthropicStreamError(o.Context, status, kind, "", message, true, MarkOpsStreamError)
		return
	}
	o.Context.JSON(status, gin.H{"type": "error", "error": gin.H{"type": kind, "message": message}})
}

// Raw writes supplied upstream bytes as application/json with the requested
// status, or emits a protocol SSE error event when event-stream framing is
// already committed. Uncommitted bytes pass through unvalidated; committed SSE
// extracts safe error fields so raw JSON is never appended to an event stream.
func (o AnthropicForwardErrorOutput) Raw(status int, body []byte) {
	if CommittedSSE(o.Context) {
		errType, code, message := extractSSEErrorFields(status, body, "upstream_error", "Upstream request failed")
		WriteAnthropicStreamError(o.Context, status, errType, code, message, true, MarkOpsStreamError)
		return
	}
	o.Context.Data(status, "application/json", body)
}
