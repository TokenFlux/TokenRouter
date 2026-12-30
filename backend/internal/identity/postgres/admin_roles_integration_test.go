//go:build integration

package postgres

import (
	"sync"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
)

// admin_roles_integration_test.go checks committed role unions, stale replacements
// and permanent loss of grants using the actual migration and credential tables.

// TestUnifiedSiteRoles exercises both membership writers against the same
// account, including the projection used by OAuth, the gateway and the panel.
func TestUnifiedSiteRoles(t *testing.T) {
	db := postgrescontainer.New(t)
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	store := NewUserStore(client, db)
	ctx := t.Context()
	actor := postgrescontainer.CreateAdmin(t, db, "admin@example.invalid")
	staff := &identity.User{Email: "staff@example.invalid", PasswordHash: "hash", Role: identity.RoleUser, Status: identity.StatusActive}
	require.NoError(t, store.Create(ctx, staff))
	roles, err := store.AdminRoles(ctx)
	require.NoError(t, err)
	require.Len(t, roles, 2)
	var base, super int64
	for _, r := range roles {
		switch r.Builtin {
		case identity.RoleUser:
			base = r.ID
			require.Equal(t, 2, r.Members)
		case identity.RoleAdmin:
			super = r.ID
			require.Equal(t, 1, r.Members)
		default:
			t.Fatalf("unexpected built-in: %v", r)
		}
		_, err = store.SaveAdminRole(ctx, actor, r)
		require.Error(t, err)
		require.Error(t, store.DeleteAdminRole(ctx, actor, r.ID, r.Version))
		_, err = db.Exec("UPDATE admin_roles SET name='renamed' WHERE id=$1", r.ID)
		require.Error(t, err)
		_, err = db.Exec("INSERT INTO admin_role_permissions VALUES($1,'users.list')", r.ID)
		require.Error(t, err)
	}
	_, err = db.Exec("DELETE FROM user_admin_roles WHERE role_id=$1", base)
	require.Error(t, err)
	for _, op := range []string{"UPDATE users SET status='disabled' WHERE id=$1", "UPDATE users SET deleted_at=now() WHERE id=$1", "DELETE FROM users WHERE id=$1", "SELECT set_super_admin($1,false)"} {
		_, err = db.Exec(op, actor)
		require.ErrorContains(t, err, "last active administrator")
	}
	support, err := store.SaveAdminRole(ctx, actor, identity.AdminRole{Name: "Support", Permissions: []string{"users.list", "mcp.use"}})
	require.NoError(t, err)
	checkFilter := func(roleID int64, expected ...int64) {
		t.Helper()
		users, page, err := store.ListWithFilters(ctx, pagination.PaginationParams{Page: 1, PageSize: 10, SortBy: "admin_roles"}, identity.UserListFilters{RoleID: roleID, IncludeSubscriptions: new(false)})
		require.NoError(t, err)
		require.Equal(t, int64(len(expected)), page.Total)
		var ids []int64
		for _, u := range users {
			ids = append(ids, u.ID)
		}
		require.ElementsMatch(t, expected, ids)
	}
	checkFilter(base, staff.ID)
	checkFilter(super, actor)
	replace := func(ids ...int64) identity.AdminAccess {
		t.Helper()
		prev, err := store.AdminAccess(ctx, staff.ID)
		require.NoError(t, err)
		require.NoError(t, store.AssignAdminRoles(ctx, actor, staff.ID, identity.AdminAssignment{Version: prev.Version, RoleIDs: append([]int64{}, ids...)}))
		current, err := store.AdminAccess(ctx, staff.ID)
		require.NoError(t, err)
		require.Equal(t, prev.Version+1, current.Version)
		require.ElementsMatch(t, ids, current.RoleIDs)
		return current
	}
	_, err = db.ExecContext(ctx, "INSERT INTO api_keys(user_id,key,name) VALUES($1,'sk-unified-rbac','test')", staff.ID)
	require.NoError(t, err)
	invalidations := func() int {
		t.Helper()
		var count int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM auth_cache_invalidation_outbox").Scan(&count))
		return count
	}
	initial := invalidations()
	require.True(t, replace(support).CanEnter())
	require.Equal(t, initial, invalidations())
	checkFilter(base)
	access := replace(super, support)
	require.True(t, access.SuperAdmin)
	require.True(t, access.CanEnter())
	require.True(t, access.Allows("roles.list"))
	require.False(t, access.Intersect([]string{"users.list"}).Allows("roles.list"))
	require.Equal(t, initial+1, invalidations())
	checkFilter(support, staff.ID)
	checkFilter(super, staff.ID, actor)
	user, err := store.GetByEmail(ctx, staff.Email)
	require.NoError(t, err)
	require.True(t, user.IsAdmin())
	user, err = store.GetByID(ctx, staff.ID)
	require.NoError(t, err)
	require.True(t, user.IsAdmin())
	own, err := store.AdminAccess(ctx, actor)
	require.NoError(t, err)
	require.Error(t, store.AssignAdminRoles(ctx, actor, actor, identity.AdminAssignment{Version: own.Version, RoleIDs: []int64{}}))
	token := &identity.MCPToken{UserID: staff.ID, Name: "admin-only", Enabled: true, Permissions: []string{"users.list", "roles.list"}, SkipBrowserConfirmation: true}
	tokens := NewMCPTokenStore(db)
	require.NoError(t, tokens.Create(ctx, token, "admin-token", "sealed"))
	// Even when all operation IDs survive, a formerly unrestricted OAuth
	// grant must lose privileged data and browser-confirmation exemptions.
	var grantID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO mcp_oauth_grants(user_id,client_id,client_name,resource,name,permissions,skip_browser_confirmation)
        VALUES($1,'app','app','resource','app','["users.list"]',true) RETURNING id`, staff.ID).Scan(&grantID))
	access = replace(support)
	require.Equal(t, initial+2, invalidations())
	var restricted bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT role_scoped AND NOT skip_browser_confirmation AND enabled AND revoked_at IS NULL
        AND permissions='["users.list"]'::jsonb FROM mcp_oauth_grants WHERE id=$1`, grantID).Scan(&restricted))
	require.True(t, restricted)
	require.False(t, access.SuperAdmin)
	require.True(t, access.Allows("users.list"))
	narrowed, err := tokens.Get(ctx, token.ID)
	require.NoError(t, err)
	require.True(t, narrowed.RoleScoped)
	require.False(t, narrowed.SkipBrowserConfirmation)
	require.Equal(t, []string{"users.list"}, narrowed.Permissions)
	for _, role := range []string{identity.RoleAdmin, identity.RoleUser} {
		user.Role = role
		require.NoError(t, store.Update(ctx, user, identity.UserUpdateFields{Role: true}))
		current, err := store.AdminAccess(ctx, staff.ID)
		require.NoError(t, err)
		require.Contains(t, current.RoleIDs, support)
		require.Equal(t, role == identity.RoleAdmin, current.SuperAdmin)
		narrowed, err = tokens.Get(ctx, token.ID)
		require.NoError(t, err)
		require.Equal(t, []string{"users.list"}, narrowed.Permissions)
	}
	replace(super, support)
	require.False(t, replace().CanEnter())
	checkFilter(base, staff.ID)
	revoked, err := tokens.Get(ctx, token.ID)
	require.NoError(t, err)
	require.NotNil(t, revoked.RevokedAt)
}

func TestAdminRoleReconciliation(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	store := NewUserStore(nil, db)
	actor := postgrescontainer.CreateAdmin(t, db, "actor@example.invalid")
	var staff int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users(email,password_hash) VALUES('staff@example.invalid','fixture') RETURNING id`).Scan(&staff))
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
	names, err := store.AdminRoleNames(ctx, []int64{actor, staff})
	require.NoError(t, err)
	require.Equal(t, map[int64][]string{staff: {"Finance", "Support"}}, names)
	names, err = store.AdminRoleNames(ctx, []int64{actor})
	require.NoError(t, err)
	require.Empty(t, names)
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
	names, err = store.AdminRoleNames(ctx, []int64{staff})
	require.NoError(t, err)
	require.Empty(t, names)
}

func TestConcurrentGlobalDemotions(t *testing.T) {
	db := postgrescontainer.New(t)
	ctx := t.Context()
	_, err := db.ExecContext(ctx, `INSERT INTO users(email,password_hash,status) VALUES('first@example.invalid','fixture','active'),('second@example.invalid','fixture','active'),('disabled@example.invalid','fixture','disabled');
        SELECT set_super_admin(id,true) FROM users`)
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, email := range []string{"first@example.invalid", "second@example.invalid"} {
		wg.Go(func() {
			_, err := db.ExecContext(ctx, "SELECT set_super_admin(id,false) FROM users WHERE email=$1", email)
			results <- err
		})
	}
	wg.Wait()
	a, b := <-results, <-results
	require.NotEqual(t, a == nil, b == nil)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM users WHERE account_role(id)='admin' AND status='active'").Scan(&count))
	require.Equal(t, 1, count)
}
