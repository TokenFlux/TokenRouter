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

// Miniredis fixtures exercise grok_sessions.go both directly through
// grokSessionBackend JSON round-trip and single-use consumption and through
// NewGrokSessionStore's outage fallback boundary, where only failed remote
// writes may fall back to process-local storage.

// TestGrokSessionBackendRoundTripAndSingleUse writes and reads a JSON session
// through grokSessionBackend before claiming its consumption marker twice. It
// requires the decoded payload, one successful claim followed by rejection,
// and absence of both Redis keys after Delete removes the session.
func TestGrokSessionBackendRoundTripAndSingleUse(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	// Release the miniredis client connection pool when this unit test exits;
	// close errors after assertions do not alter the session test outcome.
	t.Cleanup(func() {
		_ = rdb.Close()
	})
	backend := &grokSessionBackend{rdb: rdb}
	ctx := context.Background()

	require.NoError(t, backend.Set(ctx, "sid", map[string]string{"state": "state"}))
	var got map[string]string
	ok, err := backend.Get(ctx, "sid", &got)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "state", got["state"])

	ok, err = backend.TryConsume(ctx, "sid")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = backend.TryConsume(ctx, "sid")
	require.NoError(t, err)
	require.False(t, ok)
	require.True(t, mr.Exists("oauth:session:xai:sid"))
	require.True(t, mr.Exists("oauth:session:xai:used:sid"))

	require.NoError(t, backend.Delete(ctx, "sid"))
	ok, err = backend.Get(ctx, "sid", &got)
	require.NoError(t, err)
	require.False(t, ok)
	require.False(t, mr.Exists("oauth:session:xai:sid"))
	require.False(t, mr.Exists("oauth:session:xai:used:sid"))
}

// TestSessionStoreRedisFallbackIsLimitedToFailedWrites removes a remotely
// saved session before shutting Redis down and writing another session. The
// first read stays missing, while the failed write supports local reads and
// exactly one local consumption in this fixture.
func TestSessionStoreRedisFallbackIsLimitedToFailedWrites(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	// Close the test-owned connection after the deferred session-store stop; cleanup
	// errors do not replace the session assertions that describe this outage scenario.
	t.Cleanup(func() { _ = client.Close() })
	store := NewGrokSessionStore(client)
	defer store.Stop()
	session := func(state string) *provider.GrokOAuthSession {
		return &provider.GrokOAuthSession{State: state, CreatedAt: time.Now()}
	}

	store.Set("remote", session("remote"))
	require.NoError(t, (&grokSessionBackend{rdb: client}).Delete(context.Background(), "remote"))
	_, ok := store.Get("remote")
	require.False(t, ok, "a remote miss must not revive the stale local copy")

	// Force the next remote write to fail after proving a remote deletion remains
	// authoritative, so the later memory read belongs specifically
	// to failed-write fallback.
	mr.Close()
	store.Set("local-only", session("local"))
	got, ok := store.Get("local-only")
	require.True(t, ok)
	require.Equal(t, "local", got.State)
	require.True(t, store.TryConsumeSession("local-only"))
	require.False(t, store.TryConsumeSession("local-only"))
}
