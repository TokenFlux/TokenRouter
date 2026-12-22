package billing

import (
	"cmp"
	"context"
	"errors"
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

// Apply protects other live reservations inside the SQL allocation. Retire
// the submitted lease at commit, before usage logging or notifications.
// @project-doc docs/domains/routing_and_billing.md#api_cost_guard
func (f *Funds) Apply(ctx context.Context, c *UsageBillingCommand) (*UsageBillingApplyResult, error) {
	if c == nil || f.holds == nil {
		return f.store.Apply(ctx, c)
	}
	m := f.holds
	request := cmp.Or(c.HoldRequestID, c.RequestID)
	if c.BaseAmountUSD > 0 && c.APIKeyBillingMode != APIKeyBillingModeBalance {
		if result, err := f.payReserved(ctx, c, request); !errors.Is(err, errCoverageChanged) {
			return result, err
		}
	}
	p, leave, err := m.enterPayer(ctx, c.UserID, payerExclusive)
	if err != nil {
		return nil, err
	}
	defer leave()
	if c.APIKeyBillingMode != APIKeyBillingModeBalance {
		c.SoftHolds = m.claims(p, request, true)
	}
	result, err := f.store.Apply(ctx, c)
	if err != nil {
		m.changed(p, true)
		return nil, err
	}
	if result != nil && result.Applied {
		if result.SubscriptionAmountUSD > 0 {
			m.changed(p, false)
		}
		if result.BalanceAmountUSD > 0 && m.eligibility != nil {
			effects := SettlementEffects{Cache: m.eligibility}
			effects.SyncBalance(ctx, c.UserID, result)
			result.balanceSynced = true
		}
		m.transfer(ctx, p, result.Exchanges)
	}
	m.discard(ctx, m.retire(p, request))
	return result, nil
}

// payReserved allows overlapping SQL transactions only when they spend
// their own already held quota. SQL rechecks coverage against locked rows
// before writing. Keep the old lease visible to admissions until the debit
// invalidates their snapshots. Wallet or shared funding needs the full gate.
func (f *Funds) payReserved(ctx context.Context, c *UsageBillingCommand, request string) (*UsageBillingApplyResult, error) {
	m := f.holds
	p, leave, err := m.enterPayer(ctx, c.UserID, 1)
	if err != nil {
		return nil, err
	}
	defer leave()
	shares := m.reservedShares(p, request, c.BaseAmountUSD*max(1, c.SubscriptionRateMultiplierScale))
	if len(shares) == 0 {
		return nil, errCoverageChanged
	}
	c.SoftHolds = SoftHolds{owned: shares, restricted: true}
	result, err := f.store.Apply(ctx, c)
	if errors.Is(err, errCoverageChanged) {
		return nil, err
	}
	m.publishPayments(ctx, p, request, result, err)
	return result, err
}

// publishPayments collects callers that finished SQL while earlier admissions
// were reading grants. Each caller holds a shared payer gate through cleanup.
// Seal the group only after gaining visibility so queued commits invalidate
// snapshots once, without alternating database reads and Redis releases.
func (m *CostHoldManager) publishPayments(ctx context.Context, p *payerHolds, request string, result *UsageBillingApplyResult, err error) {
	// A quiet payer needs no queue, completion channel or batch allocation.
	if p.visibility.TryAcquire(payerExclusive) {
		defer p.visibility.Release(payerExclusive)
		if err != nil || result != nil && result.Applied {
			m.changed(p, err != nil)
		}
		if err == nil {
			m.discard(ctx, m.retire(p, request))
		}
		return
	}
	m.index.mu.Lock()
	batch := p.publication
	leader := batch == nil
	if leader {
		batch = &grantPublication{done: make(chan struct{})}
		p.publication = batch
	}
	if err == nil {
		batch.requests = append(batch.requests, request)
	} else {
		// Retain the lease for the completion owner on an uncertain commit.
		batch.uncertain = true
	}
	batch.changed = batch.changed || result != nil && result.Applied
	m.index.mu.Unlock()
	if !leader {
		<-batch.done
		return
	}
	defer close(batch.done)
	// Publication is mandatory after a successful commit. Background cannot
	// be cancelled while waiting for readers to finish.
	if lockErr := p.visibility.Acquire(context.Background(), payerExclusive); lockErr != nil {
		// Keep the leases for completion cleanup if acquisition ever becomes
		// cancellable. A future publication must not join this closed batch.
		m.index.mu.Lock()
		p.publication = nil
		m.index.mu.Unlock()
		m.warnStoreError("publish", "active", lockErr)
		return
	}
	defer p.visibility.Release(payerExclusive)
	m.index.mu.Lock()
	p.publication = nil
	m.index.mu.Unlock()
	if batch.changed || batch.uncertain {
		m.changed(p, batch.uncertain)
	}
	var parts []liveHold
	for _, id := range batch.requests {
		parts = append(parts, m.retire(p, id)...)
	}
	m.discard(ctx, parts)
}

func (m *CostHoldManager) reservedShares(p *payerHolds, request string, base float64) map[int64]float64 {
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	a := p.entries[request]
	if a == nil || a.reprice || len(p.pending) > 0 || base > a.estimate {
		return nil
	}
	owned := make(map[int64]float64, len(a.parts))
	for _, h := range a.parts {
		if h.grant == 0 {
			return nil
		}
		owned[h.grant] = h.amount
	}
	return owned
}

// Reserve checks temporary pressure before entering the SQL transaction.
func (f *Funds) Reserve(ctx context.Context, c *TaskFundsCommand) (*TaskFundsResult, error) {
	return f.apply(ctx, c, TaskFundingReserved, f.store.Reserve)
}

// Capture prices completed usage independently of Redis availability.
func (f *Funds) Capture(ctx context.Context, c *TaskFundsCommand) (*TaskFundsResult, error) {
	return f.apply(ctx, c, TaskFundingCaptured, f.store.Capture)
}

// Release returns the original reservation regardless of other in-flight work.
func (f *Funds) Release(ctx context.Context, c *TaskFundsCommand) (*TaskFundsResult, error) {
	return f.apply(ctx, c, TaskFundingReleased, f.store.Release)
}

func (f *Funds) apply(ctx context.Context, c *TaskFundsCommand, operation string, action func(context.Context, *TaskFundsCommand) (*TaskFundsResult, error)) (*TaskFundsResult, error) {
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
	if operation == TaskFundingReserved {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, costHoldReleaseTimeout)
		defer cancel()
	}
	p, leave, err := m.enterPayer(wait, c.UserID, payerExclusive)
	if err != nil {
		return nil, err
	}
	defer leave()
	switch operation {
	case TaskFundingReserved:
		if err := m.flushTransfers(wait, p); err != nil {
			return nil, err
		}
		c.SoftHolds, err = m.reservationPressure(wait, p, c.UserID)
		if err != nil {
			return nil, ErrBillingServiceUnavailable.WithCause(err)
		}
	case TaskFundingCaptured:
		c.SoftHolds = m.claims(p, "", true)
	}
	result, err := action(ctx, c)
	if err == nil {
		if result == nil || !result.Applied {
			return result, nil
		}
		m.transfer(ctx, p, result.Exchanges)
	}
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
