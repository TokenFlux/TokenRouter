package postgres

import "github.com/TokenFlux/TokenRouter/internal/billing"

// task_funding.go reconciles the operation claim against the locked task.
// Separate hold, capture and release identities cannot protect a reservation
// from being consumed twice by two different actions without this check.

func (op taskAllowanceOperation) state() string {
	switch op {
	case taskAllowanceReserve:
		return billing.TaskFundingReserved
	case taskAllowanceCapture:
		return billing.TaskFundingCaptured
	case taskAllowanceRelease:
		return billing.TaskFundingReleased
	default:
		return ""
	}
}

// prepareTaskAction accepts at most one terminal use of a reservation. After
// release, late confirmed work is charged without touching the returned hold.
func prepareTaskAction(c *billing.TaskFundsCommand, op taskAllowanceOperation, locked billing.TaskFundingState, claimed bool) (*billing.TaskFundsResult, error) {
	if locked.State == billing.TaskFundingInitial && (locked.Receipt != nil || c.AllowanceReserved || c.BalanceHoldAmount != 0 || len(c.SubscriptionHoldAllocations) > 0) {
		return nil, billing.ErrTaskFundingConflict
	}
	if locked.State == op.state() {
		return locked.Receipt.Replay(c)
	}
	if !claimed {
		return nil, billing.ErrTaskFundingConflict
	}
	if locked.State != billing.TaskFundingInitial && (locked.Receipt == nil || locked.Receipt.ReservationFingerprint != c.ReservationFingerprint()) {
		return nil, billing.ErrTaskFundingConflict
	}
	switch op {
	case taskAllowanceReserve:
		if locked.State != billing.TaskFundingInitial || locked.Closed || locked.Confirmed || c.RequestID != c.Task.ReserveRequestID {
			return nil, billing.ErrTaskFundingConflict
		}
	case taskAllowanceRelease:
		if locked.Confirmed || (locked.State != billing.TaskFundingInitial && locked.State != billing.TaskFundingReserved) {
			return nil, billing.ErrTaskFundingConflict
		}
	case taskAllowanceCapture:
		if !locked.Confirmed {
			return nil, billing.ErrTaskFundingConflict
		}
		switch locked.State {
		case billing.TaskFundingReserved:
			// The participant loaded the original shares; the caller's copies are ignored.
		case billing.TaskFundingInitial:
			if c.HoldAmount > 0 || c.BaseAmountUSD > 0 {
				return nil, billing.ErrTaskFundingConflict
			}
		case billing.TaskFundingReleased:
			c.HoldAmount = 0
			c.BalanceHoldAmount = 0
			c.SubscriptionHoldAllocations = nil
			c.AllowanceReserved = false
		default:
			return nil, billing.ErrTaskFundingConflict
		}
	default:
		return nil, billing.ErrTaskFundingConflict
	}
	return nil, nil
}
