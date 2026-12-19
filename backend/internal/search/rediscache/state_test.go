package rediscache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// Quota storage keys append the literal supplier identifier to a fixed prefix.
// This formatting case protects that namespace independently of Redis command
// execution, so other fixtures can seed and query the same supplier counter.

// TestQuotaRedisKey_Format formats a Brave supplier counter key without a Redis
// client. Its exact string matches the namespace used by live reservation and
// administrator reset operations.
func TestQuotaRedisKey_Format(t *testing.T) {
	key := quotaRedisKey("brave")
	require.Equal(t, "websearch:quota:brave", key)
}

// TestState_DecrementDoesNotCreateNegativeKey verifies that Decrement leaves
// missing keys absent, does not decrement counters below zero, and decrements
// positive counters while preserving their TTL.
func TestState_DecrementDoesNotCreateNegativeKey(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	state := New(rdb)
	ctx := context.Background()
	key := quotaRedisKey("brave")

	require.NoError(t, state.Decrement(ctx, "brave"))
	require.False(t, mr.Exists(key), "decrement on missing key must not create -1 key")

	require.NoError(t, mr.Set(key, "0"))
	require.NoError(t, state.Decrement(ctx, "brave"))
	val, err := mr.Get(key)
	require.NoError(t, err)
	require.Equal(t, "0", val)

	mr.Del(key)
	count, err := state.Increment(ctx, "brave", time.Minute)
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
	require.NoError(t, state.Decrement(ctx, "brave"))
	used, err := state.Usage(ctx, "brave")
	require.NoError(t, err)
	require.Equal(t, int64(0), used)
	require.Greater(t, mr.TTL(key), time.Duration(0))
}
