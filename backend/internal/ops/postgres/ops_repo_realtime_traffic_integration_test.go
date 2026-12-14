//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// ops_repo_realtime_traffic_integration_test.go exercises the raw rate query on PostgreSQL.

// TestQueryTrafficRatesGlobalSevenDayUsesCoveringIndexOnlyScan seeds multi-month
// usage_logs and ops_error_logs rows, vacuums visibility maps, and runs both
// queryTrafficRates and EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) on a global
// seven-day window. It verifies exact QPS/TPS maxima, exclusion of system
// group_probe rows, and an Index Only Scan on idx_usage_logs_ranking_cover
// with zero heap fetches.
func TestQueryTrafficRatesGlobalSevenDayUsesCoveringIndexOnlyScan(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2043, 3, 1, 0, 0, 0, 0, time.UTC)
	seedStart := base.Add(-45 * 24 * time.Hour)
	seedEnd := base.Add(20 * 24 * time.Hour)
	windowStart := base
	windowEnd := base.Add(7 * 24 * time.Hour)
	peakMinute := base.Add(6*24*time.Hour + 12*time.Hour)
	errorOnlyMinute := base.Add(6*24*time.Hour + 14*time.Hour)

	var userID, keyID, providerID int64
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, err := integrationDB.ExecContext(cleanupCtx,
			"DELETE FROM usage_logs WHERE created_at >= $1 AND created_at <= $2", seedStart, seedEnd)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx,
			"DELETE FROM ops_error_logs WHERE created_at >= $1 AND created_at <= $2", seedStart, seedEnd)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, "DELETE FROM api_keys WHERE id = $1", keyID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, "DELETE FROM providers WHERE id = $1", providerID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, "DELETE FROM users WHERE id = $1", userID)
		require.NoError(t, err)
	})

	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"INSERT INTO users(email, password_hash) VALUES('peak-cover@test.local', 'fixture') RETURNING id").Scan(&userID))
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"INSERT INTO api_keys(user_id, key, name) VALUES($1, 'sk-peak-cover', 'peak-cover') RETURNING id", userID).Scan(&keyID))
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"INSERT INTO providers(name, platform, type) VALUES('peak-cover-provider', 'openai', 'apikey') RETURNING id").Scan(&providerID))

	// Seed 7,000 rows outside the 7-day window and 3,000 single-row minutes inside
	// [windowStart, windowStart + 6.25d) so the 7-day slice spans dozens of heap
	// pages and cost estimation consistently selects idx_usage_logs_ranking_cover.
	_, err := integrationDB.ExecContext(ctx, `
INSERT INTO usage_logs (
  user_id, billing_user_id, api_key_id, provider_id, request_id,
  platform, model, input_tokens, output_tokens, cache_creation_tokens,
  cache_read_tokens, actual_cost, created_at
)
SELECT
  $1, $1, $2, $3, 'peak-hist-' || g,
  'openai', 'gpt-5', 10, 20, 0, 0, 0.01,
  $4::timestamptz + (g * interval '5 minutes')
FROM generate_series(1, 7000) g`,
		userID, keyID, providerID, seedStart)
	require.NoError(t, err)

	_, err = integrationDB.ExecContext(ctx, `
INSERT INTO usage_logs (
  user_id, billing_user_id, api_key_id, provider_id, request_id,
  platform, model, input_tokens, output_tokens, cache_creation_tokens,
  cache_read_tokens, actual_cost, created_at
)
SELECT
  $1, $1, $2, $3, 'peak-win-' || g,
  'openai', 'gpt-5', 10, 20, 0, 0, 0.01,
  $4::timestamptz + (g * interval '3 minutes')
FROM generate_series(1, 3000) g`,
		userID, keyID, providerID, windowStart)
	require.NoError(t, err)

	// Insert 10 user rows in peakMinute (each 120 + 60 + 30 + 30 = 240 tokens ->
	// 2,400 tokens/min -> 40.0 TPS) plus 2 client errors (>=400) -> 12 req/min ->
	// 0.2 QPS, and 1 system group_probe row that user_id IS NOT NULL must ignore.
	_, err = integrationDB.ExecContext(ctx, `
INSERT INTO usage_logs (
  user_id, billing_user_id, api_key_id, provider_id, request_id,
  platform, model, input_tokens, output_tokens, cache_creation_tokens,
  cache_read_tokens, actual_cost, created_at
)
SELECT
  $1, $1, $2, $3, 'peak-burst-' || g,
  'openai', 'gpt-5', 120, 60, 30, 30, 0.05,
  $4::timestamptz + (g * interval '1 second')
FROM generate_series(1, 10) g`,
		userID, keyID, providerID, peakMinute)
	require.NoError(t, err)

	_, err = integrationDB.ExecContext(ctx, `
INSERT INTO usage_logs (
  provider_id, request_id, request_source, system_usage,
  platform, model, input_tokens, output_tokens, created_at
) VALUES (
  $1, 'peak-system-probe', 'group_probe', '{"parent_request_id":"parent-peak"}',
  'openai', 'gpt-5', 9000, 9000, $2
)`, providerID, peakMinute.Add(15*time.Second))
	require.NoError(t, err)

	// Pure-error minute has 18 >=400 errors (0.3 QPS > 0.2 QPS) plus one <400 row
	// that must be ignored.
	_, err = integrationDB.ExecContext(ctx, `
INSERT INTO ops_error_logs (
  request_id, error_phase, error_type, severity, status_code, created_at
)
SELECT
  'peak-err-' || g, 'upstream', 'upstream_error', 'error', 502,
  $1::timestamptz + (g * interval '1 second')
FROM generate_series(1, 18) g`,
		errorOnlyMinute)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `
INSERT INTO ops_error_logs (
  request_id, error_phase, error_type, severity, status_code, created_at
) VALUES
  ('peak-err-burst-1', 'upstream', 'upstream_error', 'error', 500, $1),
  ('peak-err-burst-2', 'upstream', 'upstream_error', 'error', 429, $1),
  ('peak-err-recovered', 'upstream', 'upstream_error', 'warn', 200, $2)`,
		peakMinute.Add(20*time.Second), errorOnlyMinute.Add(30*time.Second))
	require.NoError(t, err)

	// VACUUM (FREEZE, ANALYZE) marks heap pages all-visible across usage_logs and
	// ops_error_logs so an eligible covering index scan performs zero heap fetches.
	_, err = integrationDB.ExecContext(ctx, "VACUUM (FREEZE, ANALYZE) usage_logs, ops_error_logs")
	require.NoError(t, err)

	repo := NewOpsRepository(integrationDB)
	qps, tps, err := repo.queryTrafficRates(ctx, &ops.OpsDashboardFilter{}, windowStart, windowEnd)
	require.NoError(t, err)
	require.InDelta(t, 0.3, *qps.Peak, 0.0001)
	require.InDelta(t, 40.0, *tps.Peak, 0.0001)

	sqlText, args := buildTrafficRatesSQL(&ops.OpsDashboardFilter{}, windowStart, windowEnd)
	rows, err := integrationDB.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT) "+sqlText, args...)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()

	var lines []string
	for rows.Next() {
		var line string
		require.NoError(t, rows.Scan(&line))
		lines = append(lines, line)
	}
	require.NoError(t, rows.Err())
	plan := strings.Join(lines, "\n")
	t.Logf("Global 7d queryTrafficRates EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT):\n%s", plan)

	require.Contains(t, plan, "Index Only Scan using idx_usage_logs_ranking_cover on usage_logs")
	require.Contains(t, plan, "Heap Fetches: 0")
	require.NotContains(t, plan, "request_source")
}
