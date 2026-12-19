package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
)

// TestRegisterDataManagementRoutesReturns410AndSkipsCatalog verifies retired
// data-management requests collapse to HTTP 410 Gone with the deprecation
// reason while staying excluded from the adminapi/MCP management catalog.
func TestRegisterDataManagementRoutesReturns410AndSkipsCatalog(t *testing.T) {
	router := gin.New()
	admin := router.Group("/api/v1/admin")
	RegisterDataManagementRoutes(admin)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/admin/data-management/agent/health"},
		{http.MethodGet, "/api/v1/admin/data-management/config"},
		{http.MethodPut, "/api/v1/admin/data-management/config"},
		{http.MethodPost, "/api/v1/admin/data-management/backups"},
		{http.MethodDelete, "/api/v1/admin/data-management/s3/profiles/1"},
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusGone, rec.Code, "%s %s", tc.method, tc.path)
		require.Contains(t, rec.Body.String(), "DATA_MANAGEMENT_DEPRECATED")
	}

	catalog, err := adminapi.FromRoutes(router.Routes())
	require.NoError(t, err)
	require.Empty(t, catalog.Operations())
}

// TestRegisterBackupRoutesAppliesStepUpToTestEndpoints verifies both backup
// connection-test routes run the supplied stepUpAuth middleware and declare
// StepUp in ManagementOperations.
func TestRegisterBackupRoutesAppliesStepUpToTestEndpoints(t *testing.T) {
	require.True(t, ManagementOperations["backups.storage_config.test.create"].StepUp)
	require.True(t, ManagementOperations["backups.s3_config.test.create"].StepUp)

	router := gin.New()
	admin := router.Group("/api/v1/admin")
	stepUp := func(c *gin.Context) {
		c.AbortWithStatus(http.StatusForbidden)
	}
	RegisterBackupRoutes(admin, NewBackupHandler(nil, nil), stepUp)

	for _, path := range []string{
		"/api/v1/admin/backups/storage-config/test",
		"/api/v1/admin/backups/s3-config/test",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		require.Equal(t, http.StatusForbidden, rec.Code, path)
	}
}
