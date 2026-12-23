package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	openaierrors "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// replay.go guards text replay against committed output and client cancellation.

// writeStreamReadFailure writes a recognized stream-read failure
// when semantic output is uncommitted. Unrecognized errors, unavailable or
// committed responses, and already delivered terminal SSE frames return false.
// Already-written HTTP headers select streaming output; the returned true
// reports fallback emission.
func writeStreamReadFailure(c *gin.Context, err error, streamStarted bool) bool {
	code, message, ok := openaierrors.OpenAIUpstreamStreamReadErrorDetails(err)
	if !ok || c == nil || c.Writer == nil || gatewayhttp.IsResponseCommitted(c) || gatewayhttp.TerminalSSEDelivered(c) {
		return false
	}
	if c.Writer.Written() {
		streamStarted = true
	}
	gatewayhttp.DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(
		c, http.StatusBadGateway, "upstream_error", code, message, streamStarted, true,
	)
	return true
}

// mayFailoverAfterWrite evaluates retry permission against meaningful-output
// size and explicit recovery evidence. Callers supply the adjusted size
// captured before forwarding, using the same Compact keepalive accounting at
// both points. Missing context or writer denies retry.
//
// An unchanged adjusted byte count permits replay even if headers were
// committed. Changed bytes require SafeToFailoverAfterWrite from the classified
// failure; the helper does not infer that permission from arbitrary content.
// Request cancellation is checked separately by the attempt's replay guard
// before entering another provider.
func mayFailoverAfterWrite(c *gin.Context, writerSizeBeforeForward int, failoverErr *failover.UpstreamFailoverError) bool {
	if c == nil || c.Writer == nil {
		return false
	}
	if gatewayhttp.HeartbeatAdjustedWrittenSize(c) == writerSizeBeforeForward {
		return true
	}
	return failoverErr != nil && failoverErr.SafeToFailoverAfterWrite
}

// requestAllowsReplay reports whether the request remains
// available for another attempt. Missing HTTP input returns false.
// FailoverClientGone supplies the active cancellation and disconnection
// decision; output-size eligibility is evaluated separately during retry
// readiness.
func requestAllowsReplay(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	return !gatewayhttp.FailoverClientGone(c)
}
