package inference

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// alphaPortsStub scripts search outcomes while counting adapter callback
// invocations.
type alphaPortsStub struct {
	// outcomes is indexed by the one-based selection count. Each test supplies
	// enough entries and keeps referenced results stable while the loop
	// executes serially.
	outcomes []Outcome // shared ordered search outcome script
	// selected advances the scripted outcome index; released, reported,
	// completed and switched count their respective callbacks. Serial tests
	// compare these observations to distinguish retry, switch and completion
	// paths.
	selected, released, reported, completed, switched int // selection callback invocations, release callback invocations, scheduling feedback calls, successful result submissions and adapter switch calls
	// exclusions stores a new map per Select call so later loop mutations
	// cannot rewrite the exclusion evidence asserted for an earlier selection.
	exclusions []map[int64]struct{} // owned exclusion-map snapshots per selection
	// cancel is invoked only when Observe sees a retry event. Tests use
	// that synchronous event before the delay to cancel waiting
	// deterministically.
	cancel context.CancelFunc // optional retry-observer cancellation callback
}

type alphaRetryLimitObserver struct {
	alphaPortsStub
	observedLimit int
}

// zeroBudgetAlpha simulates a provider whose retry allowance changes while
// a pinned retry is waiting for its slot. The first failure's deadline remains binding.
type zeroBudgetAlpha struct {
	alphaPortsStub
	cancelOnAcquire context.CancelFunc
	forwarded       int
}

// Select records a copied exclusion set and returns provider one with
// retry limit one. It observes exclusions for assertions but keeps choosing
// that provider, using selected to advance the outcome script.
func (p *alphaPortsStub) Select(_ context.Context, excluded map[int64]struct{}) (Selection, bool, error) {
	p.selected++
	snapshot := make(map[int64]struct{}, len(excluded))
	for id := range excluded {
		snapshot[id] = struct{}{}
	}
	p.exclusions = append(p.exclusions, snapshot)
	return Selection{Provider: provider.ProviderSnapshot{ID: 1}, RetryLimit: 1}, true, nil
}

// Acquire returns a fixture release callback and reports successful
// admission. Calling release increments the observation count; this stub
// acquires no external provider resource and runs under serial tests.
func (p *alphaPortsStub) Acquire(context.Context, Selection) (func(), bool) {
	return func() { p.released++ }, true
}

// Forward returns the outcome indexed by the preceding Select
// call. The test supplies enough scripted entries, and the result retains
// each entry's pointer fields for later loop handling.
func (p *alphaPortsStub) Forward(context.Context, Selection, []byte) Outcome {
	return p.outcomes[p.selected-1]
}

// Report counts scheduling feedback calls made by the search loop.
func (p *alphaPortsStub) Report(context.Context, Selection, *gatewayexecution.Observation, bool, error) {
	p.reported++
}

// Complete counts successful nonnil search results submitted for
// fixture completion.
func (p *alphaPortsStub) Complete(context.Context, Selection, *gatewayexecution.Observation) {
	p.completed++
}

// Switch counts adapter switch bookkeeping calls during search
// recovery decisions.
func (p *alphaPortsStub) Switch(Selection) { p.switched++ }

// Observe invokes an optional cancellation callback when retry is
// observed. The loop emits that event before waiting, so the fixture can
// test canceled delay without relying on wall-clock sleep.
func (p *alphaPortsStub) Observe(e Event) {
	// Cancel at synchronous retry observation before the loop enters its wait,
	// making the canceled-delay assertion independent of scheduler timing.
	if e.Kind == "retry" && p.cancel != nil {
		p.cancel()
	}
}

// ClientGone keeps the fixture client available regardless of context
// cancellation. Tests can therefore isolate cancellation in the retry delay
// from adapter-reported client departure paths.
func (p *alphaPortsStub) ClientGone() bool { return false }

// TestAlphaSearchSameProviderBudgetAndCanceledDelay first recovers on the
// same provider without excluding it. A second run cancels at retry
// observation and checks that the acquired slot ends without another
// selection or completion.
func TestAlphaSearchSameProviderBudgetAndCanceledDelay(t *testing.T) {
	// Use a retryable failure with a short configured wait, so the observer
	// can exercise cancellation at the same recovery phase as ordinary
	// same-provider success.
	retry := Outcome{Err: errors.New("retry"), Failure: &failover.FailureInfo{RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond}}
	p := &alphaPortsStub{outcomes: []Outcome{retry, {Result: &gatewayexecution.Observation{ToolResult: gatewayexecution.ToolResult{WebSearchCalls: 1}}}}}
	require.Nil(t, Run(context.Background(), nil, 3, p))
	require.Equal(t, 2, p.selected)
	require.Equal(t, 2, p.released)
	require.Equal(t, 1, p.completed)
	require.Zero(t, p.switched)
	require.Empty(t, p.exclusions[1], "同提供商恢复不能排除刚才候选")
	ctx, cancel := context.WithCancel(context.Background())
	// Release the test context registration on every return path, while the
	// retry observer can independently cancel it before the loop waits.
	defer cancel()
	p = &alphaPortsStub{outcomes: []Outcome{retry}, cancel: cancel}
	require.Nil(t, Run(ctx, nil, 3, p))
	require.Equal(t, 1, p.selected)
	require.Equal(t, 1, p.released)
	require.Zero(t, p.completed)
}

// TestAlphaSearchOutputFailureAndUnbillableResponse distinguishes a failed
// exchange from a rejection already delivered by the HTTP adapter. Only a
// served request can reset cooldowns or count as a scheduler success.
func TestAlphaSearchOutputFailureAndUnbillableResponse(t *testing.T) {
	p := &alphaPortsStub{outcomes: []Outcome{{Err: errors.New("after output"), Failure: &failover.FailureInfo{}, OutputChanged: true}}}
	failure := Run(context.Background(), nil, 3, p)
	require.Equal(t, "exhausted", failure.Stage)
	require.Equal(t, 1, p.reported)
	require.Zero(t, p.switched)
	require.Zero(t, p.completed)
	p = &alphaPortsStub{outcomes: []Outcome{{OutputChanged: true}}}
	require.Nil(t, Run(t.Context(), nil, 3, p))
	require.Equal(t, 1, p.released)
	require.Zero(t, p.reported, "a handled rejection must not affect scheduler health")
	require.Zero(t, p.completed)
	require.Zero(t, p.switched)
}

func (p *alphaRetryLimitObserver) Select(context.Context, map[int64]struct{}) (Selection, bool, error) {
	p.selected++
	return Selection{Provider: provider.ProviderSnapshot{ID: 1}, RetryLimit: 5}, true, nil
}

func (p *alphaRetryLimitObserver) Observe(e Event) {
	if e.Kind == "retry" {
		p.observedLimit = e.RetryLimit
	}
}

func TestAlphaSearchObservesEffectiveRetryLimit(t *testing.T) {
	p := &alphaRetryLimitObserver{alphaPortsStub: alphaPortsStub{
		outcomes: []Outcome{
			{Err: errors.New("retry"), Failure: &failover.FailureInfo{RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryMax: 2, SameProviderRetryDelay: time.Millisecond}},
			{},
		},
	}}
	require.Nil(t, Run(t.Context(), nil, 1, p))
	require.Equal(t, 2, p.observedLimit)
}

func (p *zeroBudgetAlpha) Select(ctx context.Context, excluded map[int64]struct{}) (Selection, bool, error) {
	if _, blocked := excluded[1]; blocked {
		return Selection{}, false, errors.New("no more candidates")
	}
	target, ok, err := p.alphaPortsStub.Select(ctx, excluded)
	if p.cancelOnAcquire != nil || p.selected > 1 {
		target.RetryLimit = 0
	}
	return target, ok, err
}

func (p *zeroBudgetAlpha) Acquire(ctx context.Context, s Selection) (func(), bool) {
	if p.cancelOnAcquire != nil {
		p.cancelOnAcquire()
	} else if p.selected > 1 {
		time.Sleep(2 * time.Second)
	}
	return p.alphaPortsStub.Acquire(ctx, s)
}

func (p *zeroBudgetAlpha) Forward(context.Context, Selection, []byte) Outcome {
	p.forwarded++
	if p.forwarded == 1 && p.cancelOnAcquire == nil {
		return Outcome{Err: errors.New("rate limited"), Failure: &failover.FailureInfo{StatusCode: 429, RetryNext: true, RetryableOnSameProvider: true, SameProviderRetryDelay: time.Millisecond, SameProviderRetryDeadline: time.Now().Add(time.Second)}}
	}
	return Outcome{Result: &gatewayexecution.Observation{}}
}

func TestAlphaSearchRechecksAdmissionWithZeroRetryBudget(t *testing.T) {
	t.Run("canceled while acquiring", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &zeroBudgetAlpha{cancelOnAcquire: cancel}
		require.Nil(t, Run(ctx, nil, 2, p))
		require.Zero(t, p.forwarded)
		require.Zero(t, p.reported)
		require.Zero(t, p.completed)
		require.Equal(t, 1, p.released)
	})
	t.Run("deadline survives budget change", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := &zeroBudgetAlpha{}
			f := Run(t.Context(), nil, 2, p)
			require.Equal(t, 1, p.forwarded)
			require.Equal(t, 1, p.reported)
			require.Zero(t, p.completed)
			require.Equal(t, 2, p.released)
			require.NotNil(t, f)
			require.Equal(t, 429, f.Outcome.Failure.StatusCode)
		})
	})
}
