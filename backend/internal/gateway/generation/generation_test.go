package generation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// generationStub scripts media outcomes and observes serial lifecycle
// callback order.
type generationStub struct {
	// selected indexes scripted outcomes; activated and acquired count earlier
	// phases, while released, completed, switched and keepaliveStopped count
	// later callbacks. Serial tests compare these totals with event order to
	// distinguish partial completion and recovery.
	selected, activated, acquired, released, completed, switched, keepaliveStopped int // selection sequence number, provider activation calls, admission callback calls, release callback invocations, completion callback calls, adapter switch calls and keepalive stop invocations
	// outcomes retains one entry per selection and its result pointers. Tests
	// provide sufficient entries for reached forwarding calls and keep the
	// script stable until assertions.
	outcomes []GenerationOutcome // shared ordered media outcome script
	// reports appends each ReportGeneration success flag in call order. The
	// slice belongs to the serial fixture and remains available to inspect
	// user-error versus provider-failure feedback.
	reports []bool // owned scheduling success-flag observations
	// terminal points to EndGeneration's copied argument after that callback
	// runs. Nested result pointers remain shared, and tests inspect the
	// terminal stage after loop completion.
	terminal *GenerationFailure // optional retained terminal failure value
	events   []string           // serial callback event sequence
	// rejected controls eligibility admission and gone reports adapter client
	// departure. The flags operate independently and do not cancel ctx or
	// exercise a real provider probe.
	rejected, gone bool // fixture rejects eligibility and adapter reports departure
}

type generationEventObserver struct {
	generationStub
	observed []string
}

// SelectGeneration returns provider one with retry limit one while
// advancing the script index. It ignores exclusions, so tests measure loop
// accounting and do not enforce routing eligibility through this fixture.
func (p *generationStub) SelectGeneration(context.Context, map[int64]struct{}) (GenerationSelection, bool, error) {
	p.selected++
	return GenerationSelection{Provider: provider.ProviderSnapshot{ID: 1}, RetryLimit: 1}, true, nil
}

// ActivateGeneration counts selected-provider activation before the fixture
// admission callback runs.
func (p *generationStub) ActivateGeneration(GenerationSelection) { p.activated++ }

// GenerationEligible returns eligibility opposite to the fixture rejected
// flag and a fixed reason. It performs no external probe, letting tests
// isolate rejection budgets from provider eligibility I/O.
func (p *generationStub) GenerationEligible(context.Context, GenerationSelection) (bool, string, error) {
	return !p.rejected, "denied", nil
}

// AcquireGeneration admits every reached call and returns a counting
// release callback. Release also appends its event so tests can compare
// slot cleanup with reporting, completion and keepalive shutdown.
func (p *generationStub) AcquireGeneration(context.Context, GenerationSelection) (func(), bool) {
	p.acquired++
	return func() { p.released++; p.events = append(p.events, "release") }, true
}

// StartGenerationKeepalive returns a stopper that records its count and
// event when called. The fixture starts no goroutine or writer, so tests
// observe loop lifecycle ordering rather than keepalive byte delivery.
func (p *generationStub) StartGenerationKeepalive() func() {
	return func() { p.keepaliveStopped++; p.events = append(p.events, "keepalive_stop") }
}

// ForwardGeneration returns the outcome indexed by the preceding selection
// count. Tests provide a sufficient stable script, and returned result
// pointers remain shared with the fixture for loop observation.
func (p *generationStub) ForwardGeneration(context.Context, GenerationSelection, []byte) GenerationOutcome {
	return p.outcomes[p.selected-1]
}

// ReportGeneration records the success flag and appends scheduling feedback
// order.
func (p *generationStub) ReportGeneration(_ context.Context, _ GenerationSelection, _ *gatewayexecution.Observation, success bool, _ error) {
	p.reports = append(p.reports, success)
	p.events = append(p.events, "report")
}

// CompleteGeneration increments completion observations and appends the
// completion-order event.
func (p *generationStub) CompleteGeneration(context.Context, GenerationSelection, *gatewayexecution.Observation) {
	p.completed++
	p.events = append(p.events, "complete")
}

// SwitchGeneration counts adapter provider-transition bookkeeping callbacks
// during fixture recovery.
func (p *generationStub) SwitchGeneration(GenerationSelection) { p.switched++ }

// GenerationClientGone returns the fixture's adapter-departure flag for
// loop handling.
func (p *generationStub) GenerationClientGone() bool { return p.gone }

// ObserveGeneration accepts loop events without mutating the fixture
// observation state.
func (p *generationStub) ObserveGeneration(GenerationEvent) {}

// EndGeneration retains the terminal argument and appends its order event.
// It copies that value while sharing any nested outcome pointers, and
// serial tests inspect the saved stage afterward.
func (p *generationStub) EndGeneration(f GenerationFailure) {
	p.terminal = &f
	p.events = append(p.events, "end")
}

// TestImagesLoopPartialOutputCompletesAndStopsKeepalive returns two
// observed images with a tail error. It checks slot release, one completion
// and deferred keepalive shutdown in order, with no separate failure-report
// or terminal callback.
func TestImagesLoopPartialOutputCompletesAndStopsKeepalive(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{{Result: &gatewayexecution.Observation{ImageResult: gatewayexecution.ImageResult{ImageCount: 2}}, Err: errors.New("tail failure")}}}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateImage, RoutingStarted: time.Now()}, p)
	require.Equal(t, 1, p.released)
	require.Equal(t, 1, p.completed)
	require.Empty(t, p.reports)
	require.Nil(t, p.terminal)
	require.Equal(t, []string{"release", "complete", "keepalive_stop"}, p.events)
}

// TestImagesLoopStopsSwitchingAfterOutput returns a classified failure
// after output changes. It checks failure feedback and exhausted handling
// after slot release, then keepalive cleanup, with no second candidate
// selected.
func TestImagesLoopStopsSwitchingAfterOutput(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("upstream"), Failure: &failover.FailureInfo{RetryNext: true}, OutputChanged: true}}}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateImage, MaxSwitches: 3, RoutingStarted: time.Now()}, p)
	require.Equal(t, 1, p.selected)
	require.Equal(t, []bool{false}, p.reports)
	require.Equal(t, "exhausted", p.terminal.Stage)
	require.Equal(t, []string{"release", "report", "end", "keepalive_stop"}, p.events)
}

// TestImagesLoopPreservesUserErrorAndSameProviderRetry first returns a user
// image error, then runs a same-provider recovery script. It checks healthy
// feedback without completion for the user error and two released attempts
// before one later completion.
func TestImagesLoopPreservesUserErrorAndSameProviderRetry(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("bad prompt"), ImageError: true}}}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateImage, Stream: true, RoutingStarted: time.Now()}, p)
	require.Equal(t, []bool{true}, p.reports)
	require.Zero(t, p.completed)
	require.Zero(t, p.switched)
	p = &generationStub{outcomes: []GenerationOutcome{{Err: errors.New("retry"), Failure: &failover.FailureInfo{RetryableOnSameProvider: true, RetryNext: true, SameProviderRetryDelay: time.Millisecond}}, {Result: &gatewayexecution.Observation{ImageResult: gatewayexecution.ImageResult{ImageCount: 1}}}}}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateImage, MaxSwitches: 1, RoutingStarted: time.Now()}, p)
	require.Equal(t, 2, p.released)
	require.Equal(t, 1, p.completed)
	require.Zero(t, p.switched)
}

// TestImagesLoopTerminalProtocolErrorDoesNotRegenerate supplies an image error
// that also carries recovery-looking metadata. The image failure terminates
// after one released attempt with no completion, retry, or provider switch.
func TestImagesLoopTerminalProtocolErrorDoesNotRegenerate(t *testing.T) {
	p := &generationStub{outcomes: []GenerationOutcome{
		{Err: errors.New("invalid upstream streaming response"), ImageError: true, ImageErrorRetryable: true, Failure: &failover.FailureInfo{RetryableOnSameProvider: true, RetryNext: true}},
		{Result: &gatewayexecution.Observation{ImageResult: gatewayexecution.ImageResult{ImageCount: 1}}},
	}}
	Run(t.Context(), GenerationRequest{Operation: capability.GenerateImage, Stream: true, MaxSwitches: 3}, p)
	require.Equal(t, 1, p.selected)
	require.Equal(t, 1, p.released)
	require.Zero(t, p.completed)
	require.Zero(t, p.switched)
	require.Equal(t, []bool{false}, p.reports)
}

// TestGenerationRejectsTaskReads ensures status and content can never enter the general candidate pool.
func TestGenerationRejectsTaskReads(t *testing.T) {
	for _, op := range []capability.Operation{capability.VideoStatus, capability.VideoContent} {
		p := &generationStub{}
		Run(t.Context(), GenerationRequest{Operation: op}, p)
		require.Zero(t, p.selected)
		require.Zero(t, p.acquired)
		require.Equal(t, "unexpected", p.terminal.Stage)
	}
}

// TestGrokLoopEligibilityAndCancellationBudgets repeatedly rejects
// eligibility with one allowed transition, then reports client departure
// before selection. It checks two candidate considerations without
// admission and an early departure with no terminal callback.
func TestGrokLoopEligibilityAndCancellationBudgets(t *testing.T) {
	p := &generationStub{rejected: true}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateVideo, MaxSwitches: 1, RoutingStarted: time.Now()}, p)
	require.Equal(t, 2, p.selected)
	require.Zero(t, p.acquired)
	require.Equal(t, "ineligible", p.terminal.Stage)
	p = &generationStub{gone: true}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateVideo}, p)
	require.Zero(t, p.selected)
	require.Nil(t, p.terminal)

	// Image generation runs with CheckEligibility enabled also exclude ineligible
	// candidates before acquisition without reporting a failure.
	p = &generationStub{rejected: true}
	Run(context.Background(), GenerationRequest{Operation: capability.GenerateImage, CheckEligibility: true, MaxSwitches: 0}, p)
	require.Equal(t, 1, p.selected)
	require.Zero(t, p.acquired)
	require.Empty(t, p.reports)
	require.Equal(t, "ineligible", p.terminal.Stage)
}

func (p *generationEventObserver) ObserveGeneration(e GenerationEvent) {
	p.observed = append(p.observed, e.Kind)
}

func TestImagesLoopSkipsAfterOutputEventWhenOutputUnchanged(t *testing.T) {
	p := &generationEventObserver{generationStub: generationStub{
		outcomes: []GenerationOutcome{{Err: errors.New("terminal"), Failure: &failover.FailureInfo{RetryNext: false}, OutputChanged: false}},
	}}
	Run(t.Context(), GenerationRequest{Operation: capability.GenerateImage, RoutingStarted: time.Now()}, p)
	require.NotContains(t, p.observed, "after_output")
	require.Equal(t, "exhausted", p.terminal.Stage)
}
