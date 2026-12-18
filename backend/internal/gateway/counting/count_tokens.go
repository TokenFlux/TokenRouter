package counting

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// count_tokens.go runs Anthropic-style token-count attempts with provider
// selection and classified failure recovery. The loop performs no request-slot
// acquisition or completion submission, leaving one-count execution and its
// resources to the adapter.
//
// Failover state maintains exclusions, delays and switch allowance after a
// classified error. Every failed Forward releases the captured session before
// another selection or terminal cancellation/exhaustion handling; an ordinary
// unclassified error is observed before that release. Preparation rejection and
// successful forwarding return through their adapter-owned paths. failover.Selection
// failure receives the preceding classified failure so the HTTP layer can
// distinguish initial unavailability from exhausted counting attempts.

// CountPorts supplies slot-free counting selection, fresh payload preparation,
// execution and failed-session release. Its adapter owns request output and
// upstream resources; RunCountTokens owns failover accounting and calls cleanup
// on failed forwarding.
type CountPorts interface {
	// Context returns the current nonnil counting request context for failover and
	// waiting. failover.Selection and forwarding retain their own cancellation handling,
	// while the loop uses this context after classified failures.
	Context() context.Context
	// Select captures a counting target using excluded provider identifiers and
	// returns its candidate metadata. It acquires no request slot; failed
	// selection is reported with the last classified attempt evidence.
	Select(map[int64]struct{}, int64) (failover.Selection, error)
	// SelectionFailed handles a counting selection error and any preceding
	// classified failure. It owns final output for initial or exhausted selection,
	// and the loop ends without forwarding another target.
	SelectionFailed(error, *failover.AttemptFailure)
	// Prepare rebuilds the count payload for the selected target and reports
	// whether forwarding can proceed. False ends this sequence; the adapter owns
	// any parse/admission error response and preparation cleanup.
	Prepare(failover.Selection) bool
	// Forward performs one count operation using the captured target and newly
	// prepared payload. Nil failure ends successfully; nonnil failure
	// distinguishes ordinary errors from policy-driven failover, with upstream
	// resources owned by the adapter.
	Forward(failover.Selection) *failover.AttemptFailure
	// ForwardFailed observes an ordinary count error using selected metadata
	// before ReleaseSession. The adapter owns any output already produced by
	// Forward, and the loop stops after releasing that failed session.
	ForwardFailed(failover.Selection, error)
	// ReleaseSession releases the reservation associated with a failed counting
	// target. It runs after failed Forward and before reselection or terminal
	// handling; concrete HTTP cleanup uses an independent context when request
	// cancellation has occurred.
	ReleaseSession(failover.Selection)
	// Exhausted handles the final classified count failure using the last selected
	// target. The session has already been released, and the adapter owns error
	// formatting for this exhausted request.
	Exhausted(failover.Selection, *failover.AttemptFailure)
	// Canceled handles cancellation recognized after a classified count failure.
	// Failed-session release runs first, and the loop then returns without another
	// preparation, selection or forwarding operation.
	Canceled()
	failover.TempUnscheduler[*failover.AttemptFailure] // classified provider temporary-exclusion operations
}

// RunCountTokens serially selects and prepares token-count attempts using
// failover's configured switch allowance. Adapters supply usable operations and
// a nonnil current context, own upstream resources, and handle local request
// output.
//
// A classified failure enters failover accounting before the failed session is
// released, then continuation rebuilds payload for another selection.
// Cancellation and exhaustion invoke their terminal operations after that same
// release. Ordinary errors are observed and released directly; successful
// forwarding and preparation rejection return through adapter-owned handling.
// The loop acquires no request slot and submits no generation completion or
// funds work.
func RunCountTokens(p CountPorts, maxSwitches int, observe failover.Observe) {
	state := failover.NewFailoverState[*failover.AttemptFailure](maxSwitches, observe)
	var pin int64
	for {
		if p.Context().Err() != nil {
			p.Canceled()
			return
		}
		selected, err := p.Select(state.FailedProviderIDs, pin)
		if err != nil {
			if pin != 0 && errors.Is(err, scheduler.ErrNoAvailableProviders) && state.Switch(p.Context(), pin).Action == failover.SwitchProvider {
				pin = 0
				continue
			}
			p.SelectionFailed(err, state.LastFailoverErr)
			return
		}
		if pin != 0 && selected.Provider.ID != pin {
			p.ReleaseSession(selected)
			p.SelectionFailed(scheduler.ErrNoAvailableProviders, state.LastFailoverErr)
			return
		}
		pin = 0
		if !p.Prepare(selected) {
			p.ReleaseSession(selected)
			return
		}
		if !state.CanDispatch(p.Context(), selected.Provider.ID) {
			p.ReleaseSession(selected)
			if p.Context().Err() != nil {
				p.Canceled()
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
			p.ReleaseSession(selected)
			return
		}
		p.ReleaseSession(selected)
		decision := state.Recover(p.Context(), p, failover.Recovery{ProviderID: selected.Provider.ID, RetryLimit: selected.RetryLimit}, failure)
		if p.Context().Err() != nil {
			p.Canceled()
			return
		}
		switch decision.Action {
		case failover.RetrySameProvider:
			pin = decision.ProviderID
			if !failover.SleepWithContext(p.Context(), decision.Delay) {
				p.Canceled()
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
