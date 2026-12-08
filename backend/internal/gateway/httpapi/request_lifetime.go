package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
)

// request_lifetime.go admits HTTP handlers through the application activity
// barrier and presents shutdown rejections in the inbound protocol.
// Requests can enqueue completion work until their handlers finish. The
// application supplies one activity barrier so shutdown can wait for that work
// before closing completion and storage dependencies; a rejected entry is
// reported in the inbound protocol.

// RequestLifetime holds the application callback used to count active requests.
type RequestLifetime struct {
	// enter is bound during assembly and read by handlers after serving begins.
	// Its owner decides shutdown admission and supplies the accepted activity release.
	enter func() (func(), error)
}

// BindRequestActivity installs the application-owned request entry callback.
// Assembly calls it before serving requests, because handlers read the binding
// directly and do not coordinate concurrent replacement.
func (r *RequestLifetime) BindRequestActivity(enter func() (func(), error)) { r.enter = enter }

// BeginRequest enters the shared activity barrier, attaches a request-scoped
// CostHoldHandle to the Gin request context, and returns a cleanup callback.
// Callers invoke the returned callback via defer so un-handed-off cost holds
// release before leaving the application activity barrier. An absent binding
// still attaches the cost-hold handle; an entry error writes a protocol-specific
// 503 and returns false before the handler reads its body.
func (r *RequestLifetime) BeginRequest(c *gin.Context, format string) (func(), bool) {
	var releaseActivity func()
	if r.enter != nil {
		var err error
		releaseActivity, err = r.enter()
		if err != nil {
			const message = "Service is shutting down"
			switch format {
			case "systemone":
				WriteSystemOneError(c, http.StatusServiceUnavailable, "api_error", "", "", message)
			case "google":
				WriteGoogleError(c, http.StatusServiceUnavailable, message)
			case "anthropic":
				WriteAnthropicError(c, http.StatusServiceUnavailable, "api_error", "", message)
			default:
				c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "api_error", "message": message}})
			}
			return nil, false
		}
	}
	var handle *requeststate.CostHoldHandle
	if c != nil && c.Request != nil {
		var ctxWithHandle context.Context
		ctxWithHandle, handle = requeststate.WithCostHoldHandle(c.Request.Context())
		c.Request = c.Request.WithContext(ctxWithHandle)
	}
	return func() {
		if handle != nil {
			var releaseCtx context.Context
			if c != nil && c.Request != nil {
				releaseCtx = c.Request.Context()
			}
			handle.Release(releaseCtx)
		}
		if releaseActivity != nil {
			releaseActivity()
		}
	}, true
}
