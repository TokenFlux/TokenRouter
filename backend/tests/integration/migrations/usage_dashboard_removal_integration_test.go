//go:build integration

package migrations_test

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/backup"
	backupstore "github.com/TokenFlux/TokenRouter/internal/backup/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/usage"
	usagepg "github.com/TokenFlux/TokenRouter/internal/usage/postgres"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// defaultBackupSettings selects the application's default table exclusions.
type defaultBackupSettings struct{ backup.SettingRepository }

func (defaultBackupSettings) GetValue(context.Context, string) (string, error) { return "", nil }

// TestUsageDashboardRemoval runs the real migration runner and PostgreSQL
// clients against a disposable pre-upgrade database. A dependent view must
// block removal rather than being dropped by a cascading migration.
func TestUsageDashboardRemoval(t *testing.T) {
	ctx := t.Context()
	db, dsn := historicalDB(t, "360_")
	port, err := strconv.Atoi(dsn.Port())
	require.NoError(t, err)
	password, _ := dsn.User.Password()
	dumper := backupstore.NewPgDumper(backupstore.DatabaseOptions{Host: dsn.Hostname(), Port: port, User: dsn.User.Username(), Password: password, DBName: dsn.Path[1:], SSLMode: "disable"})
	dump := func(exclude ...string) []byte {
		t.Helper()
		r, err := dumper.Dump(ctx, backup.BackupDumpOptions{ExcludeTableData: exclude})
		require.NoError(t, err)
		data, err := io.ReadAll(r)
		require.NoError(t, r.Close())
		require.NoError(t, err)
		return data
	}
	exec := func(q string) {
		t.Helper()
		_, err := db.ExecContext(ctx, q)
		require.NoError(t, err)
	}
	check := func(q string, want int) {
		t.Helper()
		var got int
		require.NoError(t, db.QueryRowContext(ctx, q).Scan(&got))
		require.Equal(t, want, got, q)
	}
	exec(`
          INSERT INTO users(id,email,password_hash,balance) VALUES (501,'rollups@example.invalid','fixture',42);
          INSERT INTO api_keys(id,user_id,name,key) VALUES (501,501,'rollups','sk-rollups');
          INSERT INTO providers(id,name,platform,type) VALUES (501,'rollups','openai','apikey');
          INSERT INTO usage_logs(id,user_id,billing_user_id,api_key_id,provider_id,model,request_id,actual_cost)
          VALUES(501,501,501,501,501,'test','rollups',1.2345);
          INSERT INTO billing_usage_entries(usage_log_id,user_id,api_key_id,billing_type,delta_usd)
          VALUES(501,501,501,0,1.2345);
          INSERT INTO usage_dashboard_daily(bucket_date,total_requests) VALUES ('2026-01-01',123);
          INSERT INTO usage_analytics_daily(bucket_date,user_id,billing_user_id,api_key_id,total_requests)
          VALUES ('2026-01-02',1,1,1,7);
          UPDATE usage_analytics_aggregation_state SET live_watermark='2026-01-03 12:00Z', coverage_start='2026-01-02 01:00Z' WHERE id=1;`)
	before := dump()
	const countOld = "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND tablename LIKE 'usage\\_dashboard\\_%'"
	const countMigration = "SELECT count(*) FROM schema_migrations WHERE filename='360_drop_usage_dashboard_rollups.sql'"
	const intact = "SELECT count(*) FROM usage_analytics_daily d CROSS JOIN usage_analytics_aggregation_state s WHERE d.total_requests=7 AND s.live_watermark='2026-01-03 12:00Z' AND s.coverage_start='2026-01-02 01:00Z'"
	exec("CREATE VIEW dashboard_dependency AS SELECT * FROM usage_dashboard_daily")
	var dependency *pq.Error
	require.ErrorAs(t, postgres.ApplyMigrations(ctx, db, migrations.FS), &dependency)
	require.Equal(t, "dependent_objects_still_exist", dependency.Code.Name())
	require.Contains(t, dependency.Detail, "dashboard_dependency")
	check(countOld, 5)
	check(countMigration, 0)
	exec("DROP VIEW dashboard_dependency")
	upgrade := func() {
		t.Helper()
		require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
		check(countOld, 0)
		check(countMigration, 1)
		check(intact, 1)
		check(`SELECT count(*) FROM usage_logs l JOIN billing_usage_entries e ON e.usage_log_id=l.id
         JOIN users u ON u.id=l.user_id WHERE l.id=501 AND l.actual_cost=1.2345 AND e.delta_usd=1.2345 AND u.balance=42`, 1)
	}
	upgrade()
	upgrade()
	require.NoError(t, dumper.Restore(ctx, bytes.NewReader(before)))
	check(countOld, 5)
	check(countMigration, 0)
	upgrade()
	full := dump()
	policy := backup.New(defaultBackupSettings{}, backup.Options{}, nil, nil, nil, nil, nil)
	t.Cleanup(policy.Stop)
	config, err := policy.GetContentConfig(ctx)
	require.NoError(t, err)
	withoutUsage := dump(config.ExcludedTableData...)
	require.NoError(t, dumper.Restore(ctx, bytes.NewReader(withoutUsage)))
	require.NoError(t, postgres.ApplyMigrations(ctx, db, migrations.FS))
	check("SELECT count(*) FROM usage_analytics_aggregation_state", 0)
	check("SELECT count(*) FROM usage_logs", 0)
	check("SELECT count(*) FROM users WHERE id=501 AND balance=42", 1)
	store := usagepg.NewAggregationStoreWithSQL(db)
	for range 2 {
		state, err := store.ApplyUsageAnalyticsState(ctx, usage.AnalyticsStateChange{Kind: usage.AnalyticsRunStarted, State: usage.UsageAnalyticsAggregationState{Phase: "live"}})
		require.NoError(t, err)
		require.True(t, state.LiveWatermark.Equal(time.Unix(0, 0)))
		require.Nil(t, state.CoverageStart)
	}
	check("SELECT count(*) FROM usage_analytics_aggregation_state", 1)
	require.NoError(t, dumper.Restore(ctx, bytes.NewReader(full)))
	upgrade()
}
