package text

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

func (p *recoveryFixture) Finish(served bool) { p.served = served }

func (p *recoveryFixture) Select(ids map[int64]struct{}, pin int64) (Selection, error) {
	p.attempts++
	if p.attempts > 8 {
		panic("unexpected selection loop")
	}
	p.trace = append(p.trace, len(ids))
	if p.eligibility && len(ids) > 0 {
		return Selection{}, scheduler.ErrNoAvailableProviders
	}
	return Selection{Available: true, Provider: provider.ProviderSnapshot{ID: int64(p.attempts)}}, nil
}

func TestTextRecoveryDoesNotRenewBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("temporary")
		failure := Outcome{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true, StatusCode: 503}}}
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
