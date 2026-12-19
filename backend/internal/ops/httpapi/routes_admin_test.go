package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestRegisterSystemRoutesEnforcesStepUpOnMutations checks that update,
// rollback, and restart execute the supplied step-up guard before reaching
// SystemHandler and declare StepUp in ManagementOperations.
func TestRegisterSystemRoutesEnforcesStepUpOnMutations(t *testing.T) {
	for _, id := range []string{"system.update.create", "system.rollback.create", "system.restart.create"} {
		op := ManagementOperations[id]
		require.NotNil(t, op, id)
		require.True(t, op.StepUp, id)
		require.True(t, op.Sensitive, id)
	}

	router := gin.New()
	admin := router.Group("/api/v1/admin")
	stepUpCalls := 0
	RegisterSystemRoutes(admin, &SystemHandler{}, func(c *gin.Context) {
		stepUpCalls++
		c.AbortWithStatus(http.StatusForbidden)
	})

	for _, path := range []string{
		"/api/v1/admin/system/update",
		"/api/v1/admin/system/rollback",
		"/api/v1/admin/system/restart",
	} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		require.Equal(t, http.StatusForbidden, rec.Code, path)
	}
	require.Equal(t, 3, stepUpCalls)
}
