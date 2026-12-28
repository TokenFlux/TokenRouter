package plugin

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// kvMaintenanceFixture models a finite set of expired rows.
type kvMaintenanceFixture struct {
	KVStore // unused request storage operations
	// mu protects the worker observations and configured outcomes so test calls can inspect progress while maintenance owns its goroutine.
	mu          sync.Mutex
	expireCalls int   // completed expiration batch count
	remaining   int64 // expired rows awaiting fixture cleanup
}

// KVExpire consumes at most one requested batch from the retained expired count.
func (f *kvMaintenanceFixture) KVExpire(_ context.Context, limit int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expireCalls++
	count := min(f.remaining, int64(limit))
	f.remaining -= count
	return count, nil
}

// TestKVMaintenanceIntervalsAndTerminalShutdown advances the synthetic clock through two ten-minute cleanup intervals.
// One worker runs despite repeated starts, cleanup drains bounded batches, and shutdown prevents all later scheduled work or restart.
func TestKVMaintenanceIntervalsAndTerminalShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &kvMaintenanceFixture{remaining: 2001}
		service := NewKV(store, nil)
		require.NoError(t, service.Start(t.Context()))
		t.Cleanup(func() { require.NoError(t, service.Stop(context.Background())) })
		require.NoError(t, service.Start(t.Context()))
		synctest.Wait()
		batches, remaining := store.observations()
		require.Zero(t, batches)
		require.Equal(t, int64(2001), remaining)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		batches, remaining = store.observations()
		require.Zero(t, batches)
		require.Equal(t, int64(2001), remaining)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		batches, remaining = store.observations()
		require.Equal(t, 3, batches)
		require.Zero(t, remaining)
		require.NoError(t, service.Stop(t.Context()))
		require.NoError(t, service.Start(t.Context()))
		time.Sleep(20 * time.Minute)
		synctest.Wait()
		batches, _ = store.observations()
		require.Equal(t, 3, batches)
	})
}

// observations copies worker counters so failed assertions never retain the fixture mutex.
func (f *kvMaintenanceFixture) observations() (int, int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.expireCalls, f.remaining
}
