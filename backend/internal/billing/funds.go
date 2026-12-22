package billing

import (
	"context"
	"fmt"
)

// funds.go exposes request settlement and task reservation, capture, and
// release through a shared storage adapter.
// Request settlement and asynchronous task funding share a storage adapter
// that applies their complete financial operation. Task calls require a
// registered scope and original reservation identity so the adapter can
// find the task and coordinate its funds with persisted allowance state.

// FundsStore applies request settlement and task funding with storage-owned
// transactions and deduplication. The PostgreSQL adapter normalizes supplied
// commands and can write task allocations back. Callers give each call
// exclusive access to its command until the call returns.
type FundsStore interface {
	// Apply settles one request and reports whether its financial identity
	// was newly applied. Matching replay returns Applied false; conflicting
	// fingerprints and persistence failures return errors, leaving deduplication
	// and transaction handling to the storage implementation.
	Apply(context.Context, *UsageBillingCommand) (*UsageBillingApplyResult, error)
	// Reserve records a task hold and returns its source allocations and
	// wallet state. The task reference identifies its scope and original
	// reservation; the PostgreSQL adapter updates held funds and reserved
	// allowance in one transaction.
	Reserve(context.Context, *TaskFundsCommand) (*TaskFundsResult, error)
	// Capture reconciles a completed task with its reserved source allocations.
	// The task reference keeps the original reservation identity, and the
	// PostgreSQL adapter applies the final charge and releases unused holds
	// with the task allowance reconciliation.
	Capture(context.Context, *TaskFundsCommand) (*TaskFundsResult, error)
	// Release returns a task reservation to its recorded funding sources.
	// The task reference identifies the original hold, and the PostgreSQL
	// adapter restores funds and reconciles reserved allowance before
	// committing the operation.
	Release(context.Context, *TaskFundsCommand) (*TaskFundsResult, error)
}

// Funds delegates request settlement and task funding to its configured store.
type Funds struct {
	holds *CostHoldManager
	store FundsStore // financial operation adapter
}

// NewFunds constructs a funding facade using the supplied storage adapter.
// Pass an adapter usable by subsequent calls; the constructor retains it
// as supplied, and each operation forwards its caller context to storage.
func NewFunds(store FundsStore) *Funds { return &Funds{store: store} }

// NewCoordinatedFunds binds durable writes to the gateway's shared admission
// index. Production uses a single instance for all keys of one payer.
func NewCoordinatedFunds(store FundsStore, holds *CostHoldManager, subs *SubscriptionService) *Funds {
	holds.index.subs = subs
	if holds.eligibility != nil {
		holds.eligibility.subscriptions = subs
	}
	return &Funds{store: store, holds: holds}
}

// Apply serializes the database commit with new admissions for this payer.
// The completion owner still synchronizes the wallet cache before releasing
// its lease. A committed debit invalidates older grant reads immediately.
func (f *Funds) Apply(ctx context.Context, c *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	if c == nil || f.holds == nil {
		return f.store.Apply(ctx, c)
	}
	m := f.holds
	p, leave, err := m.enterPayer(ctx, c.UserID, payerExclusive)
	if err != nil {
		return nil, err
	}
	defer leave()
	result, err := f.store.Apply(ctx, c)
	if err != nil || result != nil && result.Applied && result.SubscriptionAmountUSD > 0 {
		m.changed(p, false)
	}
	return result, err
}

// Reserve checks temporary pressure before entering the SQL transaction.
func (f *Funds) Reserve(ctx context.Context, c *TaskFundsCommand) (*TaskFundsResult, error) {
	return f.apply(ctx, c, true, f.store.Reserve)
}

// Capture prices completed usage independently of Redis availability.
func (f *Funds) Capture(ctx context.Context, c *TaskFundsCommand) (*TaskFundsResult, error) {
	return f.apply(ctx, c, false, f.store.Capture)
}

// Release returns the original reservation regardless of other in-flight work.
func (f *Funds) Release(ctx context.Context, c *TaskFundsCommand) (*TaskFundsResult, error) {
	return f.apply(ctx, c, false, f.store.Release)
}

func (f *Funds) apply(ctx context.Context, c *TaskFundsCommand, reserve bool, action func(context.Context, *TaskFundsCommand) (*TaskFundsResult, error)) (*TaskFundsResult, error) {
	if c == nil {
		return action(ctx, c)
	}
	if c.Task.Scope == "" || c.Task.ReserveRequestID == "" {
		return nil, fmt.Errorf("billing task reference is incomplete: %s", c.Task.Scope)
	}
	m := f.holds
	if m == nil {
		return action(ctx, c)
	}
	wait := ctx
	if reserve {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, costHoldReleaseTimeout)
		defer cancel()
	}
	p, leave, err := m.enterPayer(wait, c.UserID, payerExclusive)
	if err != nil {
		return nil, err
	}
	defer leave()
	if reserve {
		if err := m.rebalance(wait, p, c.UserID); err != nil {
			return nil, err
		}
		inspect, cancel := context.WithTimeout(ctx, costHoldReleaseTimeout)
		c.SoftHolds, err = m.snapshot(inspect, p, c.UserID)
		cancel()
		if err != nil {
			return nil, ErrBillingServiceUnavailable.WithCause(err)
		}
	}
	result, err := action(ctx, c)
	// Even a failed commit acknowledgement can represent a successful debit.
	// Invalidate instead of decrementing cached balances on every retry.
	m.changed(p, true)
	if m.eligibility != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), costHoldReleaseTimeout)
		defer cancel()
		if invErr := m.eligibility.InvalidateUserBalance(cleanup, c.UserID); invErr != nil {
			m.warnStoreError("invalidate", costHoldUserBucket(c.UserID), invErr)
		}
	}
	return result, err
}
