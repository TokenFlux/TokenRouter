package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubSettingsSettingsEndpoints struct {
	getCalled    int
	updateCalled int
}

type stubPreAggregationEndpoints struct{}

func (s *stubSettingsSettingsEndpoints) GetSettings(c *gin.Context) {
	s.getCalled++
	c.Status(http.StatusOK)
}

func (s *stubSettingsSettingsEndpoints) UpdateSettings(c *gin.Context) {
	s.updateCalled++
	c.Status(http.StatusOK)
}

func (stubPreAggregationEndpoints) GetPreAggregationSettings(c *gin.Context) { c.Status(http.StatusOK) }

func (stubPreAggregationEndpoints) UpdatePreAggregationSettings(c *gin.Context) {
	c.Status(http.StatusOK)
}

func (stubPreAggregationEndpoints) BackfillPreAggregation(c *gin.Context) { c.Status(http.StatusOK) }

// TestRegisterSettingsSettingsRoutesEnforcesStepUpOnUpdate ensures PUT
// /api/v1/admin/settings runs stepUpAuth before UpdateSettings (matching the
// StepUp: true declaration on settings.update), while GET remains unguarded.
func TestRegisterSettingsSettingsRoutesEnforcesStepUpOnUpdate(t *testing.T) {
	require.True(t, ManagementOperations["settings.update"].StepUp)

	endpoints := &stubSettingsSettingsEndpoints{}
	stepUpCalls := 0
	allow := false
	router := gin.New()
	RegisterSettingsSettingsRoutes(router.Group("/api/v1/admin/settings"), endpoints, stubPreAggregationEndpoints{}, func(c *gin.Context) {
		stepUpCalls++
		if !allow {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	})

	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil))
	require.Equal(t, http.StatusOK, getRec.Code)
	require.Equal(t, 1, endpoints.getCalled)
	require.Equal(t, 0, stepUpCalls)

	blockedRec := httptest.NewRecorder()
	router.ServeHTTP(blockedRec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", nil))
	require.Equal(t, http.StatusForbidden, blockedRec.Code)
	require.Equal(t, 0, endpoints.updateCalled)
	require.Equal(t, 1, stepUpCalls)

	allow = true
	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings", nil))
	require.Equal(t, http.StatusOK, okRec.Code)
	require.Equal(t, 1, endpoints.updateCalled)
	require.Equal(t, 2, stepUpCalls)
}
