package notification

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// delivery_cleanup_test.go verifies batched expiration and cancellation behavior
// for notification email delivery tracking cleanup.

// stubExpiredSettingDeleter scripts sequential batch deletion counts and errors.
type stubExpiredSettingDeleter struct {
	results []int64   // scripted deleted counts returned per call
	errAt   int       // 1-based call index returning err (0 disables)
	err     error     // error returned when errAt is reached
	calls   int       // observed invocation count
	prefix  string    // last observed prefix
	cutoff  time.Time // last observed cutoff
	limit   int       // last observed batch limit
}

// DeleteExpiredByPrefix records arguments and returns the next scripted result.
func (s *stubExpiredSettingDeleter) DeleteExpiredByPrefix(_ context.Context, prefix string, cutoff time.Time, limit int) (int64, error) {
	s.calls++
	s.prefix = prefix
	s.cutoff = cutoff
	s.limit = limit
	if s.errAt > 0 && s.calls == s.errAt {
		return 0, s.err
	}
	if s.calls-1 < len(s.results) {
		return s.results[s.calls-1], nil
	}
	return 0, nil
}

// TestCleanupExpiredDeliveriesDrainsBatches checks that cleanup loops across
// full batches and stops once a partial batch is returned.
func TestCleanupExpiredDeliveriesDrainsBatches(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	store := &stubExpiredSettingDeleter{results: []int64{100, 100, 35}}
	deleted, err := CleanupExpiredDeliveries(t.Context(), store, now, 30*24*time.Hour, 100)
	require.NoError(t, err)
	require.Equal(t, int64(235), deleted)
	require.Equal(t, 3, store.calls)
	require.Equal(t, notificationEmailDeliveryKeyPrefix, store.prefix)
	require.Equal(t, now.Add(-30*24*time.Hour), store.cutoff)
	require.Equal(t, 100, store.limit)
}

// TestCleanupExpiredDeliveriesDefaultsAndErrors checks nil-store safety,
// package default retention/batch size, and partial-total reporting on errors.
func TestCleanupExpiredDeliveriesDefaultsAndErrors(t *testing.T) {
	deleted, err := CleanupExpiredDeliveries(t.Context(), nil, time.Time{}, 0, 0)
	require.NoError(t, err)
	require.Zero(t, deleted)

	boom := errors.New("db timeout")
	store := &stubExpiredSettingDeleter{results: []int64{DefaultDeliveryCleanupBatchSize}, errAt: 2, err: boom}
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	deleted, err = CleanupExpiredDeliveries(t.Context(), store, now, 0, 0)
	require.ErrorIs(t, err, boom)
	require.Equal(t, int64(DefaultDeliveryCleanupBatchSize), deleted)
	require.Equal(t, now.Add(-DefaultDeliveryRetention), store.cutoff)
	require.Equal(t, DefaultDeliveryCleanupBatchSize, store.limit)
}
