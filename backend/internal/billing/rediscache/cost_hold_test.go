package rediscache

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// cost_hold_test.go verifies Redis reservation accounting and read-only inspection.

// TestCostHoldStoreAutoRoundingKeepsCoveredRequest exercises a fractional
// remainder after an earlier grant. A fully covered last hold must not
// require positive wallet funds when Redis rounds the stored amount down.
func TestCostHoldStoreAutoRoundingKeepsCoveredRequest(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	// Run client cleanup before the fixture shuts down its server so the
	// connection pool cannot outlive the isolated Redis instance.
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	cache := NewBillingCache(client)
	require.NoError(t, cache.SetUserBalance(ctx, 7, 0))
	eligibility := billing.NewEligibility(cache, nil, nil, func() billing.EligibilityOptions {
		return billing.EligibilityOptions{}
	}, nil)
	manager := billing.NewCostHoldManager(NewCostHoldStore(client), eligibility, 0, nil)
	now := time.Now()
	lease, err := manager.Acquire(ctx, billing.CostHoldRequest{
		PayerID:       7,
		GroupID:       5,
		RequestID:     "fraction",
		BillingMode:   billing.APIKeyBillingModeAuto,
		EstimatedCost: 1.123456784,
		Subscription: &billing.UserSubscription{
			ID:            12,
			UserID:        7,
			Plan:          &billing.SubscriptionPlan{ID: 2},
			Status:        billing.SubscriptionStatusActive,
			StartsAt:      now.Add(-time.Hour),
			ExpiresAt:     now.Add(time.Hour),
			DailyLimitUSD: new(5.0),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.True(t, server.Exists(costHoldKey("s:12")))
	lease.Release(ctx)
	require.False(t, server.Exists(costHoldKey("s:12")))
}

// TestCostHoldStoreReserveAndRelease verifies full-bucket reservation,
// concurrent accumulation, rejection with HeldBefore reporting, failover
// same-request replacement, expiration pruning, and idempotent release.
func TestCostHoldStoreReserveAndRelease(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	now := time.Unix(1_700_000_000, 0)
	store := NewCostHoldStore(rdb)
	store.now = func() time.Time { return now }

	ctx := context.Background()
	bucket := "u:42"

	// First request reserves 6.0 under a 10.0 ceiling.
	res, err := store.Reserve(ctx, bucket, "req-1", 6.0, 10.0, 5*time.Minute, false)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 6.0, res.Reserved, 1e-8)
	require.InDelta(t, 0.0, res.HeldBefore, 1e-8)

	// Second concurrent request asking for 5.0 exceeds 10.0 and reports HeldBefore=6.0.
	res, err = store.Reserve(ctx, bucket, "req-2", 5.0, 10.0, 5*time.Minute, false)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.InDelta(t, 0.0, res.Reserved, 1e-8)
	require.InDelta(t, 6.0, res.HeldBefore, 1e-8)

	// Failover re-estimation for req-1 replaces 6.0 with 8.0 instead of summing to 14.0.
	res, err = store.Reserve(ctx, bucket, "req-1", 8.0, 10.0, 5*time.Minute, false)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 8.0, res.Reserved, 1e-8)
	require.InDelta(t, 0.0, res.HeldBefore, 1e-8)

	// Second request fits within the remaining 2.0 headroom.
	res, err = store.Reserve(ctx, bucket, "req-2", 2.0, 10.0, 5*time.Minute, false)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 2.0, res.Reserved, 1e-8)
	require.InDelta(t, 8.0, res.HeldBefore, 1e-8)

	held, err := store.HeldByOthers(ctx, bucket, "req-1")
	require.NoError(t, err)
	require.Equal(t, 2.0, held)
	held, err = store.HeldByOthers(ctx, bucket, "req-2")
	require.NoError(t, err)
	require.Equal(t, 8.0, held)

	// Releasing req-1 frees 8.0 immediately and is idempotent on repeat calls.
	require.NoError(t, store.Release(ctx, bucket, "req-1"))
	require.NoError(t, store.Release(ctx, bucket, "req-1"))

	res, err = store.Reserve(ctx, bucket, "req-3", 8.0, 10.0, 5*time.Minute, false)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 2.0, res.HeldBefore, 1e-8)

	// Advancing the clock past TTL prunes stale entries inside the next Reserve call.
	now = now.Add(6 * time.Minute)
	held, err = store.HeldByOthers(ctx, bucket, "req-4")
	require.NoError(t, err)
	require.Zero(t, held)
	require.Equal(t, int64(2), rdb.HLen(ctx, costHoldKey(bucket)).Val(), "inspection must not prune expired entries")
	res, err = store.Reserve(ctx, bucket, "req-4", 10.0, 10.0, 5*time.Minute, false)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 0.0, res.HeldBefore, 1e-8)
}

// TestCostHoldStorePartialReserveAndStaleCleanup exercises partial subscription
// reservation for auto-mode spillover, verifying that remaining headroom is
// captured and a saturated bucket deletes any stale hold for the same request.
func TestCostHoldStorePartialReserveAndStaleCleanup(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	now := time.Unix(1_700_000_000, 0)
	store := NewCostHoldStore(rdb)
	store.now = func() time.Time { return now }
	ctx := context.Background()
	bucket := "s:7"

	// Request 1 takes 3.0 out of a 5.0 subscription limit.
	res, err := store.Reserve(ctx, bucket, "req-1", 3.0, 5.0, 5*time.Minute, true)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 3.0, res.Reserved, 1e-8)

	// Request 2 wants 8.0 and receives the remaining 2.0 partially.
	res, err = store.Reserve(ctx, bucket, "req-2", 8.0, 5.0, 5*time.Minute, true)
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.InDelta(t, 2.0, res.Reserved, 1e-8)
	require.InDelta(t, 3.0, res.HeldBefore, 1e-8)

	// Request 3 sees zero remaining headroom and receives Allowed=false.
	res, err = store.Reserve(ctx, bucket, "req-3", 4.0, 5.0, 5*time.Minute, true)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	require.InDelta(t, 0.0, res.Reserved, 1e-8)
	require.InDelta(t, 5.0, res.HeldBefore, 1e-8)

	// If req-1 retries when limit dropped below req-2's hold, req-1's stale entry is removed.
	res, err = store.Reserve(ctx, bucket, "req-1", 3.0, 1.0, 5*time.Minute, true)
	require.NoError(t, err)
	require.False(t, res.Allowed)
	exists, err := rdb.HExists(ctx, costHoldKey(bucket), "req-1").Result()
	require.NoError(t, err)
	require.False(t, exists)
}
