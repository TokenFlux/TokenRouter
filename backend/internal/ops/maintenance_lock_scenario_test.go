package ops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/lease"
)

// maintenance_lock_scenario_test.go covers aggregation_service.go,
// cleanup_service.go, scheduled_report_service.go, and metrics_collector.go for
// shared leader-lease competition, fallback policies, and monitoring-switch
// delegation.

// leaderCacheFixture models sequential owner-specific lease claims for
// maintenance leadership tests.
type leaderCacheFixture struct {
	owners            map[string]string
	err               error
	lastReleaseCtxErr error
}

type advisoryLockerFixture struct {
	acquired bool
	calls    int
	released int
}

type countingSettingReader struct {
	value string
	calls int
}

func (c *leaderCacheFixture) Claim(_ context.Context, key, owner string, _ time.Duration) (bool, error) {
	if c.err != nil {
		return false, c.err
	}
	if _, exists := c.owners[key]; exists {
		return false, nil
	}
	c.owners[key] = owner
	return true, nil
}

func (c *leaderCacheFixture) Release(ctx context.Context, key, owner string) error {
	c.lastReleaseCtxErr = ctx.Err()
	if c.owners[key] == owner {
		delete(c.owners, key)
	}
	return nil
}

func (*leaderCacheFixture) Get(context.Context, string) (string, error)              { return "", nil }
func (*leaderCacheFixture) Put(context.Context, string, string, time.Duration) error { return nil }

func (a *advisoryLockerFixture) Acquire(context.Context, string) (func(), bool) {
	a.calls++
	if !a.acquired {
		return nil, false
	}
	return func() { a.released++ }, true
}

func (r *countingSettingReader) GetValue(context.Context, string) (string, error) {
	r.calls++
	return r.value, nil
}

// TestMaintenanceLeaderLockCompetition verifies shared Ops leader-lease
// contention, handoff, detached release, and fail-closed/advisory fallback.
func TestMaintenanceLeaderLockCompetition(t *testing.T) {
	cases := []struct {
		name string
		key  string
		opts lease.Options
	}{
		{
			name: "cleanup",
			key:  opsCleanupLeaderLockKeyDefault,
			opts: lease.Options{Policy: lease.FallbackAdvisory},
		},
		{
			name: "report",
			key:  opsScheduledReportLeaderLockKeyDefault,
			opts: lease.Options{MissingPolicy: lease.FailOpen, ErrorPolicy: lease.FailClosed},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := &leaderCacheFixture{owners: map[string]string{}}
			workCtx, cancel := context.WithCancel(t.Context())

			release, ok := acquireOpsLeaderLock(workCtx, cache, nil, tc.key, "first", time.Minute, tc.opts)
			require.True(t, ok)
			require.NotNil(t, release)

			otherRelease, ok := acquireOpsLeaderLock(t.Context(), cache, nil, tc.key, "second", time.Minute, tc.opts)
			require.False(t, ok)
			require.Nil(t, otherRelease)
			require.Len(t, cache.owners, 1)

			// Cancel the caller's context before release to verify detached cleanup.
			cancel()
			release()
			require.NoError(t, cache.lastReleaseCtxErr)

			release, ok = acquireOpsLeaderLock(t.Context(), cache, nil, tc.key, "second", time.Minute, tc.opts)
			require.True(t, ok)
			require.NotNil(t, release)
			release()
			require.Empty(t, cache.owners)

			cache.err = errors.New("cache unavailable")
			release, ok = acquireOpsLeaderLock(t.Context(), cache, nil, tc.key, "first", time.Minute, tc.opts)
			require.False(t, ok)
			require.Nil(t, release)
		})
	}
}

// TestAcquireOpsLeaderLockAdvisoryFallbackWithoutRedis ensures jobs configured
// with FallbackAdvisory (such as metrics collector and aggregation) fall back
// to the database advisory lock when Redis is absent.
func TestAcquireOpsLeaderLockAdvisoryFallbackWithoutRedis(t *testing.T) {
	adv := &advisoryLockerFixture{acquired: true}
	release, ok := acquireOpsLeaderLock(t.Context(), nil, adv, opsMetricsCollectorLeaderLockKey, "inst-1", time.Minute, lease.Options{
		Policy: lease.FallbackAdvisory,
	})
	require.True(t, ok)
	require.Equal(t, 1, adv.calls)
	release()
	require.Equal(t, 1, adv.released)
}

// TestIsOpsMonitoringEnabledDelegatesToOpsService verifies attached OpsService
// snapshots take precedence without querying SettingValueReader, while
// standalone callers still parse persisted values.
func TestIsOpsMonitoringEnabledDelegatesToOpsService(t *testing.T) {
	cfg := &Options{}
	cfg.Ops.Enabled = true
	reader := &countingSettingReader{value: "true"}

	svc := &OpsService{cfg: cfg}
	svc.runtimeSettings.Store(&opsRuntimeSettingsSnapshot{monitoringEnabled: false})

	require.False(t, isOpsMonitoringEnabled(t.Context(), cfg, svc, reader))
	require.Equal(t, 0, reader.calls)

	svc.runtimeSettings.Store(&opsRuntimeSettingsSnapshot{monitoringEnabled: true})
	require.True(t, isOpsMonitoringEnabled(t.Context(), cfg, svc, reader))
	require.Equal(t, 0, reader.calls)

	reader.value = "off"
	require.False(t, isOpsMonitoringEnabled(t.Context(), cfg, nil, reader))
	require.Equal(t, 1, reader.calls)

	cfg.Ops.Enabled = false
	require.False(t, isOpsMonitoringEnabled(t.Context(), cfg, svc, reader))
}
