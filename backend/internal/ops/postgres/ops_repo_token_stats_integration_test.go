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

// TestGetTokenStatsMaterializesScopedLatencyOncePerRow seeds streaming,
// nonstreaming, and system usage rows in PostgreSQL, verifies GetTokenStats
// top-N aggregation outputs, and inspects EXPLAIN (VERBOSE, COSTS OFF) to
// confirm scoped is materialized once per row without duplicating JSONB TTFT
// extraction in stats.
func TestGetTokenStatsMaterializesScopedLatencyOncePerRow(t *testing.T) {
	ctx := t.Context()
	start := time.Date(2043, 4, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	var userID, keyID, providerID int64
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, err := integrationDB.ExecContext(cleanupCtx,
			"DELETE FROM usage_logs WHERE created_at >= $1 AND created_at <= $2", start, end)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, "DELETE FROM api_keys WHERE id = $1", keyID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, "DELETE FROM providers WHERE id = $1", providerID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(cleanupCtx, "DELETE FROM users WHERE id = $1", userID)
		require.NoError(t, err)
	})

	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"INSERT INTO users(email, password_hash) VALUES('token-stats-mat@test.local', 'fixture') RETURNING id").Scan(&userID))
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"INSERT INTO api_keys(user_id, key, name) VALUES($1, 'sk-token-stats-mat', 'token-stats-mat') RETURNING id", userID).Scan(&keyID))
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"INSERT INTO providers(name, platform, type) VALUES('token-stats-mat-provider', 'openai', 'apikey') RETURNING id").Scan(&providerID))

	_, err := integrationDB.ExecContext(ctx, `
INSERT INTO usage_logs (
  user_id, billing_user_id, api_key_id, provider_id, request_id,
  platform, model, output_tokens, duration_ms, timings, created_at
) VALUES
  ($1, $1, $2, $3, 'ts-mat-1', 'openai', 'gpt-5', 50, 600,
   '{"upstream_stream":true,"upstream_complete":true,"usage_complete":true,"ttft_mode":"first_output","values":{"upstream_started_ms":100,"upstream_first_output_ms":220,"upstream_last_output_ms":600}}'::jsonb,
   $4),
  ($1, $1, $2, $3, 'ts-mat-2', 'openai', 'gpt-5', 200, 1000,
   '{"upstream_stream":true,"upstream_complete":true,"usage_complete":true,"ttft_mode":"first_event","values":{"upstream_started_ms":50,"upstream_first_event_ms":230,"upstream_last_output_ms":1050}}'::jsonb,
   $5),
  ($1, $1, $2, $3, 'ts-mat-3', 'openai', 'gpt-5', 30, 300, NULL, $6)`,
		userID, keyID, providerID,
		start.Add(time.Minute), start.Add(2*time.Minute), start.Add(3*time.Minute))
	require.NoError(t, err)

	// System probe row must be excluded from user token stats.
	_, err = integrationDB.ExecContext(ctx, `
INSERT INTO usage_logs (
  provider_id, request_id, request_source, system_usage,
  platform, model, output_tokens, duration_ms, created_at
) VALUES (
  $1, 'ts-mat-probe', 'group_probe', '{"parent_request_id":"parent-ts"}',
  'openai', 'gpt-5', 999, 999, $2
)`, providerID, start.Add(4*time.Minute))
	require.NoError(t, err)

	_, err = integrationDB.ExecContext(ctx, "ANALYZE usage_logs")
	require.NoError(t, err)

	filter := &ops.OpsTokenStatsFilter{
		StartTime: start,
		EndTime:   end,
		TopN:      5,
	}
	repo := NewOpsRepository(integrationDB)
	resp, err := repo.GetTokenStats(ctx, filter)
	require.NoError(t, err)
	require.Equal(t, int64(1), resp.Total)
	require.Len(t, resp.Items, 1)
	item := resp.Items[0]
	require.Equal(t, "gpt-5", item.Model)
	require.Equal(t, int64(3), item.RequestCount)
	require.Equal(t, int64(280), item.TotalOutputTokens)
	require.Equal(t, int64(633), item.AvgDurationMs)
	require.Equal(t, int64(2), item.RequestsWithFirstToken)
	require.NotNil(t, item.AvgTokensPerSec)
	require.InDelta(t, 150.0, *item.AvgTokensPerSec, 0.0001)
	require.NotNil(t, item.AvgTTFTMs)
	require.InDelta(t, 150.0, *item.AvgTTFTMs, 0.0001)

	_, querySQL, args := buildTokenStatsSQL(filter)
	rows, err := integrationDB.QueryContext(ctx, "EXPLAIN (VERBOSE, COSTS OFF, FORMAT TEXT) "+querySQL, args...)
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
	t.Logf("Global top_n=5 GetTokenStats EXPLAIN (VERBOSE, COSTS OFF, FORMAT TEXT):\n%s", plan)

	require.Contains(t, plan, "CTE scoped")
	require.Contains(t, plan, "CTE Scan on scoped")

	// Inspect CTE stats and the outer query after CTE scoped to confirm AVG and
	// COUNT consume materialized scoped.ttft_ms rather than re-evaluating timings.
	cteStatsIdx := strings.Index(plan, "CTE stats")
	require.Positive(t, cteStatsIdx)
	afterScopedRegion := plan[cteStatsIdx:]
	require.Contains(t, afterScopedRegion, "avg(scoped.ttft_ms)")
	require.Contains(t, afterScopedRegion, "count(scoped.ttft_ms)")
	require.NotContains(t, afterScopedRegion, "timings")
}
