package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
)

// TestOpenAIWSIngressEndedByClient_BareNormalClosureIsNotProviderFailure
// supplies the network library's unwrapped normal-close error. It requires
// client-end attribution even though the error is not a gateway close wrapper.
func TestOpenAIWSIngressEndedByClient_BareNormalClosureIsNotProviderFailure(t *testing.T) {
	err := coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "client done"}

	// Classification must also accept the network library's close error type.
	var closeErr *gatewayws.ClientCloseError
	require.False(t, errors.As(err, &closeErr),
		"裸 coderws.CloseError 不是 *gatewayws.ClientCloseError，旧的 errors.As 必然为假")
	require.Equal(t, coderws.StatusNormalClosure, coderws.CloseStatus(err))

	require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)))
}

// TestOpenAIWSIngressEndedByClient_WrappedBareNormalClosureIsNotProviderFailure
// wraps a library normal-close error with turn context. Client-end attribution
// must still recognize the normal status through the error chain.
func TestOpenAIWSIngressEndedByClient_WrappedBareNormalClosureIsNotProviderFailure(t *testing.T) {
	err := fmt.Errorf("ingress turn 3: %w",
		coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "client done"})

	require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)))
}

// TestOpenAIWSIngressEndedByClient_ClientCancelDuringTurnIsNotProviderFailure
// wraps cancellation with a going-away close code. It requires client-end
// attribution from the cause even though the selected code differs from normal
// closure.
func TestOpenAIWSIngressEndedByClient_ClientCancelDuringTurnIsNotProviderFailure(t *testing.T) {
	err := gatewayws.NewClientCloseError(
		int(coderws.StatusGoingAway), "websocket request canceled", context.Canceled)

	// Cancellation counts as a client end even with status 1001 rather than 1000.
	var closeErr *gatewayws.ClientCloseError
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorAs(t, fmt.Errorf("turn failure: %w", err), &closeErr)
	require.Equal(t, coderws.StatusGoingAway, coderws.StatusCode(closeErr.Status))
	require.NotEqual(t, coderws.StatusNormalClosure, coderws.StatusCode(closeErr.Status))

	require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)))
}

// TestOpenAIWSIngressEndedByClient_GatewayNormalClosureStillRecognised wraps
// deadline expiry with a normal idle close instruction. The explicit normal
// status keeps this gateway control result attributed to the client.
func TestOpenAIWSIngressEndedByClient_GatewayNormalClosureStillRecognised(t *testing.T) {
	err := gatewayws.NewClientCloseError(
		int(coderws.StatusNormalClosure), "websocket idle timeout", context.DeadlineExceeded)

	require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)))
}

// TestCloseResponsesWSFailureAppliesErrorPolicy confirms that credential
// failures stay private even if the original body would match a rule.
func TestCloseResponsesWSFailureAppliesErrorPolicy(t *testing.T) {
	rule := gatewaytestkit.NonFailoverRule(502, "upstream_custom", 429, "custom ws rate limit")
	rule.SkipMonitoring, rule.SkipSLA = true, true
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{rule})
	t.Cleanup(rules.Stop)
	for _, auth := range []bool{false, true} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		gatewayhttp.BindErrorPassthroughService(c, rules)
		failure := &failover.UpstreamFailoverError{Platform: "openai", StatusCode: 502, ResponseBody: []byte(`{"error":{"message":"upstream_custom"}}`)}
		if auth {
			failure.Stage = failover.GatewayFailureStageProviderAuth
		}
		CloseResponsesWSFailure(c, nil, failure)
		got, ok := gatewayhttp.GetOpsStreamError(c)
		require.True(t, ok)
		require.Equal(t, !auth, c.GetBool(gatewayhttp.OpsSkipPassthroughKey))
		require.Equal(t, !auth, c.GetBool(gatewayhttp.OpsSkipSLAPassthroughKey))
		if auth {
			require.Equal(t, http.StatusServiceUnavailable, got.IntendedStatus)
			require.Equal(t, "api_error", got.ErrType)
			require.Equal(t, failover.GrokCredentialUnavailableClientMessage, got.Message)
			continue
		}
		require.Equal(t, http.StatusTooManyRequests, got.IntendedStatus)
		require.Equal(t, "rate_limit_error", got.ErrType)
		require.Equal(t, "rate_limit_error", got.Code)
		require.Equal(t, "custom ws rate limit", got.Message)
	}
}

// TestCloseResponsesWSFailurePreservesPayloadLimit verifies the logical status
// after a bridged HTTP 413 exhausts provider replacement on an upgraded socket.
func TestCloseResponsesWSFailurePreservesPayloadLimit(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	CloseResponsesWSFailure(c, nil, &failover.UpstreamFailoverError{Platform: "openai", StatusCode: 413})
	got, ok := gatewayhttp.GetOpsStreamError(c)
	require.True(t, ok)
	require.Equal(t, 413, got.IntendedStatus)
	require.Equal(t, "invalid_request_error", got.ErrType)
	require.Equal(t, "invalid_request_error", got.Code)
	require.Equal(t, "Request payload is too large", got.Message)
}
