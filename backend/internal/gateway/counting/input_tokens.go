package counting

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// input_tokens.go adapts Responses input-token counting ports to the shared
// counting.Run failover loop so pin verification, optional temporary
// unscheduling, and failover observation stay aligned with count_tokens.

// InputTokensPorts supplies input-count selection, forwarding, resource
// release, and terminal output operations. Forward releases any selected
// provider resource before returning; the loop performs no user-slot
// acquisition or generation completion submission.
type InputTokensPorts interface {
	// Context returns the current nonnil counting request context used by
	// same-provider waiting.
	Context() context.Context
	// Select captures a usable count target using excluded provider IDs and
	// reports availability.
	Select(map[int64]struct{}, int64) (failover.Selection, bool, error)
	// SelectionFailed handles selection error or unavailable target alongside
	// preceding failure and availability evidence.
	SelectionFailed(error, *failover.AttemptFailure, bool)
	// Forward counts the supplied selection and releases any selected provider
	// resource before returning.
	Forward(failover.Selection) *failover.AttemptFailure
	// Release retires a selected target when the attempt does not reach Forward.
	Release()
	// ForwardFailed handles an unclassified count failure with selected provider
	// metadata.
	ForwardFailed(failover.Selection, error)
	// Exhausted formats the classified count failure when retry is disallowed or
	// switching allowance ends.
	Exhausted(*failover.AttemptFailure)
}

// RunInputTokens delegates Responses input-token counting to Run, preserving
// pin mismatch rejection (with Release), optional failover observation, and
// optional TempUnscheduler support when implemented by p.
func RunInputTokens(p InputTokensPorts, maxSwitches int, observe ...failover.Observe) {
	var obs failover.Observe
	if len(observe) > 0 {
		obs = observe[0]
	}
	unscheduler, _ := p.(failover.TempUnscheduler[*failover.AttemptFailure])
	Run(Ports{
		Context:         p.Context,
		Select:          p.Select,
		SelectionFailed: p.SelectionFailed,
		Release: func(failover.Selection) {
			p.Release()
		},
		Forward:       p.Forward,
		ForwardFailed: p.ForwardFailed,
		Exhausted: func(_ failover.Selection, failure *failover.AttemptFailure) {
			p.Exhausted(failure)
		},
		TempUnscheduler:  unscheduler,
		ExhaustOnPinMiss: true,
	}, maxSwitches, obs)
}
