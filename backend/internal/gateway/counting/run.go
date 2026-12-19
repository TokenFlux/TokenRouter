package counting

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// run.go coordinates serial token-counting attempts behind one shared failover
// loop so Anthropic count_tokens and OpenAI Responses input_tokens enforce the
// same pin-matching, dispatch-window, temporary-unscheduling, cancellation, and
// failover-observation semantics without duplicating retry state.

// Ports binds counting selection, optional payload preparation, forwarding,
// optional resource release, and terminal callbacks to Run.
type Ports struct {
	// Context returns the current nonnil counting request context for failover
	// and retry waiting.
	Context func() context.Context
	// Select chooses a target outside excluded, optionally pinned to pin when
	// retrying the same provider.
	Select func(excluded map[int64]struct{}, pin int64) (failover.Selection, bool, error)
	// SelectionFailed handles a selection error, unavailable target, or pinned
	// provider mismatch alongside any preceding classified failure.
	SelectionFailed func(err error, last *failover.AttemptFailure, available bool)
	// Prepare optionally rebuilds the attempt payload for the selected target.
	// Returning false stops the loop after releasing the selected target.
	Prepare func(failover.Selection) bool
	// Release optionally retires a selected resource when the attempt is aborted
	// before Forward runs (for example on a pin mismatch, Prepare failure, or
	// expired dispatch window).
	Release func(failover.Selection)
	// Forward executes one counting exchange and returns nil on success.
	Forward func(failover.Selection) *failover.AttemptFailure
	// ForwardFailed observes an unclassified forwarding error before returning.
	ForwardFailed func(failover.Selection, error)
	// Exhausted reports the terminal classified failure when retries and switches
	// are exhausted.
	Exhausted func(failover.Selection, *failover.AttemptFailure)
	// Canceled optionally runs when the request context is canceled before
	// selection, dispatch, or retry completion.
	Canceled func()
	// TempUnscheduler optionally applies cooldowns to retryable provider failures.
	TempUnscheduler failover.TempUnscheduler[*failover.AttemptFailure]
	// ExhaustOnPinMiss calls Exhausted instead of SelectionFailed when a pinned
	// retry target is unavailable and the provider switch budget is exhausted.
	ExhaustOnPinMiss bool
}

// Run executes serial token-counting attempts with failover accounting, pin
// verification, optional temporary unscheduling, and failover observation.
func Run(p Ports, maxSwitches int, observe failover.Observe) {
	state := failover.NewFailoverState[*failover.AttemptFailure](maxSwitches, observe)
	cancel := func() {
		if p.Canceled != nil {
			p.Canceled()
		}
	}
	release := func(selected failover.Selection) {
		if p.Release != nil {
			p.Release(selected)
		}
	}
	var pin int64
	for {
		if p.Context().Err() != nil {
			cancel()
			return
		}
		selected, available, err := p.Select(state.FailedProviderIDs, pin)
		if err != nil || !available {
			if pin != 0 && (err == nil || errors.Is(err, scheduler.ErrNoAvailableProviders)) {
				if state.Switch(p.Context(), pin).Action == failover.SwitchProvider {
					pin = 0
					continue
				}
				if p.ExhaustOnPinMiss {
					p.Exhausted(failover.Selection{}, state.LastFailoverErr)
					return
				}
			}
			p.SelectionFailed(err, state.LastFailoverErr, available)
			return
		}
		if pin != 0 && selected.Provider.ID != pin {
			release(selected)
			p.SelectionFailed(scheduler.ErrNoAvailableProviders, state.LastFailoverErr, false)
			return
		}
		pin = 0
		if p.Prepare != nil && !p.Prepare(selected) {
			release(selected)
			return
		}
		if !state.CanDispatch(p.Context(), selected.Provider.ID) {
			release(selected)
			if p.Context().Err() != nil {
				cancel()
				return
			}
			if state.Switch(p.Context(), selected.Provider.ID).Action != failover.SwitchProvider {
				p.Exhausted(selected, state.LastFailoverErr)
				return
			}
			continue
		}
		failure := p.Forward(selected)
		if failure == nil {
			return
		}
		if failure.Policy == nil {
			p.ForwardFailed(selected, failure.Cause)
			return
		}
		decision := state.Recover(p.Context(), p.TempUnscheduler, failover.Recovery{ProviderID: selected.Provider.ID, RetryLimit: selected.RetryLimit}, failure)
		if p.Context().Err() != nil {
			cancel()
			return
		}
		switch decision.Action {
		case failover.RetrySameProvider:
			pin = decision.ProviderID
			if !failover.SleepWithContext(p.Context(), decision.Delay) {
				cancel()
				return
			}
		case failover.SwitchProvider:
			continue
		default:
			p.Exhausted(selected, failure)
			return
		}
	}
}
