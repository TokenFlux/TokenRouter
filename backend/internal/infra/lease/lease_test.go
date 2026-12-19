package lease

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// lease_test.go verifies singleton lease admission, contention, fallback
// policies, and detached release context handling.

type stubLeaderLocker struct {
	mu                sync.Mutex
	owners            map[string]string
	acquireErr        error
	releaseErr        error
	lastReleaseCtx    context.Context
	lastReleaseCtxErr error
	lastReleaseKey    string
	lastReleaseOwn    string
	releaseCalled     bool
	acquireCallSeen   int
}

type leaseContextKey struct{}

func (s *stubLeaderLocker) TryAcquireLeaderLock(_ context.Context, key, owner string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquireCallSeen++
	if s.acquireErr != nil {
		return false, s.acquireErr
	}
	if s.owners == nil {
		s.owners = map[string]string{}
	}
	if _, held := s.owners[key]; held {
		return false, nil
	}
	s.owners[key] = owner
	return true, nil
}

func (s *stubLeaderLocker) ReleaseLeaderLock(ctx context.Context, key, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseCalled = true
	s.lastReleaseCtx = ctx
	s.lastReleaseCtxErr = ctx.Err()
	s.lastReleaseKey = key
	s.lastReleaseOwn = owner
	if s.owners[key] == owner {
		delete(s.owners, key)
	}
	return s.releaseErr
}

func TestAcquireSingletonLease_DetachedReleaseContext(t *testing.T) {
	locker := &stubLeaderLocker{}
	baseCtx := context.WithValue(context.Background(), leaseContextKey{}, "trace-1")
	workCtx, cancel := context.WithCancel(baseCtx)

	release, ok := AcquireSingletonLease(workCtx, "k", "owner-a", time.Minute, Options{
		Leader:         locker,
		ReleaseTimeout: 5 * time.Second,
	})
	require.True(t, ok)
	require.NotNil(t, release)

	// Cancel caller work before releasing; cleanup must observe a live context
	// with a deadline and retained context values.
	cancel()
	release()

	require.True(t, locker.releaseCalled)
	require.Equal(t, "k", locker.lastReleaseKey)
	require.Equal(t, "owner-a", locker.lastReleaseOwn)
	require.NoError(t, locker.lastReleaseCtxErr)
	require.Equal(t, "trace-1", locker.lastReleaseCtx.Value(leaseContextKey{}))
	deadline, hasDeadline := locker.lastReleaseCtx.Deadline()
	require.True(t, hasDeadline)
	require.WithinDuration(t, time.Now().Add(5*time.Second), deadline, time.Second)
}

func TestAcquireSingletonLease_ContentionSkipsFallback(t *testing.T) {
	locker := &stubLeaderLocker{owners: map[string]string{"k": "owner-a"}}
	advisoryCalled := false
	contendedCalled := false

	release, ok := AcquireSingletonLease(context.Background(), "k", "owner-b", time.Minute, Options{
		Leader: locker,
		Policy: FallbackAdvisory,
		Advisory: func(context.Context, string) (func(), bool) {
			advisoryCalled = true
			return func() {}, true
		},
		OnContended: func() { contendedCalled = true },
	})
	require.False(t, ok)
	require.Nil(t, release)
	require.False(t, advisoryCalled)
	require.True(t, contendedCalled)
}

func TestAcquireSingletonLease_FallbackPolicies(t *testing.T) {
	sentinel := errors.New("redis down")

	t.Run("missing defaults fail-closed", func(t *testing.T) {
		missingCalled := false
		release, ok := AcquireSingletonLease(context.Background(), "k", "a", time.Minute, Options{
			OnLeaderMissing: func() { missingCalled = true },
		})
		require.False(t, ok)
		require.Nil(t, release)
		require.True(t, missingCalled)
	})

	t.Run("missing fail-open returns noop release", func(t *testing.T) {
		release, ok := AcquireSingletonLease(nil, "k", "a", time.Minute, Options{ //nolint:staticcheck // verify nil ctx fallback
			Policy: FailOpen,
		})
		require.True(t, ok)
		require.NotNil(t, release)
		require.NotPanics(t, release)
	})

	t.Run("error policy overrides default missing policy", func(t *testing.T) {
		var seenErr error
		locker := &stubLeaderLocker{acquireErr: sentinel}
		release, ok := AcquireSingletonLease(context.Background(), "k", "a", time.Minute, Options{
			Leader:        locker,
			MissingPolicy: FailOpen,
			ErrorPolicy:   FailClosed,
			OnLeaderError: func(err error) { seenErr = err },
		})
		require.False(t, ok)
		require.Nil(t, release)
		require.ErrorIs(t, seenErr, sentinel)
	})

	t.Run("fallback advisory without callback fails closed", func(t *testing.T) {
		release, ok := AcquireSingletonLease(context.Background(), "k", "a", time.Minute, Options{
			Policy: FallbackAdvisory,
		})
		require.False(t, ok)
		require.Nil(t, release)
	})

	t.Run("fallback advisory delegates and normalizes nil release", func(t *testing.T) {
		locker := &stubLeaderLocker{acquireErr: sentinel}
		var gotKey string
		release, ok := AcquireSingletonLease(context.Background(), "job:1", "a", time.Minute, Options{
			Leader: locker,
			Policy: FallbackAdvisory,
			Advisory: func(_ context.Context, key string) (func(), bool) {
				gotKey = key
				return nil, true
			},
		})
		require.True(t, ok)
		require.NotNil(t, release)
		require.NotPanics(t, release)
		require.Equal(t, "job:1", gotKey)
	})

	t.Run("fallback advisory refusal denies", func(t *testing.T) {
		release, ok := AcquireSingletonLease(context.Background(), "job:1", "a", time.Minute, Options{
			Policy: FallbackAdvisory,
			Advisory: func(context.Context, string) (func(), bool) {
				return nil, false
			},
		})
		require.False(t, ok)
		require.Nil(t, release)
	})
}
