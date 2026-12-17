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

var errPrompt = errors.New("prompt too long")

// Exercise request-wide exhaustion across group recovery using loop.go and executor.go.

type recoveryFixture struct {
	*responseFixture
	eligibility bool
	attempts    int
	fallback    bool
	trace       []int
	served      bool
}

func (p *recoveryFixture) Finish(served bool) { p.served = served }
func (p *recoveryFixture) TryGroupFallback(err error) (bool, bool) {
	if errors.Is(err, errPrompt) && !p.fallback {
		p.fallback = true
		return true, true
	}
	return false, false
}

func (p *recoveryFixture) Select(ids map[int64]struct{}) (Selection, error) {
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

func TestTextFallbackRecoveryDoesNotRenewBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("temporary")
		failure := Outcome{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true, StatusCode: 503}}}
		p := &recoveryFixture{responseFixture: &responseFixture{outcomes: []Outcome{failure, {Err: errPrompt}, failure}}, eligibility: true}
		start := time.Now()
		result, err := Run(Options{MaxSwitches: 2}, p)
		require.ErrorIs(t, err, scheduler.ErrNoAvailableProviders)
		require.Equal(t, 3, result.Attempts)
		require.Equal(t, []int{0, 1, 0, 0, 1}, p.trace)
		require.Equal(t, failover.SingleProviderBackoffDelay, time.Since(start))
		require.ErrorIs(t, p.selectionFailureLast, cause)
		require.Zero(t, p.completed)
		require.False(t, p.served)
	})
}

func TestTextFallbackCanServeAtBudgetLimit(t *testing.T) {
	first := errors.New("unavailable")
	failure := Outcome{Err: first, Failure: &AttemptFailure{Cause: first, Policy: &failover.FailureInfo{RetryNext: true, StatusCode: 502}}}
	for _, ok := range []bool{false, true} {
		last := failure
		if ok {
			last = Outcome{HasResult: true}
		}
		p := &recoveryFixture{responseFixture: &responseFixture{outcomes: []Outcome{failure, {Err: errPrompt}, last}}}
		result, err := Run(Options{MaxSwitches: 1}, p)
		require.Equal(t, 3, result.Attempts)
		require.Equal(t, []int{0, 1, 0}, p.trace)
		require.Equal(t, ok, p.served)
		require.Equal(t, ok, err == nil)
		require.Equal(t, ok, p.completed == 1)
		require.Equal(t, 1, p.switched)
	}
}
