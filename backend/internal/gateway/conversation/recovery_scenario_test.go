package conversation

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// Exercise request-wide exhaustion across temporary candidate exhaustion using loop.go and executor.go.

type recoveryFixture struct {
	*responseFixture
	eligibility bool
	attempts    int
	trace       []int
	served      bool
}

type delayedAcquire struct{ *responseFixture }

func (p *recoveryFixture) Finish(served bool) { p.served = served }

func (p *recoveryFixture) Select(ids map[int64]struct{}, pin int64) (failover.Selection, error) {
	p.attempts++
	if p.attempts > 8 {
		panic("unexpected selection loop")
	}
	p.trace = append(p.trace, len(ids))
	if p.eligibility && len(ids) > 0 {
		return failover.Selection{}, scheduler.ErrNoAvailableProviders
	}
	return failover.Selection{Available: true, Provider: provider.ProviderSnapshot{ID: int64(p.attempts)}}, nil
}

func TestTextRecoveryDoesNotRenewBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("temporary")
		failure := Outcome{Err: cause, Failure: &failover.AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true, StatusCode: 503}}}
		p := &recoveryFixture{responseFixture: &responseFixture{outcomes: []Outcome{failure, failure}}, eligibility: true}
		start := time.Now()
		result, err := Run(Options{MaxSwitches: 2}, p)
		require.ErrorIs(t, err, scheduler.ErrNoAvailableProviders)
		require.Equal(t, 2, result.Attempts)
		require.Equal(t, []int{0, 1, 0, 1}, p.trace)
		require.Equal(t, failover.SingleProviderBackoffDelay, time.Since(start))
		require.ErrorIs(t, p.selectionFailureLast, cause)
		require.Zero(t, p.completed)
		require.False(t, p.served)
	})
}

func (p *delayedAcquire) Acquire() bool {
	if p.forwarded == 1 {
		time.Sleep(2 * time.Second)
	}
	return true
}

func TestRetryWindowExpiresInQueue(t *testing.T) {
	for _, budget := range []int{0, 1} {
		synctest.Test(t, func(t *testing.T) {
			initial := time.Now()
			e := errors.New("throttled")
			f := &failover.AttemptFailure{Cause: e, Policy: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond * 500, SameProviderRetryDeadline: initial.Add(time.Second)}}
			ports := &delayedAcquire{&responseFixture{outcomes: []Outcome{{Err: e, Failure: f}, {Completion: Completed}}}}
			out, err := Run(Options{MaxSwitches: budget}, ports)
			require.Equal(t, 1, ports.released)
			require.Equal(t, 1+budget, out.Attempts)
			require.Equal(t, budget, ports.switched)
			if budget == 0 {
				require.ErrorIs(t, err, e)
				require.Equal(t, 1, ports.exhausted)
				require.Zero(t, ports.completed)
			} else {
				require.NoError(t, err)
				require.Equal(t, int64(2), out.Provider.ID)
				require.Equal(t, 1, ports.completed)
			}
		})
	}
}
