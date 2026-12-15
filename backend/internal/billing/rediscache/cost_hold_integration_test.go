//go:build integration

package rediscache

import (
	"time"

	"github.com/stretchr/testify/require"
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
