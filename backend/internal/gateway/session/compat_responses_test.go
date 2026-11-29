package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestCompatResponses_TurnStateLifecycleAndIsolation binds opaque turn state
// across distinct provider/key/prompt keys and exercises expiration and blank
// input guards. Only matching live keys return the trimmed turn state.
func TestCompatResponses_TurnStateLifecycleAndIsolation(t *testing.T) {
	t.Parallel()

	var nilStore *CompatResponses
	require.Empty(t, nilStore.TurnState("k"))
	nilStore.BindTurnState("k", "ts")

	require.Empty(t, CompatResponseKey(1, 2, "   "))
	keyA := CompatResponseKey(1, 2, " cache-seed ")
	keyB := CompatResponseKey(1, 3, "cache-seed")
	require.NotEmpty(t, keyA)
	require.NotEqual(t, keyA, keyB)

	ttl := time.Hour
	store := &CompatResponses{TTL: func() time.Duration { return ttl }}
	store.BindTurnState(keyA, "  turn_state_1  ")
	store.BindTurnState(keyA, "   ")
	require.Equal(t, "turn_state_1", store.TurnState(keyA))
	require.Empty(t, store.TurnState(keyB))

	ttl = -time.Second
	store.BindTurnState(keyA, "turn_state_expired")
	require.Empty(t, store.TurnState(keyA))
}
