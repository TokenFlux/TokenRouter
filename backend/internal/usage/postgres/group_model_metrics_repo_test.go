package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// group_model_metrics_repo_test.go checks accumulator weighted averages,
// nil handling for zero-sample metrics, SQL expectations for group-model
// rollup rebuilding, raw head span caps, independent raw-edge timeouts, and
// raw fallback queries.

// groupModelMetricsInterceptExecutor intercepts selected QueryContext calls
// while forwarding other SQL operations to an underlying sqlExecutor. Tests use
// it to simulate lib/pq statement-cancellation errors after a child context
// deadline expires without altering production store code.
type groupModelMetricsInterceptExecutor struct {
	base    infrapostgres.Executor                                                        // fallback SQL executor
	onQuery func(ctx context.Context, query string, args ...any) (*sql.Rows, error, bool) // optional query hook
}

// ExecContext forwards write statements directly to the underlying executor.
func (e *groupModelMetricsInterceptExecutor) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return e.base.ExecContext(ctx, query, args...)
}

// QueryContext invokes onQuery when configured and delegates unhandled queries
// to the underlying executor.
func (e *groupModelMetricsInterceptExecutor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if e.onQuery != nil {
		if rows, err, handled := e.onQuery(ctx, query, args...); handled {
			return rows, err
		}
	}
	return e.base.QueryContext(ctx, query, args...)
}

// groupModelMetricsTestColumns returns the eleven result columns shared by
// group-model rollup and raw queries in test fixtures.
func groupModelMetricsTestColumns() []string {
	return []string{
		"bucket_key", "sample_count", "input_tokens", "cache_creation_tokens",
		"cache_read_tokens", "ttft_sum_ms", "ttft_sample_count",
		"tps_sum", "tps_sample_count", "duration_sum_ms", "duration_sample_count",
	}
}

// newEnabledGroupModelMetricsStore builds a Store with usage pre-aggregation
// enabled for hybrid rollup-and-edge unit tests.
func newEnabledGroupModelMetricsStore(exec infrapostgres.Executor) *Store {
	return &Store{
		sql: exec,
		preAggregation: preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
			Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
		}),
		calendar: timezone.NewCalendar(time.UTC),
	}
}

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
	require.EqualValues(t, 1100, result.Summary.TotalInputTokens)
	require.Len(t, result.Points, 2)
	require.EqualValues(t, 100, result.Points[0].TotalInputTokens)
	require.EqualValues(t, 9, result.Points[1].TTFTSampleCount)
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

// TestGetGroupModelMetricsSkipsOversizedRawHeadAndKeepsTail queries a thirty-day
// window when model-metrics backfill covers only the recent seven days. It
// verifies that the multi-day uncovered head is skipped while the rollup and
// active-hour raw tail merge cleanly.
func TestGetGroupModelMetricsSkipsOversizedRawHeadAndKeepsTail(t *testing.T) {
	db, mock := newSQLMock(t)
	store := newEnabledGroupModelMetricsStore(db)
	start := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	coverage := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 12, 7, 20, 30, 0, 0, time.UTC)
	rollupEnd := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)

	mock.ExpectQuery("(?s)SELECT live_watermark, model_metrics_coverage_start").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "model_metrics_coverage_start"}).
			AddRow(watermark, coverage))
	mock.ExpectQuery("(?s)FROM usage_group_model_metrics_hourly").
		WithArgs(int64(60), sqlmock.AnyArg(), coverage, rollupEnd, "UTC").
		WillReturnRows(sqlmock.NewRows(groupModelMetricsTestColumns()).AddRow(
			"2026-12-06", int64(10), int64(200), int64(0),
			int64(800), int64(5000), int64(10),
			600.0, int64(10), int64(20000), int64(10),
		))
	mock.ExpectQuery("(?s)FROM usage_logs ul").
		WithArgs(int64(60), sqlmock.AnyArg(), rollupEnd, end, "UTC").
		WillReturnRows(sqlmock.NewRows(groupModelMetricsTestColumns()).AddRow(
			"2026-12-07", int64(2), int64(100), int64(0),
			int64(100), int64(600), int64(2),
			140.0, int64(2), int64(2000), int64(2),
		))

	result, err := store.GetGroupModelMetrics(context.Background(), usage.GroupModelMetricsQuery{
		GroupID:     60,
		Models:      []string{"gpt-6.2-sol"},
		StartTime:   start,
		EndTime:     end,
		Granularity: "day",
		Timezone:    "UTC",
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, int64(12), result.Summary.SampleCount)
	require.Len(t, result.Points, 2)
	require.Equal(t, "2026-12-06", result.Points[0].Bucket)
	require.Equal(t, "2026-12-07", result.Points[1].Bucket)
}

// TestGetGroupModelMetricsDegradesOnLibPQTimeoutAndRunsTailIndependently models
// a raw head query canceled by lib/pq with SQLSTATE 57014 after hitting its
// local timeout. It verifies that rollup metrics still return and that the raw
// tail runs under a fresh, non-expired context.
func TestGetGroupModelMetricsDegradesOnLibPQTimeoutAndRunsTailIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, mock := newSQLMock(t)
		start := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
		coverage := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
		watermark := time.Date(2026, 12, 7, 20, 30, 0, 0, time.UTC)
		rollupEnd := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
		end := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)

		mock.ExpectQuery("(?s)SELECT live_watermark, model_metrics_coverage_start").
			WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "model_metrics_coverage_start"}).
				AddRow(watermark, coverage))
		mock.ExpectQuery("(?s)FROM usage_group_model_metrics_hourly").
			WithArgs(int64(43), sqlmock.AnyArg(), coverage, rollupEnd, "UTC").
			WillReturnRows(sqlmock.NewRows(groupModelMetricsTestColumns()).AddRow(
				"2026-12-07 10:00", int64(8), int64(200), int64(0),
				int64(600), int64(4000), int64(8),
				400.0, int64(8), int64(16000), int64(8),
			))
		mock.ExpectQuery("(?s)FROM usage_logs ul").
			WithArgs(int64(43), sqlmock.AnyArg(), rollupEnd, end, "UTC").
			WillReturnRows(sqlmock.NewRows(groupModelMetricsTestColumns()).AddRow(
				"2026-12-07 20:00", int64(2), int64(50), int64(0),
				int64(150), int64(1000), int64(2),
				120.0, int64(2), int64(4000), int64(2),
			))

		rawCalls := 0
		var tailCtxErr error
		exec := &groupModelMetricsInterceptExecutor{
			base: db,
			onQuery: func(ctx context.Context, query string, _ ...any) (*sql.Rows, error, bool) {
				if !strings.Contains(query, "FROM usage_logs ul") {
					return nil, nil, false
				}
				rawCalls++
				if rawCalls == 1 {
					// Block until the head edge timeout expires, then return the
					// lib/pq statement-cancellation error that does not wrap DeadlineExceeded.
					<-ctx.Done()
					return nil, &pq.Error{Code: "57014", Message: "canceling statement due to user request"}, true
				}
				tailCtxErr = ctx.Err()
				return nil, nil, false
			},
		}
		store := newEnabledGroupModelMetricsStore(exec)

		result, err := store.GetGroupModelMetrics(context.Background(), usage.GroupModelMetricsQuery{
			GroupID:     43,
			Models:      []string{"claude-opus-4-6"},
			StartTime:   start,
			EndTime:     end,
			Granularity: "hour",
			Timezone:    "UTC",
		})
		require.NoError(t, err)
		require.NoError(t, tailCtxErr)
		require.Equal(t, 2, rawCalls)
		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, int64(10), result.Summary.SampleCount)
		require.Len(t, result.Points, 2)
		require.Equal(t, "2026-12-07 10:00", result.Points[0].Bucket)
		require.Equal(t, "2026-12-07 20:00", result.Points[1].Bucket)
	})
}

// TestGetGroupModelMetricsPropagatesParentCancelAndDatabaseErrors checks that
// caller cancellation and non-timeout database errors on raw edges still fail
// the query instead of degrading silently to partial rollup data.
func TestGetGroupModelMetricsPropagatesParentCancelAndDatabaseErrors(t *testing.T) {
	start := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	coverage := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 12, 7, 20, 30, 0, 0, time.UTC)
	rollupEnd := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)

	t.Run("parent cancel propagates", func(t *testing.T) {
		db, mock := newSQLMock(t)
		parentCtx, cancelParent := context.WithCancel(context.Background())
		defer cancelParent()

		mock.ExpectQuery("(?s)SELECT live_watermark, model_metrics_coverage_start").
			WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "model_metrics_coverage_start"}).
				AddRow(watermark, coverage))
		mock.ExpectQuery("(?s)FROM usage_group_model_metrics_hourly").
			WithArgs(int64(43), sqlmock.AnyArg(), coverage, rollupEnd, "UTC").
			WillReturnRows(sqlmock.NewRows(groupModelMetricsTestColumns()).AddRow(
				"2026-12-07 10:00", int64(4), int64(100), int64(0),
				int64(100), int64(2000), int64(4),
				200.0, int64(4), int64(8000), int64(4),
			))

		exec := &groupModelMetricsInterceptExecutor{
			base: db,
			onQuery: func(_ context.Context, query string, _ ...any) (*sql.Rows, error, bool) {
				if !strings.Contains(query, "FROM usage_logs ul") {
					return nil, nil, false
				}
				cancelParent()
				return nil, &pq.Error{Code: "57014", Message: "canceling statement due to user request"}, true
			},
		}
		store := newEnabledGroupModelMetricsStore(exec)

		_, err := store.GetGroupModelMetrics(parentCtx, usage.GroupModelMetricsQuery{
			GroupID:     43,
			Models:      []string{"claude-opus-4-6"},
			StartTime:   start,
			EndTime:     end,
			Granularity: "hour",
			Timezone:    "UTC",
		})
		require.Error(t, err)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("non-timeout database error propagates", func(t *testing.T) {
		db, mock := newSQLMock(t)
		mock.ExpectQuery("(?s)SELECT live_watermark, model_metrics_coverage_start").
			WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "model_metrics_coverage_start"}).
				AddRow(watermark, coverage))
		mock.ExpectQuery("(?s)FROM usage_group_model_metrics_hourly").
			WithArgs(int64(43), sqlmock.AnyArg(), coverage, rollupEnd, "UTC").
			WillReturnRows(sqlmock.NewRows(groupModelMetricsTestColumns()).AddRow(
				"2026-12-07 10:00", int64(4), int64(100), int64(0),
				int64(100), int64(2000), int64(4),
				200.0, int64(4), int64(8000), int64(4),
			))
		mock.ExpectQuery("(?s)FROM usage_logs ul").
			WithArgs(int64(43), sqlmock.AnyArg(), start, coverage, "UTC").
			WillReturnError(errors.New("pq: relation missing"))

		store := newEnabledGroupModelMetricsStore(db)
		_, err := store.GetGroupModelMetrics(context.Background(), usage.GroupModelMetricsQuery{
			GroupID:     43,
			Models:      []string{"claude-opus-4-6"},
			StartTime:   start,
			EndTime:     end,
			Granularity: "hour",
			Timezone:    "UTC",
		})
		require.ErrorContains(t, err, "relation missing")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// TestGroupModelMetricsWeights preserves distinct counts and cache writes after merging.
func TestGroupModelMetricsWeights(t *testing.T) {
	acc := groupModelMetricAccumulator{sampleCount: 3, inputTokens: 833, cacheCreationTokens: 5534, ttftSampleCount: 2, durationSampleCount: 3}
	acc.add(groupModelMetricAccumulator{sampleCount: 9, cacheReadTokens: 2122, ttftSampleCount: 4, tpsSampleCount: 3, durationSampleCount: 8})
	point := acc.toPoint("2026-12-16")
	require.EqualValues(t, 12, point.SampleCount)
	require.EqualValues(t, 8489, point.TotalInputTokens)
	require.EqualValues(t, 6, point.TTFTSampleCount)
	require.EqualValues(t, 3, point.TPSSampleCount)
	require.EqualValues(t, 11, point.DurationSampleCount)
	require.InDelta(t, 25, *point.AvgCacheHitRate, 0.001)
}
