package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// TestDashboardWindow checks that only the completed oldest partial date can
// be selected as a whole, including while publication lags bucket writes.
func TestDashboardWindow(t *testing.T) {
	midnight := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	now := midnight.Add(7*24*time.Hour + 40*time.Minute)
	oldest := sql.NullTime{Time: midnight.Add(80 * time.Minute), Valid: true}
	coverage := sql.NullTime{Time: midnight.Add(2 * time.Hour), Valid: true}
	w, ok := dashboardWindow(now, now, coverage, oldest)
	require.True(t, ok)
	require.Equal(t, coverage.Time, w.aggregateStart)
	require.Equal(t, midnight.Add(24*time.Hour), w.dailyStart)
	coverage.Time = coverage.Time.Add(-time.Hour)
	w, ok = dashboardWindow(now, now, coverage, oldest)
	require.True(t, ok)
	require.Equal(t, midnight, w.aggregateStart)
	require.Equal(t, midnight, w.dailyStart)
	require.Equal(t, now.Truncate(time.Hour), w.rawTailStart)
	_, ok = dashboardWindow(now, time.Unix(0, 0), coverage, oldest)
	require.False(t, ok)
}

// TestDashboardCalendarEdges covers a fractional midnight and the two
// occurrences of the same wall clock hour at daylight saving fallback.
func TestDashboardCalendarEdges(t *testing.T) {
	kathmandu, err := time.LoadLocation("Asia/Kathmandu")
	require.NoError(t, err)
	today := time.Date(2026, 7, 1, 0, 0, 0, 0, kathmandu)
	now := today.Add(10 * time.Hour)
	start := sql.NullTime{Time: today.AddDate(0, 0, -8).UTC().Truncate(time.Hour), Valid: true}
	w, ok := dashboardWindow(now, now, start, start)
	require.True(t, ok)
	require.Equal(t, now.UTC().Truncate(time.Hour), w.rawTailStart)
	shared, raw := dashboardTodayBoundary(w, today)
	require.True(t, raw)
	require.Equal(t, w.rawTailStart, shared)
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	for _, h := range []int{5, 6} {
		at := time.Date(2026, 11, 1, h, 30, 0, 0, time.UTC)
		require.Equal(t, at.Truncate(time.Hour), startOfLocalHour(at, ny).UTC())
	}
}

// A coverage read failure and a failed rollup must both retry exactly one
// full raw query. A canceled operation cannot start another database scan.
func TestDashboardPublicFallback(t *testing.T) {
	now := time.Date(2026, 12, 8, 15, 42, 0, 0, time.UTC)
	for _, stage := range []string{"state", "query", "disabled"} {
		t.Run(stage, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := &Store{sql: db, calendar: timezone.NewCalendar(time.UTC)}
			if stage != "disabled" {
				state := mock.ExpectQuery("SELECT live_watermark, coverage_start, source_oldest_at")
				if stage == "state" {
					state.WillReturnError(errors.New("state unavailable"))
				} else {
					state.WillReturnRows(sqlmock.NewRows([]string{"live", "coverage", "oldest"}).AddRow(now, now.Add(-72*time.Hour), now.Add(-72*time.Hour)))
					mock.ExpectQuery("WITH combined .*usage_analytics_daily").WillReturnError(errors.New("rollup unavailable"))
				}
			}
			mock.ExpectQuery("WITH scoped .* FROM usage_logs").
				WithArgs(now.Add(-48*time.Hour), now.Truncate(24*time.Hour), now.Truncate(time.Hour), now).
				WillReturnRows(sqlmock.NewRows([]string{"today", "total", "users"}).AddRow(5, 12, 2))
			stats, err := repo.GetDashboardPublicStats(t.Context(), now.Add(-48*time.Hour), now, stage != "disabled")
			require.NoError(t, err)
			require.Equal(t, &usage.DashboardPublicStats{TodayTokens: 5, TotalTokens: 12, TotalUsers: 2}, stats)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, err = repo.GetDashboardPublicStats(ctx, now.Add(-48*time.Hour), now, true)
			require.ErrorIs(t, err, context.Canceled)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
