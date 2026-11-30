package postgres

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
)

// TestPageAPIKeyIDsByUsageOrdersAndPaginatesInSQL checks raw and pre-aggregated
// SQL shapes, ascending/descending direction clauses, and negative or
// out-of-range offset skips for PageAPIKeyIDsByUsage.
func TestPageAPIKeyIDsByUsageOrdersAndPaginatesInSQL(t *testing.T) {
	db, mock := newSQLMock(t)

	// Out-of-bounds and negative offsets skip SQL execution and return non-nil empty slices.
	for _, badOffset := range []int{2, -1, math.MinInt} {
		empty, err := PageAPIKeyIDsByUsage(context.Background(), db, nil, []int64{10, 20}, false, 10, badOffset)
		require.NoError(t, err)
		require.NotNil(t, empty)
		require.Empty(t, empty)
	}

	mock.ExpectQuery(`(?s)FROM candidates c\s+LEFT JOIN totals t ON t\.api_key_id = c\.id\s+ORDER BY COALESCE\(t\.usage, 0\) DESC, c\.id DESC\s+LIMIT \$4 OFFSET \$5`).
		WithArgs(pq.Array([]int64{10, 20, 30}), sqlmock.AnyArg(), sqlmock.AnyArg(), 2, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(30)).AddRow(int64(20)))

	descPage, err := PageAPIKeyIDsByUsage(context.Background(), db, nil, []int64{10, 20, 30}, false, 2, 0)
	require.NoError(t, err)
	require.Equal(t, []int64{30, 20}, descPage)

	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	now := time.Date(2026, 8, 6, 14, 30, 0, 0, time.UTC)
	coverage := now.AddDate(0, 0, -40).Truncate(24 * time.Hour)
	watermark := now.Add(-5 * time.Minute)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery(`(?s)FROM usage_analytics_daily[\s\S]+ORDER BY COALESCE\(t\.usage, 0\) ASC, c\.id ASC\s+LIMIT \$11 OFFSET \$12`).
		WithArgs(
			pq.Array([]int64{10, 20, 30}),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(),
			1, 1,
		).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(20)))

	ascPage, err := pageAPIKeyIDsByUsageAt(context.Background(), db, settings, []int64{10, 20, 30}, true, 1, 1, now)
	require.NoError(t, err)
	require.Equal(t, []int64{20}, ascPage)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestPageAPIKeyIDsByUsageFallsBackToRawAcrossUncoveredUTCMidnight models UTC
// 00:02 when the live watermark remains at 23:55 of the previous day and that
// day's daily bucket is not yet materialized. It protects parity with
// ReadAPIKeyUsageTotals by falling back to raw usage_logs so key 10 (cost 9)
// precedes key 20 (cost 1) instead of sorting both keys at zero usage.
func TestPageAPIKeyIDsByUsageFallsBackToRawAcrossUncoveredUTCMidnight(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	now := time.Date(2026, 8, 6, 0, 2, 0, 0, time.UTC)
	start := now.AddDate(0, 0, -30)
	watermark := time.Date(2026, 8, 5, 23, 55, 0, 0, time.UTC)
	coverage := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery(`(?s)FROM usage_logs\s+WHERE api_key_id = ANY\(\$1\)[\s\S]+ORDER BY COALESCE\(t\.usage, 0\) DESC, c\.id DESC\s+LIMIT \$4 OFFSET \$5`).
		WithArgs(pq.Array([]int64{10, 20}), start, now, 1, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(10)))

	page, err := pageAPIKeyIDsByUsageAt(context.Background(), db, settings, []int64{10, 20}, false, 1, 0, now)
	require.NoError(t, err)
	require.Equal(t, []int64{10}, page)

	// ReadAPIKeyUsageTotals at the same fixed instant uses the identical raw
	// fallback predicate and returns matching 30-day totals.
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery(`(?s)WITH\s+totals AS \(\s*SELECT api_key_id, COALESCE\(SUM\(actual_cost\), 0\)::float8 AS usage\s+FROM usage_logs`).
		WithArgs(pq.Array([]int64{10, 20}), start, now).
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "usage"}).AddRow(int64(10), 9.0).AddRow(int64(20), 1.0))

	totals, err := readAPIKeyUsageTotalsAt(context.Background(), db, settings, []int64{10, 20}, now)
	require.NoError(t, err)
	require.Equal(t, map[int64]float64{10: 9.0, 20: 1.0}, totals)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestPrepareAPIKeyThirtyDayTotalsPlanAcrossFirstBucketWatermarkLag models
// ten-second live_watermark lag across the first UTC hour boundary in UTC and
// Asia/Kolkata alongside a stalled multi-hour lag. Eligible cases keep
// thirty-day key plans on pre-aggregated rollups plus a bounded raw tail, while
// stalled watermarks fall back to raw queries.
func TestPrepareAPIKeyThirtyDayTotalsPlanAcrossFirstBucketWatermarkLag(t *testing.T) {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	require.NoError(t, err)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	coverage := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name             string    // timezone and watermark-lag subcase label
		now              time.Time // captured thirty-day query upper bound
		watermark        time.Time // persisted live_watermark instant
		wantAnalytics    bool      // expected usedAnalytics flag
		wantRawTailStart time.Time // expected bounded raw tail start when usedAnalytics is true
	}{
		{
			name:             "kolkata_01_30_05_with_10s_lag",
			now:              time.Date(2026, 8, 7, 1, 30, 5, 0, kolkata),
			watermark:        time.Date(2026, 8, 7, 1, 29, 55, 0, kolkata).UTC(),
			wantAnalytics:    true,
			wantRawTailStart: time.Date(2026, 8, 6, 19, 0, 0, 0, time.UTC),
		},
		{
			name:             "kolkata_00_30_05_with_10s_lag",
			now:              time.Date(2026, 8, 7, 0, 30, 5, 0, kolkata),
			watermark:        time.Date(2026, 8, 7, 0, 29, 55, 0, kolkata).UTC(),
			wantAnalytics:    true,
			wantRawTailStart: time.Date(2026, 8, 6, 18, 0, 0, 0, time.UTC),
		},
		{
			name:             "utc_01_00_05_with_10s_lag",
			now:              time.Date(2026, 8, 6, 1, 0, 5, 0, time.UTC),
			watermark:        time.Date(2026, 8, 6, 0, 59, 55, 0, time.UTC),
			wantAnalytics:    true,
			wantRawTailStart: time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC),
		},
		{
			name:          "kolkata_04_30_00_with_stalled_watermark",
			now:           time.Date(2026, 8, 7, 4, 30, 0, 0, kolkata),
			watermark:     time.Date(2026, 8, 7, 1, 29, 55, 0, kolkata).UTC(),
			wantAnalytics: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
				WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(tc.watermark, coverage))

			plan := prepareAPIKeyThirtyDayTotalsPlan(context.Background(), db, settings, []int64{10, 20}, tc.now)
			require.Equal(t, tc.wantAnalytics, plan.usedAnalytics)
			if tc.wantAnalytics {
				require.Len(t, plan.args, 10)
				require.Equal(t, tc.wantRawTailStart, plan.args[4])
				require.Equal(t, tc.wantRawTailStart, plan.args[5])
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
