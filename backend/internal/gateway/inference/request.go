package inference

import (
	"context"
	"errors"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// request.go shares one retry and completion lifecycle for Embeddings and
// standalone Alpha Search. The endpoint chooses its own provider constraints,
// same-provider budget and forwarding behavior. Slots are released before
// scheduling feedback and completion, even for a terminal delivery error.

// Selection pairs the selected provider snapshot with its
// same-provider retry limit.
type Selection struct {
	Provider   provider.ProviderSnapshot // selected request provider snapshot
	RetryLimit int                       // same-provider retry policy limit
}

// Outcome carries request observations and recovery classification from
// one forwarding call.
type Outcome struct {
	// Result may accompany an error or be absent on success. Run
	// passes it to reporting, and invokes successful completion only when the
	// pointer is nonnil.
	Result *gatewayexecution.Observation // optional request response observations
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

// Event records the active inference stage and its available
// observations.
type Event struct {
	Kind     string                    // request execution stage label
	Provider provider.ProviderSnapshot // stage-selected provider snapshot
	Outcome  Outcome                   // shared forwarding outcome evidence
	// Switches and MaxSwitches describe provider transitions; RetryLimit and
	// RetryCount describe repeated attempts for one provider. Observers
	// interpret counters according to Kind because unrelated event fields
	// remain zero.
	Switches, MaxSwitches, RetryLimit, RetryCount int // used provider transitions, allowed provider transitions, same-provider retry limit and used same-provider retries
	Excluded                                      int
	Elapsed, RetryDelay                           time.Duration // observed phase elapsed time and selected same-provider retry delay
}

// Ports binds request selection, output policy, scheduling
// feedback and completion.
type Ports interface {
	// Select chooses a candidate using ctx and the excluded provider IDs.
	// An error or absent candidate ends selection; the loop consults
	// ClientGone before returning a selection failure.
	Select(context.Context, map[int64]struct{}) (Selection, bool, error)
	// Acquire waits for the selected provider slot and reports admission.
	// False ends execution with adapter-owned handling; a nonnil release is
	// invoked after Forward, before any feedback or completion.
	Acquire(context.Context, Selection) (func(), bool)
	// Forward performs one request attempt with the shared request body
	// and selected provider. It returns observed output and recovery
	// classification; the loop leaves byte ownership and response emission
	// with the adapter.
	Forward(context.Context, Selection, []byte) Outcome
	// Report receives successful receipts or failed exchanges after slot
	// release. A delivered rejection without a receipt or a canceled
	// dispatch has no scheduling effect.
	Report(context.Context, Selection, *gatewayexecution.Observation, bool, error)
	// Complete submits successful request observations after slot release
	// and scheduling feedback. The loop calls it only for a nonnil result; the
	// implementation owns usage recording and its failures.
	Complete(context.Context, Selection, *gatewayexecution.Observation)
	// Switch applies adapter bookkeeping before excluding the current
	// provider from future selection. It also runs when the switch allowance
	// is already exhausted, before the loop returns its terminal failure.
	Switch(Selection)
	// Observe receives an execution event synchronously at the indicated
	// stage. Event result pointers and provider data retain their supplied
	// references; observers arrange any copying needed for later processing.
	Observe(Event)
	// ClientGone reports whether the request adapter considers the client
	// unavailable. The loop uses it to suppress final selection/forwarding
	// failure handling and to stop recovery after reporting a classified
	// failure.
	ClientGone() bool
}

// Failure identifies terminal request state for the HTTP error adapter.
type Failure struct {
	Stage    string  // selection, forward or exhausted stage
	Err      error   // direct selection or forwarding error
	Outcome  Outcome // terminal or prior attempt evidence
	Excluded int     // excluded provider count for selection
}

type attempt struct {
	ports          Ports
	body           []byte
	routingStarted time.Time
	current        Selection
	last           Outcome
	lastElapsed    time.Duration
	switches       int
	completed      bool
	stopSilently   bool
	terminal       *Failure
}

// Run performs admitted request attempts with separate
// same-provider retry and provider-switch accounting via failover.RunRequestWithOptions.
// Nonpositive maxSwitches uses failover.DefaultMaxSwitches; each available release
// callback runs immediately after forwarding, before feedback and completion.
// Nil can mean success, client departure or adapter-handled admission failure.
// @project-doc docs/decisions/gateway_execution.md#attempt_contract
func Run(ctx context.Context, body []byte, maxSwitches int, ports Ports) *Failure {
	if maxSwitches <= 0 {
		maxSwitches = failover.DefaultMaxSwitches
	}
	current := &attempt{
		ports:          ports,
		body:           body,
		routingStarted: time.Now(),
	}
	_ = failover.RunRequestWithOptions(ctx, maxSwitches, failover.RequestOptions{
		CheckContextBeforeSelect: true,
	}, current)
	if current.completed || current.stopSilently || ctx.Err() != nil {
		return nil
	}
	if current.terminal != nil {
		return current.terminal
	}
	if ports.ClientGone() {
		return nil
	}
	return &Failure{Stage: "exhausted", Outcome: current.last}
}

func (a *attempt) SelectRequest(ctx context.Context, excluded map[int64]struct{}, pin int64) (failover.Attempt[Selection], error) {
	selection, present, err := a.ports.Select(scheduler.WithRetryProvider(ctx, pin), excluded)
	if pin != 0 && (errors.Is(err, scheduler.ErrNoAvailableProviders) || (err == nil && !present)) {
		return failover.Attempt[Selection]{}, err
	}
	if err != nil || !present {
		if a.ports.ClientGone() {
			a.ports.Observe(Event{Kind: "select_canceled", Outcome: Outcome{Err: err}})
			a.stopSilently = true
			return failover.Attempt[Selection]{}, err
		}
		stage := "selection"
		if err == nil {
			stage = "empty_selection"
		} else {
			a.ports.Observe(Event{Kind: "select_failed", Outcome: Outcome{Err: err}, Excluded: len(excluded)})
		}
		a.terminal = &Failure{Stage: stage, Err: err, Outcome: a.last, Excluded: len(excluded)}
		return failover.Attempt[Selection]{}, err
	}
	a.current = selection
	a.ports.Observe(Event{Kind: "selected", Provider: selection.Provider})
	return failover.Attempt[Selection]{Target: selection, ProviderID: selection.Provider.ID, Available: true, PoolRetryLimit: selection.RetryLimit}, nil
}

func (a *attempt) AcquireRequest(ctx context.Context, selection Selection) (func(), bool) {
	release, acquired := a.ports.Acquire(ctx, selection)
	if !acquired {
		a.stopSilently = true
		return nil, false
	}
	return release, true
}

func (a *attempt) ExchangeRequest(ctx context.Context, selection Selection) Outcome {
	a.ports.Observe(Event{Kind: "routing", Elapsed: time.Since(a.routingStarted)})
	started := time.Now()
	outcome := a.ports.Forward(ctx, selection, a.body)
	a.lastElapsed = time.Since(started)
	return outcome
}

func (a *attempt) FinishRequest(ctx context.Context, selection Selection, outcome Outcome) (*failover.FailureInfo, error) {
	a.ports.Observe(Event{Kind: "response", Elapsed: a.lastElapsed})
	// The adapter can deliver an upstream rejection verbatim or through an
	// administrator rule. Neither owns a receipt or a recovery decision.
	if outcome.Err == nil && outcome.Result == nil {
		a.stopSilently = true
		return nil, nil
	}
	if outcome.Err == nil {
		a.ports.Report(ctx, selection, outcome.Result, true, nil)
		a.ports.Complete(ctx, selection, outcome.Result)
		a.ports.Observe(Event{Kind: "completed", Provider: selection.Provider, Switches: a.switches})
		a.completed = true
		return nil, nil
	}
	if a.ports.ClientGone() || ctx.Err() != nil {
		a.ports.Observe(Event{Kind: "forward_canceled", Provider: selection.Provider, Outcome: outcome})
		a.stopSilently = true
		return nil, nil
	}
	a.ports.Report(ctx, selection, outcome.Result, false, outcome.Err)
	if outcome.Failure == nil {
		a.terminal = &Failure{Stage: "forward", Err: outcome.Err, Outcome: outcome}
		return nil, outcome.Err
	}
	if outcome.OutputChanged || !outcome.Failure.RetryNext {
		a.terminal = &Failure{Stage: "exhausted", Outcome: outcome}
		return nil, outcome.Err
	}
	a.last = outcome
	return outcome.Failure, outcome.Err
}

func (a *attempt) RequestSwitch() {
	a.ports.Switch(a.current)
}

func (a *attempt) RequestRetried(_ int64, _, limit int, retry failover.RetryWindow) {
	a.ports.Observe(Event{Kind: "retry", Provider: a.current.Provider, Outcome: a.last, RetryLimit: limit, RetryCount: retry.Count, RetryDelay: retry.Delay})
}

func (a *attempt) RequestSwitched(_ int64, _, count, limit int) {
	a.switches = count
	a.ports.Observe(Event{Kind: "switch", Provider: a.current.Provider, Outcome: a.last, Switches: count, MaxSwitches: limit})
}
