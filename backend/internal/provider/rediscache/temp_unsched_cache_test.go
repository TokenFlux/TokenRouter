package rediscache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// OpenAI API Key failures count events within a sliding Redis window, while
// the retired TempUnschedCache methods are no-ops that perform no Redis I/O.
// These isolated Redis cases cover temp_unsched_cache.go.

// newTempUnschedCacheTest returns a suspension adapter, client, and isolated
// miniredis server for one test. The test owns those handles; cleanup closes
// the client before RunT's registered server shutdown, and callers may
// advance the server clock independently.
func newTempUnschedCacheTest(t *testing.T) (provider.TempUnschedCache, *redis.Client, *miniredis.Miniredis) {
	t.Helper()

	// Give each fixture its own Redis clock and keys so advancing suspension expiry
	// or rolling-window time cannot alter another test's provider observations.
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() {
		// The fixture owns this client and closes it before RunT tears down Redis;
		// cleanup failure is ignored after the test's state assertions have completed.
		_ = client.Close()
	})

	return NewTempUnschedCache(client), client, server
}

// TestTempUnschedCacheMethodsAreNoOps checks that the retired suspension
// methods return nil without reading, writing, or deleting Redis keys.
func TestTempUnschedCacheMethodsAreNoOps(t *testing.T) {
	cache, client, _ := newTempUnschedCacheTest(t)
	ctx := context.Background()
	state := &provider.TempUnschedState{
		UntilUnix:       time.Now().Add(5 * time.Minute).Unix(),
		TriggeredAtUnix: time.Now().Unix(),
		StatusCode:      429,
		ErrorMessage:    "temporary state",
	}

	require.NoError(t, cache.SetTempUnsched(ctx, 101, state))
	require.Zero(t, client.Exists(ctx, "temp_unsched:provider:101").Val())

	require.NoError(t, client.Set(ctx, "temp_unsched:provider:101", "{invalid-json", time.Minute).Err())
	got, err := cache.GetTempUnsched(ctx, 101)
	require.NoError(t, err)
	require.Nil(t, got)
	require.NoError(t, cache.DeleteTempUnsched(ctx, 101))
	require.EqualValues(t, 1, client.Exists(ctx, "temp_unsched:provider:101").Val())
}

// TestOpenAIAPIKeyHealthCacheTripsWithinRollingWindow records three failures
// inside a one-minute window with a threshold of three. Counts increase one
// at a time and only the third call reports a trip.
func TestOpenAIAPIKeyHealthCacheTripsWithinRollingWindow(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	// Close the client after observing the threshold result, leaving RunT to
	// remove this fixture's rolling-window and sequence keys with its isolated server.
	t.Cleanup(func() { _ = client.Close() })
	store, ok := NewTempUnschedCache(client).(provider.OpenAIAPIKeyHealthCache)
	require.True(t, ok)

	ctx := context.Background()
	for attempt := 1; attempt <= 3; attempt++ {
		count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, 42, 1, 3)
		require.NoError(t, err)
		require.EqualValues(t, attempt, count)
		require.Equal(t, attempt == 3, tripped)
	}
}

// TestOpenAIAPIKeyHealthCacheDropsFailuresOutsideRollingWindow advances
// miniredis's server time beyond the first failure's one-minute window. The
// next failure starts at count one and remains below the trip threshold.
func TestOpenAIAPIKeyHealthCacheDropsFailuresOutsideRollingWindow(t *testing.T) {
	server := miniredis.RunT(t)
	now := time.Unix(1_700_000_000, 0)
	server.SetTime(now)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	// Close the connection before RunT discards this fixture's controlled server
	// clock, keeping its shifted rolling-window observation local to the test.
	t.Cleanup(func() { _ = client.Close() })
	store, ok := NewTempUnschedCache(client).(provider.OpenAIAPIKeyHealthCache)
	require.True(t, ok)

	ctx := context.Background()
	count, tripped, err := store.RecordOpenAIAPIKeyHealthFailure(ctx, 42, 1, 3)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.False(t, tripped)

	// Move server time beyond the first failure's rolling window while its key
	// remains live, making score eviction observable independently of key expiry.
	server.SetTime(now.Add(61 * time.Second))
	count, tripped, err = store.RecordOpenAIAPIKeyHealthFailure(ctx, 42, 1, 3)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	require.False(t, tripped)
}
