//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// unified_rbac_integration_test.go upgrades a legacy administrator, ordinary
// account and delegated operator without deriving authority from role names.
func TestUnifiedRBACUpgrade(t *testing.T) {
	ctx := t.Context()
	db, _ := historicalDB(t, "364_")
	_, err := db.ExecContext(ctx, `
        INSERT INTO users(id,email,password_hash,role) VALUES
        (101,'admin@example.invalid','hash','admin'),(102,'user@example.invalid','hash','user'),
        (103,'staff@example.invalid','hash','user');
        INSERT INTO admin_roles(name) VALUES ('Super administrator');
        INSERT INTO admin_role_permissions SELECT id,'users.list' FROM admin_roles;
        INSERT INTO user_admin_roles SELECT 103,id FROM admin_roles;
        INSERT INTO admin_access_versions VALUES(103,5);`)
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	var ok bool
	require.NoError(t, db.QueryRowContext(ctx, `
        SELECT NOT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_name='users' AND column_name='role')
        AND account_role(101)='admin' AND account_role(102)='user' AND account_role(103)='user'
        AND cardinality(admin_grants_for(102))=0 AND admin_grants_for(103)=ARRAY['users.list']
        AND (SELECT version FROM admin_access_versions WHERE user_id=103)=5
        AND (SELECT count(*) FROM user_admin_roles b JOIN admin_roles r ON r.id=b.role_id WHERE r.builtin='user')=3`).Scan(&ok))
	require.True(t, ok)
}
