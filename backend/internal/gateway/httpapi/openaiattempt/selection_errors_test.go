package openaiattempt

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// TestOpenAIAttemptBridgesSelectionFailureWithPriorFailoverUsesExhausted
// simulates a same-provider retry that records an upstream 429 failure while
// leaving excludedCount at zero before subsequent selection fails. Responses,
// Chat, and OpenAI Messages attempt bridges must render the retained 429
// failover error instead of initial selection diagnosis.
func TestOpenAIAttemptBridgesSelectionFailureWithPriorFailoverUsesExhausted(t *testing.T) {
	failoverErr := &forwardcore.UpstreamFailoverError{
		StatusCode:   http.StatusTooManyRequests,
		ResponseBody: []byte(`{"error":{"message":"rate limited"}}`),
	}
	last := &textflow.AttemptFailure{Cause: failoverErr, Policy: failoverErr.RetryFailure()}
	selectErr := &routing.GroupModelUnsupportedError{RequestedModel: "gpt-5.4", AvailableModels: []string{"gpt-5.4-mini"}}
	gid := int64(9)
	groupID := &gid

	runtime := New(Bindings{})

	t.Run("responses bridge", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		streamStarted := false
		bridge := &responsesAttemptBridge{
			bindings:      runtime.bindings,
			c:             c,
			apiKey:        &apikey.APIKey{GroupID: groupID},
			reqModel:      "gpt-5.4",
			streamStarted: &streamStarted,
			reqLog:        zap.NewNop(),
		}
		bridge.SelectionFailure(scheduler.ErrNoAvailableProviders, 0, last)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})

	t.Run("chat bridge", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		streamStarted := false
		bridge := &openAIChatAttemptBridge{
			responsesAttemptBridge: responsesAttemptBridge{
				bindings:      runtime.bindings,
				c:             c,
				apiKey:        &apikey.APIKey{GroupID: groupID},
				reqModel:      "gpt-5.4",
				streamStarted: &streamStarted,
				reqLog:        zap.NewNop(),
			},
		}
		bridge.SelectionFailure(selectErr, 0, last)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})

	t.Run("openai messages bridge", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		streamStarted := false
		bridge := &openAIMessageAttemptBridge{
			responsesAttemptBridge: responsesAttemptBridge{
				bindings:      runtime.bindings,
				c:             c,
				apiKey:        &apikey.APIKey{GroupID: groupID},
				reqModel:      "gpt-5.4",
				streamStarted: &streamStarted,
				reqLog:        zap.NewNop(),
			},
		}
		bridge.SelectionFailure(selectErr, 0, last)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.False(t, gatewayhttp.HasOpsClientBusinessLimited(c))
	})
}
