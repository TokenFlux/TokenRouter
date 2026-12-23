package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/systemone"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/systemone"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// handler.go admits SystemOne decisions and preserves multipart replay.

// Handler owns the HTTP entry and its selected provider exchanges.
type Handler struct {
	gatewayhttp.Operation

	ForwardSystemOne func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, []byte) (upstream.AttemptResult, error)
}

type requestInput struct {
	Model   string
	Body    []byte
	Mapping routing.GroupMappingResult
}

func (h *Handler) SystemOne(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "systemone")
	if !accepted {
		return
	}
	defer done()
	started := time.Now()
	stream := false
	access, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok {
		writeDecisionError(c, 401, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		writeDecisionError(c, 500, "api_error", "User context not found")
		return
	}
	log := gatewayhttp.RequestLogger(c, "handler.systemone", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID))
	if !h.Dependencies.Ensure(c, log) {
		return
	}
	h.BindErrors(c)
	body, ok := gatewayhttp.ReadOperationBody(c, writeDecisionError)
	if !ok {
		return
	}
	request, err := wire.ParsePayload(body, c.GetHeader("Content-Type"))
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, wire.ErrPayloadTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		writeDecisionError(c, status, "invalid_request_error", err.Error())
		return
	}
	gatewayhttp.ObserveOperationRequest(c, request.Model, false, true)
	_, mapping := h.Plan(c, access, request.Model, true)
	if h.moderate(c, log, request.Model, request.ModerationBody()) {
		return
	}
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(started).Milliseconds())
	release, ok := h.AcquireUser(c, subject.UserID, subject.Concurrency, false, &stream, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	if failure := h.FundingFailure(c, false); failure != nil {
		if failure.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		writeDecisionError(c, failure.Status, failure.Code, failure.Message)
		return
	}
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	run := &systemOneRun{h: h, c: c, key: access, subscription: subscription, log: log, stream: &stream, input: requestInput{Model: request.Model, Body: body, Mapping: mapping}}
	run.renderFailure(systemone.Run(c.Request.Context(), h.MaxSwitches, run))
}

func writeDecisionError(c *gin.Context, status int, kind, message string) {
	gatewayhttp.WriteSystemOneError(c, status, kind, "", "", message)
}
