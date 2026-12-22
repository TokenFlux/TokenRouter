//go:build integration

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// TestAPICostGuardMigration preserves explicit settings and their timestamps.
// Existing destination values win and unrelated keys must survive a retry.
func TestAPICostGuardMigration(t *testing.T) {
	ctx := t.Context()
	tx := historicalTx(t, "354_")
	migration, err := migrations.FS.ReadFile("354_api_cost_guard_settings.sql")
	require.NoError(t, err)
	exec := func(sql string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, sql)
		require.NoError(t, err)
	}
	exec("DELETE FROM settings WHERE key LIKE '%cost_guard%'")
	exec(string(migration))
	exec(`INSERT INTO settings (key,value,updated_at) VALUES
 ('chat_cost_guard_enabled','false','2026-01-01Z'),
 ('chat_cost_guard_max_request_cost','19','2026-01-01Z'),
 ('api_cost_guard_max_request_cost','0','2026-01-02Z'),
 ('chat_cost_guard_estimate_multiplier','1.2345','2026-01-01Z'),
 ('chat_cost_guard_overdraft_tolerance','0','2026-01-01Z'),
 ('chat_cost_guard_custom','keep','2026-01-02Z')`)
	exec(string(migration))
	exec(string(migration))
	var got string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT string_agg(key||'='||value||'@'||to_char(updated_at AT TIME ZONE 'UTC','DD'),',' ORDER BY key)
 FROM settings WHERE key LIKE '%cost_guard%'`).Scan(&got))
	require.Equal(t, "api_cost_guard_enabled=false@01,api_cost_guard_estimate_multiplier=1.2345@01,api_cost_guard_max_request_cost=0@02,api_cost_guard_overdraft_tolerance=0@01,chat_cost_guard_custom=keep@02", got)
}
