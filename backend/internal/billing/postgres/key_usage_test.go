package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// TestAPIKeyRateLimitSQL_UsesUnifiedCalendarAnchors verifies that regular
// settlement, direct key-store increments, window resets, task reservations and
// task charges all share the calendar-aligned anchors from billing and reset
// NULL window starts to the supplied cost instead of accumulating stale totals.
func TestAPIKeyRateLimitSQL_UsesUnifiedCalendarAnchors(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	cal := timezone.NewCalendar(shanghai)

	yesterday1400 := time.Date(2026, 6, 1, 14, 0, 0, 0, shanghai)
	today0005 := time.Date(2026, 6, 2, 0, 5, 0, 0, shanghai)
	anchorsYesterday := billing.APIKeyRateLimitAnchors(yesterday1400, cal)
	anchorsToday := billing.APIKeyRateLimitAnchors(today0005, cal)

	require.True(t, time.Date(2026, 6, 1, 0, 0, 0, 0, shanghai).Equal(anchorsYesterday.DayStart))
	require.True(t, anchorsYesterday.DayStart.Equal(anchorsYesterday.WeekStart))
	require.True(t, time.Date(2026, 6, 2, 0, 0, 0, 0, shanghai).Equal(anchorsToday.DayStart))
	require.True(t, anchorsToday.DayStart.Equal(anchorsToday.WeekStart))
	// Yesterday 14:00 anchored at yesterday 00:00 expires by today 00:05.
	require.True(t, billing.IsWindowExpiredAt(&anchorsYesterday.DayStart, billing.RateLimitWindow1d, today0005))
	require.False(t, billing.IsWindowExpiredAt(&anchorsYesterday.WeekStart, billing.RateLimitWindow7d, today0005))

	// Shared SQL must reset NULL starts to $1 and must not rely on date_trunc.
	require.Contains(t, apiKeyRateLimitUsageSetSQL, "window_5h_start IS NULL OR window_5h_start + INTERVAL '5 hours' <= $3 THEN $1")
	require.Contains(t, apiKeyRateLimitUsageSetSQL, "window_1d_start IS NULL OR window_1d_start + INTERVAL '24 hours' <= $3 THEN $1")
	require.Contains(t, apiKeyRateLimitUsageSetSQL, "window_7d_start IS NULL OR window_7d_start + INTERVAL '7 days' <= $3 THEN $1")
	require.NotContains(t, apiKeyRateLimitUsageSetSQL, "date_trunc")

	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() {
		mock.ExpectClose()
		require.NoError(t, db.Close())
	}()

	ctx := context.Background()
	store := NewKeyUsageStore(nil, db)

	mock.ExpectExec("UPDATE api_keys SET").
		WithArgs(10.0, int64(42), anchorsYesterday.Now, anchorsYesterday.DayStart, anchorsYesterday.WeekStart).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, store.IncrementRateLimitUsageAt(ctx, 42, 10.0, anchorsYesterday))

	mock.ExpectExec("UPDATE api_keys SET").
		WithArgs(int64(42), anchorsToday.Now, anchorsToday.DayStart, anchorsToday.WeekStart).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, store.ResetRateLimitWindowsAt(ctx, 42, anchorsToday))

	mock.ExpectBegin()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)

	mock.ExpectExec("UPDATE api_keys SET").
		WithArgs(1.5, int64(42), anchorsToday.Now, anchorsToday.DayStart, anchorsToday.WeekStart).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, incrementUsageBillingAPIKeyRateLimit(ctx, tx, 42, 1.5, anchorsToday))

	mock.ExpectQuery("UPDATE api_keys SET").
		WithArgs(2.5, int64(42), anchorsToday.Now, anchorsToday.DayStart, anchorsToday.WeekStart, "quota_exhausted", "active").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(42)))
	require.NoError(t, reserveTaskAPIKeyAllowance(ctx, tx, 42, 2.5, anchorsToday))

	mock.ExpectExec("UPDATE api_keys SET").
		WithArgs(0.75, int64(42), anchorsToday.Now, anchorsToday.DayStart, anchorsToday.WeekStart, "quota_exhausted").
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, chargeTaskAPIKey(ctx, tx, 42, 0.75, anchorsToday))

	mock.ExpectRollback()
	require.NoError(t, tx.Rollback())
	require.NoError(t, mock.ExpectationsWereMet())
}
