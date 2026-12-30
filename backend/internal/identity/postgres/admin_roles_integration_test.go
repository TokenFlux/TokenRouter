//go:build integration

package postgres

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// admin_roles_integration_test.go checks committed role unions, stale replacements
// and permanent loss of grants using the actual migration and credential tables.

func TestAdminRoleReconciliation(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	store := NewUserStore(nil, db)
	var actor, staff int64
	for email, id := range map[string]*int64{"actor": &actor, "staff": &staff} {
		role := "user"
		if email == "actor" {
			role = "admin"
		}
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash,role) VALUES($1,'fixture',$2) RETURNING id`, email+"@example.invalid", role).Scan(id))
	}
	reader, err := store.SaveAdminRole(ctx, actor, identity.AdminRole{Name: "Support", Permissions: []string{"payment.orders.list", "mcp.use"}})
	require.NoError(t, err)
	finance, err := store.SaveAdminRole(ctx, actor, identity.AdminRole{Name: "Finance", Permissions: []string{"payment.orders.list", "payment.orders.refund.create", "data.request_ip"}})
	require.NoError(t, err)
	all := identity.AdminAssignment{RoleIDs: []int64{reader, finance}}
	require.Error(t, store.AssignAdminRoles(ctx, staff, staff, all))
	require.NoError(t, store.AssignAdminRoles(ctx, actor, staff, all))
	access, err := store.AdminAccess(ctx, staff)
	require.NoError(t, err)
	require.Len(t, access.Permissions, 4)
	require.Error(t, store.DeleteAdminRole(ctx, actor, reader, 1))
	require.Error(t, store.AssignAdminRoles(ctx, actor, staff, all))
	grants := NewMCPTokenStore(db)
	token := &identity.MCPToken{UserID: staff, Name: "Current", Enabled: true, Permissions: []string{"payment.orders.list", "payment.orders.refund.create", "data.request_ip"}}
	require.NoError(t, grants.Create(ctx, token, "grant-hash", "sealed"))
	var app int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO mcp_oauth_grants(user_id,client_id,client_name,resource,name,permissions) SELECT user_id,'demo','demo','test','test',permissions FROM mcp_access_tokens WHERE id=$1 RETURNING id`, token.ID).Scan(&app))
	require.NoError(t, store.AssignAdminRoles(ctx, actor, staff, identity.AdminAssignment{Version: access.Version, RoleIDs: []int64{reader}}))
	access, err = store.AdminAccess(ctx, staff)
	require.NoError(t, err)
	all.Version = access.Version
	require.NoError(t, store.AssignAdminRoles(ctx, actor, staff, all))
	current, err := grants.Get(ctx, token.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"payment.orders.list"}, current.Permissions)
	var permissions string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT permissions::text FROM mcp_oauth_grants WHERE id=$1", app).Scan(&permissions))
	require.JSONEq(t, `["payment.orders.list"]`, permissions)
	_, err = store.SaveAdminRole(ctx, actor, identity.AdminRole{ID: reader, Name: "Support", Version: 1, Permissions: []string{"payment.orders.list"}})
	require.NoError(t, err)
	current, err = grants.Get(ctx, token.ID)
	require.NoError(t, err)
	require.NotNil(t, current.RevokedAt)
	var revoked bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT revoked_at IS NOT NULL FROM mcp_oauth_grants WHERE id=$1", app).Scan(&revoked))
	require.True(t, revoked)
	require.Error(t, store.AssignAdminRoles(ctx, actor, staff, identity.AdminAssignment{Version: all.Version + 2, RoleIDs: []int64{999999}}))
	access, err = store.AdminAccess(ctx, staff)
	require.NoError(t, err)
	require.ElementsMatch(t, all.RoleIDs, access.RoleIDs)
	_, err = db.ExecContext(ctx, "UPDATE users SET deleted_at=now() WHERE id=$1", staff)
	require.NoError(t, err)
	require.NoError(t, store.DeleteAdminRole(ctx, actor, finance, 1))
	_, err = db.ExecContext(ctx, "UPDATE users SET deleted_at=NULL WHERE id=$1", staff)
	require.NoError(t, err)
	restored, err := store.AdminAccess(ctx, staff)
	require.NoError(t, err)
	require.Empty(t, restored.RoleIDs)
	require.False(t, restored.CanEnter())
}

func TestConcurrentGlobalDemotions(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO users(email,password_hash,role,status) VALUES('first@example.invalid','fixture','admin','active'),('second@example.invalid','fixture','admin','active'),('disabled@example.invalid','fixture','admin','disabled')`)
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, email := range []string{"first@example.invalid", "second@example.invalid"} {
		wg.Go(func() {
			_, err := db.ExecContext(ctx, "UPDATE users SET role='user' WHERE email=$1", email)
			results <- err
		})
	}
	wg.Wait()
	a, b := <-results, <-results
	require.NotEqual(t, a == nil, b == nil)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE role='admin' AND status='active'").Scan(&count))
	require.Equal(t, 1, count)
}
