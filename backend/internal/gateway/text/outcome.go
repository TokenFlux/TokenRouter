package text

import (
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// outcome.go records per-candidate routing, recovery and completion evidence.
// A terminal HTTP response and a result eligible for settlement are independent.

// AttemptFailure carries a forwarding cause and the adapter's optional retry
// policy. Failover reads Policy, while Error and Unwrap expose Cause; callers
// supply a nonnil cause before formatting this error.
type AttemptFailure struct {
	Cause  error                 // underlying forwarding failure cause
	Policy *failover.FailureInfo // optional parsed retry policy
}

// Selection captures one chosen provider, optional route plan, and
// same-provider retry limit.
type Selection struct {
	Available bool                      // a usable target was selected
	Skip      *AttemptFailure           // hard rejection before forwarding
	OAuth     failover.OAuth429Provider // credential-specific recovery limits
	// Plan and PlanProvided are captured together. PlanProvided tells consumers
	// whether the adapter supplied an admitted candidate; the loop retains the
	// value even when that flag is false.
	Plan         routing.CandidatePlan     // selected candidate route plan
	PlanProvided bool                      // candidate plan presence flag
	Provider     provider.ProviderSnapshot // selected provider snapshot value
	RetryLimit   int                       // same-provider retry allowance
}

// Outcome separates early local rejection, recoverable failures and usable
// results. Native partial output closes replay but retains measured usage.
type Outcome struct {
	Attempt             upstream.AttemptResult
	Err                 error
	Failure             *AttemptFailure
	Images              bool
	NativePartial       bool
	FirstOutputRecovery bool
	HasResult           bool
	Stop                bool
}

// Error returns Cause's error text for a classified attempt failure. Callers
// provide a nonnil receiver and Cause before formatting; this method performs
// no nil recovery or message rewriting.
func (e *AttemptFailure) Error() string { return e.Cause.Error() }

// Unwrap exposes the underlying forwarding Cause to error-chain inspection.
// Callers provide a nonnil receiver, while a nil Cause is returned unchanged
// for the chain walker.
func (e *AttemptFailure) Unwrap() error { return e.Cause }

// RetryFailure returns the adapter's retry policy for failover decisions. Nil
// receivers and absent policy return nil, distinguishing an ordinary forwarding
// error from a classified recovery opportunity.
func (e *AttemptFailure) RetryFailure() *failover.FailureInfo {
	if e == nil {
		return nil
	}
	return e.Policy
}
