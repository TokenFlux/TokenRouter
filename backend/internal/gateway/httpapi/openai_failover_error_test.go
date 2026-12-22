package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
)

// openai_failover_error_test.go verifies terminal OpenAI failover rule
// matching and matched-rule observation hook delivery for skip_sla and
// skip_monitoring flags. It invokes WriteOpenAIFailoverExhausted directly with
// synthetic failure projections and an in-memory rule matcher to isolate final
// status selection and Gin context markers.

// TestWriteOpenAIFailoverExhausted_ApplyRuleObservationSkipSLA matches an
// OpenAI failover error against a skip_sla rule and wires
// ApplyOpsErrorRuleObservation. The writer must return the rule status and mark
// OpsSkipSLAPassthroughKey without setting OpsSkipPassthroughKey.
func TestWriteOpenAIFailoverExhausted_ApplyRuleObservationSkipSLA(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	rule := gatewaytestkit.NonFailoverRule(http.StatusBadRequest, "context length exceeded", http.StatusBadRequest, "context length exceeded")
	rule.SkipSLA = true
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{rule})

	failure := &OpenAIFailoverError{
		Status:          http.StatusBadRequest,
		Body:            []byte(`{"error":{"message":"context length exceeded"}}`),
		UpstreamMessage: "context length exceeded",
	}

	var gotStatus int
	var gotType, gotMsg string
	WriteOpenAIFailoverExhausted(
		c,
		failure,
		false,
		rules,
		FailoverErrorHooks{
			Upstream:             func(*gin.Context, int, string) {},
			ApplyRuleObservation: ApplyOpsErrorRuleObservation,
		},
		func(_ *gin.Context, status int, kind, message string, _ bool) {
			gotStatus = status
			gotType = kind
			gotMsg = message
		},
	)

	require.Equal(t, http.StatusBadRequest, gotStatus)
	require.Equal(t, "invalid_request_error", gotType)
	require.Equal(t, "context length exceeded", gotMsg)
	require.True(t, c.GetBool(OpsSkipSLAPassthroughKey))
	require.False(t, c.GetBool(OpsSkipPassthroughKey))
}
