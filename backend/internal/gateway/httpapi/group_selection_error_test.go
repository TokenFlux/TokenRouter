package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// TestFormatGroupModelUnsupportedErrorAndBusinessWriter tests allowlist and
// custom-list filtering alongside effort-guidance preservation in
// FormatGroupModelUnsupportedError and WriteGroupSelectionBusinessError.
func TestFormatGroupModelUnsupportedErrorAndBusinessWriter(t *testing.T) {
	gin.SetMode(gin.TestMode)

	modelErr := &routing.GroupModelUnsupportedError{
		Platform:         "gemini",
		RequestedModel:   "gemini-4-hydrogen",
		SupportedEfforts: []string{"high", "low"},
		AvailableModels:  []string{"gemini-4-neon", "gemini-4-neon-high"},
	}

	t.Run("routing allowlist filters suggestions when custom list is disabled", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{
			ID: 1,
			Group: &routing.Group{
				ID: 59,
				RoutingPolicy: accessview.GroupRoutingPolicy{
					Enabled:                true,
					RestrictModels:         true,
					RestrictionModelSource: routing.BillingModelSourceRequested,
					AllowedModels:          []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon"},
				},
				ModelsListConfig: accessview.GroupModelsListConfig{Enabled: false},
			},
		})

		got := FormatGroupModelUnsupportedError(c, modelErr, keyhttp.GetAPIKeyFromContext)
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-hydrogen" without a supported reasoning effort. Supported reasoning efforts: low, high. Available models: gemini-4-neon`,
			got,
		)

		var status int
		var errType, message string
		handled := WriteGroupSelectionBusinessError(
			c,
			fmt.Errorf("wrap: %w", modelErr),
			false,
			keyhttp.GetAPIKeyFromContext,
			nil,
			func(gotStatus int, gotType, gotMessage string, _ bool) {
				status = gotStatus
				errType = gotType
				message = gotMessage
			},
		)
		require.True(t, handled)
		require.Equal(t, http.StatusForbidden, status)
		require.Equal(t, "permission_error", errType)
		require.Equal(t, got, message)
	})

	t.Run("custom list filters models while preserving effort text", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{
			ID: 2,
			Group: &routing.Group{
				ID: 59,
				ModelsListConfig: accessview.GroupModelsListConfig{
					Enabled: true,
					Models:  []string{"gemini-4-neon"},
				},
			},
		})

		got := FormatGroupModelUnsupportedError(c, modelErr, keyhttp.GetAPIKeyFromContext)
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-hydrogen" without a supported reasoning effort. Supported reasoning efforts: low, high. Available models: gemini-4-neon`,
			got,
		)
	})

	t.Run("missing key returns raw error text", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

		got := FormatGroupModelUnsupportedError(c, modelErr, keyhttp.GetAPIKeyFromContext)
		require.Equal(t, modelErr.Error(), got)
	})

	t.Run("effort-only fallback suggestions obey routing allowlist and custom list", func(t *testing.T) {
		fallbackErr := &routing.GroupModelUnsupportedError{
			Platform:                  "gemini",
			RequestedModel:            "gemini-4-hydrogn",
			AvailableModelsWithEffort: []string{"gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-hydrogen-high"},
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{
			ID: 3,
			Group: &routing.Group{
				ID: 59,
				RoutingPolicy: accessview.GroupRoutingPolicy{
					Enabled:                true,
					RestrictModels:         true,
					RestrictionModelSource: routing.BillingModelSourceRequested,
					AllowedModels:          []string{"gemini-4-carbon", "gemini-4-hydrogen"},
				},
				ModelsListConfig: accessview.GroupModelsListConfig{
					Enabled: true,
					Models:  []string{"gemini-4-hydrogen"},
				},
			},
		})

		got := FormatGroupModelUnsupportedError(c, fallbackErr, keyhttp.GetAPIKeyFromContext)
		require.Equal(
			t,
			`The current group does not support the requested model "gemini-4-hydrogn". Available models (require reasoning effort): gemini-4-hydrogen`,
			got,
		)
	})
}
