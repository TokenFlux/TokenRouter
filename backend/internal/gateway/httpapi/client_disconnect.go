package httpapi

import (
	"github.com/gin-gonic/gin"
)

// client_disconnect.go marks terminal disconnects before provider feedback.

// FailoverClientGone reports whether request cancellation has ended the retry window.
// Any request-context error, including a deadline, returns true. Missing request
// data or an active context returns false; callers stop their retry loop on true.
//
// Heartbeat stopping precedes status selection so the caller waits for current
// heartbeat writes before taking over output. A started heartbeat or already
// written response retains its status; other canceled requests select 499 for
// access observation. The helper's status decision leaves resource cleanup and
// any already captured completion work under their existing owners.
func FailoverClientGone(c *gin.Context) bool {
	if c == nil || c.Request == nil || c.Request.Context().Err() == nil {
		return false
	}
	// A heartbeat may be writing as cancellation is observed. Wait for that
	// controller operation before choosing status, retaining framing it already selected for this response.
	if StopOpenAICompactSSEKeepaliveCommitted(c) {
		return true
	}
	if !c.Writer.Written() {
		c.Status(StatusClientClosedRequest)
	}
	return true
}

// MarkClientDisconnect reports whether client disconnection ended the attempt,
// either because the request context failed or the forwarder flagged a
// downstream disconnect. It runs FailoverClientGone first so active SSE
// keepalive stops cleanly and unwritten responses receive 499 even when the
// forwarder reported ClientDisconnect before request-context cancellation
// propagated.
func MarkClientDisconnect(c *gin.Context, resultDisconnected bool) bool {
	if FailoverClientGone(c) {
		return true
	}
	if !resultDisconnected {
		return false
	}
	// A downstream write error can set ClientDisconnect before the HTTP server
	// cancels Request.Context. Stop any keepalive controller and mark unwritten
	// responses 499 before returning so access logs record client departure.
	if c != nil && !StopOpenAICompactSSEKeepaliveCommitted(c) && !c.Writer.Written() {
		c.Status(StatusClientClosedRequest)
	}
	return true
}
