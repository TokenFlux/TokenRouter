package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// group_model_metrics_repo_test.go checks accumulator weighted averages,
// nil handling for zero-sample metrics, and SQL expectations for group-model
// rollup rebuilding and raw fallback queries.

// TestBuildGroupModelMetricsResultComputesWeightedAverages merges two buckets
// with different token and request weights and checks that period averages are
// weighted by underlying totals rather than unweighted bucket means.
func TestBuildGroupModelMetricsResultComputesWeightedAverages(t *testing.T) {
	buckets := map[string]groupModelMetricAccumulator{
		"2026-12-07 11:00": {
			sampleCount:         9,
			inputTokens:         100,
			cacheCreationTokens: 0,
			cacheReadTokens:     900,
			ttftSumMs:           9000,
			ttftSampleCount:     9,
			tpsSum:              540.0,
			tpsSampleCount:      9,
			durationSumMs:       18000,
			durationSampleCount: 9,
		},
		"2026-12-07 10:00": {
			sampleCount:         1,
			inputTokens:         100,
			cacheCreationTokens: 0,
			cacheReadTokens:     0,
			ttftSumMs:           200,
			ttftSampleCount:     1,
			tpsSum:              100.0,
			tpsSampleCount:      1,
			durationSumMs:       1000,
			durationSampleCount: 1,
		},
	}

	result := buildGroupModelMetricsResult(buckets)
	require.Equal(t, int64(10), result.Summary.SampleCount)
	require.Len(t, result.Points, 2)
	require.Equal(t, "2026-12-07 10:00", result.Points[0].Bucket)
	require.Equal(t, "2026-12-07 11:00", result.Points[1].Bucket)

	// Weighted TTFT: (9000 + 200) / 10 = 920.0 (unweighted mean would be 600.0).
	require.NotNil(t, result.Summary.AvgTTFTMs)
	require.InDelta(t, 920.0, *result.Summary.AvgTTFTMs, 0.01)
	// Weighted TPS: (540 + 100) / 10 = 64.0.
	require.NotNil(t, result.Summary.AvgTPS)
	require.InDelta(t, 64.0, *result.Summary.AvgTPS, 0.01)
	// Weighted cache hit rate: 900 / 1100 * 100 = 81.8%.
	require.NotNil(t, result.Summary.AvgCacheHitRate)
	require.InDelta(t, 81.8, *result.Summary.AvgCacheHitRate, 0.01)
	// Weighted duration: (18000 + 1000) / 10 = 1900.0 ms.
	require.NotNil(t, result.Summary.AvgDurationMs)
	require.InDelta(t, 1900.0, *result.Summary.AvgDurationMs, 0.01)
}

// TestGroupModelMetricAccumulatorKeepsMissingSamplesNil constructs a
// non-streaming bucket with duration observations but no TTFT, TPS, or input
// tokens, verifying absent metrics remain nil instead of zero.
func TestGroupModelMetricAccumulatorKeepsMissingSamplesNil(t *testing.T) {
	acc := groupModelMetricAccumulator{
		sampleCount:         3,
		durationSumMs:       4500,
		durationSampleCount: 3,
	}
	point := acc.toPoint("2026-12-07 10:00")
	require.Nil(t, point.AvgTTFTMs)
	require.Nil(t, point.AvgTPS)
	require.Nil(t, point.AvgCacheHitRate)
	require.NotNil(t, point.AvgDurationMs)
	require.InDelta(t, 1500.0, *point.AvgDurationMs, 0.01)
}

// TestAggregateGroupModelMetricsHourlyRangeReplacesHourlyRows verifies that
// standalone model-metrics backfill deletes affected UTC hours, inserts summed
// user-request rows, and commits atomically.
func TestAggregateGroupModelMetricsHourlyRangeReplacesHourlyRows(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := newDashboardAggregationRepositoryWithSQL(db)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM usage_group_model_metrics_hourly").
		WithArgs(start, end).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec("(?s)INSERT INTO usage_group_model_metrics_hourly").
		WithArgs(start, end).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()

	require.NoError(t, repo.AggregateGroupModelMetricsHourlyRange(context.Background(), start, end))
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetGroupModelMetricsFallsBackToRawWithoutPreAggregation verifies that a
// store without pre-aggregation queries usage_logs directly and decodes hourly
// bucket averages in the requested timezone.
func TestGetGroupModelMetricsFallsBackToRawWithoutPreAggregation(t *testing.T) {
	db, mock := newSQLMock(t)
	store := NewUsageLogRepositoryWithSQL(nil, db, timezone.NewCalendar(time.UTC))
	start := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)

	mock.ExpectQuery("(?s)FROM usage_logs ul").
		WithArgs(int64(42), sqlmock.AnyArg(), start, end, "Asia/Shanghai").
		WillReturnRows(sqlmock.NewRows([]string{
			"bucket_key", "sample_count", "input_tokens", "cache_creation_tokens",
			"cache_read_tokens", "ttft_sum_ms", "ttft_sample_count",
			"tps_sum", "tps_sample_count", "duration_sum_ms", "duration_sample_count",
		}).AddRow(
			"2026-12-07 08:00", int64(5), int64(500), int64(100),
			int64(400), int64(2500), int64(5),
			325.0, int64(5), int64(10000), int64(5),
		))

	result, err := store.GetGroupModelMetrics(context.Background(), usage.GroupModelMetricsQuery{
		GroupID:     42,
		Models:      []string{"claude-sonnet-4"},
		StartTime:   start,
		EndTime:     end,
		Granularity: "hour",
		Timezone:    "Asia/Shanghai",
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, int64(5), result.Summary.SampleCount)
	require.Len(t, result.Points, 1)
	require.Equal(t, "2026-12-07 08:00", result.Points[0].Bucket)
	require.InDelta(t, 500.0, *result.Points[0].AvgTTFTMs, 0.01)
	require.InDelta(t, 65.0, *result.Points[0].AvgTPS, 0.01)
	require.InDelta(t, 40.0, *result.Points[0].AvgCacheHitRate, 0.01)
	require.InDelta(t, 2000.0, *result.Points[0].AvgDurationMs, 0.01)
}
