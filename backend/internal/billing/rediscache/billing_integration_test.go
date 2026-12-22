//go:build integration

package rediscache

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// BillingCacheSuite exercises billing balance operations against the embedded
// Redis container fixture.
type BillingCacheSuite struct {
	// Suite owns Redis fixture setup, context and cleanup for these cases.
	// Embedded methods remain available to establish isolated clients and assert
	// TTL bounds.
	rediscontainer.Suite // inherited Redis fixture lifecycle
}

// TestUserBalance exercises missing, stored, deducted and invalidated balance
// keys against Redis. It checks numeric values and TTL bounds before/after
// deduction; those bounds do not independently prove expiry increased relative
// to its earlier value.
func (s *BillingCacheSuite) TestUserBalance() {
	tests := []struct {
		name string // test case display name
		// fn runs this case's assertions with the freshly selected fixture client
		// and cache. The owning suite controls execution and client cleanup.
		fn func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) // supplied fixture case callback
	}{
		{
			name: "missing_key_returns_redis_nil",
			fn: func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) {
				_, err := cache.GetUserBalance(ctx, 1)
				require.ErrorIs(s.T(), err, redis.Nil, "expected redis.Nil for missing balance key")
			},
		},
		{
			name: "deduct_on_nonexistent_is_noop",
			fn: func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) {
				userID := int64(1)
				balanceKey := fmt.Sprintf("%s%d", "billing:balance:", userID)

				require.NoError(s.T(), cache.ReconcileUserBalance(ctx, userID, 1, 0), "ReconcileUserBalance should not error")

				_, err := rdb.Get(ctx, balanceKey).Result()
				require.ErrorIs(s.T(), err, redis.Nil, "expected missing key after deduct on non-existent")
			},
		},
		{
			name: "set_and_get_with_ttl",
			fn: func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) {
				userID := int64(2)
				balanceKey := fmt.Sprintf("%s%d", "billing:balance:", userID)

				require.NoError(s.T(), cache.SetUserBalance(ctx, userID, 10.5), "SetUserBalance")

				got, err := cache.GetUserBalance(ctx, userID)
				require.NoError(s.T(), err, "GetUserBalance")
				require.Equal(s.T(), 10.5, got, "balance mismatch")

				ttl, err := rdb.TTL(ctx, balanceKey).Result()
				require.NoError(s.T(), err, "TTL")
				s.AssertTTLWithin(ttl, 1*time.Second, (5 * time.Minute))
			},
		},
		{
			name: "deduct_reduces_balance",
			fn: func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) {
				userID := int64(3)

				require.NoError(s.T(), cache.SetUserBalance(ctx, userID, 10.5), "SetUserBalance")
				require.NoError(s.T(), cache.ReconcileUserBalance(ctx, userID, 10.5, 8.25), "ReconcileUserBalance")

				got, err := cache.GetUserBalance(ctx, userID)
				require.NoError(s.T(), err, "GetUserBalance after deduct")
				require.Equal(s.T(), 8.25, got, "deduct mismatch")
			},
		},
		{
			name: "invalidate_removes_key",
			fn: func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) {
				userID := int64(100)
				balanceKey := fmt.Sprintf("%s%d", "billing:balance:", userID)

				require.NoError(s.T(), cache.SetUserBalance(ctx, userID, 50.0), "SetUserBalance")

				exists, err := rdb.Exists(ctx, balanceKey).Result()
				require.NoError(s.T(), err, "Exists")
				require.Equal(s.T(), int64(1), exists, "expected balance key to exist")

				require.NoError(s.T(), cache.InvalidateUserBalance(ctx, userID), "InvalidateUserBalance")

				exists, err = rdb.Exists(ctx, balanceKey).Result()
				require.NoError(s.T(), err, "Exists after invalidate")
				require.Equal(s.T(), int64(0), exists, "expected balance key to be removed after invalidate")

				_, err = cache.GetUserBalance(ctx, userID)
				require.ErrorIs(s.T(), err, redis.Nil, "expected redis.Nil after invalidate")
			},
		},
		{
			name: "deduct_refreshes_ttl",
			fn: func(ctx context.Context, rdb *redis.Client, cache billing.BillingCache) {
				userID := int64(103)
				balanceKey := fmt.Sprintf("%s%d", "billing:balance:", userID)

				require.NoError(s.T(), cache.SetUserBalance(ctx, userID, 100.0), "SetUserBalance")

				ttl1, err := rdb.TTL(ctx, balanceKey).Result()
				require.NoError(s.T(), err, "TTL before deduct")
				s.AssertTTLWithin(ttl1, 1*time.Second, (5 * time.Minute))

				require.NoError(s.T(), cache.ReconcileUserBalance(ctx, userID, 100, 75), "ReconcileUserBalance")

				balance, err := cache.GetUserBalance(ctx, userID)
				require.NoError(s.T(), err, "GetUserBalance")
				require.Equal(s.T(), 75.0, balance, "expected balance 75.0")

				ttl2, err := rdb.TTL(ctx, balanceKey).Result()
				require.NoError(s.T(), err, "TTL after deduct")
				s.AssertTTLWithin(ttl2, 1*time.Second, (5 * time.Minute))
			},
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			rdb := s.Client(s.T())
			cache := NewBillingCache(rdb)
			ctx := context.Background()

			tt.fn(ctx, rdb, cache)
		})
	}
}

// TestReconcileUserBalance_ErrorPropagation exercises missing and stored balances
// plus an already-cancelled context. It checks no-error missing updates, the
// resulting stored amount and an error from the cancelled operation.
func (s *BillingCacheSuite) TestReconcileUserBalance_ErrorPropagation() {
	tests := []struct {
		name string // test case display name
		// fn runs this case's assertions with the freshly selected fixture client
		// and cache. The owning suite controls execution and client cleanup.
		fn        func(ctx context.Context, cache billing.BillingCache) // supplied fixture case callback
		expectErr bool                                                  // unused expected error flag
	}{
		{
			name: "key_not_exists_returns_nil",
			fn: func(ctx context.Context, cache billing.BillingCache) {
				// For a missing key, Lua returns integer zero and ReconcileUserBalance returns nil.
				err := cache.ReconcileUserBalance(ctx, 99999, 1, 0)
				require.NoError(s.T(), err, "ReconcileUserBalance on non-existent key should return nil")
			},
		},
		{
			name: "existing_key_deducts_successfully",
			fn: func(ctx context.Context, cache billing.BillingCache) {
				require.NoError(s.T(), cache.SetUserBalance(ctx, 200, 50.0))
				err := cache.ReconcileUserBalance(ctx, 200, 50, 40)
				require.NoError(s.T(), err, "ReconcileUserBalance should succeed")

				bal, err := cache.GetUserBalance(ctx, 200)
				require.NoError(s.T(), err)
				require.Equal(s.T(), 40.0, bal, "余额应为 40.0")
			},
		},
		{
			name: "cancelled_context_propagates_error",
			fn: func(ctx context.Context, cache billing.BillingCache) {
				require.NoError(s.T(), cache.SetUserBalance(ctx, 201, 50.0))

				cancelCtx, cancel := context.WithCancel(ctx)
				// Cancel before invoking the cache so this case exercises the
				// already-cancelled operation path, independently of racing a Redis
				// response.
				cancel()

				err := cache.ReconcileUserBalance(cancelCtx, 201, 50, 40)
				require.Error(s.T(), err, "cancelled context should propagate error")
			},
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			rdb := s.Client(s.T())
			cache := NewBillingCache(rdb)
			ctx := context.Background()
			tt.fn(ctx, cache)
		})
	}
}

// TestBillingCacheSuite runs the Redis-backed balance suite under integration
// setup. The embedded fixture supplies isolated clients so its balance
// mutation and cancellation cases can execute against a real server.
func TestBillingCacheSuite(t *testing.T) {
	suite.Run(t, new(BillingCacheSuite))
}
