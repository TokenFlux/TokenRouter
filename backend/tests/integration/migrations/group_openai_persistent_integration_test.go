//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// TestPersistentPermissionMigration simulates an existing group before adding
// the permission. New and existing rows must default to enabled while rerunning
// the migration preserves an administrator's explicit denial.
func TestPersistentPermissionMigration(t *testing.T) {
	db := historicalTx(t, "341_")
	ctx := t.Context()
	script, err := migrations.FS.ReadFile("341_group_openai_persistent.sql")
	require.NoError(t, err)
	// The historical fixture omits the permission column. Insert a pre-upgrade
	// group before applying the SQL so the test checks the existing row too.
	_, err = db.ExecContext(ctx, "INSERT INTO groups(name) VALUES('existing-astra')")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(script))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO groups(name) VALUES('new-astra')")
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM groups WHERE name IN ('existing-astra','new-astra') AND openai_persistent_enabled").Scan(&count))
	require.Equal(t, 2, count)
	_, err = db.ExecContext(ctx, "UPDATE groups SET openai_persistent_enabled=false WHERE name='existing-astra'")
	require.NoError(t, err)
	// Reapply the same SQL after an administrator changes the migrated group
	// to ensure the default only affects the first installation.
	_, err = db.ExecContext(ctx, string(script))
	require.NoError(t, err)
	var enabled bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT openai_persistent_enabled FROM groups WHERE name='existing-astra'").Scan(&enabled))
	require.False(t, enabled)
}
