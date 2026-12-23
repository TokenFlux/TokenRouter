package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// handler_test.go checks realtime adapter edge cases.

// TestIsExpectedGrokRealtimeClose supplies ordinary departure codes and a
// policy violation from Realtime relay. The departure codes qualify for
// completion, while the policy violation does not.
func TestIsExpectedGrokRealtimeClose(t *testing.T) {
	for _, status := range []coderws.StatusCode{
		coderws.StatusNormalClosure,
		coderws.StatusGoingAway,
		coderws.StatusNoStatusRcvd,
		coderws.StatusAbnormalClosure,
	} {
		if !isExpectedGrokRealtimeClose(coderws.CloseError{Code: status}) {
			t.Fatalf("status %v should be treated as an expected session close", status)
		}
	}
	if isExpectedGrokRealtimeClose(coderws.CloseError{Code: coderws.StatusPolicyViolation}) {
		t.Fatal("policy violations must not be treated as billable normal closes")
	}
}

// TestGrokRealtimeAdmissionOrderAndSlot observes the real route binding,
// provider budget and user lease through unsuccessful upstream handshakes.
func TestGrokRealtimeAdmissionOrderAndSlot(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	(&Handler{}).GrokRealtime(c)
	require.Equal(t, 426, rec.Code)
	rec = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime?model=grok-voice-latest", nil)
	c.Request.Header.Set("Upgrade", "websocket")
	c.Request.Header.Set("Connection", "Upgrade")
	groupID := int64(7)
	c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{ID: 1, GroupID: &groupID, Group: &routing.Group{ID: groupID}})
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 9, Concurrency: 2})
	var order []string
	selects, releases := 0, 0
	var dialed string
	handler := &Handler{}
	handler.Dependencies = gatewayhttp.OpenAIDependencies{Handler: true, Keys: true, Funding: true, Concurrency: true, Gateway: true}
	handler.MaxSwitches = 1
	handler.PlanRoute = func(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
		require.Equal(t, model, gatewayhttp.GetOpsModel(c))
		order = append(order, "observe", "plan:"+model)
		return routing.Plan(routing.PlanInput{RequestedModel: model, Group: key.Group, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "grok-voice-mapped"}})
	}
	handler.AcquireUser = func(_ *gin.Context, id int64, n int, _ bool, _ *bool, _ *zap.Logger) (func(), bool) {
		require.EqualValues(t, 9, id)
		require.Equal(t, 2, n)
		order = append(order, "acquireUser")
		return func() { order = append(order, "releaseUser") }, true
	}
	handler.CheckFunding = func(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error {
		order = append(order, "billing")
		return nil
	}
	handler.Common.Support = &attemptsupport.Support{}
	handler.Common.Selection.SelectProviderWithSchedulerForCapability = func(_ context.Context, _ *int64, _, _, model string, _ map[int64]struct{}, _ egress.OpenAIUpstreamTransport, _ provider.OpenAIEndpointCapability, _, _ bool, _ ...string) (*gatewayprovider.SelectionResult, scheduler.PlatformDecision, error) {
		selects++
		require.Equal(t, "grok-voice-mapped", model)
		return &gatewayprovider.SelectionResult{Acquired: true, Provider: gatewayprovider.NewExecutionProvider(&provider.Record{ID: int64(selects), Platform: "grok"}), ReleaseFunc: func() { releases++ }}, scheduler.PlatformDecision{}, nil
	}
	handler.Credential = func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider) (string, string, error) {
		return "token", "", nil
	}
	handler.OpenRealtime = func(_ context.Context, _ *gatewayprovider.ExecutionProvider, _, model string) (upstream.FrameConn, error) {
		dialed = model
		return nil, errors.New("unavailable")
	}
	handler.RealtimeError = func(context.Context, *gatewayprovider.ExecutionProvider, int, []byte) {}
	handler.GrokRealtime(c)
	require.Equal(t, 502, rec.Code, rec.Body.String())
	require.Equal(t, "grok-voice-mapped", dialed)
	require.Equal(t, 2, selects)
	require.Equal(t, 2, releases)
	require.Equal(t, []string{"observe", "plan:grok-voice-latest", "acquireUser", "billing", "releaseUser"}, order)
}
