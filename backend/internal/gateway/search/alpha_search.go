package search

import (
	"context"
	"errors"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// alpha_search.go runs Alpha Search provider attempts with bounded retries,
// capacity ownership and completion callbacks.
// An Alpha Search attempt can retry the same provider before selecting
// another, but an observed output change closes that window. Same-provider
// counts belong to provider IDs, while a separate switch count limits new
// selections and a failure record carries the last attempt into the HTTP
// error adapter.
//
// Each acquired slot surrounds only ForwardAlpha and is released before
// scheduling feedback or usage completion. Failure reporting precedes the
// output-change decision, and client departure or failed slot acquisition
// returns nil because the adapter already owns that response. Switching
// excludes the selected provider before checking exhaustion; nonpositive
// configured allowance selects three switches.

// AlphaSelection pairs the selected provider snapshot with its
// same-provider retry limit.
type AlphaSelection struct {
	Provider   provider.ProviderSnapshot // selected search provider snapshot
	RetryLimit int                       // same-provider retry policy limit
}

// AlphaOutcome carries search observations and recovery classification from
// one forwarding call.
type AlphaOutcome struct {
	// Result may accompany an error or be absent on success. RunAlphaSearch
	// passes it to reporting, and invokes successful completion only when the
	// pointer is nonnil.
	Result *gatewayexecution.Observation // optional search response observations
	Err    error                         // forwarding result error value
	// Failure is required for the loop to consider recovery after Err. A nil
	// classification returns a forward-stage failure regardless of the
	// output-change flag.
	Failure *failover.FailureInfo // classified attempt recovery evidence
	// OutputChanged ends classified-error recovery after scheduling feedback
	// has been sent. The adapter measures writer changes; this flag does not
	// establish receipt by the client.
	OutputChanged bool // observed downstream output change
}

// AlphaEvent records the active search-loop stage and its available
// observations.
type AlphaEvent struct {
	Kind     string                    // search execution stage label
	Provider provider.ProviderSnapshot // stage-selected provider snapshot
	Outcome  AlphaOutcome              // shared forwarding outcome evidence
	// Switches and MaxSwitches describe provider transitions; RetryLimit and
	// RetryCount describe repeated attempts for one provider. Observers
	// interpret counters according to Kind because unrelated event fields
	// remain zero.
	Switches, MaxSwitches, RetryLimit, RetryCount int           // used provider transitions, allowed provider transitions, same-provider retry limit and used same-provider retries
	Elapsed, RetryDelay                           time.Duration // observed phase elapsed time and selected same-provider retry delay
}

// AlphaPorts binds Alpha Search selection, output policy, scheduling
// feedback and completion.
type AlphaPorts interface {
	// SelectAlpha chooses a candidate using ctx and the excluded provider IDs.
	// An error or absent candidate ends selection; the loop consults
	// AlphaClientGone before returning a selection failure.
	SelectAlpha(context.Context, map[int64]struct{}) (AlphaSelection, bool, error)
	// AcquireAlpha waits for the selected provider slot and reports admission.
	// False ends execution with adapter-owned handling; a nonnil release is
	// invoked after ForwardAlpha, before any feedback or completion.
	AcquireAlpha(context.Context, AlphaSelection) (func(), bool)
	// ForwardAlpha performs one search attempt with the shared request body
	// and selected provider. It returns observed output and recovery
	// classification; the loop leaves byte ownership and response emission
	// with the adapter.
	ForwardAlpha(context.Context, AlphaSelection, []byte) AlphaOutcome
	// ReportAlpha records scheduling feedback after the attempt slot has been
	// released. It receives optional result evidence, a success flag and the
	// error, including failures whose output already changed.
	ReportAlpha(context.Context, AlphaSelection, *gatewayexecution.Observation, bool, error)
	// CompleteAlpha submits successful search observations after slot release
	// and scheduling feedback. The loop calls it only for a nonnil result; the
	// implementation owns usage recording and its failures.
	CompleteAlpha(context.Context, AlphaSelection, *gatewayexecution.Observation)
	// SwitchAlpha applies adapter bookkeeping before excluding the current
	// provider from future selection. It also runs when the switch allowance
	// is already exhausted, before the loop returns its terminal failure.
	SwitchAlpha(AlphaSelection)
	// ObserveAlpha receives an execution event synchronously at the indicated
	// stage. Event result pointers and provider data retain their supplied
	// references; observers arrange any copying needed for later processing.
	ObserveAlpha(AlphaEvent)
	// AlphaClientGone reports whether the request adapter considers the client
	// unavailable. The loop uses it to suppress final selection/forwarding
	// failure handling and to stop recovery after reporting a classified
	// failure.
	AlphaClientGone() bool
}

// AlphaFailure identifies terminal search state for the HTTP error adapter.
type AlphaFailure struct {
	Stage    string       // selection, forward or exhausted stage
	Err      error        // direct selection or forwarding error
	Outcome  AlphaOutcome // terminal or prior attempt evidence
	Excluded int          // excluded provider count for selection
}

type alphaAttempt struct {
	ports          AlphaPorts
	body           []byte
	routingStarted time.Time
	current        AlphaSelection
	last           AlphaOutcome
	lastElapsed    time.Duration
	completed      bool
	stopSilently   bool
	terminal       *AlphaFailure
}

// RunAlphaSearch performs admitted search attempts with separate
// same-provider retry and provider-switch accounting via failover.RunRequestWithOptions.
// Nonpositive maxSwitches uses failover.DefaultMaxSwitches; each available release
// callback runs immediately after forwarding, before feedback and completion.
// Nil can mean success, client departure or adapter-handled admission failure.
func RunAlphaSearch(ctx context.Context, body []byte, maxSwitches int, ports AlphaPorts) *AlphaFailure {
	if maxSwitches <= 0 {
		maxSwitches = failover.DefaultMaxSwitches
	}
	attempt := &alphaAttempt{
		ports:          ports,
		body:           body,
		routingStarted: time.Now(),
	}
	_ = failover.RunRequestWithOptions(ctx, maxSwitches, failover.RequestOptions{
		CheckContextBeforeSelect: true,
	}, attempt)
	if attempt.completed || attempt.stopSilently || ctx.Err() != nil {
		return nil
	}
	if attempt.terminal != nil {
		return attempt.terminal
	}
	if ports.AlphaClientGone() {
		return nil
	}
	return &AlphaFailure{Stage: "exhausted", Outcome: attempt.last}
}

func (a *alphaAttempt) SelectRequest(ctx context.Context, excluded map[int64]struct{}, pin int64) (failover.Attempt[AlphaSelection], error) {
	selection, present, err := a.ports.SelectAlpha(scheduler.WithRetryProvider(ctx, pin), excluded)
	if pin != 0 && (errors.Is(err, scheduler.ErrNoAvailableProviders) || (err == nil && !present)) {
		return failover.Attempt[AlphaSelection]{}, err
	}
	if err != nil || !present {
		if a.ports.AlphaClientGone() {
			a.ports.ObserveAlpha(AlphaEvent{Kind: "select_canceled", Outcome: AlphaOutcome{Err: err}})
			a.stopSilently = true
			return failover.Attempt[AlphaSelection]{}, err
		}
		a.terminal = &AlphaFailure{Stage: "selection", Err: err, Outcome: a.last, Excluded: len(excluded)}
		return failover.Attempt[AlphaSelection]{}, err
	}
	a.current = selection
	a.ports.ObserveAlpha(AlphaEvent{Kind: "selected", Provider: selection.Provider})
	limit := selection.RetryLimit
	return failover.Attempt[AlphaSelection]{Target: selection, ProviderID: selection.Provider.ID, Available: true, PoolRetryLimit: &limit}, nil
}

func (a *alphaAttempt) AcquireRequest(ctx context.Context, selection AlphaSelection) (func(), bool) {
	release, acquired := a.ports.AcquireAlpha(ctx, selection)
	if !acquired {
		a.stopSilently = true
		return nil, false
	}
	return release, true
}

func (a *alphaAttempt) ExchangeRequest(ctx context.Context, selection AlphaSelection) AlphaOutcome {
	a.ports.ObserveAlpha(AlphaEvent{Kind: "routing", Elapsed: time.Since(a.routingStarted)})
	started := time.Now()
	outcome := a.ports.ForwardAlpha(ctx, selection, a.body)
	a.lastElapsed = time.Since(started)
	return outcome
}

func (a *alphaAttempt) FinishRequest(ctx context.Context, selection AlphaSelection, outcome AlphaOutcome) (*failover.FailureInfo, error) {
	a.ports.ObserveAlpha(AlphaEvent{Kind: "response", Elapsed: a.lastElapsed})
	if outcome.Err == nil {
		a.ports.ReportAlpha(ctx, selection, outcome.Result, true, nil)
		if outcome.Result != nil {
			a.ports.CompleteAlpha(ctx, selection, outcome.Result)
		}
		a.completed = true
		return nil, nil
	}
	a.ports.ReportAlpha(ctx, selection, outcome.Result, false, outcome.Err)
	if outcome.Failure == nil {
		a.terminal = &AlphaFailure{Stage: "forward", Err: outcome.Err, Outcome: outcome}
		return nil, outcome.Err
	}
	if outcome.OutputChanged || !outcome.Failure.RetryNext {
		a.terminal = &AlphaFailure{Stage: "exhausted", Outcome: outcome}
		return nil, outcome.Err
	}
	if a.ports.AlphaClientGone() {
		a.ports.ObserveAlpha(AlphaEvent{Kind: "forward_canceled", Provider: selection.Provider, Outcome: outcome})
		a.stopSilently = true
		return nil, nil
	}
	a.last = outcome
	return outcome.Failure, outcome.Err
}

func (a *alphaAttempt) RequestSwitch() {
	a.ports.SwitchAlpha(a.current)
}

func (a *alphaAttempt) RequestRetried(_ int64, _, limit int, retry failover.RetryWindow) {
	a.ports.ObserveAlpha(AlphaEvent{Kind: "retry", Provider: a.current.Provider, Outcome: a.last, RetryLimit: limit, RetryCount: retry.Count, RetryDelay: retry.Delay})
}

func (a *alphaAttempt) RequestSwitched(_ int64, _, count, limit int) {
	a.ports.ObserveAlpha(AlphaEvent{Kind: "switch", Provider: a.current.Provider, Outcome: a.last, Switches: count, MaxSwitches: limit})
}
