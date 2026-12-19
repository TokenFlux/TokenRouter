package rediscache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// OpenAI API Key failures count events within a sliding Redis window.
// These isolated Redis cases cover openai_apikey_health_cache.go.

// TestOpenAIAPIKeyHealthCacheTripsWithinRollingWindow records three failures
// inside a one-minute window with a threshold of three. Counts increase one
// at a time and only the third call reports a trip.
func TestOpenAIAPIKeyHealthCacheTripsWithinRollingWindow(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	// Close the client after observing the threshold result, leaving RunT to
	// remove this fixture's rolling-window and sequence keys with its isolated server.
	t.Cleanup(func() { _ = client.Close() })
	store := NewOpenAIAPIKeyHealthCache(client)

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
	store := NewOpenAIAPIKeyHealthCache(client)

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
