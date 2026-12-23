package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// count_failure_scenario_test.go verifies exhausted count delivery with the production rule matcher.

type countTokensFailureExecutor struct {
	err error
}

type countTokensFailureTarget struct{ err error }

type countTokensNoopFunding struct{}

type countTokensNoopPrompt struct{}

func (e countTokensFailureExecutor) SelectCountTarget(context.Context, *int64, string, string, map[int64]struct{}) (CountTarget, error) {
	return countTokensFailureTarget(e), nil
}

func (countTokensFailureExecutor) PlanCountRoute(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	return routing.Plan(routing.PlanInput{GroupID: key.GroupID, Group: key.Group, RequestedModel: model})
}

func (countTokensFailureExecutor) TempUnscheduleRetryableError(context.Context, int64, *failover.UpstreamFailoverError) {
}

func (countTokensFailureTarget) Snapshot() provider.ProviderSnapshot {
	return provider.ProviderSnapshot{ID: 1, Platform: capability.PlatformAnthropic}
}

func (countTokensFailureTarget) RetryLimit() int { return 0 }

func (t countTokensFailureTarget) ForwardCountTokens(context.Context, *gin.Context, *requeststate.ParsedRequest) error {
	return t.err
}

func (countTokensNoopFunding) CheckKey(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error {
	return nil
}

func (countTokensNoopPrompt) ApplyUserPromptReplacementToBody(_ context.Context, body []byte, _ string) []byte {
	return body
}

// TestCountTokensExhaustionUsesWriteTextFailure verifies that count_tokens
// routes exhausted upstream failures through WriteTextFailure, preserving
// Retry-After headers and matching status-only rules on empty response bodies.
func TestCountTokensExhaustionUsesWriteTextFailure(t *testing.T) {
	custom := "count throttled"
	respCode := http.StatusTooManyRequests
	rule := &errorpolicy.ErrorPassthroughRule{
		ID:              1,
		Name:            "empty-429",
		Enabled:         true,
		Priority:        1,
		ErrorCodes:      []int{http.StatusTooManyRequests},
		MatchMode:       errorpolicy.MatchModeAny,
		PassthroughCode: false,
		ResponseCode:    &respCode,
		PassthroughBody: false,
		CustomMessage:   &custom,
	}
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{rule})

	ports := CountHTTPPorts{
		Executor: countTokensFailureExecutor{err: &failover.UpstreamFailoverError{
			StatusCode:      http.StatusTooManyRequests,
			ResponseHeaders: http.Header{"Retry-After": {"12"}},
		}},
		Funding: countTokensNoopFunding{},
		Rules:   rules,
	}
	handler := NewCountTokensHandler(1<<20, 0, ports, countTokensNoopPrompt{})
	groupID := int64(7)
	key := &apikey.APIKey{ID: 3, GroupID: &groupID, Group: &routing.Group{ID: groupID, Status: routing.StatusActive}}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`))
	c.Set("gateway_effective_key", key)
	authctx.SetPrincipal(c, identity.Principal{UserID: 9}, 1, "")

	handler.CountTokens(c)
	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	require.Equal(t, "12", rec.Header().Get("Retry-After"))
	require.Contains(t, rec.Body.String(), `"type":"error"`)
	require.Contains(t, rec.Body.String(), custom)
}
