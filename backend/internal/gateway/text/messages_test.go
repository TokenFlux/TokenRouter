package text

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// messageFixture supplies serial Messages outcomes and records loop progress,
// completion and final service evidence.
type messageFixture struct {
	// outcomes is retained as a read-only script whose entries Forward selects by
	// its invocation counter. Mutable references inside each supplied outcome
	// stay shared with the test.
	outcomes                                          []Outcome // retained ordered forwarding outcome script
	prepares, selected, forwards, completed, switches int       // attempt preparation calls, selection callback invocations, forwarding callback invocations, completion callback invocations and switch callback invocations
	// finished and served capture Finish invocation and its served argument.
	// exhausted and forcedStream capture terminal Exhausted handling and its
	// stream argument; the fixture records those separate callback pairs
	// serially.
	finished, served, exhausted, forcedStream bool // Finish callback ran, request marked served, terminal exhaustion observed and captured exhaustion stream flag
	// selectErrAt fails Select starting at the 1-based invocation count when
	// positive; retryLimit sets Selection.RetryLimit for each selected target.
	selectErrAt int             // optional 1-based Select invocation where selection fails
	selectErr   error           // error returned once selectErrAt is reached
	retryLimit  int             // per-selection same-provider retry limit
	firstFails  int             // FirstSelectionFailure invocation count
	singleRetry int             // SingleProviderRetry invocation count
	lastExhaust *AttemptFailure // failure passed to Exhausted
}

// Context returns an active background context for Messages fixture retries.
func (*messageFixture) Context() context.Context { return context.Background() }

// Begin accepts fixture lifecycle start without allocating any request
// resources.
func (*messageFixture) Begin() {}

// Finish records lifecycle completion and the supplied served decision.
func (p *messageFixture) Finish(served bool) { p.finished = true; p.served = served }

// PrepareAttempt counts fresh preparation and permits another fixture
// selection.
func (p *messageFixture) PrepareAttempt() bool { p.prepares++; return true }

// Select returns a newly numbered Anthropic candidate for each fixture
// invocation, or returns selectErr once selectErrAt is reached.
func (p *messageFixture) Select(map[int64]struct{}) (Selection, error) {
	p.selected++
	if p.selectErrAt > 0 && p.selected >= p.selectErrAt {
		return Selection{}, p.selectErr
	}
	return Selection{Provider: provider.ProviderSnapshot{ID: int64(p.selected), Platform: "anthropic"}, RetryLimit: p.retryLimit}, nil
}

// FirstSelectionFailure counts initial selection failures observed by this
// fixture.
func (p *messageFixture) FirstSelectionFailure(error, bool) { p.firstFails++ }

// SingleProviderRetry counts reopened single-provider selection opportunities.
func (p *messageFixture) SingleProviderRetry() { p.singleRetry++ }

// Canceled accepts cancellation observation without altering this fixture's
// recorded counters.
func (*messageFixture) Canceled() {}

// Exhausted records terminal classified failure and its changed-output bool.
func (p *messageFixture) Exhausted(failure *AttemptFailure, _ string, stream bool) {
	p.exhausted = true
	p.forcedStream = stream
	p.lastExhaust = failure
}

// Intercept leaves this fixture request available for acquisition and
// forwarding.
func (*messageFixture) Intercept() bool { return false }

// Acquire permits forwarding while the fixture owns no external resources.
func (*messageFixture) Acquire() bool { return true }

// Forward advances the fixture outcome cursor and returns the retained value.
// Reading past supplied outcomes yields Stop, preventing an unexpected loop
// continuation from indexing beyond the scripted fixture.
func (p *messageFixture) Forward(AttemptState) Outcome {
	i := p.forwards
	p.forwards++
	if i >= len(p.outcomes) {
		return Outcome{Stop: true}
	}
	return p.outcomes[i]
}

// PolicyFailure accepts fixture refusal handling without producing request
// output.
func (*messageFixture) PolicyFailure(error) {}

// Fallback declines group recovery for every supplied Messages fixture error.
func (*messageFixture) Fallback(error, bool) bool { return false }

// OtherFailure accepts fixture error observation without changing completion
// counters.
func (*messageFixture) OtherFailure(error) {}

// Complete counts completion capture requested by the Messages loop.
func (p *messageFixture) Complete(AttemptState) { p.completed++ }

// Success accepts provider-success observation without performing funds
// persistence work.
func (*messageFixture) Success() {}

// Switched counts allowed failover continuation observed by this Messages
// fixture.
func (p *messageFixture) Switched() { p.switches++ }

// Abandon accepts fixture target retirement without owning external provider
// resources.
func (*messageFixture) Abandon(int64) {}

// TempUnscheduleRetryableError accepts fixture scheduling feedback without
// mutating provider state.
func (*messageFixture) TempUnscheduleRetryableError(context.Context, int64, *AttemptFailure) {}

// TestMessagesKeepPartialCompletionPerEntry runs ordinary partial failure with
// completion disabled and enabled. The selected option must control callback
// count and Finish's served flag while forwarding occurs once.
func TestMessagesKeepPartialCompletionPerEntry(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := &messageFixture{outcomes: []Outcome{{Err: errors.New("stream ended"), HasResult: true}}}
		RunMessages(MessageOptions{MaxSwitches: 3, CompletePartialFailure: enabled}, p)
		require.Equal(t, 1, p.forwards)
		require.True(t, p.finished)
		require.Equal(t, enabled, p.served)
		want := 0
		if enabled {
			want = 1
		}
		require.Equal(t, want, p.completed)
	}
}

// TestMessagesRetryRebuildsAndCompletesOnlyFinalAttempt supplies a classified
// transient failure followed by success. The loop must prepare and forward
// twice, observe one continuation, and capture completion only for the final
// result.
func TestMessagesRetryRebuildsAndCompletesOnlyFinalAttempt(t *testing.T) {
	err := errors.New("temporary failure")
	p := &messageFixture{outcomes: []Outcome{{Err: err, Failure: &AttemptFailure{Cause: err, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true}}}, {HasResult: true}}}
	RunMessages(MessageOptions{MaxSwitches: 3, CompletePartialFailure: true}, p)
	require.Equal(t, 2, p.prepares)
	require.Equal(t, 2, p.forwards)
	require.Equal(t, 1, p.completed)
	require.Equal(t, 1, p.switches)
	require.True(t, p.served)
}

// TestMessagesWrittenFailureCannotSwitchOrComplete marks changed output on a
// classified forwarding failure. The loop must stop after one selection,
// request stream-safe exhaustion, and leave retry and completion counters at
// zero.
func TestMessagesWrittenFailureCannotSwitchOrComplete(t *testing.T) {
	err := errors.New("failure after output")
	p := &messageFixture{outcomes: []Outcome{{Err: err, HasResult: true, OutputChanged: true, Failure: &AttemptFailure{Cause: err, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true}}}}}
	RunMessages(MessageOptions{MaxSwitches: 3, CompletePartialFailure: true}, p)
	require.Equal(t, 1, p.selected)
	require.Zero(t, p.switches)
	require.Zero(t, p.completed)
	require.True(t, p.exhausted)
	require.True(t, p.forcedStream)
	require.True(t, p.finished)
}

// TestMessagesSameProviderRetrySelectionFailureUsesExhausted reproduces a
// single provider returning three same-provider-retryable 429 responses before
// becoming unschedulable on the next Select while FailedProviderIDs is empty.
// RunMessages must preserve the 429 error through Exhausted and never call
// FirstSelectionFailure.
func TestMessagesSameProviderRetrySelectionFailureUsesExhausted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("upstream 429")
		rateLimitOutcome := Outcome{
			Err: cause,
			Failure: &AttemptFailure{
				Cause: cause,
				Policy: &failover.FailureInfo{
					StatusCode:              429,
					RetryNext:               true,
					RetryableOnSameProvider: true,
					SameProviderRetryDelay:  time.Millisecond,
				},
			},
		}
		p := &messageFixture{
			outcomes:    []Outcome{rateLimitOutcome, rateLimitOutcome, rateLimitOutcome},
			retryLimit:  3,
			selectErrAt: 4,
			selectErr:   errors.New("no available providers"),
		}
		RunMessages(MessageOptions{MaxSwitches: 3}, p)
		require.Equal(t, 3, p.forwards)
		require.Zero(t, p.firstFails)
		require.True(t, p.exhausted)
		require.NotNil(t, p.lastExhaust)
		require.ErrorIs(t, p.lastExhaust.Cause, cause)
	})
}

// TestMessagesResetFailedProvidersStillUsesExhaustedWithoutLooping fails a 503
// attempt, lets HandleSelectionExhausted clear FailedProviderIDs once, and
// keeps the reopened Select failing. RunMessages must exhaust with the 503
// failure without calling FirstSelectionFailure or looping indefinitely.
func TestMessagesResetFailedProvidersStillUsesExhaustedWithoutLooping(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cause := errors.New("upstream 503")
		p := &messageFixture{
			outcomes: []Outcome{{
				Err: cause,
				Failure: &AttemptFailure{
					Cause:  cause,
					Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true},
				},
			}},
			selectErrAt: 2,
			selectErr:   errors.New("no available providers"),
		}
		RunMessages(MessageOptions{MaxSwitches: 3}, p)
		require.Equal(t, 1, p.forwards)
		require.Equal(t, 1, p.singleRetry)
		require.Equal(t, 3, p.selected)
		require.Zero(t, p.firstFails)
		require.True(t, p.exhausted)
		require.NotNil(t, p.lastExhaust)
		require.ErrorIs(t, p.lastExhaust.Cause, cause)
	})
}
