package httpapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestOpenAIWSStandaloneFailedStructured403AppliesProviderSideEffectsOnce
// supplies a nested credential rejection in response.failed. The helper
// reports applied effects, writes the provider error once, and marks that
// provider blocked.
func TestOpenAIWSStandaloneFailedStructured403AppliesProviderSideEffectsOnce(t *testing.T) {
	repo := &openAIStream403ProviderRepo{}
	svc := newWSFixture(wsFixtureInputs{health: newUpstreamHealthForTest(repo, nil, nil, providercore.HealthOptions{}, nil)})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 923, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth}}
	failed := []byte(`{"type":"response.failed","response":{"error":{"type":"permission_error","code":"invalid_api_key","status_code":403,"message":"credential rejected"}}}`)

	require.True(t, svc.handleOpenAIWSFailureProviderSideEffects(context.Background(), provider, "gpt-5", nil, failed))
	require.Equal(t, 1, repo.setErrorCalls)
	require.True(t, wsFixtureProviderBlocked(svc, provider))
}

// TestOpenAIWSPairedStructured403SideEffectsCanBeDeduplicated processes a
// workspace-suspended error followed by its matching failed event. The
// caller's applied flag skips the second helper call, leaving one recorded
// provider error.
func TestOpenAIWSPairedStructured403SideEffectsCanBeDeduplicated(t *testing.T) {
	repo := &openAIStream403ProviderRepo{}
	svc := newWSFixture(wsFixtureInputs{health: newUpstreamHealthForTest(repo, nil, nil, providercore.HealthOptions{}, nil)})
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 924, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth}}
	errorEvent := []byte(`{"type":"error","error":{"code":"workspace_suspended","status_code":403,"message":"workspace is suspended"}}`)
	failedEvent := []byte(`{"type":"response.failed","response":{"error":{"code":"workspace_suspended","status_code":403,"message":"workspace is suspended"}}}`)

	applied := svc.handleOpenAIWSFailureProviderSideEffects(context.Background(), provider, "gpt-5", nil, errorEvent)
	if !applied {
		applied = svc.handleOpenAIWSFailureProviderSideEffects(context.Background(), provider, "gpt-5", nil, failedEvent)
	}

	require.True(t, applied)
	require.Equal(t, 1, repo.setErrorCalls)
}

// TestMarkOpenAIWSClientVisibleFailure_ResponseFailedNestedError marks a
// nested context-length rejection selected for client delivery. Ops retains
// the supplied 400 status, type, code and message and marks the failure as
// counting toward SLA.
func TestMarkOpenAIWSClientVisibleFailure_ResponseFailedNestedError(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	markOpenAIWSClientVisibleFailure(c, "response.failed", []byte(`{"type":"response.failed","response":{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"too long","status_code":400}}}`), http.StatusOK)

	got, ok := gatewayhttp.GetOpsStreamError(c)
	require.True(t, ok)
	require.True(t, got.CountTowardsSLA)
	require.Equal(t, http.StatusBadRequest, got.IntendedStatus)
	require.Equal(t, "invalid_request_error", got.ErrType)
	require.Equal(t, new(http.StatusOK), got.WireUpstreamStatus)
	require.Equal(t, "context_length_exceeded", got.Code)
	require.Equal(t, "too long", got.Message)
}

// TestMarkOpenAIWSClientVisibleFailure_ErrorAndSuccessBoundary compares a
// standalone rate-limit error with a completed event. The error receives a
// derived 429 Ops status; completion leaves the Ops stream-error observation
// absent.
func TestMarkOpenAIWSClientVisibleFailure_ErrorAndSuccessBoundary(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		c, _ := gin.CreateTestContext(nil)
		markOpenAIWSClientVisibleFailure(c, "error", []byte(`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"slow down"}}`), http.StatusOK)
		got, ok := gatewayhttp.GetOpsStreamError(c)
		require.True(t, ok)
		require.Equal(t, http.StatusTooManyRequests, got.IntendedStatus)
	})

	t.Run("completed does not mark", func(t *testing.T) {
		c, _ := gin.CreateTestContext(nil)
		markOpenAIWSClientVisibleFailure(c, "response.completed", []byte(`{"type":"response.completed"}`), http.StatusOK)
		_, ok := gatewayhttp.GetOpsStreamError(c)
		require.False(t, ok)
	})
}

// TestClientFailureFrameReplacesConflictingFields keeps the terminal identity
// and original evidence when a rule changes the error category.
func TestClientFailureFrameReplacesConflictingFields(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenAI}}
	rule := gatewaytestkit.NonFailoverRule(413, "size limit", 429, "Try later")
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{rule})
	t.Cleanup(rules.Stop)
	gatewayhttp.BindErrorPassthroughService(c, rules)
	raw := []byte(`{"type":"response.failed","status_code":413,"error":{"status":413,"message":"old message"},"response":{"id":"resp_1","status":"failed","error":{"status_code":413,"code":"too_big","param":"input","message":"size limit"}}}`)
	client := clientFailureFrame(c, provider, raw)
	require.Equal(t, "resp_1", gjson.GetBytes(client, "response.id").String())
	require.Equal(t, "rate_limit_error", gjson.GetBytes(client, "response.error.type").String())
	require.Equal(t, "Try later", gjson.GetBytes(client, "response.error.message").String())
	require.False(t, gjson.GetBytes(client, "response.error.param").Exists())
	require.Equal(t, 429, openAIWSErrorPolicyStatus(client))
	require.Equal(t, int64(429), gjson.GetBytes(client, "status_code").Int())
	require.Equal(t, "failed", gjson.GetBytes(client, "response.status").String())
	require.NotContains(t, string(client), "old message")
	require.NotContains(t, string(client), "413")
	markOpenAIWSClientVisibleFailure(c, "response.failed", client, 200)
	observed, ok := gatewayhttp.GetOpsStreamError(c)
	require.True(t, ok)
	require.Equal(t, 413, observed.EventStatus)
	require.Equal(t, 429, observed.IntendedStatus)
	require.Equal(t, new(200), observed.WireUpstreamStatus)
	require.Equal(t, 413, openAIWSErrorPolicyStatus(raw))
}

// TestWSRootRejectionStatus uses the same explicit status for Ops and
// recovery even when the nested error type would otherwise imply a 400.
func TestWSRootRejectionStatus(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	raw := []byte(`{"type":"error","status_code":413,"error":{"type":"invalid_request_error","message":"too large"}}`)
	markOpenAIWSClientVisibleFailure(c, "error", raw, http.StatusOK)
	got, ok := gatewayhttp.GetOpsStreamError(c)
	require.True(t, ok)
	require.Equal(t, 413, got.IntendedStatus)
}

// TestWSConflictingReasonWithCorrectType strips stale retry metadata even
// when the error type itself agrees with the final status.
func TestWSConflictingReasonWithCorrectType(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenAI}}
	raw := []byte(`{"type":"error","status":413,"error":{"type":"invalid_request_error","code":"rate_limit_exceeded","param":"quota","message":"too large"}}`)
	client := clientFailureFrame(c, provider, raw)
	require.Equal(t, 413, openAIWSErrorPolicyStatus(client))
	require.Equal(t, "invalid_request_error", gjson.GetBytes(client, "error.code").String())
	require.False(t, gjson.GetBytes(client, "error.param").Exists())
}

// TestBridgeRetainsStatusOnBareFailure exercises the event synthesized at
// EOF, where a source status would otherwise be lost before rule matching.
func TestBridgeRetainsStatusOnBareFailure(t *testing.T) {
	event := buildOpenAIWSHTTPBridgeFailedEvent("resp_client", "model", []byte(`{"type":"error","status_code":413,"error":{"type":"invalid_request_error","message":"too large"}}`), "")
	require.Equal(t, 413, openAIWSErrorPolicyStatus(event))
}

// Native failover happens before client delivery. Only the failed provider
// matches the monitoring exemption, even when the next frame has the same code.
func TestWSFailoverKeepsTurnAndAttemptScope(t *testing.T) {
	c := &gin.Context{}
	gatewayhttp.SetOpenAIClientTransport(c, gatewayhttp.OpenAIClientTransportWS)
	gatewayhttp.BeginOpsTurnRequest(c, 1, "child")
	gatewayhttp.BeginOpsTurnAttempt(c, t.Context(), 1)
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{{
		ID: 1, Enabled: true, MatchMode: errorpolicy.MatchModeAll, Platforms: []string{"openai"},
		Keywords: []string{"internal-limit"}, ErrorCodes: []int{429}, PassthroughCode: true, SkipMonitoring: true,
	}})
	t.Cleanup(rules.Stop)
	gatewayhttp.BindErrorPassthroughService(c, rules)
	a := &wsStreamAdapter{wsPassthroughAdapter: &wsPassthroughAdapter{
		request: c, provider: &gatewayprovider.ExecutionProvider{Record: providercore.Record{ID: 1, Platform: capability.PlatformOpenAI, LoadLocation: time.LoadLocation}},
	}}
	err := a.RawFailure(429, nil, []byte(`{"type":"error","error":{"status_code":429,"message":"internal-limit"}}`), false)
	require.Error(t, err)
	attempts := gatewayhttp.GetOpsUpstreamErrors(c)
	require.Len(t, attempts, 1)
	require.Equal(t, 429, attempts[0].EventStatus)
	require.Zero(t, attempts[0].UpstreamStatusCode)
	require.Nil(t, attempts[0].RuleBody)
	require.True(t, attempts[0].SkipMonitoring)
	gatewayhttp.BeginOpsTurnRequest(c, 1, "child")
	gatewayhttp.BeginOpsTurnAttempt(c, t.Context(), 2)
	frame := gatewayhttp.PrepareWebSocketFailure(c, "openai", 2, []byte(`{"type":"error","error":{"status_code":429,"message":"limited"}}`))
	gatewayhttp.ObserveWebSocketDelivery(c, "error", frame, 0)
	final, ok := gatewayhttp.GetOpsStreamError(c)
	require.True(t, ok)
	require.False(t, final.SkipMonitoring)
	require.Equal(t, "child", final.RequestID)
	require.Equal(t, int64(2), final.ProviderID)
	require.Len(t, final.UpstreamErrors, 1)
	require.Equal(t, "switch", final.UpstreamErrors[0].RecoveryAction)
}
