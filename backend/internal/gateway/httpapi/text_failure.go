package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// WriteTextFailure applies terminal policy using the failed provider's identity.
// The caller owns replay eligibility. The protocol determines only framing.
// @project-doc docs/architecture/gateway_request_lifecycle.md#account_selection_and_failover
func WriteTextFailure(c *gin.Context, source protocol.ProtocolID, rules *errorpolicy.ErrorPassthroughService, failure *failover.UpstreamFailoverError, started bool) {
	if IsResponseCommitted(c) || TerminalSSEDelivered(c) || FailoverClientGone(c) {
		return
	}
	var matcher ErrorRuleMatcher
	if rules != nil {
		matcher = rules
	}
	hooks := FailoverErrorHooks{Upstream: func(c *gin.Context, status int, message string) { SetOpsUpstreamError(c, status, message, "") }, ApplyRuleObservation: ApplyOpsErrorRuleObservation}
	WriteOpenAIFailoverExhausted(c, ProjectOpenAIFailoverError(failure), started || CommittedSSE(c), matcher, hooks, func(c *gin.Context, status int, kind, message string, stream bool) {
		switch source {
		case protocol.ProtocolGeminiGenerateContent:
			WriteGoogleError(c, status, message)
		case protocol.ProtocolAnthropicMessages:
			if kind == "server_error" {
				kind = "api_error"
			}
			if failure != nil && failure.StatusCode == 529 && status == http.StatusServiceUnavailable && kind == "upstream_error" {
				kind = "overloaded_error"
			}
			DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, status, kind, message, stream)
		case protocol.ProtocolOpenAIResponses:
			if stream {
				if HeartbeatAdjustedWrittenSize(c) > 0 {
					return
				}
				MarkOpsStreamError(c, kind, message, status)
				WriteResponsesFailedSSE(c, kind, "", message, ErrorRequestID(c), ErrorRequestModel(c))
				return
			}
			DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, kind, kind, message, false, false)
		default:
			DefaultOpenAIErrorOutput().StreamError(c, status, kind, message, stream)
		}
	})
}

// EnsureAnthropicErrorResponse supplies a default Messages upstream error when
// the response still lacks a final failure. Nil contexts, missing writers,
// semantically committed responses, delivered terminal SSE frames, and non-SSE
// written responses return false.
//
// An open event stream that has only delivered heartbeats or partial content
// promotes streamStarted so the fallback emits an Anthropic SSE error event
// rather than appending raw JSON.
func EnsureAnthropicErrorResponse(c *gin.Context, streamStarted bool) bool {
	if c == nil || c.Writer == nil || IsResponseCommitted(c) || TerminalSSEDelivered(c) {
		return false
	}
	if c.Writer.Written() {
		// Non-SSE headers or bodies belong to an already written response; only an
		// open event stream can accept an appended fallback SSE error frame.
		if !CommittedSSE(c) {
			return false
		}
		streamStarted = true
	}
	DefaultOpenAIErrorOutput().WriteAnthropicStreamingError(c, http.StatusBadGateway, "api_error", "Upstream request failed", streamStarted)
	return true
}
