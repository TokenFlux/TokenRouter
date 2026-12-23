package attemptsupport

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
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// operation.go shares admission and feedback for single-operation handlers.

// Operation holds request-scoped admission dependencies. Each endpoint
// controls when to read its payload, acquire a slot and recheck funding.
type Operation struct {
	gatewayhttp.RequestLifetime
	Common       Bindings
	Dependencies gatewayhttp.OpenAIDependencies
	MaxSwitches  int
	Quota        completion.AuthInvalidator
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

// WriteError preserves the decision endpoint envelope during admission.
func WriteError(c *gin.Context, status int, code, message string) {
	if gatewayhttp.IsSystemOneEndpoint(c.Request.URL.Path) {
		gatewayhttp.WriteSystemOneError(c, status, code, "", "", message)
		return
	}
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, code, message)
}

// ObserveRequest attaches the admitted model and optional endpoint metadata.
func ObserveRequest(c *gin.Context, model string, stream, endpoint bool) {
	gatewayhttp.SetOpsRequestContext(c, model, stream)
	if endpoint {
		gatewayhttp.SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(stream, false)))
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
	if h.Common.Support != nil && h.Common.Support.Rules != nil {
		gatewayhttp.BindErrorPassthroughService(c, h.Common.Support.Rules)
	}
}

// FundingFailure rechecks the current funding source after waiting without consuming RPM twice.
func (h *Operation) FundingFailure(c *gin.Context, afterWait bool) *FundingRejection {
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	err := h.CheckFunding(c.Request.Context(), key, subscription, "", afterWait)
	if err == nil {
		return nil
	}
	status, code, message, retry := gatewayhttp.BillingErrorDetails(err)
	return &FundingRejection{Status: status, Code: code, Message: message, RetryAfter: retry, Err: err}
}

// ReadBody enforces the configured size limit and requires a nonempty payload.
func ReadBody(c *gin.Context) ([]byte, bool) {
	body, err := gatewayhttp.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		if exceeded, ok := errors.AsType[*http.MaxBytesError](err); ok {
			WriteError(c, 413, "invalid_request_error", gatewayhttp.BodyTooLargeMessage(exceeded.Limit))
		} else {
			WriteError(c, 400, "invalid_request_error", gatewayhttp.RequestBodyReadErrorMessage(err))
		}
		return nil, false
	}
	if len(body) == 0 {
		WriteError(c, 400, "invalid_request_error", "Request body is empty")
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
	wrote := gatewayhttp.DefaultOpenAIErrorOutput().EnsureFallback(c, started)
	gatewayhttp.RequestLogger(c, "handler.openai_gateway.responses").Error("openai.responses_panic_recovered", zap.Bool("fallback_error_response_written", wrote), zap.Any("panic", recovered), zap.ByteString("stack", debug.Stack()))
}

// Moderate isolates the authenticated key before passing request data to moderation.
func (h *Operation) Moderate(c *gin.Context, log *zap.Logger, key *apikey.APIKey, subject authctx.AuthSubject, protocol, model string, body []byte) *moderation.Decision {
	return gatewayhttp.RunContentModeration(gatewayhttp.GatewayModerationEndpoints{}, c, log, h.Common.Support.Moderation, apikey.CopyAPIKey(key), subject, protocol, model, body)
}

// ReportScheduleResult reports a selected provider outcome using the
// typed selection-aware reporter when available so only advanced-scheduler
// selections update EWMA statistics (a nil selection records basic cooldown
// recovery without EWMA updates). Non-provider faults skip negative feedback.
// Callers without ReportSelection fall back to the legacy
// ReportOpenAIProviderScheduleResult callback.
func ReportScheduleResult(
	ctx context.Context,
	ports SelectionPorts,
	selected *gatewayprovider.SelectionResult,
	provider *gatewayprovider.ExecutionProvider,
	model string,
	success bool,
	ttftMs *int,
	observedErr ...error,
) {
	if provider == nil || provider.Record.ID == 0 {
		return
	}
	var err error
	if len(observedErr) > 0 {
		err = observedErr[0]
	}
	if !success {
		// Read the latest dispatch for this provider, never the HTTP status
		// possibly overridden by a client-facing administrator rule.
		status := 0
		if observed := telemetry.UpstreamHTTPStatus(ctx, provider.Record.ID); observed != nil && *observed >= 400 {
			status = *observed
		}
		if gatewayhttp.IsAnthropicBetaBlockedError(err) || !failover.IsProviderFault(err, status) {
			return
		}
	}
	if ports.ReportSelection != nil {
		if !success && err != nil && ports.ObserveOpenAIProviderHealthFailure != nil {
			ports.ObserveOpenAIProviderHealthFailure(ctx, provider, err)
		}
		ports.ReportSelection(selected, provider.Record.ID, model, success, ttftMs)
		return
	}
	if ports.ReportOpenAIProviderScheduleResult != nil {
		if err != nil {
			ports.ReportOpenAIProviderScheduleResult(provider, model, success, ttftMs, err)
			return
		}
		ports.ReportOpenAIProviderScheduleResult(provider, model, success, ttftMs)
	}
}
