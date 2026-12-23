package httpapi

import (
	"context"
	"errors"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// operation_admission.go shares authenticated request admission and funding
// rechecks. Each endpoint controls payload parsing and slot lifetimes.

// Operation holds request-scoped admission dependencies. Each endpoint
// controls when to read its payload, acquire a slot and recheck funding.
type Operation struct {
	RequestLifetime
	Resources    *AttemptResources
	Recorder     *completion.Recorder
	Selection    OperationSelection
	Dependencies OpenAIDependencies
	MaxSwitches  int

	PlanRoute    func(context.Context, *apikey.APIKey, string) routing.RoutePlan
	CheckFunding func(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error
	AcquireUser  func(*gin.Context, int64, int, bool, *bool, *zap.Logger) (func(), bool)
}

// FundingRejection retains the cause and the Retry-After value separately.
type FundingRejection struct {
	Status        int
	Code, Message string
	RetryAfter    int
	Err           error
}

// ObserveOperationRequest attaches the admitted model and optional endpoint metadata.
func ObserveOperationRequest(c *gin.Context, model string, stream, endpoint bool) {
	SetOpsRequestContext(c, model, stream)
	if endpoint {
		SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(stream, false)))
	}
}

// Plan resolves the authenticated mapping and optionally binds it to the request.
func (h *Operation) Plan(c *gin.Context, key *apikey.APIKey, model string, bind bool) (context.Context, routing.GroupMappingResult) {
	plan := h.PlanRoute(c.Request.Context(), key, model)
	ctx := requeststate.WithRoutePlan(c.Request.Context(), plan)
	if bind {
		c.Request = c.Request.WithContext(ctx)
	}
	return ctx, plan.Mapping()
}

// BindErrors exposes configured rules to the current HTTP attempt.
func (h *Operation) BindErrors(c *gin.Context) {
	if h.Resources != nil && h.Resources.Rules != nil {
		BindErrorPassthroughService(c, h.Resources.Rules)
	}
}

// FundingFailure rechecks the current funding source after waiting without consuming RPM twice.
func (h *Operation) FundingFailure(c *gin.Context, afterWait bool) *FundingRejection {
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	subscription, _ := SubscriptionFromContext(c)
	err := h.CheckFunding(c.Request.Context(), key, subscription, "", afterWait)
	if err == nil {
		return nil
	}
	status, code, message, retry := BillingErrorDetails(err)
	return &FundingRejection{Status: status, Code: code, Message: message, RetryAfter: retry, Err: err}
}

// ReadOperationBody enforces the configured size limit and requires a nonempty payload.
func ReadOperationBody(c *gin.Context, reject func(*gin.Context, int, string, string)) ([]byte, bool) {
	body, err := ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if exceeded, ok := errors.AsType[*http.MaxBytesError](err); ok {
			reject(c, 413, "invalid_request_error", BodyTooLargeMessage(exceeded.Limit))
		} else {
			reject(c, 400, "invalid_request_error", RequestBodyReadErrorMessage(err))
		}
		return nil, false
	}
	if len(body) == 0 {
		reject(c, 400, "invalid_request_error", "Request body is empty")
		return nil, false
	}
	return body, true
}

// RecoverOutput must be deferred so a panic cannot append a second response.
func RecoverOutput(c *gin.Context, stream *bool) {
	recovered := recover()
	if recovered == nil {
		return
	}
	started := false
	if stream != nil {
		started = *stream
	}
	wrote := DefaultOpenAIErrorOutput().EnsureFallback(c, started)
	RequestLogger(c, "handler.openai_gateway.responses").Error("openai.responses_panic_recovered", zap.Bool("fallback_error_response_written", wrote), zap.Any("panic", recovered), zap.ByteString("stack", debug.Stack()))
}

// Moderate isolates the authenticated key before passing request data to moderation.
func (h *Operation) Moderate(c *gin.Context, log *zap.Logger, key *apikey.APIKey, subject authctx.AuthSubject, protocol, model string, body []byte) *moderation.Decision {
	return RunContentModeration(GatewayModerationEndpoints{}, c, log, h.Resources.Moderation, apikey.CopyAPIKey(key), subject, protocol, model, body)
}
