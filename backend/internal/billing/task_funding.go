package billing

import (
	"math"
	"strings"
)

// task_funding.go defines the persistent facts needed to replay a task
// without consulting mutable prices, quotas or current balances.

const (
	TaskFundingInitial  = "initial"
	TaskFundingReserved = "reserved"
	TaskFundingCaptured = "captured"
	TaskFundingReleased = "released"
)

// TaskFundingState is read under the task lock in the payer transaction.
type TaskFundingState struct {
	State     string
	Receipt   *TaskFundingReceipt
	Confirmed bool
	Closed    bool
}

// Validate rejects corrupt inputs before any fund mutation.
func (c *TaskFundsCommand) Validate() error {
	if c.UserID <= 0 || c.APIKeyID <= 0 || strings.TrimSpace(c.Task.ID) == "" || strings.TrimSpace(c.Task.ReserveRequestID) == "" {
		return ErrTaskFundingConflict
	}
	for _, n := range []float64{c.BaseAmountUSD, c.ActualBaseAmountUSD, c.SubscriptionRateMultiplier, c.SubscriptionRateMultiplierScale, c.BalanceRateMultiplier, c.ProviderQuotaCost} {
		if n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
			return ErrTaskFundingConflict
		}
	}
	return nil
}

// ReservationFingerprint binds a capture or release to the price policy,
// payer and authorization of the original reservation.
func (c TaskFundsCommand) ReservationFingerprint() string {
	c.RequestID = c.Task.ReserveRequestID
	c.ActualBaseAmountUSD = 0
	return buildTaskFundsFingerprint(&c)
}

// NewTaskReceipt snapshots the transaction result before delivery and log I/O.
func NewTaskReceipt(c *TaskFundsCommand, r *TaskFundsResult) *TaskFundingReceipt {
	return &TaskFundingReceipt{
		UsageCosts: c.UsageCosts,
		RequestID:  c.RequestID, Fingerprint: c.RequestFingerprint, ReservationFingerprint: c.ReservationFingerprint(),
		BaseAmountUSD: c.ActualBaseAmountUSD, ActualAmountUSD: r.ActualAmountUSD, SubscriptionAmountUSD: r.SubscriptionAmountUSD,
		BalanceAmountUSD: r.BalanceAmountUSD, Allocations: CloneBillingAllocations(r.BillingAllocations),
	}
}

// Replay returns committed source amounts without repeating post-commit effects.
func (r *TaskFundingReceipt) Replay(c *TaskFundsCommand) (*TaskFundsResult, error) {
	if r == nil || r.RequestID != c.RequestID || r.Fingerprint != c.RequestFingerprint ||
		r.ReservationFingerprint != c.ReservationFingerprint() || math.Abs(r.BaseAmountUSD-c.ActualBaseAmountUSD) > 1e-10 {
		return nil, ErrTaskFundingConflict
	}
	var subscription, wallet float64
	for _, item := range r.Allocations {
		if item.AmountUSD < 0 {
			return nil, ErrTaskFundingConflict
		}
		switch item.Type {
		case BillingAllocationTypeSubscription:
			if item.SubscriptionID == nil || item.RateMultiplier <= 0 {
				return nil, ErrTaskFundingConflict
			}
			subscription += item.AmountUSD
		case BillingAllocationTypeBalance:
			wallet += item.AmountUSD
		default:
			return nil, ErrTaskFundingConflict
		}
	}
	if math.Abs(subscription-r.SubscriptionAmountUSD) > 1e-10 || math.Abs(wallet-r.BalanceAmountUSD) > 1e-10 ||
		(r.RequestID != c.Task.ReserveRequestID && math.Abs(subscription+wallet-r.ActualAmountUSD) > 1e-10) {
		return nil, ErrTaskFundingConflict
	}
	return &TaskFundsResult{
		BaseAmountUSD:   r.BaseAmountUSD,
		UsageCosts:      r.UsageCosts,
		ActualAmountUSD: r.ActualAmountUSD, SubscriptionAmountUSD: r.SubscriptionAmountUSD, BalanceAmountUSD: r.BalanceAmountUSD,
		BillingAllocations: CloneBillingAllocations(r.Allocations), HoldAmountUSD: c.HoldAmount, EstimatedAmountUSD: c.HoldAmount,
	}, nil
}
