package inference

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// embeddingPortsStub scripts embedding attempts and records observable
// callback order.
type embeddingPortsStub struct {
	// outcomes is indexed by selected minus one and retains result pointers.
	// Tests supply sufficient entries and execute forwarding and assertions
	// serially.
	outcomes []Outcome // shared embedding outcome script
	// selected determines candidate IDs and script position; acquired,
	// released, reported, completed and switches count later callbacks. Serial
	// assertions relate their totals to the events sequence for admission and
	// recovery.
	selected, acquired, released, reported, completed, switches int // selection sequence number, admitted callback count, release callback invocations, scheduling feedback calls, successful completion calls and adapter transition calls
	// events records forward, release, report and complete under serial
	// execution. Tests compare the entire sequence to protect slot release
	// before feedback and completion.
	events []string // ordered fixture callback event labels
	// bodies stores a separate byte copy per Forward call. Retry
	// assertions can compare each payload independently of the original
	// request storage or later attempts.
	bodies [][]byte // owned forwarded request byte snapshots
	// exclusions stores separately copied maps before each selection result.
	// The fixture records rejected IDs for assertions but returns increasing
	// candidate IDs rather than filtering them itself.
	exclusions []map[int64]struct{} // owned selection exclusion snapshots
	// gone and denyAcquire independently select early-exit paths: ClientGone
	// reports gone, and Acquire rejects when denyAcquire is true.
	// They do not cancel a context or operate a real wait queue.
	gone, denyAcquire bool // adapter reports departure and fixture rejects admission
	// selectErr ends Select after its call count and copied
	// exclusions are recorded. Nil permits returning the next increasing
	// fixture provider ID.
	selectErr error // optional injected selection error
}

type embeddingEmptyAfterFailStub struct {
	embeddingPortsStub
}

// Select copies exclusions and advances the candidate and script
// index. It returns selectErr when injected; otherwise the selection count
// supplies the provider ID without enforcing the exclusion set.
func (p *embeddingPortsStub) Select(_ context.Context, excluded map[int64]struct{}) (Selection, bool, error) {
	p.selected++
	copySet := make(map[int64]struct{}, len(excluded))
	for id := range excluded {
		copySet[id] = struct{}{}
	}
	p.exclusions = append(p.exclusions, copySet)
	if p.selectErr != nil {
		return Selection{}, false, p.selectErr
	}
	return Selection{Provider: provider.ProviderSnapshot{ID: int64(p.selected)}}, true, nil
}

// Acquire returns false when denyAcquire is set, before recording
// admission. Otherwise its release callback records both a count and
// release event, allowing serial ordering assertions without a real
// provider slot.
func (p *embeddingPortsStub) Acquire(context.Context, Selection) (func(), bool) {
	if p.denyAcquire {
		return nil, false
	}
	p.acquired++
	return func() { p.released++; p.events = append(p.events, "release") }, true
}

// Forward copies the supplied body, records a forward event and
// returns the selected script entry. Tests provide enough outcomes, while
// copied request bytes remain independent for retry payload assertions.
func (p *embeddingPortsStub) Forward(_ context.Context, _ Selection, body []byte) Outcome {
	p.bodies = append(p.bodies, append([]byte(nil), body...))
	p.events = append(p.events, "forward")
	return p.outcomes[p.selected-1]
}

// Report increments feedback observations and appends the
// report-order event.
func (p *embeddingPortsStub) Report(context.Context, Selection, *gatewayexecution.Observation, bool, error) {
	p.reported++
	p.events = append(p.events, "report")
}

// Complete records successful completion count and its
// callback-order event.
func (p *embeddingPortsStub) Complete(context.Context, Selection, *gatewayexecution.Observation) {
	p.completed++
	p.events = append(p.events, "complete")
}

// Switch increments the fixture count of provider transition
// bookkeeping callbacks.
func (p *embeddingPortsStub) Switch(Selection) { p.switches++ }

// Observe accepts loop events without adding fixture state or
// effects.
func (p *embeddingPortsStub) Observe(Event) {}

// ClientGone returns the fixture's injected client-departure flag to the
// loop.
func (p *embeddingPortsStub) ClientGone() bool { return p.gone }

// TestEmbeddingsRetryReleasesBeforeFeedbackAndCompletesOnce switches after
// one classified failure and forwards the same body again. It checks the
// copied exclusion, release-before-feedback event order and one completion
// on subsequent success.
func TestEmbeddingsRetryReleasesBeforeFeedbackAndCompletesOnce(t *testing.T) {
	failure := errors.New("switch")
	ports := &embeddingPortsStub{outcomes: []Outcome{{Err: failure, Failure: &failover.FailureInfo{RetryNext: true}}, {Result: &gatewayexecution.Observation{RequestID: "ok"}}}}
	body := []byte(`{"model":"alias","input":["a","b"]}`)
	require.Nil(t, Run(context.Background(), body, 1, ports))
	require.Equal(t, 2, ports.selected)
	require.Equal(t, 2, ports.released)
	require.Equal(t, 1, ports.completed)
	require.Equal(t, 1, ports.switches)
	require.Equal(t, []string{"forward", "release", "report", "forward", "release", "report", "complete"}, ports.events)
	require.Contains(t, ports.exclusions[1], int64(1))
	require.Equal(t, body, ports.bodies[0])
	require.Equal(t, body, ports.bodies[1])
}

// TestEmbeddingsOutputClosesRetryWindow injects a failover error with
// changed output. It checks the exhausted stage after slot release and
// confirms failure reporting still runs while switch and completion do not.
func TestEmbeddingsOutputClosesRetryWindow(t *testing.T) {
	ports := &embeddingPortsStub{outcomes: []Outcome{{Err: errors.New("partial"), Failure: &failover.FailureInfo{RetryNext: true}, OutputChanged: true}}}
	failure := Run(context.Background(), nil, 3, ports)
	require.NotNil(t, failure)
	require.Equal(t, "exhausted", failure.Stage)
	require.True(t, failure.Outcome.OutputChanged)
	require.Equal(t, 1, ports.released)
	require.Equal(t, 1, ports.reported)
	require.Zero(t, ports.completed)
	require.Zero(t, ports.switches)
	require.Equal(t, []string{"forward", "release", "report"}, ports.events)
}

// TestEmbeddingsWaitCancellationAndExhaustion injects wait rejection,
// adapter-reported client departure and repeated failover errors. The cases
// distinguish early handling from transition exhaustion and check release
// and completion counts for each path.
func TestEmbeddingsWaitCancellationAndExhaustion(t *testing.T) {
	t.Run("wait", func(t *testing.T) {
		ports := &embeddingPortsStub{denyAcquire: true}
		require.Nil(t, Run(context.Background(), nil, 1, ports))
		require.Zero(t, ports.acquired)
		require.Empty(t, ports.bodies)
	})
	t.Run("canceled after failure", func(t *testing.T) {
		ports := &embeddingPortsStub{gone: true, outcomes: []Outcome{{Err: context.Canceled, Failure: &failover.FailureInfo{RetryNext: true}}}}
		require.Nil(t, Run(context.Background(), nil, 3, ports))
		require.Equal(t, 1, ports.released)
		require.Zero(t, ports.switches)
		require.Zero(t, ports.reported)
	})
	t.Run("limit", func(t *testing.T) {
		failure := Outcome{Err: errors.New("switch"), Failure: &failover.FailureInfo{RetryNext: true}}
		ports := &embeddingPortsStub{outcomes: []Outcome{failure, failure}}
		result := Run(context.Background(), nil, 1, ports)
		require.Equal(t, "exhausted", result.Stage)
		require.Equal(t, 2, ports.selected)
		require.Equal(t, 2, ports.released)
		require.Zero(t, ports.completed)
	})
}

func (p *embeddingEmptyAfterFailStub) Select(_ context.Context, excluded map[int64]struct{}) (Selection, bool, error) {
	if len(excluded) > 0 {
		return Selection{}, false, nil
	}
	return p.embeddingPortsStub.Select(context.Background(), excluded)
}

func TestEmbeddingsEmptySelectionPreservesLastOutcome(t *testing.T) {
	firstErr := errors.New("first failed")
	p := &embeddingEmptyAfterFailStub{embeddingPortsStub: embeddingPortsStub{
		outcomes: []Outcome{{Err: firstErr, Failure: &failover.FailureInfo{RetryNext: true}}},
	}}
	failure := Run(t.Context(), nil, 3, p)
	require.NotNil(t, failure)
	require.Equal(t, "empty_selection", failure.Stage)
	require.ErrorIs(t, failure.Outcome.Err, firstErr)
	require.Equal(t, 1, failure.Excluded)
}
