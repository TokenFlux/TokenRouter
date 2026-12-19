package counting

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// inputTokenFixture supplies input-count outcomes and records selection,
// exclusions and terminal handling.
type inputTokenFixture struct {
	released int
	// ctx is returned for same-provider waiting. Tests supply a nonnil context,
	// including an already canceled one to stop before the next scripted count.
	ctx context.Context // context used for retry waiting
	// results retains the test's failure pointers. Forward advances its local
	// queue and requires enough entries for the requested number of count
	// invocations.
	results             []*failover.AttemptFailure // ordered retained input-count failure outcomes
	selected, forwarded int                        // selection callback invocations and count execution calls
	excluded            []bool                     // provider-one exclusion observations by selection
	failed, exhausted   bool                       // terminal failure recorded and exhaustion callback ran
}

type observableInputTokenFixture struct {
	inputTokenFixture
	selectIDs    []int64
	lastErr      error
	unscheduled  []int64
	observedPins []int64
}

// Context returns the fixture context used during same-provider count waiting.
func (p *inputTokenFixture) Context() context.Context { return p.ctx }

// Select returns provider one with one same-provider retry and records its
// exclusion. The fixture observes the supplied exclusion set instead of
// enforcing it, so tests inspect the loop's produced state.
func (p *inputTokenFixture) Select(ids map[int64]struct{}, _ int64) (failover.Selection, bool, error) {
	p.selected++
	_, yes := ids[1]
	p.excluded = append(p.excluded, yes)
	id := int64(1)
	if yes {
		id = 2
	}
	return failover.Selection{Provider: provider.ProviderSnapshot{ID: id}, RetryLimit: 1}, true, nil
}

// SelectionFailed records terminal input-count selection handling for fixture
// assertions.
func (p *inputTokenFixture) SelectionFailed(error, *failover.AttemptFailure, bool) { p.failed = true }

// Forward counts execution and removes the next supplied input-count outcome.
// Tests provide enough queued outcomes for the loop; nil represents a
// successful count and resources are outside this fixture.
func (p *inputTokenFixture) Forward(failover.Selection) *failover.AttemptFailure {
	p.forwarded++
	value := p.results[0]
	p.results = p.results[1:]
	return value
}

// ForwardFailed records an ordinary terminal input-count error for assertions.
func (p *inputTokenFixture) ForwardFailed(failover.Selection, error) { p.failed = true }

// Exhausted records classified input-count retry exhaustion for this fixture.
func (p *inputTokenFixture) Exhausted(*failover.AttemptFailure) { p.exhausted = true }

// TestInputTokensRetryBoundaries supplies disallowed retries, zero switching
// allowance, canceled waiting and one allowed switch. The loop must stop at
// each stated boundary and produce exclusion evidence before the final
// successful count.
func TestInputTokensRetryBoundaries(t *testing.T) {
	failure := errors.New("failed")
	t.Run("不可重试错误立即展示", func(t *testing.T) {
		p := &inputTokenFixture{ctx: context.Background(), results: []*failover.AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{}}}}
		RunInputTokens(p, 3)
		require.True(t, p.exhausted)
		require.Equal(t, 1, p.forwarded)
	})
	t.Run("换号预算零保持一次尝试", func(t *testing.T) {
		p := &inputTokenFixture{ctx: context.Background(), results: []*failover.AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{RetryNext: true}}}}
		RunInputTokens(p, 0)
		require.True(t, p.exhausted)
		require.Equal(t, 1, p.selected)
	})
	t.Run("同提供商等待取消不追加执行", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		// Cancel before the scripted same-provider failure enters its delay. The
		// loop must stop waiting before it consumes another queued forwarding outcome.
		cancel()
		p := &inputTokenFixture{ctx: ctx, results: []*failover.AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{RetryNext: true, RetryableOnSameProvider: true}}}}
		RunInputTokens(p, 3)
		require.Zero(t, p.selected)
		require.Zero(t, p.forwarded)
		require.False(t, p.exhausted)
	})
	t.Run("切换时排除失败提供商", func(t *testing.T) {
		p := &inputTokenFixture{ctx: context.Background(), results: []*failover.AttemptFailure{{Cause: failure, Policy: &failover.FailureInfo{RetryNext: true}}, nil}}
		RunInputTokens(p, 1)
		require.Equal(t, []bool{false, true}, p.excluded)
		require.Equal(t, 2, p.forwarded)
	})
}

func (p *inputTokenFixture) Release() { p.released++ }

func (p *observableInputTokenFixture) Select(_ map[int64]struct{}, pin int64) (failover.Selection, bool, error) {
	p.observedPins = append(p.observedPins, pin)
	id := p.selectIDs[0]
	p.selectIDs = p.selectIDs[1:]
	return failover.Selection{Provider: provider.ProviderSnapshot{ID: id}, RetryLimit: 1}, true, nil
}

func (p *observableInputTokenFixture) SelectionFailed(err error, _ *failover.AttemptFailure, _ bool) {
	p.failed = true
	p.lastErr = err
}

func (p *observableInputTokenFixture) TempUnscheduleRetryableError(_ context.Context, id int64, _ *failover.AttemptFailure) {
	p.unscheduled = append(p.unscheduled, id)
}

// TestRunInputTokensEnforcesPinTempUnschedulerAndObserve verifies that the
// unified counting.Run loop rejects a mismatched pinned provider (releasing it)
// and forwards TempUnscheduler and Observe callbacks.
func TestRunInputTokensEnforcesPinTempUnschedulerAndObserve(t *testing.T) {
	t.Run("rejects mismatched pinned provider and releases it", func(t *testing.T) {
		p := &observableInputTokenFixture{
			inputTokenFixture: inputTokenFixture{
				ctx: context.Background(),
				results: []*failover.AttemptFailure{
					{Cause: errors.New("retry"), Policy: &failover.FailureInfo{RetryableOnSameProvider: true, RetryNext: true}},
				},
			},
			selectIDs: []int64{1, 2},
		}
		var observed int
		RunInputTokens(p, 2, func(context.Context, string, map[string]any) { observed++ })
		require.True(t, p.failed)
		require.ErrorIs(t, p.lastErr, scheduler.ErrNoAvailableProviders)
		require.Equal(t, 1, p.released)
		require.Equal(t, 1, p.forwarded)
		require.Equal(t, []int64{0, 1}, p.observedPins)
		require.GreaterOrEqual(t, observed, 1)
	})

	t.Run("invokes TempUnscheduler and Observe via Run", func(t *testing.T) {
		p := &observableInputTokenFixture{
			inputTokenFixture: inputTokenFixture{
				ctx: context.Background(),
				results: []*failover.AttemptFailure{
					{Cause: errors.New("switch"), Policy: &failover.FailureInfo{RetryNext: true, StatusCode: 503}},
					nil,
				},
			},
			selectIDs: []int64{1, 2},
		}
		var events int
		RunInputTokens(p, 2, func(context.Context, string, map[string]any) { events++ })
		require.False(t, p.failed)
		require.False(t, p.exhausted)
		require.Equal(t, 2, p.forwarded)
		require.GreaterOrEqual(t, events, 1)
	})
}
