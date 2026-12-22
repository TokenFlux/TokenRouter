package billing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
	"golang.org/x/sync/singleflight"
)

// cost_hold_lifecycle.go coordinates durable task admission with overlapping
// soft holds in the single gateway instance. Admission checks Redis, while
// settlement protects the live shares tracked by the coordinating gateway.

const (
	payerExclusive   int64 = 1 << 30
	renewalInterval        = 30 * time.Second
	renewalLead            = 2 * time.Minute
	renewalBatchSize       = 128
)

// HoldIdentity fences callbacks from an older attempt of the same request.
type HoldIdentity struct {
	Bucket    string
	RequestID string
	Owner     string
}

// RenewableHolds extends a production hold store with conditional cleanup,
// batched inspection and renewal. A false renewal means the owner is gone.
type RenewableHolds interface {
	Renew(context.Context, []HoldIdentity, time.Duration) ([]bool, error)
	ReleaseOwned(context.Context, ...HoldIdentity) error
	HeldAmounts(context.Context, []string) ([]float64, error)
}

type payerHolds struct {
	// Concurrent readers of the same funding generation can share a refresh.
	// A cancelled last waiter can leave an older database read in flight.
	refreshes singleflight.Group
	version   uint64
	// gate excludes changes to other requests' funding. visibility protects
	// grant reads during the much shorter commit-to-release handoff.
	gate       *semaphore.Weighted
	visibility *semaphore.Weighted
	// A single writer publishes all covered payments waiting for visibility.
	publication *grantPublication // protected by the hold index mutex
	users       int
	freshUntil  time.Time
	changedAt   time.Time                  // last invalidation of a captured subscription
	pending     map[string]HoldReplacement // unacknowledged committed transfers
	entries     map[string]*holdIntent
}

// grantPublication groups the handoff only. Each transaction still owns
// its own result and returns only after the group has released its holds.
type grantPublication struct {
	done               chan struct{}
	requests           []string
	changed, uncertain bool
}

type liveHold struct {
	id             HoldIdentity
	grant          int64
	walletPerQuota float64
	amount         float64
	expires        time.Time
}

type holdIndex struct {
	mu     sync.Mutex
	payers map[int64]*payerHolds
	subs   *SubscriptionService
	cancel context.CancelFunc
	done   chan struct{}
}

// enterPayer admits readers and fully covered payments concurrently. Only
// shared funding decisions take the exclusive gate. Acquire visibility
// second when needed, and never hold either across an upstream call.
func (m *CostHoldManager) enterPayer(ctx context.Context, id, weight int64) (*payerHolds, func(), error) {
	idx := &m.index
	idx.mu.Lock()
	if idx.payers == nil {
		idx.payers = make(map[int64]*payerHolds)
	}
	p := idx.payers[id]
	if p == nil {
		p = &payerHolds{gate: semaphore.NewWeighted(payerExclusive), visibility: semaphore.NewWeighted(payerExclusive), entries: make(map[string]*holdIntent)}
		idx.payers[id] = p
	}
	p.users++
	idx.mu.Unlock()
	drop := func() {
		idx.mu.Lock()
		p.users--
		if p.users == 0 && len(p.entries) == 0 && time.Now().After(p.freshUntil) && time.Since(p.changedAt) >= defaultCostHoldTTL {
			delete(idx.payers, id)
		}
		idx.mu.Unlock()
	}
	if err := p.gate.Acquire(ctx, weight); err != nil {
		drop()
		return nil, nil, ErrBillingServiceUnavailable.WithCause(err)
	}
	return p, func() { p.gate.Release(weight); drop() }, nil
}

// enterAdmission shares the normal path even after a debit. Only an
// unconfirmed Redis transfer needs a repair before admitting new work.
func (m *CostHoldManager) enterAdmission(ctx context.Context, id int64) (*payerHolds, func(), error) {
	wait, cancel := context.WithTimeout(ctx, costHoldReleaseTimeout)
	defer cancel()
	p, leave, err := m.enterPayer(wait, id, 1)
	if err != nil {
		return nil, nil, err
	}
	if len(p.pending) == 0 {
		if err := p.visibility.Acquire(wait, 1); err != nil {
			leave()
			return nil, nil, ErrBillingServiceUnavailable.WithCause(err)
		}
		return p, func() { p.visibility.Release(1); leave() }, nil
	}
	leave()
	p, leave, err = m.enterPayer(wait, id, payerExclusive)
	if err != nil {
		return nil, nil, err
	}
	if err := m.flushTransfers(wait, p); err != nil {
		leave()
		return nil, nil, err
	}
	return p, leave, nil
}

// Start runs one renewal loop independent of client cancellation.
func (m *CostHoldManager) Start() {
	if _, ok := m.store.(RenewableHolds); !ok {
		return
	}
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	if m.index.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.index.cancel = cancel
	done := make(chan struct{})
	m.index.done = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(renewalInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.renewDue(ctx, now)
			}
		}
	}()
}

// Stop runs after the completion queue has drained.
func (m *CostHoldManager) Stop() {
	m.index.mu.Lock()
	cancel, done := m.index.cancel, m.index.done
	m.index.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (m *CostHoldManager) renewDue(ctx context.Context, now time.Time) {
	store, ok := m.store.(RenewableHolds)
	if !ok {
		return
	}
	idx := &m.index
	idx.mu.Lock()
	var ids []HoldIdentity
	var payers []*payerHolds
	for id, p := range idx.payers {
		if p.users == 0 && len(p.entries) == 0 && now.After(p.freshUntil) && now.Sub(p.changedAt) >= defaultCostHoldTTL {
			delete(idx.payers, id)
			continue
		}
		for _, a := range p.entries {
			for _, h := range a.parts {
				if !h.expires.After(now.Add(renewalLead)) {
					ids = append(ids, h.id)
					payers = append(payers, p)
				}
			}
		}
	}
	idx.mu.Unlock()
	for offset := 0; offset < len(ids) && ctx.Err() == nil; offset += renewalBatchSize {
		batch := ids[offset:min(offset+renewalBatchSize, len(ids))]
		call, cancel := context.WithTimeout(ctx, costHoldReleaseTimeout)
		renewed, err := store.Renew(call, batch, m.ttl)
		cancel()
		if err != nil {
			m.warnStoreError("renew", "active", err)
			continue
		}
		idx.mu.Lock()
		for i, id := range batch {
			p := payers[offset+i]
			a := p.entries[id.RequestID]
			if a == nil {
				continue
			}
			for j, h := range a.parts {
				if h.id != id {
					continue
				}
				if renewed[i] {
					a.parts[j].expires = now.Add(m.ttl)
				} else if _, waiting := p.pending[id.RequestID]; !waiting {
					a.parts = slices.Delete(a.parts, j, j+1)
					if len(a.parts) == 0 {
						delete(p.entries, id.RequestID)
					}
				}
				break
			}
		}
		idx.mu.Unlock()
	}
}

// reservationPressure verifies the local reservation totals against Redis
// before freezing durable funds. Failed inspection cannot authorize a task.
func (m *CostHoldManager) reservationPressure(ctx context.Context, p *payerHolds, payer int64) (SoftHolds, error) {
	holds := m.claims(p, "", false)
	if m.store == nil {
		return holds, nil
	}
	keys := []string{costHoldUserBucket(payer)}
	ids := make([]int64, 0, len(holds.Subscriptions))
	for id := range holds.Subscriptions {
		keys = append(keys, costHoldSubscriptionBucket(id))
		ids = append(ids, id)
	}
	var values []float64
	if store, ok := m.store.(RenewableHolds); ok {
		var err error
		values, err = store.HeldAmounts(ctx, keys)
		if err != nil {
			return SoftHolds{}, err
		}
	} else {
		for _, bucket := range keys {
			v, err := m.store.HeldByOthers(ctx, bucket, "")
			if err != nil {
				return SoftHolds{}, err
			}
			values = append(values, v)
		}
	}
	if len(values) != len(keys) {
		return SoftHolds{}, ErrBillingServiceUnavailable
	}
	holds.Wallet = max(holds.Wallet, values[0])
	for i, id := range ids {
		holds.Subscriptions[id] = max(holds.Subscriptions[id], values[i+1])
	}
	return holds, nil
}

// refreshFunding coalesces identical reads inside one payer generation.
// The shared query owns its deadline. Each caller still releases its
// admission locks promptly on cancellation, even if the query continues.
func (m *CostHoldManager) refreshFunding(ctx context.Context, p *payerHolds, req *CostHoldRequest) error {
	req.freshBalance = m.eligibility != nil && m.eligibility.userRepo != nil
	reader := m.index.subs
	if reader == nil || req.BillingMode == APIKeyBillingModeBalance {
		return nil
	}
	var preferred int64
	if req.BillingMode == APIKeyBillingModeSubscription {
		if req.Subscription == nil || req.Subscription.ID <= 0 {
			return ErrPreferredSubscriptionInvalid
		}
		preferred = req.Subscription.ID
	}
	payer, group := req.PayerID, req.GroupID
	key := fmt.Sprintf("%d/%d/%d", p.version, group, preferred)
	result := p.refreshes.DoChan(key, func() (any, error) {
		read, cancel := context.WithTimeout(context.WithoutCancel(ctx), costHoldReleaseTimeout)
		defer cancel()
		if preferred > 0 {
			sub, err := reader.GetSubscriptionForAPIKey(read, payer, preferred)
			if err != nil {
				return nil, ErrPreferredSubscriptionInvalid
			}
			return sub, nil
		}
		sub, _, err := reader.GetUsableSubscription(read, payer, group)
		if err != nil && !errors.Is(err, ErrSubscriptionNotFound) {
			return nil, ErrBillingServiceUnavailable.WithCause(err)
		}
		return sub, nil
	})
	select {
	case <-ctx.Done():
		return ErrBillingServiceUnavailable.WithCause(ctx.Err())
	case read := <-result:
		if read.Err != nil {
			return read.Err
		}
		// Admission treats the selected grant and its continuation as immutable.
		req.Subscription, _ = read.Val.(*UserSubscription)
		return nil
	}
}
