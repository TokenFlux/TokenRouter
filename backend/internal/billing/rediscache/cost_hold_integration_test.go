//go:build integration

package rediscache

import (
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// cost_hold_integration_test.go exercises concurrent quota inspection against Redis.

// TestCostHoldInspection verifies that reading competing wallet reservations
// neither consumes available funds nor rewrites the caller's prior hold.
func (s *BillingCacheSuite) TestCostHoldInspection() {
	t := s.T()
	ctx := t.Context()
	store := NewCostHoldStore(s.RDB)
	const bucket = "u:9"
	for id, amount := range map[string]float64{"other": 6.8, "retry": 1} {
		result, err := store.Reserve(ctx, bucket, id, amount, 10, time.Minute, false)
		require.NoError(t, err)
		require.True(t, result.Allowed)
	}
	before, err := s.RDB.HGetAll(ctx, costHoldKey(bucket)).Result()
	require.NoError(t, err)
	require.Len(t, before, 2)
	held, err := store.HeldByOthers(ctx, bucket, "retry")
	require.NoError(t, err)
	require.Equal(t, 6.8, held)
	after, err := s.RDB.HGetAll(ctx, costHoldKey(bucket)).Result()
	require.NoError(t, err)
	require.Equal(t, before, after)
}

// TestCostHoldStoreRenewal verifies renewal, stale owner fencing and the
// crash timeout independently of the Redis server's wall clock.
func (s *BillingCacheSuite) TestCostHoldStoreRenewal() {
	t := s.T()
	ctx := t.Context()
	store := NewCostHoldStore(s.RDB)
	start := time.Now()
	now := start
	store.now = func() time.Time { return now }
	const ttl = 5 * time.Minute
	reserve := func(request string, amount float64) billing.CostHoldReserveResult {
		t.Helper()
		r, err := store.Reserve(ctx, "u:1", request, amount, 10, ttl, false)
		require.NoError(t, err)
		return r
	}
	owner := func() billing.HoldIdentity {
		res := reserve("a", 8)
		require.True(t, res.Allowed)
		return billing.HoldIdentity{Bucket: "u:1", RequestID: "a", Owner: res.Owner}
	}
	old, current := owner(), owner()
	require.NotEqual(t, old.Owner, current.Owner)
	require.NoError(t, store.ReleaseOwned(ctx, old))
	now = start.Add(180 * time.Second)
	ok, err := store.Renew(ctx, []billing.HoldIdentity{old, current}, ttl)
	require.NoError(t, err)
	require.Equal(t, []bool{false, true}, ok)
	now = start.Add(301 * time.Second)
	require.False(t, reserve("b", 8).Allowed)
	amounts, err := store.HeldAmounts(ctx, []string{"u:1", "s:1"})
	require.NoError(t, err)
	require.Equal(t, []float64{8, 0}, amounts)
	now = start.Add(481 * time.Second)
	ok, err = store.Renew(ctx, []billing.HoldIdentity{current}, ttl)
	require.NoError(t, err)
	require.Equal(t, []bool{false}, ok)
	current = owner()
	require.NoError(t, store.ReleaseOwned(ctx, current))
	ok, err = store.Renew(ctx, []billing.HoldIdentity{current}, ttl)
	require.NoError(t, err)
	require.Equal(t, []bool{false}, ok)
	require.True(t, reserve("b", 8).Allowed)
}

// TestHoldReallocation preserves other owners and expiration when moving
// between grants and a wallet. A release or replacement fences a stale move.
func (s *BillingCacheSuite) TestHoldReallocation() {
	t := s.T()
	ctx := t.Context()
	store := NewCostHoldStore(s.RDB)
	now := time.Now()
	store.now = func() time.Time { return now }
	reserve := func(id string) billing.HoldIdentity {
		h, err := store.Reserve(ctx, "s:88", id, 8, 20, 5*time.Minute, false)
		require.NoError(t, err)
		require.True(t, h.Allowed)
		return billing.HoldIdentity{Bucket: "s:88", RequestID: id, Owner: h.Owner}
	}
	original := reserve("one")
	replacement := reserve("one")
	other := reserve("two")
	move := func(owner billing.HoldIdentity, want bool) {
		ok, err := store.Reallocate(ctx, []billing.HoldReplacement{{Previous: []billing.HoldIdentity{owner}, Amounts: map[string]float64{"s:88": 2, "u:88": 6}}})
		require.NoError(t, err)
		require.Equal(t, []bool{want}, ok)
	}
	now = now.Add(120 * time.Second)
	move(original, false)
	move(replacement, true)
	move(replacement, true) // retry after a missing acknowledgement
	require.NoError(t, store.ReleaseOwned(ctx, other))
	move(other, false)
	amounts, err := store.HeldAmounts(ctx, []string{"s:88", "u:88"})
	require.NoError(t, err)
	require.Equal(t, []float64{2, 6}, amounts)
	now = now.Add(181 * time.Second)
	amounts, err = store.HeldAmounts(ctx, []string{"s:88", "u:88"})
	require.NoError(t, err)
	require.Equal(t, []float64{0, 0}, amounts)
	move(replacement, false)
}
