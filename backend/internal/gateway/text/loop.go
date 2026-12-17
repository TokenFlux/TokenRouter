package text

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// loop.go owns the single serial selection loop. Group changes only replace
// the admitted route. Recovery allowances live until this request finishes.

// Ports binds resource ownership and protocol-specific output to the loop.
type Ports interface {
	Context() context.Context
	Begin()
	Finish(served bool)
	CanAttempt() bool
	Select(map[int64]struct{}) (Selection, error)
	Acquire() bool
	Forward() Outcome
	RecoveryPorts
	ResultPorts
}

// RecoveryPorts exposes the HTTP replay guard and provider health effects.
type RecoveryPorts interface {
	TryGroupFallback(error) (handled, retry bool)
	RetryReady(*AttemptFailure) bool
	Switched(*AttemptFailure, int, int)
	failover.TempUnscheduler[*AttemptFailure]
}

// ResultPorts renders terminal errors and snapshots accepted results before
// the request-scoped HTTP state can be reused.
type ResultPorts interface {
	SelectionFailure(error, int, *AttemptFailure)
	Exhausted(*AttemptFailure)
	OtherFailure(error)
	Success()
	Complete()
	Completed(int)
}

// Run retains the selected plan by value and counts only Forward calls.
// A rejected continuation never spends a switch or registers a completion.
// @project-doc docs/architecture/gateway_request_lifecycle.md#account_selection_and_failover
func Run(options Options, p Ports) (result execution.ExecutionResult, err error) {
	served := false
	defer func() { p.Finish(served) }()
	p.Begin()
	state := failover.NewFailoverState[*AttemptFailure](options.MaxSwitches, options.Observe)
	var skipped *AttemptFailure
	for {
		if !p.CanAttempt() {
			return result, rejected(p.Context().Err())
		}
		selected, selectErr := p.Select(state.FailedProviderIDs)
		if selectErr != nil {
			if !p.CanAttempt() {
				return result, rejected(p.Context().Err())
			}
			// Only a capacity miss after an admitted recovery can reopen the
			// provider set. Business/credential and protocol errors are terminal.
			last := state.LastFailoverErr
			if last != nil && errors.Is(selectErr, scheduler.ErrNoAvailableProviders) {
				switch state.HandleSelectionExhausted(p.Context()) {
				case failover.FailoverContinue:
					continue
				case failover.FailoverCanceled:
					p.CanAttempt()
					return result, rejected(p.Context().Err())
				}
			}
			if last == nil {
				last = skipped
			}
			p.SelectionFailure(selectErr, len(state.FailedProviderIDs), last)
			return result, selectErr
		}
		if !selected.Available {
			return result, ErrExecutionRejected
		}
		if selected.Skip != nil {
			state.Exclude(selected.Provider.ID)
			skipped = selected.Skip
			continue
		}
		if !p.Acquire() {
			return result, ErrExecutionRejected
		}
		out := p.Forward()
		result = execution.ExecutionResult{Attempts: result.Attempts + 1, Attempt: out.Attempt, Provider: selected.Provider, Plan: selected.Plan, PlanProvided: selected.PlanProvided}
		if out.Stop || errors.Is(out.Err, admission.ErrModelPricingRejected) || admission.IsChatCostRejected(out.Err) {
			return result, rejected(out.Err)
		}
		if out.Err == nil || out.Images && !out.NativePartial {
			served = out.Attempt.Served || out.HasResult
			p.Success()
			p.Complete()
			p.Completed(state.SwitchCount)
			return result, out.Err
		}
		if !out.NativePartial {
			if handled, retry := p.TryGroupFallback(out.Err); handled {
				if !retry || !state.BeginFallback() {
					return result, out.Err
				}
				skipped = nil
				continue
			}
			if failure := out.Failure; failure != nil {
				if !p.RetryReady(failure) {
					return result, out.Err
				}
				previous := state.SwitchCount
				action := state.Recover(p.Context(), p, failover.Recovery{
					ProviderID: selected.Provider.ID, Platform: selected.Provider.Platform,
					RetryLimit: selected.RetryLimit, OAuth: selected.OAuth, FirstOutput: out.FirstOutputRecovery,
				}, failure)
				switch action {
				case failover.FailoverContinue:
					if state.SwitchCount > previous {
						p.Switched(failure, state.SwitchCount, state.MaxSwitches)
					}
					continue
				case failover.FailoverCanceled:
					p.CanAttempt()
					return result, rejected(p.Context().Err())
				default:
					p.Exhausted(failure)
					return result, out.Err
				}
			}
		}
		p.OtherFailure(out.Err)
		if out.HasResult {
			served = out.Attempt.Served || out.Attempt.HasUsage
			p.Complete()
		}
		return result, out.Err
	}
}

// rejected distinguishes local cancellation from an adapter-owned response.
func rejected(err error) error {
	if err != nil {
		return err
	}
	return ErrExecutionRejected
}
