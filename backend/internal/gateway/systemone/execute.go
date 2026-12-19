package systemone

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// execute.go runs SystemOne provider attempts and routes served results to
// completion or missing-usage observation. Served results finish the attempt:
// valid usage reaches completion, while missing usage reaches its observation
// callback, and neither result starts another provider inference.
//
// Unserved failures can retry on the held provider according to failover
// policy, then switch within an independent outer budget if response commitment
// still permits it. Reporting and completion run before the acquired provider
// release callback. Same-provider backoff is cancellable, and the outer loop
// checks cancellation before selection and switching. Acquisition refusal
// returns the current context error; the HTTP adapter can already have
// presented a local slot error while that context remains live.

// ErrNoProvider reports that selection returned no usable SystemOne provider
// for the request.
var ErrNoProvider = errors.New("no available SystemOne provider")

// Outcome holds an exchange result and the retry state allowed by the gateway.
type Outcome struct {
	Result     upstream.AttemptResult // observed selected attempt result
	Err        error                  // exchange or output failure
	Failure    *failover.FailureInfo  // optional classified recovery decision
	RetryLimit int                    // ordinary same-provider retry allowance
}

// Ports supplies provider selection, slot acquisition, exchange, completion,
// and health feedback for a request.
type Ports interface {
	// Select returns an eligible provider outside excluded and prepares
	// request-local exchange state. A zero provider identifier means unavailable;
	// selection errors return directly unless a prior failure supplies the final
	// cause.
	Select(context.Context, map[int64]struct{}) (provider.ProviderSnapshot, error)
	// Acquire obtains the selected provider slot and its release callback. A
	// false result ends Run with ctx.Err, which can be nil when an adapter has
	// already handled the local refusal response.
	Acquire(context.Context) (func(), bool)
	// Forward exchanges once on the currently acquired provider and returns
	// observed output, usage, and failure decisions. The loop can call it
	// repeatedly within that lease when same-provider retries remain eligible.
	Forward(context.Context) Outcome
	// Report observes every exchange outcome before usage completion or retry
	// handling. It runs synchronously while the provider slot remains held,
	// allowing health feedback to use the current attempt state.
	Report(context.Context, Outcome)
	// Complete captures served results with observed usage before the provider
	// slot is released. The loop calls it even when output reports an error,
	// retaining usage that already represents served work.
	Complete(context.Context, upstream.AttemptResult)
	// MissingUsage observes a served result whose usage is unavailable before
	// releasing the provider slot. Such an answer ends recovery, and the callback
	// records the missing-usage outcome separately from billing completion.
	MissingUsage(context.Context, upstream.AttemptResult)
	// Switch synchronously records an outer provider change after exclusion is
	// added.
	Switch()
}

type systemOneAttempt struct {
	ports   Ports
	pending []Outcome
}

// Run executes SystemOne with same-provider retries inside a separate
// provider-switch budget via failover.RunRequestWithOptions with
// HoldSlotAcrossRetry enabled. Negative maxSwitches permits the initial
// provider alone, and a nil release callback is accepted for a successful
// acquisition.
//
// Each held slot stays open across same-provider retry waits and exchanges, and
// is released before Report, Complete, MissingUsage, provider switching, or
// exit. Acquire refusal returns ctx.Err directly, including nil when that
// context remains live.
// @project-doc docs/interfaces/jev_upstream.md#systemone_usage
func Run(ctx context.Context, maxSwitches int, ports Ports) error {
	return failover.RunRequestWithOptions(ctx, max(0, maxSwitches), failover.RequestOptions{
		HoldSlotAcrossRetry:      true,
		CheckContextBeforeSelect: true,
		ReturnCanceledError:      true,
	}, &systemOneAttempt{ports: ports})
}

func (a *systemOneAttempt) SelectRequest(ctx context.Context, excluded map[int64]struct{}, _ int64) (failover.Attempt[provider.ProviderSnapshot], error) {
	selected, err := a.ports.Select(ctx, excluded)
	if err != nil {
		return failover.Attempt[provider.ProviderSnapshot]{}, err
	}
	if selected.ID == 0 {
		return failover.Attempt[provider.ProviderSnapshot]{}, ErrNoProvider
	}
	return failover.Attempt[provider.ProviderSnapshot]{Target: selected, ProviderID: selected.ID, Available: true}, nil
}

func (a *systemOneAttempt) AcquireRequest(ctx context.Context, _ provider.ProviderSnapshot) (func(), bool) {
	return a.ports.Acquire(ctx)
}

func (a *systemOneAttempt) ExchangeRequest(ctx context.Context, _ provider.ProviderSnapshot) Outcome {
	outcome := a.ports.Forward(ctx)
	a.pending = append(a.pending, outcome)
	return outcome
}

func (a *systemOneAttempt) ClassifyRequest(_ provider.ProviderSnapshot, outcome Outcome) (*failover.FailureInfo, int, error) {
	if !outcome.canRetry() {
		return nil, 0, outcome.Err
	}
	return outcome.Failure, outcome.RetryLimit, outcome.Err
}

func (a *systemOneAttempt) FinishRequest(ctx context.Context, _ provider.ProviderSnapshot, outcome Outcome) (*failover.FailureInfo, error) {
	for _, recorded := range a.pending {
		a.ports.Report(ctx, recorded)
	}
	a.pending = nil
	// Retain completion for served work even when its exchange reports an output
	// error; missing usage is observed separately and cannot authorize a normal
	// settlement.
	if outcome.Result.Served {
		if outcome.Result.HasUsage {
			a.ports.Complete(ctx, outcome.Result)
		} else {
			a.ports.MissingUsage(ctx, outcome.Result)
		}
	}
	if !outcome.canRetry() {
		return nil, outcome.Err
	}
	return outcome.Failure, outcome.Err
}

func (a *systemOneAttempt) RequestSwitch() {}

func (a *systemOneAttempt) RequestRetried(int64, int, int, failover.RetryWindow) {}

func (a *systemOneAttempt) RequestSwitched(int64, int, int, int) {
	a.ports.Switch()
}

// canRetry reports whether this failed outcome permits replay before service
// or output commitment. It requires RetryNext and a nonnil classified failure;
// served, HTTP-committed, and retry-committed outcomes refuse recovery.
func (o Outcome) canRetry() bool {
	return o.Err != nil && o.Failure != nil && o.Failure.RetryNext && !o.Result.Served && !o.Result.HTTPCommitted && !o.Result.RetryCommitted
}
