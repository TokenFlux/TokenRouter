package provider

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// creative_outputs_scenario_test.go checks HTTP status classes and generic
// errors used for creative worker retry decisions across gateway/image
// classification and creative/execution_error.go retry classification.

// TestCreativeErrorRetryableMatrix constructs errors for the listed
// connection, rate-limit, server, and client statuses. It checks their retry
// booleans together with nil, generic, and explicitly nonretryable errors.
func TestCreativeErrorRetryableMatrix(t *testing.T) {
	retryable := []int{0, 429, 500, 502, 503}
	for _, status := range retryable {
		err := gatewayimage.ClassifyUpstreamFailure(status, "", "", "boom", "", status == 0 || status == 429 || status >= 500)
		require.True(t, creative.IsRetryableCreativeError(err), "status %d 应当可重试", status)
	}
	nonRetryable := []int{400, 401, 403, 404, 422}
	for _, status := range nonRetryable {
		err := gatewayimage.ClassifyUpstreamFailure(status, "", "", "bad request", "", status == 0 || status == 429 || status >= 500)
		require.False(t, creative.IsRetryableCreativeError(err), "status %d 应当不可重试", status)
	}
	require.False(t, creative.IsRetryableCreativeError(nil))
	require.True(t, creative.IsRetryableCreativeError(errors.New("network down")))
	require.True(t, creative.IsRetryableCreativeError(creative.CreativeNonRetryableError("x")) == false)
}
