package httpapi

import (
	"context"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/idempotency"
	middleware2 "github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	logger "github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	response "github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// admin.go executes administrator write commands through idempotency
// coordination and renders replay or fail-close error responses.
// Administrator write commands identify retries by scope, actor, method, route,
// key, and payload through the shared coordinator. JSON helpers return replay
// and retry-delay headers and always reject requests (fail-close) when
// idempotency persistence is unavailable.

// ExecuteAdminIdempotent invokes the coordinator using the administrator's actor
// scope and current HTTP request metadata. Keys are requested as required, subject
// to the coordinator's observe-only configuration; a missing coordinator invokes
// the callback directly for standalone HTTP fixtures.
// Callers provide a nonnil callback for both execution paths.
func (e *Executor) ExecuteAdminIdempotent(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	execute func(context.Context) (any, error),
) (*idempotency.IdempotencyExecuteResult, error) {
	coordinator := e.coordinator
	if coordinator == nil {
		// Standalone fixtures may lack app binding. Execute their callback directly
		// so handler tests can exercise business responses without constructing persistence dependencies.
		data, err := execute(c.Request.Context())
		if err != nil {
			return nil, err
		}
		return &idempotency.IdempotencyExecuteResult{Data: data}, nil
	}

	return coordinator.Execute(c.Request.Context(), idempotency.IdempotencyExecuteOptions{
		Scope:          scope,
		ActorScope:     AdminActorScope(c),
		Method:         requestMethod(c),
		Route:          requestRoute(c),
		IdempotencyKey: c.GetHeader(response.HeaderIdempotencyKey),
		Payload:        payload,
		RequireKey:     true,
		TTL:            ttl,
	}, execute)
}

// AdminActorScope returns the authenticated administrator's idempotency actor label.
// A context without an authentication subject uses admin:0; production routes
// install administrator authentication before invoking helpers that consume this label.
func AdminActorScope(c *gin.Context) string {
	actorScope := "admin:0"
	if subject, ok := middleware2.GetAuthSubjectFromContext(c); ok {
		actorScope = "admin:" + strconv.FormatInt(subject.UserID, 10)
	}
	return actorScope
}

// ExecuteAdminIdempotentJSON runs an administrator callback and writes its JSON
// response, marking stored-response replays, forwarding retry-delay metadata,
// and rejecting storage outages (fail-close).
func (e *Executor) ExecuteAdminIdempotentJSON(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	execute func(context.Context) (any, error),
) {
	result, err := e.ExecuteAdminIdempotent(c, scope, payload, ttl, execute)
	if err != nil {
		if response.ErrorCode(err) == response.ErrorCode(idempotency.ErrIdempotencyStoreUnavail) {
			method := requestMethod(c)
			route := requestRoute(c)
			e.coordinator.RecordIdempotencyStoreUnavailable(route, scope, "handler_fail_close")
			logger.LegacyPrintf("handler.idempotency", "[Idempotency] store unavailable: method=%s route=%s scope=%s strategy=fail_close", method, route, scope)
		}
		if retryAfter := idempotency.RetryAfterSecondsFromError(err); retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		response.ErrorFrom(c, err)
		return
	}
	if result != nil && result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, result.Data)
}
