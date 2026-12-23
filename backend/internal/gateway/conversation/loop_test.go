package conversation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// responseFixture supplies serial Responses outcomes and records retries,
// partial handling and completion callbacks.
type responseFixture struct {
	// outcomes is retained and read by the Forward cursor. Mutable result
	// references inside its entries remain shared, and exhausted scripts yield
	// Stop for terminal fixture handling.
	outcomes []Outcome // retained ordered response outcome script
	// skipFirst sets Skip on the first captured selection. That fixture path
	// tests candidate exclusion before forwarding while the ordinary switch
	// counter stays unchanged.
	skipFirst                                                              bool                     // skip first unsupported continuation candidate
	released, selected, forwarded, completed, switched, retries, exhausted int                      // selection callback invocations, forwarding callback invocations, completion capture calls, switch observation calls, retry delay observations, partial-image handling calls and exhaustion handling calls
	providers                                                              []int64                  // selected provider identifiers in order
	failures, successes                                                    int                      // OtherFailure callback invocations, Failed callback invocations and Success callback invocations
	selectErrAt                                                            int                      // optional 1-based Select invocation where selection fails
	selectErr                                                              error                    // error returned once selectErrAt is reached
	selectionFailureCalls                                                  int                      // SelectionFailure invocation count
	selectionFailureExcluded                                               int                      // excluded count reported to SelectionFailure
	selectionFailureLast                                                   *failover.AttemptFailure // prior failure reported to SelectionFailure
}

// Context returns an active background context for Responses fixture waiting.
func (*responseFixture) Context() context.Context { return context.Background() }

// CanAttempt permits each scripted Responses fixture execution to select again.
func (*responseFixture) CanAttempt() bool { return true }

// Select returns provider one until excluded, then provider two, and records
// selected identifiers. skipFirst marks its first captured candidate
// unsupported, while repeated excluded-provider enforcement beyond these two
// choices remains outside this fixture.
func (p *responseFixture) Select(excluded map[int64]struct{}, pin int64) (failover.Selection, error) {
	p.selected++
	if p.selectErrAt > 0 && p.selected >= p.selectErrAt {
		if p.selected > 1 && len(excluded) == 0 {
			p.retries++
		}
		return failover.Selection{}, p.selectErr
	}
	id := int64(1)
	if _, ok := excluded[id]; ok {
		id = 2
	}
	selected := failover.Selection{Provider: provider.ProviderSnapshot{ID: id}, RetryLimit: 2, Available: true}
	if p.skipFirst && p.selected == 1 {
		selected.Skip = &failover.AttemptFailure{Cause: errors.New("HTTP continuation unsupported")}
	}
	if len(p.providers) > 0 && p.providers[len(p.providers)-1] == id {
		p.retries++
	}
	p.providers = append(p.providers, id)
	return selected, nil
}

// SelectionFailure records the exclusion count and prior failure passed when
// candidate selection terminates the Responses loop.
func (p *responseFixture) SelectionFailure(_ error, excludedCount int, last *failover.AttemptFailure) {
	p.selectionFailureCalls++
	p.selectionFailureExcluded = excludedCount
	p.selectionFailureLast = last
}

// Acquire permits fixture forwarding while no external provider resource is
// owned.
func (p *responseFixture) Release()    { p.released++ }
func (*responseFixture) Acquire() bool { return true }

// Forward advances the supplied outcome cursor and returns its retained value.
// Running past that script yields Stop, so unexpected continuation ends safely
// without indexing beyond fixture input.
func (p *responseFixture) Forward() Outcome {
	index := p.forwarded
	p.forwarded++
	if index >= len(p.outcomes) {
		return Outcome{Stop: true}
	}
	return p.outcomes[index]
}

// RetryReady permits every classified fixture failure to enter recovery
// decisions.
func (*responseFixture) RetryReady(*failover.AttemptFailure) bool { return true }

// Exhausted counts terminal classified recovery failures in this Responses
// fixture.
func (p *responseFixture) Exhausted(*failover.AttemptFailure) { p.exhausted++ }

// Switched counts ordinary provider-switch observations before final budget
// evaluation.
func (p *responseFixture) Switched(*failover.AttemptFailure, int, int) { p.switched++ }

// OtherFailure counts ordinary or native-partial error handling before
// completion.
func (p *responseFixture) OtherFailure(error) { p.failures++ }

// Complete counts completion capture requested by the Responses loop.
func (p *responseFixture) Complete() { p.completed++ }

// Success counts successful or retained-image provider feedback requested by
// execution.
func (p *responseFixture) Success() { p.successes++ }

// Completed accepts final switch-count reporting without changing fixture
// observations.
func (*responseFixture) Completed(int) {}

// TestResponsesUnsupportedContinuationSkipsWithoutSwitchBudget marks the first
// candidate unsupported and supplies a successful next target. The loop must
// exclude that candidate without spending a zero switch allowance or forwarding
// it.
func TestResponsesUnsupportedContinuationSkipsWithoutSwitchBudget(t *testing.T) {
	p := &responseFixture{skipFirst: true, outcomes: []Outcome{{Completion: Completed}}}
	_, runErr := Run(Options{MaxSwitches: 0}, p)
	require.NoError(t, runErr)
	require.Equal(t, []int64{1, 2}, p.providers)
	require.Equal(t, 1, p.forwarded)
	require.Zero(t, p.switched)
	require.Equal(t, 1, p.completed)
}

// TestResponsesSameProviderBudgetThenSingleCompletion supplies two classified
// failures and a success with one same-provider retry allowed. Execution must
// wait once, switch once, and complete only the final attempt.
func TestResponsesSameProviderBudgetThenSingleCompletion(t *testing.T) {
	cause := errors.New("temporary failure")
	failed := Outcome{Err: cause, Failure: &failover.AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 503, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryMax: 1, SameProviderRetryDelay: time.Millisecond}}}
	p := &responseFixture{outcomes: []Outcome{failed, failed, {Completion: Completed}}}
	_, runErr := Run(Options{MaxSwitches: 1}, p)
	require.NoError(t, runErr)
	require.Equal(t, []int64{1, 1, 2}, p.providers)
	require.Equal(t, 1, p.retries)
	require.Equal(t, 1, p.switched)
	require.Equal(t, 1, p.completed)
}

// TestResponsesPartialImagesDoNotRetry supplies an error with retained
// image-result evidence and a retry policy. The image path must handle the
// partial error and complete once while keeping switch count zero.
func TestResponsesPartialImagesDoNotRetry(t *testing.T) {
	cause := errors.New("stream interrupted")
	p := &responseFixture{outcomes: []Outcome{{Err: cause, Completion: Completed, Failure: &failover.AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true}}}}}
	_, runErr := Run(Options{MaxSwitches: 3}, p)
	require.Error(t, runErr)
	require.Equal(t, 1, p.forwarded)
	require.Equal(t, 1, p.successes)
	require.Zero(t, p.switched)
	require.Equal(t, 1, p.completed)
}

// TestResponsesFirstOutputRecoveryHasSeparateBudget supplies repeated
// first-output recovery failures under a large ordinary switch allowance. The
// separate allowance must end after one switch, with exhaustion and zero
// completion callbacks.
func TestResponsesFirstOutputRecoveryHasSeparateBudget(t *testing.T) {
	cause := errors.New("no semantic output")
	failure := Outcome{FirstOutputRecovery: true, Err: cause, Failure: &failover.AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{RetryNext: true}}}
	p := &responseFixture{outcomes: []Outcome{failure, failure}}
	_, runErr := Run(Options{MaxSwitches: 10}, p)
	require.Error(t, runErr)
	require.Equal(t, 2, p.forwarded)
	require.Equal(t, 1, p.switched)
	require.Equal(t, 1, p.exhausted)
	require.Zero(t, p.completed)
}

// TestResponsesSameProviderRetrySelectionFailureRetainsLastFailure triggers a
// same-provider retryable 429 and then fails the subsequent Select while
// excluded stays empty. SelectionFailure must receive the prior 429 failure so
// adapters render exhausted upstream errors instead of initial selection errors.
func TestResponsesSameProviderRetrySelectionFailureRetainsLastFailure(t *testing.T) {
	cause := errors.New("upstream 429")
	failed := Outcome{
		Err: cause,
		Failure: &failover.AttemptFailure{
			Cause: cause,
			Policy: &failover.FailureInfo{
				StatusCode:              429,
				RetryNext:               true,
				RetryableOnSameProvider: true,
				SameProviderRetryMax:    2,
				SameProviderRetryDelay:  time.Millisecond,
			},
		},
	}
	p := &responseFixture{
		outcomes:    []Outcome{failed},
		selectErrAt: 2,
		selectErr:   errors.New("no available providers"),
	}
	_, runErr := Run(Options{MaxSwitches: 3}, p)
	require.Error(t, runErr)
	require.Equal(t, 1, p.forwarded)
	require.Equal(t, 1, p.retries)
	require.Equal(t, 1, p.selectionFailureCalls)
	require.Zero(t, p.selectionFailureExcluded)
	require.NotNil(t, p.selectionFailureLast)
	require.ErrorIs(t, p.selectionFailureLast.Cause, cause)
}

func (*responseFixture) Begin()      {}
func (*responseFixture) Finish(bool) {}
func (*responseFixture) TempUnscheduleRetryableError(context.Context, int64, *failover.AttemptFailure) {
}

// TestResponsesFailedTurnCompletion distinguishes diagnostics alone from
// observed partial usage, including a valid explicit zero receipt.
func TestResponsesFailedTurnCompletion(t *testing.T) {
	for _, tc := range []struct {
		name        string
		attempt     execution.TextAttempt
		completions int
	}{
		{"rejection", execution.TextAttempt{}, 0},
		{"partial", execution.TextAttempt{Served: true}, 1},
		{"usage receipt", execution.TextAttempt{Usage: protocol.UsageEvidence{State: protocol.UsageValid}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := errors.New("failed turn")
			p := &responseFixture{outcomes: []Outcome{{Completion: InterruptedCompletion(tc.attempt), Attempt: tc.attempt, Err: failure}}}
			_, err := Run(Options{MaxSwitches: 2}, p)
			require.ErrorIs(t, err, failure)
			require.Equal(t, tc.completions, p.completed)
			require.Equal(t, 1, p.forwarded)
		})
	}
}

// A nil Go error without an execution receipt cannot authorize completion.
func TestEmptyOutcomeDoesNotSettle(t *testing.T) {
	p := &responseFixture{outcomes: []Outcome{{}}}
	_, err := Run(Options{}, p)
	require.NoError(t, err)
	require.Zero(t, p.successes)
	require.Zero(t, p.completed)
}
