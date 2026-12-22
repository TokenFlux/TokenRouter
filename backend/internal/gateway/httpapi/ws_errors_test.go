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
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
)

// TestOpenAIWSIngressEndedByClient_BareNormalClosureIsNotProviderFailure
// supplies the network library's unwrapped normal-close error. It requires
// client-end attribution even though the error is not a gateway close wrapper.
func TestOpenAIWSIngressEndedByClient_BareNormalClosureIsNotProviderFailure(t *testing.T) {
	err := coderws.CloseError{Code: coderws.StatusNormalClosure, Reason: "client done"}

	// Classification must also accept the network library's close error type.
	var closeErr *OpenAIWSClientCloseError
	require.False(t, errors.As(err, &closeErr),
		"裸 coderws.CloseError 不是 *OpenAIWSClientCloseError，旧的 errors.As 必然为假")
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
	err := NewOpenAIWSClientCloseError(
		coderws.StatusGoingAway, "websocket request canceled", context.Canceled)

	// Cancellation counts as a client end even with status 1001 rather than 1000.
	var closeErr *OpenAIWSClientCloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusGoingAway, closeErr.StatusCode())
	require.NotEqual(t, coderws.StatusNormalClosure, closeErr.StatusCode())

	require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)))
}

// TestOpenAIWSIngressEndedByClient_GatewayNormalClosureStillRecognised wraps
// deadline expiry with a normal idle close instruction. The explicit normal
// status keeps this gateway control result attributed to the client.
func TestOpenAIWSIngressEndedByClient_GatewayNormalClosureStillRecognised(t *testing.T) {
	err := NewOpenAIWSClientCloseError(
		coderws.StatusNormalClosure, "websocket idle timeout", context.DeadlineExceeded)

	require.True(t, ResponsesWSEndedByClient(err, ResponsesWSCloseInfo(err)))
}

// TestCloseResponsesWSFailureAppliesErrorPolicy verifies that
// CloseResponsesWSFailure resolves matching administrator rules via
// errorpolicy.ResolveResponse (from either failoverErr.Rules or the bound Gin
// context), sets skip_monitoring/skip_sla flags, and still lets ProviderAuth
// take precedence over rules.
func TestCloseResponsesWSFailureAppliesErrorPolicy(t *testing.T) {
	rule := gatewaytestkit.NonFailoverRule(http.StatusBadGateway, "upstream_custom", http.StatusTooManyRequests, "custom ws rate limit")
	rule.SkipMonitoring = true
	rule.SkipSLA = true
	rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{rule})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	BindErrorPassthroughService(c, rules)

	var gotType, gotCode, gotMsg string
	var gotStatus int
	CloseResponsesWSFailure(c, nil, &ResponsesWSFailure{
		Platform:     "openai",
		StatusCode:   http.StatusBadGateway,
		ResponseBody: []byte(`{"error":{"message":"upstream_custom"}}`),
	}, func(_ *gin.Context, errType, code, msg string, status int) {
		gotType, gotCode, gotMsg, gotStatus = errType, code, msg, status
	})
	require.Equal(t, http.StatusTooManyRequests, gotStatus)
	require.Equal(t, "rate_limit_error", gotType)
	require.Equal(t, "rate_limit_error", gotCode)
	require.Equal(t, "custom ws rate limit", gotMsg)
	require.True(t, c.GetBool(OpsSkipPassthroughKey))
	require.True(t, c.GetBool(OpsSkipSLAPassthroughKey))

	// ProviderAuth must override error-passthrough rules.
	authRec := httptest.NewRecorder()
	authCtx, _ := gin.CreateTestContext(authRec)
	authCtx.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	CloseResponsesWSFailure(authCtx, nil, &ResponsesWSFailure{
		Platform:          "openai",
		StatusCode:        http.StatusBadGateway,
		ResponseBody:      []byte(`{"error":{"message":"upstream_custom"}}`),
		ProviderAuth:      true,
		CredentialMessage: "credential unavailable",
		Rules:             rules,
	}, func(_ *gin.Context, errType, _, msg string, status int) {
		gotType, gotMsg, gotStatus = errType, msg, status
	})
	require.Equal(t, http.StatusServiceUnavailable, gotStatus)
	require.Equal(t, "api_error", gotType)
	require.Equal(t, "credential unavailable", gotMsg)
	require.False(t, authCtx.GetBool(OpsSkipPassthroughKey))
}

// TestCloseResponsesWSFailurePreservesPayloadLimit verifies the logical status
// after a bridged HTTP 413 exhausts provider replacement on an upgraded socket.
func TestCloseResponsesWSFailurePreservesPayloadLimit(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	var calls int
	CloseResponsesWSFailure(c, nil, &ResponsesWSFailure{Platform: "openai", StatusCode: 413, ClientStatus: 413, ClientMessage: "Request payload is too large"}, func(_ *gin.Context, typ, code, msg string, status int) {
		calls++
		require.Equal(t, 413, status)
		require.Equal(t, "invalid_request_error", typ)
		require.Equal(t, "invalid_request_error", code)
		require.Equal(t, "Request payload is too large", msg)
	})
	require.Equal(t, 1, calls)
}
