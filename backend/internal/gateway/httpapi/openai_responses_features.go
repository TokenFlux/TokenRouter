package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// openai_responses_features.go binds native Responses requirements at HTTP
// admission. Generation and input counting use the same validation boundary.
// The effective group controls persistent reasoning before effort rewriting,
// provider selection and any opportunity for a fallback to lose input.

// bindResponsesFeatures validates a parsed request and records immutable
// selection facts. A nonzero status instructs the caller to reject locally
// using the endpoint's existing error and observation machinery.
func bindResponsesFeatures(c *gin.Context, key *apikey.APIKey, body []byte, codex bool) (int, string, string) {
	features, err := openai.InspectResponses(body, codex)
	if err != nil {
		return http.StatusBadRequest, "invalid_request_error", err.Error()
	}
	ctx := c.Request.Context()
	if features.Persistent {
		if key != nil && key.Group != nil && key.Group.OpenAIPersistentDisabled {
			return http.StatusForbidden, "permission_error", "Persistent reasoning is disabled for this group"
		}
		ctx = requeststate.WithRequestedReasoningEffort(ctx, openai.PersistentEffort)
	}
	features.Lite = (media.ImageIntentPolicy{}).IsOpenAIResponsesLiteHeader(c.GetHeader(media.ResponsesLiteHeader))
	c.Request = c.Request.WithContext(requeststate.WithResponsesFeatures(ctx, features))
	return 0, "", ""
}
