package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// admin_access_test.go exercises data projection and deny-by-default policy
// at the same route boundary shared by panel and internal tool requests.

func TestRoleCannotGrantProtectedAction(t *testing.T) {
	a := identity.AdminAccess{Permissions: []string{"roles.create", "users.list", "mcp.use", "providers.data.list"}}
	require.False(t, DelegableOperation(a, nil))
	require.False(t, DelegableOperation(a, ManagementOperations["roles.create"]))
	require.False(t, DelegableOperation(a, &adminapi.Operation{ID: "users.list"}))
	require.True(t, DelegableOperation(a, ManagementOperations["users.list"]))
	require.False(t, DelegableOperation(a, ManagementOperations["users.get"]))
	op := &adminapi.Operation{ID: "providers.data.list", Access: adminapi.WithCredentials}
	require.False(t, DelegableOperation(a, op))
	a.Permissions = append(a.Permissions, identity.AdminSecrets)
	require.True(t, DelegableOperation(a, op))
	require.False(t, DelegableOperation(a.Intersect([]string{op.ID}), op))
	require.False(t, DelegableOperation(a.Intersect([]string{identity.AdminSecrets}), op))
}

func TestDelegatedDataProjection(t *testing.T) {
	row := gin.H{"id": int64(9007199254740993), "ip_address": "203.0.113.2", "provider_stats_cost": 19, "actual_cost": 4, "api_key": gin.H{"key": "secret", "name": "test-key"}, "credentials": gin.H{"password": "secret"}}
	a := identity.AdminAccess{Permissions: []string{"users.list"}}
	router := gin.New()
	const path = "/api/v1/admin/users"
	router.GET(path, func(c *gin.Context) {
		if authorizeDelegated(c, a) {
			httpx.Success(c, []gin.H{row})
		}
	})
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	w := get()
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "9007199254740993")
	require.Contains(t, w.Body.String(), "test-key")
	for _, field := range []string{"secret", "ip_address", "provider_stats_cost", "credentials"} {
		require.NotContains(t, w.Body.String(), field)
	}
	a.Permissions = append(a.Permissions, identity.AdminKeys)
	w = get()
	require.Contains(t, w.Body.String(), `"key":"secret"`)
	require.NotContains(t, w.Body.String(), "credentials")
	require.Contains(t, row, "credentials")
	a.Permissions = []string{identity.AdminKeys}
	require.False(t, a.CanEnter())
	require.Equal(t, http.StatusForbidden, get().Code)
}

func TestRoleTemplatesExcludeSensitiveGrants(t *testing.T) {
	require.Len(t, adminTemplates, 5)
	for name, ids := range adminTemplates {
		for _, id := range []string{identity.AdminMCP, identity.AdminIP, identity.AdminKeys, identity.AdminCosts, "payment.orders.refund.create", "users.balance.create", "usage.export_tasks.create", "roles.create", "users.roles.update"} {
			require.NotContains(t, ids, id, name)
		}
	}
	require.Contains(t, adminTemplates["support"], "users.notes.update")
	require.NotContains(t, adminTemplates["support"], "users.update")
	require.NotContains(t, adminTemplates["observer"], "dashboard.users_ranking.list")
}
