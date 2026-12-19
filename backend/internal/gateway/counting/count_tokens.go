package counting

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// count_tokens.go adapts Anthropic-style token-count ports to the shared
// counting.Run failover loop. Count selection runs in slot-free SelectOnly mode
// and never registers a provider session, so RunCountTokens does not invoke
// ReleaseSession on failure.

// CountPorts supplies slot-free counting selection, fresh payload preparation,
// and execution to RunCountTokens.
type CountPorts interface {
	// Context returns the current nonnil counting request context for failover and
	// waiting.
	Context() context.Context
	// Select captures a counting target using excluded provider identifiers and
	// returns its candidate metadata without acquiring a slot or session.
	Select(map[int64]struct{}, int64) (failover.Selection, error)
	// SelectionFailed handles a counting selection error and any preceding
	// classified failure.
	SelectionFailed(error, *failover.AttemptFailure)
	// Prepare rebuilds the count payload for the selected target and reports
	// whether forwarding can proceed.
	Prepare(failover.Selection) bool
	// Forward performs one count operation using the captured target and newly
	// prepared payload.
	Forward(failover.Selection) *failover.AttemptFailure
	// ForwardFailed observes an ordinary count error using selected metadata.
	ForwardFailed(failover.Selection, error)
	// Exhausted handles the final classified count failure using the last selected
	// target.
	Exhausted(failover.Selection, *failover.AttemptFailure)
	// Canceled handles cancellation observed before selection, dispatch, or retry.
	Canceled()
	failover.TempUnscheduler[*failover.AttemptFailure] // classified provider temporary-exclusion operations
}

// RunCountTokens delegates Anthropic-style token-count attempts to Run with
// temporary unscheduling and failover observation enabled. Because selection
// uses SelectOnly without registering sessions, no session-release callback is
// invoked when an attempt fails.
func RunCountTokens(p CountPorts, maxSwitches int, observe failover.Observe) {
	Run(Ports{
		Context: p.Context,
		Select: func(excluded map[int64]struct{}, pin int64) (failover.Selection, bool, error) {
			selected, err := p.Select(excluded, pin)
			return selected, err == nil, err
		},
		SelectionFailed: func(err error, last *failover.AttemptFailure, _ bool) {
			p.SelectionFailed(err, last)
		},
		Prepare:         p.Prepare,
		Forward:         p.Forward,
		ForwardFailed:   p.ForwardFailed,
		Exhausted:       p.Exhausted,
		Canceled:        p.Canceled,
		TempUnscheduler: p,
	}, maxSwitches, observe)
}
