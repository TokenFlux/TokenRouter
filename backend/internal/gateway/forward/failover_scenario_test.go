package forward

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewaytelemetry "github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// failover_scenario_test.go checks separate counters for same-provider
// retries and provider switching. These scenarios connect failure.go's RetryFailure
// view to gateway/failover/state.go and its request-state handlers. They inspect
// actions, retained failures, and exclusions. A mock records temporary-exclusion
// requests, while the production telemetry observer can receive the state events;
// these assertions establish state behavior rather than telemetry delivery.
//
// Synthetic-clock bubbles let waits complete or receive scheduled cancellation
// without real-time sleeping. Cancellation before entry leaves checked state
// untouched, while cancellation during retry waiting follows the counter update.
// The fixtures also distinguish deadline-only allowance from a positive
// error-specific cap, and retry eligibility from the budget for provider switches.

// mockTempUnscheduler records exclusion requests for sequential failover scenario assertions.
type mockTempUnscheduler struct {
	// calls retains entries in callback order, including shared failure pointers.
	// Assertions read it after synchronous handling; the mock provides no locking.
	calls []tempUnscheduleCall
}

// tempUnscheduleCall pairs a selected provider with its recorded failure argument.
type tempUnscheduleCall struct {
	providerID int64 // excluded upstream provider
	// failoverErr retains the supplied pointer for argument checks. Later
	// mutation remains visible because the mock does not clone that failure.
	failoverErr *UpstreamFailoverError
}

// TestSameProviderRetryDelayFor checks request-transient delays from the first
// retry through the eight-second cap. Ordinary and nil failures retain the
// fixed delay, while a positive explicit delay overrides backoff.
func TestSameProviderRetryDelayFor(t *testing.T) {
	capacityErr := &UpstreamFailoverError{RequestScopedTransient: true}

	for _, tt := range []struct {
		name       string        // retry-delay case label
		retryCount int           // selected retry ordinal
		want       time.Duration // expected synthetic wait
	}{
		{name: "first retry", retryCount: 1, want: 500 * time.Millisecond},
		{name: "second retry", retryCount: 2, want: time.Second},
		{name: "third retry", retryCount: 3, want: 2 * time.Second},
		{name: "fourth retry", retryCount: 4, want: 4 * time.Second},
		{name: "fifth retry", retryCount: 5, want: 8 * time.Second},
		{name: "capped retry", retryCount: 10, want: 8 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				require.Equal(t, tt.want, failover.SameProviderRetryDelayFor(capacityErr.RetryFailure(), tt.retryCount))
			})
		})
	}

	t.Run("ordinary error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			require.Equal(t, failover.SameProviderRetryDelay, failover.SameProviderRetryDelayFor((&UpstreamFailoverError{}).RetryFailure(), 10))
		})
	})
	t.Run("nil error", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			require.Equal(t, failover.SameProviderRetryDelay, failover.SameProviderRetryDelayFor((*UpstreamFailoverError)(nil).RetryFailure(), 10))
		})
	})

	t.Run("explicit oauth delay wins", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			err := &UpstreamFailoverError{SameProviderRetryDelay: 3 * time.Second}
			require.Equal(t, 3*time.Second, failover.SameProviderRetryDelayFor(err.RetryFailure(), 1))
		})
	})
}

func TestRetryDeadlineCannotBypassPoolCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := &UpstreamFailoverError{
			RetryableOnSameProvider:   true,
			SameProviderRetryDeadline: time.Now().Add(time.Minute),
		}
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 100, 0))
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 100, failover.MaxSameProviderRetries))
		err.SameProviderRetryDeadline = time.Now().Add(-time.Second)
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 0, 100))
	})
}

// TestSameProviderRetryAllowedRequiresOptInAndDefaultsToCountLimit checks retry
// permission before ordinary count eligibility. A future deadline without
// opt-in is rejected, and the opted-in no-deadline fixture stops when its count
// reaches the supplied limit.
func TestSameProviderRetryAllowedRequiresOptInAndDefaultsToCountLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := &UpstreamFailoverError{SameProviderRetryDeadline: time.Now().Add(time.Minute)}
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 0, failover.MaxSameProviderRetries))

		err.RetryableOnSameProvider = true
		err.SameProviderRetryDeadline = time.Time{}
		require.True(t, failover.SameProviderRetryAllowed(err.RetryFailure(), failover.MaxSameProviderRetries-1, failover.MaxSameProviderRetries))
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), failover.MaxSameProviderRetries, failover.MaxSameProviderRetries))
	})
}

// TestSameProviderRetryAllowedHonorsErrorMaxBeforeDeadline combines a future
// deadline with an error-specific one-retry cap. The first retry is eligible,
// reaching that cap stops retries, and a zero caller allowance remains
// disabled.
func TestSameProviderRetryAllowedHonorsErrorMaxBeforeDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		err := &UpstreamFailoverError{
			RetryableOnSameProvider:   true,
			SameProviderRetryDeadline: time.Now().Add(time.Minute),
			SameProviderRetryMax:      1,
		}
		require.True(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 0, failover.MaxSameProviderRetries))
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 1, failover.MaxSameProviderRetries))
		require.False(t, failover.SameProviderRetryAllowed(err.RetryFailure(), 0, 0), "an explicit zero retry budget remains disabled")
	})
}

// TestEffectiveSameProviderRetryLimitHonorsErrorCapAndDisabledProvider uses an
// API-key pool with a configured count and a smaller error cap. The effective
// limit shrinks to one, while an explicitly zero pool count stays zero.
func TestEffectiveSameProviderRetryLimitHonorsErrorCapAndDisabledProvider(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &providercore.Record{Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_count": float64(3)}}
		require.Equal(t, 1, failover.EffectiveSameProviderRetryLimit((&UpstreamFailoverError{SameProviderRetryMax: 1}).RetryFailure(), provider.GetPoolModeRetryCount()))
		provider.Credentials["pool_mode_retry_count"] = float64(0)
		require.Equal(t, 0, failover.EffectiveSameProviderRetryLimit((&UpstreamFailoverError{SameProviderRetryMax: 1}).RetryFailure(), provider.GetPoolModeRetryCount()))
	})
}

// TestNewFailoverState checks positive and zero switch budgets. Each request
// must start with empty provider exclusions, fresh retry counters, and no
// retained failure.
func TestNewFailoverState(t *testing.T) {
	t.Run("初始化字段正确", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := failover.NewFailoverState[*UpstreamFailoverError](5, gatewaytelemetry.Failover)
			require.Equal(t, 5, fs.MaxSwitches)
			require.Equal(t, 0, fs.SwitchCount)
			require.NotNil(t, fs.FailedProviderIDs)
			require.Empty(t, fs.FailedProviderIDs)
			require.Nil(t, fs.LastFailoverErr)
		})
	})

	t.Run("零最大切换次数", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fs := failover.NewFailoverState[*UpstreamFailoverError](0, gatewaytelemetry.Failover)
			require.Equal(t, 0, fs.MaxSwitches)
		})
	})
}

// Each provider has its own count. The shared switch budget never resets.
func TestRecoveryIndependentProviderBudgets(t *testing.T) {
	ctx := t.Context()
	s := failover.NewFailoverState[*UpstreamFailoverError](10)
	cooldown := &mockTempUnscheduler{}
	attempts := 0
	for id := int64(1); id <= 11; id++ {
		a := failover.Recovery{ProviderID: id, RetryLimit: 3}
		for n := range 4 {
			attempts++
			f := newTestFailoverErr(429, true)
			d := s.Recover(ctx, cooldown, a, f)
			require.Same(t, f, s.LastFailoverErr)
			if n < 3 {
				require.Equal(t, failover.RetrySameProvider, d.Action)
				require.Equal(t, id, d.ProviderID)
				require.Equal(t, failover.SameProviderRetryDelay, d.Delay)
				require.NotContains(t, s.FailedProviderIDs, id)
			} else {
				if id == 11 {
					require.Equal(t, failover.Stop, d.Action)
				} else {
					require.Equal(t, failover.SwitchProvider, d.Action)
				}
				require.Contains(t, s.FailedProviderIDs, id)
				require.Equal(t, tempUnscheduleCall{id, f}, cooldown.calls[id-1])
			}
		}
	}
	require.Equal(t, 44, attempts)
	require.Equal(t, 10, s.SwitchCount)
	require.Len(t, cooldown.calls, 11)
}

func TestRecoveryReopenOnlyTemporaryFailures(t *testing.T) {
	ctx := t.Context()
	s := failover.NewFailoverState[*UpstreamFailoverError](4)
	s.Exclude(3)
	require.Equal(t, failover.Stop, s.SelectionExhausted(ctx).Action)
	for _, status := range []int{502, 503} {
		d := s.Recover(ctx, nil, failover.Recovery{ProviderID: int64(status)}, newTestFailoverErr(status, false))
		require.Equal(t, failover.SwitchProvider, d.Action)
		if status != 503 {
			require.Equal(t, failover.Stop, s.SelectionExhausted(ctx).Action)
		}
	}
	d := s.SelectionExhausted(ctx)
	require.Equal(t, failover.ReopenCandidates, d.Action)
	require.Equal(t, 2*time.Second, d.Delay)
	require.Equal(t, map[int64]struct{}{3: {}, 502: {}}, s.FailedProviderIDs)
	require.Equal(t, 2, s.SwitchCount)
	s.Recover(ctx, nil, failover.Recovery{ProviderID: 503}, newTestFailoverErr(503, false))
	require.Equal(t, failover.Stop, s.SelectionExhausted(ctx).Action)
}

func TestRecoveryDeadlineCancellationAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s := failover.NewFailoverState[*UpstreamFailoverError](2)
		a := failover.Recovery{ProviderID: 5, RetryLimit: 3}
		f := newTestFailoverErr(429, true)
		f.SameProviderRetryDeadline = time.Now().Add(time.Second)
		require.Equal(t, failover.RetrySameProvider, s.Recover(ctx, nil, a, f).Action)
		time.Sleep(600 * time.Millisecond)
		f.SameProviderRetryDeadline = time.Now().Add(time.Minute)
		require.Equal(t, failover.SwitchProvider, s.Recover(ctx, nil, a, f).Action)
		f.NextProviderAction = NextProviderStop
		require.Equal(t, failover.Stop, s.Recover(ctx, nil, a, f).Action)
		cancel()
		require.Equal(t, failover.Stop, s.Recover(ctx, nil, a, newTestFailoverErr(503, true)).Action)
		require.Same(t, f, s.LastFailoverErr)
		require.False(t, failover.SleepWithContext(ctx, time.Second))
		require.Equal(t, 1, s.SwitchCount)
	})
}

// TempUnscheduleRetryableError appends the supplied provider and failure
// pointer for later scenario assertions. Calls must be serialized with reads of
// the mock; retaining the pointer makes later failure mutation visible in
// recorded entries.
func (m *mockTempUnscheduler) TempUnscheduleRetryableError(_ context.Context, providerID int64, failoverErr *UpstreamFailoverError) {
	m.calls = append(m.calls, tempUnscheduleCall{providerID: providerID, failoverErr: failoverErr})
}

// newTestFailoverErr builds a failure fixture with source status, same-provider
// eligibility. Remaining fields keep their zero
// values, so RetryFailure uses the legacy default permitting provider
// switching.
func newTestFailoverErr(statusCode int, retryable bool) *UpstreamFailoverError {
	return &UpstreamFailoverError{
		StatusCode:              statusCode,
		RetryableOnSameProvider: retryable,
	}
}

func TestRetryAfterCannotBeShortenedToFitBudget(t *testing.T) {
	for _, tt := range []struct {
		value   string
		allowed bool
	}{{"0.75", true}, {"8", true}, {"9", false}, {"3600", false}} {
		f := &UpstreamFailoverError{StatusCode: 429, RetryableOnSameProvider: true, ResponseHeaders: map[string][]string{"Retry-After": {tt.value}}}
		require.Equal(t, tt.allowed, failover.SameProviderRetryAllowed(f.RetryFailure(), 0, 3), tt.value)
	}
}

// Reopening must leave slow, permanently blocked and expired providers excluded.
func TestReopenRespectsIndividualProviderWindows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s := failover.NewFailoverState[*UpstreamFailoverError](5)
		for i, f := range []*UpstreamFailoverError{
			{StatusCode: 503, ResponseHeaders: http.Header{"Retry-After": {"30"}}},
			{StatusCode: 503, ProviderBlocked: true, RetryableOnSameProvider: true},
			{StatusCode: 503, SameProviderRetryDeadline: time.Now().Add(time.Second)},
			{StatusCode: 503, ResponseHeaders: http.Header{"Retry-After": {"2"}}},
		} {
			d := s.Recover(ctx, nil, failover.Recovery{ProviderID: int64(i + 1), RetryLimit: 1}, f)
			require.Equal(t, failover.SwitchProvider, d.Action)
		}
		d := s.SelectionExhausted(ctx)
		require.Equal(t, failover.ReopenCandidates, d.Action)
		require.False(t, s.CanDispatch(ctx, 4))
		time.Sleep(d.Delay)
		for _, id := range []int64{1, 2, 3} {
			require.False(t, s.CanDispatch(ctx, id))
		}
		require.True(t, s.CanDispatch(ctx, 4))
		require.Equal(t, 4, s.SwitchCount)
	})
}
