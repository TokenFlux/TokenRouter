package billing

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

// hold_reallocation.go tracks admitted shares by request and transfers only
// quota used by a committed exchange. The payer gate excludes settlement
// while an admission is publishing, and the index mutex protects renewal.

// HoldReplacement moves an existing lease without changing its expiration.
// Each prior bucket has its own ownership token. All replacement buckets
// inherit the first token, which is unique to this attempt.
type HoldReplacement struct {
	Previous []HoldIdentity
	Amounts  map[string]float64
}

// HoldReallocator compares live ownership and replaces all shares atomically.
// False means that the original lease no longer exists.
type HoldReallocator interface {
	Reallocate(context.Context, []HoldReplacement) ([]bool, error)
}

type holdIntent struct {
	// A more expensive fallback must recheck earlier grants under the
	// exclusive payer gate. Other subscription-only payments stay parallel.
	reprice  bool
	estimate float64
	request  string
	payer    int64
	parts    []liveHold
}

func (a *holdIntent) add(bucket string, res CostHoldReserveResult, grant int64, walletPerQuota float64) {
	a.parts = append(a.parts, liveHold{
		id:    HoldIdentity{Bucket: bucket, RequestID: a.request, Owner: res.Owner},
		grant: grant, amount: res.Reserved, walletPerQuota: walletPerQuota,
	})
}

// publish replaces a retry as one logical lease. The Redis owner already
// changed on overlapping buckets, so only the old, disjoint shares need cleanup.
func (m *CostHoldManager) publish(ctx context.Context, p *payerHolds, a *holdIntent) *CostHoldLease {
	if len(a.parts) == 0 {
		return nil
	}
	expiry := time.Now().Add(m.ttl)
	for i := range a.parts {
		a.parts[i].expires = expiry
	}
	m.index.mu.Lock()
	prev := p.entries[a.request]
	p.entries[a.request] = a
	var retired []liveHold
	if prev != nil {
		for _, h := range prev.parts {
			if !slices.ContainsFunc(a.parts, func(n liveHold) bool { return n.id.Bucket == h.id.Bucket }) {
				retired = append(retired, h)
			}
		}
	}
	m.index.mu.Unlock()
	m.discard(ctx, retired)
	return &CostHoldLease{release: func(ctx context.Context) { m.releaseIntent(ctx, p, a) }}
}

// releaseIntent normally finds that Apply already retired the lease. A
// cancelled request or an independent settlement still owns its final cleanup.
func (m *CostHoldManager) releaseIntent(ctx context.Context, p *payerHolds, a *holdIntent) {
	m.index.mu.Lock()
	active := p.entries[a.request] == a
	m.index.mu.Unlock()
	if !active {
		return
	}
	current, leave, err := m.enterPayer(context.Background(), a.payer, payerExclusive)
	if err != nil {
		return
	}
	defer leave()
	m.index.mu.Lock()
	active = current == p && p.entries[a.request] == a
	m.index.mu.Unlock()
	if !active {
		return
	}
	parts := m.retire(p, a.request)
	// A caller can settle through another store before returning the lease.
	// Invalidate pre-existing grant reads without recomputing other holds.
	if slices.ContainsFunc(parts, func(h liveHold) bool { return h.grant != 0 }) {
		m.changed(p, false)
	}
	m.discard(ctx, parts)
}

// retire removes an exact request while the caller owns the payer gate.
// Include both possible Redis owners when a move acknowledgement was lost.
func (m *CostHoldManager) retire(p *payerHolds, request string) []liveHold {
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	a := p.entries[request]
	if a == nil {
		return nil
	}
	delete(p.entries, request)
	parts := a.parts
	if mv, ok := p.pending[request]; ok {
		for _, id := range mv.Previous {
			parts = append(parts, liveHold{id: id})
		}
		delete(p.pending, request)
	}
	return parts
}

func (m *CostHoldManager) discard(ctx context.Context, parts []liveHold) {
	if len(parts) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), costHoldReleaseTimeout)
	defer cancel()
	if store, ok := m.store.(RenewableHolds); ok {
		ids := make([]HoldIdentity, len(parts))
		for i, h := range parts {
			ids[i] = h.id
		}
		if err := store.ReleaseOwned(cleanup, ids...); err != nil {
			m.warnStoreError("release", ids[0].Bucket, err)
		}
		return
	}
	for _, h := range parts {
		if err := m.store.Release(cleanup, h.id.Bucket, h.id.RequestID); err != nil {
			m.warnStoreError("release", h.id.Bucket, err)
		}
	}
}

// changed holds the exclusive payer or visibility gate. Invalidation outlives the
// current entries so a waiter with an older subscription must refresh it.
func (m *CostHoldManager) changed(p *payerHolds, refreshWallet bool) {
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	p.version++
	p.changedAt = time.Now()
	if refreshWallet {
		p.freshUntil = p.changedAt.Add(defaultCostHoldTTL)
	}
}

// claims snapshots the single gateway's live reservations under the payer
// gate, without making SQL settlement dependent on Redis availability.
func (m *CostHoldManager) claims(p *payerHolds, request string, exchange bool) SoftHolds {
	var holds SoftHolds
	_, canMove := m.store.(HoldReallocator)
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	for id, a := range p.entries {
		for _, h := range a.parts {
			if request != "" && id == request {
				if h.grant == 0 {
					holds.budget = h.amount
					continue
				}
				if holds.owned == nil {
					holds.owned = make(map[int64]float64)
				}
				holds.owned[h.grant] = h.amount
				continue
			}
			if h.grant == 0 {
				holds.Wallet += h.amount
				continue
			}
			if holds.Subscriptions == nil {
				holds.Subscriptions = make(map[int64]float64)
			}
			holds.Subscriptions[h.grant] += h.amount
			if exchange && canMove && h.walletPerQuota > 0 && len(p.pending) == 0 {
				if holds.offers == nil {
					holds.offers = make(map[int64][]quotaOffer)
				}
				holds.offers[h.grant] = append(holds.offers[h.grant], quotaOffer{request: id, amount: h.amount, walletPerQuota: h.walletPerQuota})
			}
		}
	}
	return holds
}

// transfer replaces only the requests named in the committed plan. Keep
// the new logical coverage even if Redis loses the acknowledgement. No
// admission may spend the newly released wallet until Redis agrees.
func (m *CostHoldManager) transfer(ctx context.Context, p *payerHolds, exchanges []HoldExchange) {
	if len(exchanges) == 0 {
		return
	}
	m.index.mu.Lock()
	p.pending = make(map[string]HoldReplacement)
	for _, x := range exchanges {
		a := p.entries[x.request]
		if a == nil {
			continue
		}
		mv := p.pending[x.request]
		if mv.Amounts == nil {
			mv.Amounts = make(map[string]float64)
			for _, h := range a.parts {
				mv.Previous = append(mv.Previous, h.id)
				mv.Amounts[h.id.Bucket] = h.amount
			}
		}
		k := costHoldSubscriptionBucket(x.grant)
		mv.Amounts[k] = QuantizeUsageBillingAmount(mv.Amounts[k] - x.quota)
		if mv.Amounts[k] <= 0 {
			delete(mv.Amounts, k)
		}
		mv.Amounts[costHoldUserBucket(a.payer)] += x.wallet
		p.pending[x.request] = mv
	}
	for id, mv := range p.pending {
		a := p.entries[id]
		owner := mv.Previous[0].Owner
		expiry := a.parts[0].expires
		var next []liveHold
		for _, h := range a.parts {
			if h.expires.Before(expiry) {
				expiry = h.expires
			}
			if amount := mv.Amounts[h.id.Bucket]; h.grant != 0 && amount > 0 {
				h.id.Owner = owner
				h.amount = amount
				next = append(next, h)
			}
		}
		wallet := costHoldUserBucket(a.payer)
		next = append(next, liveHold{id: HoldIdentity{Bucket: wallet, RequestID: id, Owner: owner}, amount: mv.Amounts[wallet]})
		for i := range next {
			next[i].expires = expiry
		}
		a.parts = next
	}
	m.index.mu.Unlock()
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), costHoldReleaseTimeout)
	defer cancel()
	if err := m.flushTransfers(cleanup, p); err != nil {
		m.warnStoreError("exchange", "active", err)
	}
}

// flushTransfers replays only owner-fenced, committed moves. Missing or
// replaced owners stay fenced until the affected request exits.
func (m *CostHoldManager) flushTransfers(ctx context.Context, p *payerHolds) error {
	if len(p.pending) == 0 {
		return nil
	}
	store, ok := m.store.(HoldReallocator)
	if !ok {
		return ErrBillingServiceUnavailable
	}
	moves := slices.Collect(maps.Values(p.pending))
	applied, err := store.Reallocate(ctx, moves)
	if err != nil {
		return ErrBillingServiceUnavailable.WithCause(err)
	}
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	if len(applied) != len(moves) {
		return ErrBillingServiceUnavailable
	}
	for i, ok := range applied {
		if ok {
			delete(p.pending, moves[i].Previous[0].RequestID)
		}
	}
	if len(p.pending) > 0 {
		return ErrBillingServiceUnavailable.WithCause(errors.New("unconfirmed reservation transfer"))
	}
	return nil
}
