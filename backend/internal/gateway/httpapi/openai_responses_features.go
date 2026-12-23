package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// openai_responses_features.go binds native Responses requirements at HTTP
// admission. Generation and input counting use the same validation boundary.
// The effective group controls persistent reasoning before effort rewriting,
// provider selection and any opportunity for a fallback to lose input.

// BindResponsesFeatures validates a parsed request and records immutable
// selection facts and pre-policy client effort on the request context. A
// non-nil response rejects locally. Only group policy denials are marked.
func BindResponsesFeatures(c *gin.Context, key *apikey.APIKey, body []byte, codex bool) *errorpolicy.Response {
	features, err := openai.InspectResponses(body, codex)
	if err != nil {
		return &errorpolicy.Response{
			Status:  http.StatusBadRequest,
			Type:    "invalid_request_error",
			Message: err.Error(),
		}
	}
	ctx := c.Request.Context()
	if features.Persistent && key != nil && !key.Group.AllowsOpenAIPersistent() {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return &errorpolicy.Response{
			Status:  http.StatusForbidden,
			Type:    "permission_error",
			Message: "Persistent reasoning is disabled for this group",
		}
	}
	if requested := requeststate.RequestedResponsesEffortFromSelection(body, features.Reasoning); requested != nil {
		ctx = requeststate.WithRequestedReasoningEffort(ctx, *requested)
	}
	features.Lite = (gatewayimage.ImageIntentPolicy{}).IsOpenAIResponsesLiteHeader(c.GetHeader(gatewayimage.ResponsesLiteHeader))
	c.Request = c.Request.WithContext(requeststate.WithResponsesFeatures(ctx, features))
	return nil
}
