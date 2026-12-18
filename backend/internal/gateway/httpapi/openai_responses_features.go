package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// openai_responses_features.go binds native Responses requirements at HTTP
// admission. Generation and input counting use the same validation boundary.
// The effective group controls persistent reasoning before effort rewriting,
// provider selection and any opportunity for a fallback to lose input.

// responsesAdmissionOutcome reports an optional HTTP rejection from
// bindResponsesFeatures while distinguishing payload validation errors from
// administrator group-policy denials.
type responsesAdmissionOutcome struct {
	status       int    // nonzero HTTP rejection status
	kind         string // OpenAI error type label
	message      string // client-safe rejection description
	policyDenied bool   // true only when group policy rejected a valid request
}

// bindResponsesFeatures validates a parsed request and records immutable
// selection facts and pre-policy client effort on the request context. A
// nonzero outcome status instructs the caller to reject locally, marking
// PolicyDenied only when policyDenied is true.
func bindResponsesFeatures(c *gin.Context, key *apikey.APIKey, body []byte, codex bool) responsesAdmissionOutcome {
	features, err := openai.InspectResponses(body, codex)
	if err != nil {
		return responsesAdmissionOutcome{
			status:  http.StatusBadRequest,
			kind:    "invalid_request_error",
			message: err.Error(),
		}
	}
	ctx := c.Request.Context()
	if features.Persistent && key != nil && !key.Group.AllowsOpenAIPersistent() {
		return responsesAdmissionOutcome{
			status:       http.StatusForbidden,
			kind:         "permission_error",
			message:      "Persistent reasoning is disabled for this group",
			policyDenied: true,
		}
	}
	if requested := requeststate.RequestedResponsesEffortFromSelection(body, features.Reasoning); requested != nil {
		ctx = requeststate.WithRequestedReasoningEffort(ctx, *requested)
	}
	features.Lite = (gatewayimage.ImageIntentPolicy{}).IsOpenAIResponsesLiteHeader(c.GetHeader(gatewayimage.ResponsesLiteHeader))
	c.Request = c.Request.WithContext(requeststate.WithResponsesFeatures(ctx, features))
	return responsesAdmissionOutcome{}
}
