package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// unavailableAttributeRepo injects group lookup failure into attribute resolution.
type unavailableAttributeRepo struct {
	routing.ModelAttributeRepository // unused repository operations
}

// ForGroup returns a database failure for every group attribute lookup.
func (unavailableAttributeRepo) ForGroup(context.Context, int64) (*routing.ModelAttributeConfig, error) {
	return nil, errors.New("database offline")
}

// TestModelAttributeFailureHTTPProtocols establishes unavailable model
// attributes before writing Responses, Messages and Gemini errors. Each
// protocol must return 503 with a safe configuration message that excludes the
// repository failure.
func TestModelAttributeFailureHTTPProtocols(t *testing.T) {
	for _, tc := range []struct {
		name, path string             // protocol case name and request path
		write      func(*gin.Context) // protocol error writer
	}{
		{"responses", "/v1/responses", func(c *gin.Context) {
			DefaultOpenAIErrorOutput().EnsureResponse(c, false, errors.New("wrapped configuration failure"))
		}},
		{"messages", "/v1/messages", func(c *gin.Context) { EnsureAnthropicErrorResponse(c, false) }},
		{"gemini", "/v1beta/models/test:generateContent", func(c *gin.Context) { WriteGoogleError(c, http.StatusBadGateway, "Upstream request failed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := routing.WithModelAttributes(context.Background(), &routing.ModelAttributeService{Repo: unavailableAttributeRepo{}})
			_, err := routing.ModelAttributesFromContext(ctx).Resolve(ctx, 1, modelrules.Target{Model: "unknown"})
			require.Error(t, err)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil).WithContext(ctx)
			tc.write(c)
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
			require.Contains(t, gjson.GetBytes(recorder.Body.Bytes(), "error.message").String(), "Model attribute configuration")
			require.NotContains(t, recorder.Body.String(), "database offline")
		})
	}
}

// TestOpenAIErrorOutput_EnsureResponse_HandlesAnthropicBetaBlockedError wraps
// an Anthropic BetaBlockedError as returned by converted forwarding and checks
// that OpenAIErrorOutput returns HTTP 400 invalid_request_error with local
// business-limited ops attribution instead of HTTP 502 upstream_error.
func TestOpenAIErrorOutput_EnsureResponse_HandlesAnthropicBetaBlockedError(t *testing.T) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	wrapped := fmt.Errorf("build upstream request: %w", &anthropic.BetaBlockedError{Message: "beta feature " + protocolanthropic.BetaFastMode + " is not allowed"})
	require.True(t, IsAnthropicBetaBlockedError(wrapped))
	require.True(t, DefaultOpenAIErrorOutput().EnsureResponse(c, false, wrapped))
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Equal(t, "invalid_request_error", gjson.GetBytes(recorder.Body.Bytes(), "error.type").String())
	require.Contains(t, gjson.GetBytes(recorder.Body.Bytes(), "error.message").String(), protocolanthropic.BetaFastMode)
	reason, ok := c.Get(OpsClientBusinessLimitedReasonKey)
	require.True(t, ok)
	require.Equal(t, OpsClientBusinessLimitedReasonLocalPolicyDenied, reason)
}
