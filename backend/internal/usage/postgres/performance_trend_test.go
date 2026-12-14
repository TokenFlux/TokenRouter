package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// TestPerformanceTrendRetryDiscardsPartialRows simulates a late error after
// one rolled bucket. The full raw read is the only result that may escape.
func TestPerformanceTrendRetryDiscardsPartialRows(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &Store{sql: db, preAggregation: preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true},
	})}
	start := time.Date(2026, 10, 5, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	columns := []string{"bucket", "ttft", "ttft_count", "duration", "duration_count", "tps", "tps_count"}
	mock.ExpectQuery("SELECT live_watermark, coverage_start, performance_coverage_start").
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"watermark", "coverage", "performance", "retained"}).AddRow(end, start, start, start))
	mock.ExpectQuery("(?s)FROM usage_analytics_hourly.*UNION ALL").
		WillReturnRows(sqlmock.NewRows(columns).
			AddRow("2026-10-05 00:00", 123, 1, 1000, 1, 9, 1).
			AddRow("2026-10-05 01:00", 100, 1, 2000, 1, 5, 1).
			RowError(1, errors.New("rollup read failed")))
	mock.ExpectQuery("(?s)FROM usage_logs WHERE created_at >= .*created_at < ").
		WithArgs(start, end, "UTC").
		WillReturnRows(sqlmock.NewRows(columns).AddRow("2026-10-05 01:00", nil, 0, 1234, 1, nil, 0))
	result, err := repo.GetPerformanceTrend(t.Context(), usage.PerformanceTrendQuery{
		Filters:     usage.UsageLogFilters{StartTime: &start, EndTime: &end},
		Granularity: "hour", Timezone: "UTC",
	})
	require.NoError(t, err)
	require.Len(t, result.Points, 1)
	require.Equal(t, "2026-10-05 01:00", result.Points[0].Bucket)
	require.Nil(t, result.Points[0].AvgTPS)
	require.Equal(t, 1234.0, *result.Points[0].AvgDurationMs)
	require.NoError(t, mock.ExpectationsWereMet())
}
