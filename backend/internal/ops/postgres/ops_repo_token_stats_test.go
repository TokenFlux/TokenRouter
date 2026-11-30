package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// TestOpsRepositoryGetTokenStats_PaginationMode supplies two ranked model rows
// with a larger model total. It protects normalized platform arguments, page
// offset, nullable measurements, and returned pagination metadata.
func TestOpsRepositoryGetTokenStats_PaginationMode(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &Store{db: db}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	groupID := int64(9)

	filter := &ops.OpsTokenStatsFilter{
		TimeRange: "1d",
		StartTime: start,
		EndTime:   end,
		Platform:  " Anthropic ",
		GroupID:   &groupID,
		Page:      2,
		PageSize:  10,
	}

	rows := sqlmock.NewRows([]string{
		"model",
		"request_count",
		"avg_tokens_per_sec",
		"avg_ttft_ms",
		"total_output_tokens",
		"avg_duration_ms",
		"requests_with_first_token",
		"has_item",
		"total",
	}).
		AddRow("claude-sonnet-4", int64(20), 21.56, 120.34, int64(3000), int64(850), int64(18), true, int64(12)).
		AddRow("claude-opus-4", int64(20), 10.2, 240.0, int64(2500), int64(900), int64(20), true, int64(12))

	mock.ExpectQuery(`ORDER BY request_count DESC, model ASC\s+LIMIT \$5 OFFSET \$6[\s\S]+LEFT JOIN paged p ON TRUE`).
		WithArgs(start, end, groupID, "anthropic", 10, 10).
		WillReturnRows(rows)

	resp, err := repo.GetTokenStats(context.Background(), filter)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, int64(12), resp.Total)
	require.Equal(t, 2, resp.Page)
	require.Equal(t, 10, resp.PageSize)
	require.Nil(t, resp.TopN)
	require.Equal(t, "anthropic", resp.Platform)
	require.NotNil(t, resp.GroupID)
	require.Equal(t, groupID, *resp.GroupID)
	require.Len(t, resp.Items, 2)
	require.Equal(t, "claude-sonnet-4", resp.Items[0].Model)
	require.NotNil(t, resp.Items[0].AvgTokensPerSec)
	require.InDelta(t, 21.56, *resp.Items[0].AvgTokensPerSec, 0.0001)
	require.NotNil(t, resp.Items[0].AvgTTFTMs)
	require.InDelta(t, 120.34, *resp.Items[0].AvgTTFTMs, 0.0001)

	require.NoError(t, mock.ExpectationsWereMet())
}

// TestOpsRepositoryGetTokenStats_TopNMode supplies a leading-model limit and
// missing rate and latency measurements. It protects limit-only SQL, nil
// averages, and absent pagination metadata in that mode.
func TestOpsRepositoryGetTokenStats_TopNMode(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &Store{db: db}

	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	filter := &ops.OpsTokenStatsFilter{
		TimeRange: "1h",
		StartTime: start,
		EndTime:   end,
		TopN:      5,
	}

	rows := sqlmock.NewRows([]string{
		"model",
		"request_count",
		"avg_tokens_per_sec",
		"avg_ttft_ms",
		"total_output_tokens",
		"avg_duration_ms",
		"requests_with_first_token",
		"has_item",
		"total",
	}).
		AddRow("gpt-4o", int64(5), nil, nil, int64(0), int64(0), int64(0), true, int64(1))

	mock.ExpectQuery(`ORDER BY request_count DESC, model ASC\s+LIMIT \$3[\s\S]+LEFT JOIN paged p ON TRUE`).
		WithArgs(start, end, 5).
		WillReturnRows(rows)

	resp, err := repo.GetTokenStats(context.Background(), filter)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.TopN)
	require.Equal(t, 5, *resp.TopN)
	require.Equal(t, 0, resp.Page)
	require.Equal(t, 0, resp.PageSize)
	require.Len(t, resp.Items, 1)
	require.Nil(t, resp.Items[0].AvgTokensPerSec)
	require.Nil(t, resp.Items[0].AvgTTFTMs)

	require.NoError(t, mock.ExpectationsWereMet())
}

// TestOpsRepositoryGetTokenStats_EmptyResult supplies the left join's synthetic
// row for an empty model selection. It protects zero total, an empty Items
// slice, and retained page metadata.
func TestOpsRepositoryGetTokenStats_EmptyResult(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &Store{db: db}

	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	filter := &ops.OpsTokenStatsFilter{
		TimeRange: "30m",
		StartTime: start,
		EndTime:   end,
		Page:      1,
		PageSize:  20,
	}

	mock.ExpectQuery(`ORDER BY request_count DESC, model ASC\s+LIMIT \$3 OFFSET \$4[\s\S]+LEFT JOIN paged p ON TRUE`).
		WithArgs(start, end, 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{
			"model",
			"request_count",
			"avg_tokens_per_sec",
			"avg_ttft_ms",
			"total_output_tokens",
			"avg_duration_ms",
			"requests_with_first_token",
			"has_item",
			"total",
		}).AddRow(nil, nil, nil, nil, nil, nil, nil, false, int64(0)))

	resp, err := repo.GetTokenStats(context.Background(), filter)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, int64(0), resp.Total)
	require.Len(t, resp.Items, 0)
	require.Equal(t, 1, resp.Page)
	require.Equal(t, 20, resp.PageSize)

	require.NoError(t, mock.ExpectationsWereMet())
}

// TestOpsRepositoryGetTokenStats_ComputesLatencyExpressionsOncePerRow checks
// the generated SQL shape for GetTokenStats. It protects explicit CTE
// materialization of narrow per-row TPS and TTFT values in scoped so AVG and
// COUNT reuse ttft_ms without planner flattening.
func TestOpsRepositoryGetTokenStats_ComputesLatencyExpressionsOncePerRow(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &Store{db: db}
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	mock.ExpectQuery(`WITH scoped AS MATERIALIZED \([\s\S]+AND ul\.request_source = 'user'\s+AND ul\.user_id IS NOT NULL\s+\),\s+stats AS \([\s\S]+ROUND\(AVG\(scoped\.ttft_ms\)::numeric, 2\)::float8 AS avg_ttft_ms,[\s\S]+COUNT\(scoped\.ttft_ms\)::bigint AS requests_with_first_token[\s\S]+FROM scoped\s+GROUP BY scoped\.model`).
		WithArgs(start, end, 5).
		WillReturnRows(sqlmock.NewRows([]string{
			"model",
			"request_count",
			"avg_tokens_per_sec",
			"avg_ttft_ms",
			"total_output_tokens",
			"avg_duration_ms",
			"requests_with_first_token",
			"has_item",
			"total",
		}).AddRow(nil, nil, nil, nil, nil, nil, nil, false, int64(0)))

	resp, err := repo.GetTokenStats(context.Background(), &ops.OpsTokenStatsFilter{
		StartTime: start,
		EndTime:   end,
		TopN:      5,
	})
	require.NoError(t, err)
	require.Empty(t, resp.Items)
	require.NoError(t, mock.ExpectationsWereMet())
}
