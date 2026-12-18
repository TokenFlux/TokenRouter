package conversation

import (
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// outcome.go records per-candidate routing, recovery and completion evidence.
// A terminal HTTP response and a result eligible for settlement are independent.

// Outcome separates early local rejection, recoverable failures and usable
// results. Native partial output closes replay but retains measured usage.
type Outcome struct {
	Attempt             upstream.AttemptResult
	Err                 error
	Failure             *failover.AttemptFailure
	Images              bool
	NativePartial       bool
	FirstOutputRecovery bool
	HasResult           bool
	Stop                bool
}
