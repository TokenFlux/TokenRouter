package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/catalogue"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// provider_rejection.go keeps local selection denials distinct from upstream
// failover exhaustion when presenting a terminal HTTP failure.

// HandleOpenAISelectionBusinessError writes recognized group-selection errors
// using OpenAI framing. Native Chat tool incompatibility is a client request
// error. Callers continue availability or exhausted-retry classification only
// when this returns false.
func HandleOpenAISelectionBusinessError(c *gin.Context, err error, streamStarted bool) bool {
	if apperror.Reason(err) == modelinput.NativeChatFunctionToolsUnsupported {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalModelConfiguration)
		DefaultOpenAIErrorOutput().StreamError(c, http.StatusBadRequest, "invalid_request_error", apperror.Message(err), streamStarted)
		return true
	}
	return WriteGroupSelectionBusinessError(c, err, streamStarted, keyhttp.GetAPIKeyFromContext, catalogue.ModelDisplayCatalogue{}, func(status int, errType string, message string, streamStarted bool) {
		DefaultOpenAIErrorOutput().StreamError(c, status, errType, message, streamStarted)
	})
}

// HandleFailoverExhausted writes terminal OpenAI recovery output under
// configured error rules. Rules are optional. The shared writer updates
// upstream observations and matched-rule monitoring or SLA state through
// synchronous hooks, using the supplied stream marker and projected failure.
func (h *AttemptResources) HandleFailoverExhausted(c *gin.Context, failoverErr *failover.UpstreamFailoverError, streamStarted bool) {
	var rules ErrorRuleMatcher
	if h != nil && h.Rules != nil {
		rules = h.Rules
	}
	DefaultOpenAIErrorOutput().WriteFailoverExhausted(
		c,
		ProjectOpenAIFailoverError(failoverErr),
		streamStarted,
		rules,
		FailoverErrorHooks{
			Upstream: func(c *gin.Context, status int, message string) {
				SetOpsUpstreamError(c, status, message, "")
			},
			ApplyRuleObservation: ApplyOpsErrorRuleObservation,
		},
	)
}

// DiagnoseRequestSelection diagnoses request selection and publishes
// local model attribution. It uses the inbound context when available,
// otherwise background context. Model-not-found results mark the HTTP request
// as locally limited; the returned classification still remains usable when c
// is nil.
func DiagnoseRequestSelection(
	c *gin.Context,
	diag routing.ModelAvailabilityDiagnoser,
	apiKey *apikey.APIKey,
	routingModel string,
	displayModel string,
	platform string,
) SelectionErrorResponse {
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	var groupID *int64
	if apiKey != nil {
		groupID = apiKey.GroupID
	}
	classification := ClassifySelectionError(ctx, diag, groupID, routingModel, displayModel, platform)
	if classification.ModelNotFound {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalModelConfiguration)
	}
	return classification
}
