package conversation

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// loop.go owns the single serial selection loop. The admitted route
// and request-wide recovery allowances survive every provider change.

var ErrExecutionRejected = errors.New("text execution rejected by request operation")

// Options separates configured ceilings from per-provider retry policy.
type Options struct {
	MaxSwitches int
	Observe     failover.Observe
}

// Ports binds resource ownership and protocol-specific output to the loop.
type Ports interface {
	Context() context.Context
	Begin()
	Finish(served bool)
	CanAttempt() bool
	Select(map[int64]struct{}, int64) (failover.Selection, error)
	Acquire() bool
	Release()
	Forward() Outcome

	RetryReady(*failover.AttemptFailure) bool
	Switched(*failover.AttemptFailure, int, int)
	failover.TempUnscheduler[*failover.AttemptFailure]

	SelectionFailure(error, int, *failover.AttemptFailure)
	Exhausted(*failover.AttemptFailure)
	OtherFailure(error)
	Success()
	// Complete snapshots accepted results before the request-scoped HTTP state can be reused.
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
	state := failover.NewFailoverState[*failover.AttemptFailure](options.MaxSwitches, options.Observe)
	var skipped *failover.AttemptFailure
	var pin int64
	for {
		if !p.CanAttempt() {
			return result, rejected(p.Context().Err())
		}
		selected, selectErr := p.Select(state.FailedProviderIDs, pin)
		if selectErr != nil {
			if !p.CanAttempt() {
				return result, rejected(p.Context().Err())
			}
			// Only a capacity miss after an admitted recovery can reopen the
			// provider set. Business/credential and protocol errors are terminal.
			last := state.LastFailoverErr
			if last != nil && errors.Is(selectErr, scheduler.ErrNoAvailableProviders) {
				if pin != 0 {
					decision := state.Switch(p.Context(), pin)
					if decision.Action != failover.SwitchProvider {
						p.Exhausted(last)
						return result, last.Cause
					}
					p.Switched(last, state.SwitchCount, state.MaxSwitches)
					pin = 0
					continue
				}
				if decision := state.SelectionExhausted(p.Context()); decision.Action == failover.ReopenCandidates {
					if !failover.SleepWithContext(p.Context(), decision.Delay) {
						p.CanAttempt()
						return result, rejected(p.Context().Err())
					}
					continue
				}
			}
			if last == nil {
				last = skipped
			}
			p.SelectionFailure(selectErr, len(state.FailedProviderIDs), last)
			return result, selectErr
		}
		if !selected.Available || pin != 0 && selected.Provider.ID != pin {
			return result, ErrExecutionRejected
		}
		pin = 0
		if selected.Skip != nil {
			state.Exclude(selected.Provider.ID)
			skipped = selected.Skip
			continue
		}
		if !p.Acquire() {
			return result, ErrExecutionRejected
		}
		// Capacity and queue waits may consume the remaining provider window.
		if !state.CanDispatch(p.Context(), selected.Provider.ID) {
			p.Release()
			if !p.CanAttempt() {
				return result, rejected(p.Context().Err())
			}
			last := state.LastFailoverErr
			if last == nil {
				return result, ErrExecutionRejected
			}
			if state.Switch(p.Context(), selected.Provider.ID).Action != failover.SwitchProvider {
				p.Exhausted(last)
				return result, last.Cause
			}
			p.Switched(last, state.SwitchCount, state.MaxSwitches)
			continue
		}
		out := p.Forward()
		result = execution.ExecutionResult{Attempts: result.Attempts + 1, Attempt: out.Attempt, Provider: selected.Provider, Plan: selected.Plan, PlanProvided: selected.PlanProvided}
		if out.Stop || errors.Is(out.Err, admission.ErrModelPricingRejected) || admission.IsAPICostRejected(out.Err) {
			return result, rejected(out.Err)
		}
		if out.Err == nil && out.Completion == NoCompletion {
			// Counting, local interceptions and empty diagnostics provide no generation receipt.
			served = out.Attempt.Served
			return result, nil
		}
		if out.Completion == Completed {
			served = out.Attempt.Served || out.Completion == Completed
			p.Success()
			p.Complete()
			p.Completed(state.SwitchCount)
			return result, out.Err
		}
		if failure := out.Failure; failure != nil && (out.Completion != Partial || !out.Attempt.Served) {
			if !p.RetryReady(failure) {
				return result, out.Err
			}
			decision := state.Recover(p.Context(), p, failover.Recovery{ProviderID: selected.Provider.ID, RetryLimit: selected.RetryLimit, FirstOutput: out.FirstOutputRecovery}, failure)
			switch decision.Action {
			case failover.RetrySameProvider:
				pin = decision.ProviderID
				if !failover.SleepWithContext(p.Context(), decision.Delay) {
					p.CanAttempt()
					return result, rejected(p.Context().Err())
				}
				continue
			case failover.SwitchProvider:
				p.Switched(failure, state.SwitchCount, state.MaxSwitches)
				continue
			default:
				if !p.CanAttempt() {
					return result, rejected(p.Context().Err())
				}
				p.Exhausted(failure)
				return result, out.Err
			}
		}
		p.OtherFailure(out.Err)
		// A reader can return a diagnostic result for a rejected first frame.
		// Only observed work (including an explicit zero-usage receipt) is
		// eligible for partial completion.
		if out.Completion == Partial {
			served = true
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
