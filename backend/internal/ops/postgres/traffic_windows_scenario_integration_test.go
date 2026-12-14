//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// traffic_windows_scenario_integration_test.go compares ops_repo_realtime_traffic.go,
// ops_repo_dashboard.go and ops_repo_trends.go on identical persisted traffic.

// TestTrafficWindowBoundaries covers fractional seconds, partial and idle
// intervals, persisted hourly totals and non-integral time zone offsets.
func TestTrafficWindowBoundaries(t *testing.T) {
	db := integrationDB
	ctx := t.Context()
	repo := NewOpsRepository(db)
	start := time.Date(2019, 2, 1, 0, 0, 30, 500000000, time.UTC)
	end := start.Add(time.Minute)
	var uid, kid, pid int64
	t.Cleanup(func() {
		ctx := context.Background()
		_, err := db.ExecContext(ctx, "DELETE FROM usage_logs WHERE user_id=$1", uid)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "DELETE FROM ops_error_logs WHERE request_id LIKE 'ops-window-%'")
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "DELETE FROM api_keys WHERE id=$1", kid)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "DELETE FROM providers WHERE id=$1", pid)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, "DELETE FROM users WHERE id=$1", uid)
		require.NoError(t, err)
	})
	require.NoError(t, db.QueryRowContext(ctx, "INSERT INTO users(email, password_hash) VALUES('ops-window@test.local','fixture') RETURNING id").Scan(&uid))
	require.NoError(t, db.QueryRowContext(ctx, "INSERT INTO api_keys(user_id,key,name) VALUES($1,'sk-ops-window','fixture') RETURNING id", uid).Scan(&kid))
	require.NoError(t, db.QueryRowContext(ctx, "INSERT INTO providers(name,platform,type) VALUES('ops-window','openai','apikey') RETURNING id").Scan(&pid))
	// Two groups of observations straddle a wall-clock minute. The inclusive
	// start contributes 2,950 tokens and the second group contributes 3,050.
	_, err := db.ExecContext(ctx, `
INSERT INTO usage_logs (user_id,billing_user_id,api_key_id,provider_id,request_id,platform,model,input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens,created_at)
SELECT $1,$1,$2,$3,'ops-window-'||g,'openai','gpt-5',100,100,50,
       CASE WHEN g <= 10 THEN 45 ELSE 55 END,
       $4::timestamptz + CASE WHEN g<=10 THEN interval '0' ELSE interval '30 seconds' END
FROM generate_series(1,20) g`, uid, kid, pid, start)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `
INSERT INTO ops_error_logs(request_id,error_phase,error_type,severity,status_code,created_at)
SELECT 'ops-window-error-'||g,'upstream','upstream_error','error',502,
       $1::timestamptz + CASE WHEN g <= 10 THEN interval '0' ELSE interval '30 seconds' END
FROM generate_series(1,40) g`, start)
	require.NoError(t, err)
	t.Run("minute", func(t *testing.T) {
		filter := &ops.OpsDashboardFilter{StartTime: start, EndTime: end}
		rt, err := repo.GetRealtimeTrafficSummary(ctx, filter)
		require.NoError(t, err)
		overview, err := repo.GetDashboardOverview(ctx, filter)
		require.NoError(t, err)
		require.Equal(t, rt.QPS, overview.QPS)
		require.Equal(t, rt.TPS, overview.TPS)
		require.Equal(t, 1.0, rt.QPS.Avg)
		require.Equal(t, 100.0, rt.TPS.Avg)
		require.Equal(t, rt.TPS.Avg, rt.TPS.Current)
		require.Equal(t, rt.QPS.Avg, rt.QPS.Current)
		require.Equal(t, rt.TPS.Avg, *rt.TPS.Peak)
		require.Equal(t, rt.QPS.Avg, *rt.QPS.Peak)
	})
	t.Run("end_aligned_minutes", func(t *testing.T) {
		for _, tc := range []struct {
			window             time.Duration
			current, peak, avg float64
		}{
			// The second batch is exactly on the exclusive upper bound.
			{30 * time.Second, 98.3, 98.3, 98.3},
			// Only the first 30 seconds form a partial bucket.
			{90 * time.Second, 50.8, 98.3, 66.7},
			// All traffic belongs to the previous full minute.
			{2 * time.Minute, 0, 100, 50},
		} {
			f := &ops.OpsDashboardFilter{StartTime: start, EndTime: start.Add(tc.window)}
			rt, err := repo.GetRealtimeTrafficSummary(ctx, f)
			require.NoError(t, err)
			require.Equal(t, tc.current, rt.TPS.Current)
			require.Equal(t, tc.peak, *rt.TPS.Peak)
			require.Equal(t, tc.avg, rt.TPS.Avg)
			overview, err := repo.GetDashboardOverview(ctx, f)
			require.NoError(t, err)
			require.Equal(t, rt.QPS, overview.QPS)
			require.Equal(t, rt.TPS, overview.TPS)
		}
	})
	t.Run("hourly_totals_and_raw_tail", func(t *testing.T) {
		// A covered empty hour followed by a 90.5 second raw tail. The last
		// end-aligned minute contains the entire burst, unlike a UTC minute.
		hour := start.Truncate(time.Hour).Add(-time.Hour)
		_, err := db.ExecContext(ctx, "INSERT INTO ops_metrics_hourly(bucket_start) VALUES($1)", hour)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := db.ExecContext(context.Background(), "DELETE FROM ops_metrics_hourly WHERE bucket_start=$1", hour)
			require.NoError(t, err)
		})
		f := &ops.OpsDashboardFilter{StartTime: hour, EndTime: end}
		mixed, err := repo.getDashboardOverviewPreaggregated(ctx, f)
		require.NoError(t, err)
		raw, err := repo.getDashboardOverviewRaw(ctx, f)
		require.NoError(t, err)
		require.Equal(t, raw.QPS, mixed.QPS)
		require.Equal(t, raw.TPS, mixed.TPS)
		require.Equal(t, 100.0, *mixed.TPS.Peak)
		require.Equal(t, 1.0, *mixed.QPS.Peak)
		require.Equal(t, 1.6, mixed.TPS.Avg)
	})
	t.Run("empty_tail", func(t *testing.T) {
		f := &ops.OpsDashboardFilter{StartTime: end.Add(-4 * time.Second), EndTime: end}
		rt, err := repo.GetRealtimeTrafficSummary(ctx, f)
		require.NoError(t, err)
		require.Zero(t, rt.TPS.Current)
		overview, err := repo.GetDashboardOverview(ctx, f)
		require.NoError(t, err)
		require.Zero(t, overview.QPS.Current)
		require.Zero(t, overview.TPS.Current)
	})
	t.Run("partial_edges", func(t *testing.T) {
		trend, err := repo.GetThroughputTrend(ctx, &ops.OpsDashboardFilter{StartTime: start, EndTime: end}, 60)
		require.NoError(t, err)
		require.Len(t, trend.Points, 2)
		require.True(t, trend.Points[0].Partial)
		require.True(t, trend.Points[1].Partial)
		require.Equal(t, 100.0, trend.Points[0].TPS)
		require.Equal(t, 100.0, trend.Points[1].TPS)
		require.Equal(t, 0.7, trend.Points[0].QPS)
		require.Equal(t, 1.3, trend.Points[1].QPS)
	})
	t.Run("hourly_timezone", func(t *testing.T) {
		// Keep the session setting local to one connection and restore it before
		// other tests borrow the shared pool.
		previous := db.Stats().MaxOpenConnections
		db.SetMaxOpenConns(1)
		t.Cleanup(func() {
			db.SetMaxOpenConns(previous)
		})
		_, err := db.ExecContext(ctx, "SET TIME ZONE 'Asia/Kathmandu'")
		require.NoError(t, err)
		t.Cleanup(func() {
			_, err := db.ExecContext(context.Background(), "RESET TIME ZONE")
			require.NoError(t, err)
		})
		f := &ops.OpsDashboardFilter{StartTime: start, EndTime: start.Add(48 * time.Hour)}
		trend, err := repo.GetThroughputTrend(ctx, f, 3600)
		require.NoError(t, err)
		failures, err := repo.GetErrorTrend(ctx, f, 3600)
		require.NoError(t, err)
		require.Equal(t, int64(6000), trend.Points[0].TokenConsumed)
		require.Equal(t, int64(60), trend.Points[0].RequestCount)
		require.Equal(t, int64(40), failures.Points[0].ErrorCountTotal)
	})
}
