package textattempt

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/protocol"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestHandleGeminiGroupModelUnsupportedError_FiltersAllowlistAndKeepsEffort
// checks that native Gemini rejection presentation filters AvailableModels
// through the group's routing allowlist while keeping effort guidance.
func TestHandleGeminiGroupModelUnsupportedError_FiltersAllowlistAndKeepsEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-4-hydrogen:generateContent", nil)
	c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{
		ID: 1,
		Group: &routing.Group{
			ID: 59,
			RoutingPolicy: routing.GroupRoutingPolicy{
				Enabled:                true,
				RestrictModels:         true,
				RestrictionModelSource: routing.BillingModelSourceRequested,
				AllowedModels:          []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"},
			},
		},
	})

	err := fmt.Errorf("wrap: %w", &routing.GroupModelUnsupportedError{
		Platform:         "gemini",
		RequestedModel:   "gemini-4-hydrogen",
		SupportedEfforts: []string{"low", "high"},
		AvailableModels:  []string{"gemini-4-neon", "gemini-4-neon-high"},
	})
	s := &textSession{source: protocol.ProtocolGeminiGenerateContent, c: c, reqLog: zap.NewNop(), streamStarted: new(bool)}
	s.SelectionFailure(err, 0, nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), `The current group does not support the requested model \"gemini-4-hydrogen\" without a supported reasoning effort. Supported reasoning efforts: low, high. Available models: gemini-4-neon`)
	require.NotContains(t, rec.Body.String(), "gemini-4-neon-high")
}
