//go:build integration

package migrations_test

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// TestOpsAttemptsUpgrade exercises the previous writer on both sides of an
// upgrade and verifies that each source contributes exactly one switch.
func TestOpsAttemptsUpgrade(t *testing.T) {
	db, _ := newUsagePerformanceMigrationDB(t)
	ctx := t.Context()
	previous := fstest.MapFS{}
	entries, err := migrations.FS.ReadDir(".")
	require.NoError(t, err)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name >= "357_" {
			continue
		}
		data, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)
		previous[name] = &fstest.MapFile{Data: data}
	}
	require.NoError(t, postgres.ApplyMigrations(ctx, db, previous))
	const legacy = `INSERT INTO ops_error_logs(request_id,error_phase,error_type,status_code,upstream_errors)
 VALUES ($1,'upstream','upstream_error',200,'[{"kind":"failover","upstream_status_code":429}]')`
	_, err = db.ExecContext(ctx, legacy, "before")
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	_, err = db.ExecContext(ctx, `
 INSERT INTO ops_error_logs(request_id,error_phase,error_type,status_code,client_status_code,upstream_status_code,upstream_event_status_code,has_attempts,upstream_errors)
 VALUES ('new','upstream','invalid_request_error',422,200,200,413,true,'[{"kind":"failover"}]');
 INSERT INTO ops_upstream_attempts(request_id,error_phase,error_type,attempt_number,recovery_action) VALUES
 ('new','upstream','failover',1,'retry'),('new','upstream','failover',2,'switch');`)
	require.NoError(t, err)
	// Roll back only the application. Its previous schema set must still
	// validate, and old queries must see the unchanged wire and logical fields.
	require.NoError(t, postgres.ApplyMigrations(ctx, db, previous))
	var logical, wire int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT status_code, client_status_code FROM ops_error_logs WHERE request_id='new'").Scan(&logical, &wire))
	require.Equal(t, 422, logical)
	require.Equal(t, 200, wire)
	_, err = db.ExecContext(ctx, legacy, "after")
	require.NoError(t, err)
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	var unknown, uniqueIDs, rows, switches int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE upstream_event_status_code IS NULL AND attempt_number IS NULL), COUNT(DISTINCT id), COUNT(*), (SELECT count(*) FROM ops_provider_switches) FROM ops_error_observations`).Scan(&unknown, &uniqueIDs, &rows, &switches))
	require.Equal(t, 2, unknown)
	require.Equal(t, 5, rows)
	require.Equal(t, rows, uniqueIDs)
	require.Equal(t, 3, switches)
}
