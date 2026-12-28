//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/testutil/postgrescontainer"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// plugin_kv_storage_integration_test.go exercises migration 362 against legacy
// KV rows without an installation, including a retained expired record.

// TestPluginKVStorageUpgrade applies the full migration set to a clean database,
// reconstructs the previous KV schema, and runs the migration runner twice.
// Backfill must count UTF-8 keys and normalized JSONB without rewriting values.
func TestPluginKVStorageUpgrade(t *testing.T) {
	ctx := t.Context()
	db := postgrescontainer.New(t)
	_, err := db.ExecContext(ctx, `
 DROP TRIGGER plugin_kv_account_write ON plugin_kv;
 DROP TRIGGER plugin_kv_account_delete ON plugin_kv;
 DROP TRIGGER plugin_kv_account_truncate ON plugin_kv;
 DROP TABLE plugin_kv_storage;
 DELETE FROM schema_migrations WHERE filename='362_plugin_kv_storage.sql';
 INSERT INTO plugin_kv(plugin_id,collection,key,value,expires_at,version)
 VALUES ('old.plugin','a','猫','{"x":1}',NULL,12),
        ('old.plugin','b','猫','2',NOW()-INTERVAL '1 day',8),
        ('other.plugin','a','id','0',NULL,7);`)
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	_, err = db.ExecContext(ctx, `UPDATE plugin_kv_storage SET max_bytes=10737418240,max_keys=6000000 WHERE plugin_id='old.plugin'`)
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations WHERE filename='362_plugin_kv_storage.sql'`).Scan(&count))
	require.Equal(t, 1, count)
	var keys, size, maxKeys, maxBytes int64
	read := func() {
		t.Helper()
		require.NoError(t, db.QueryRowContext(ctx, `SELECT used_keys,used_bytes,max_keys,max_bytes FROM plugin_kv_storage WHERE plugin_id='old.plugin'`).Scan(&keys, &size, &maxKeys, &maxBytes))
		require.Equal(t, int64(6_000_000), maxKeys)
		require.Equal(t, int64(10<<30), maxBytes)
	}
	read()
	require.Equal(t, int64(2), keys)
	require.Equal(t, int64(15), size)
	_, err = db.ExecContext(ctx, `UPDATE plugin_kv SET value='100' WHERE plugin_id='old.plugin' AND collection='b';
 DELETE FROM plugin_kv WHERE plugin_id='old.plugin' AND version=12;`)
	require.NoError(t, err)
	read()
	require.Equal(t, int64(1), keys)
	require.Equal(t, int64(6), size)
	_, err = db.ExecContext(ctx, "TRUNCATE plugin_kv")
	require.NoError(t, err)
	read()
	require.Zero(t, keys)
	require.Zero(t, size)
}
