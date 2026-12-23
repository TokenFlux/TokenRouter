package conversation

import (
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

const (
	NoCompletion Completion = iota
	Partial
	Completed
)

// outcome.go records per-candidate routing, recovery and completion evidence.
// A terminal HTTP response and a result eligible for settlement are independent.

// Outcome separates early local rejection, recoverable failures and usable
// results. Native partial output closes replay but retains measured usage.
type Outcome struct {
	Attempt             execution.TextAttempt
	Err                 error
	Failure             *failover.AttemptFailure
	Completion          Completion
	FirstOutputRecovery bool
	Stop                bool
}

// Completion distinguishes a diagnostic snapshot from chargeable work.
// A completed image can survive a delivery error. A partial receipt remains
// eligible for accounting, but must not report a successful exchange.
type Completion uint8

// InterruptedCompletion keeps measured work from being replayed. A valid zero
// is still a receipt when the operation has no safe recovery left.
func InterruptedCompletion(a execution.TextAttempt) Completion {
	if a.HasReceipt() {
		return Partial
	}
	return NoCompletion
}
