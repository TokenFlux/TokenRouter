package billing

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"time"
)

// hold_reallocation.go keeps the funding policy of each admitted request,
// independent of where Redis currently holds its money. Only amounts and
// funding identities survive the request, never the prompt or credentials.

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
	request          string
	payer            int64
	mode             string
	group, preferred int64
	base, rate       float64
	order            uint64
	parts            []liveHold
	uncertain        []HoldIdentity // possible destinations of an unacknowledged move
}

type grantBudget struct {
	grant     UserSubscription
	available float64
}

func newHoldIntent(r CostHoldRequest) *holdIntent {
	mode, _ := NormalizeAPIKeyBillingMode(r.BillingMode)
	a := &holdIntent{request: r.RequestID, payer: r.PayerID, mode: mode, group: r.GroupID, base: r.EstimatedCost, rate: r.groupRate()}
	if mode == APIKeyBillingModeSubscription && r.Subscription != nil {
		a.preferred = r.Subscription.ID
	}
	return a
}

func (a *holdIntent) add(bucket string, res CostHoldReserveResult) {
	a.parts = append(a.parts, liveHold{id: HoldIdentity{Bucket: bucket, RequestID: a.request, Owner: res.Owner}, intent: a, amount: res.Reserved})
}

// publish installs an attempt only after all of its sources were admitted.
// Overlapping buckets now belong to this attempt, so a late release by its
// predecessor cannot touch them.
func (m *CostHoldManager) publish(ctx context.Context, p *payerHolds, a *holdIntent) *CostHoldLease {
	if len(a.parts) == 0 {
		return nil
	}
	var retired []liveHold
	m.index.mu.Lock()
	m.index.sequence++
	a.order = m.index.sequence
	for _, h := range a.parts {
		h.expires = time.Now().Add(m.ttl)
		p.entries[holdKey{h.id.Bucket, a.request}] = h
	}
	// Only the new policy may participate in a later reallocation. Drop
	// non-overlapping retry buckets before leaving the payer gate.
	for k, h := range p.entries {
		if k.request == a.request && h.intent != a {
			retired = append(retired, h)
			delete(p.entries, k)
		}
	}
	a.parts = nil
	m.index.mu.Unlock()
	m.discard(ctx, retired)
	return &CostHoldLease{release: func(ctx context.Context) { m.releaseIntent(ctx, p, a) }}
}

func (m *CostHoldManager) releaseIntent(ctx context.Context, p *payerHolds, a *holdIntent) {
	// Completion, not the HTTP caller, owns this final cleanup. Keep the
	// payer pinned through the same barrier as settlement and redistribution.
	current, leave, err := m.enterPayer(context.Background(), a.payer, payerExclusive)
	if err != nil {
		return
	}
	defer leave()
	if current != p {
		return
	}
	var parts []liveHold
	subHeld := false
	wallet := costHoldUserBucket(a.payer)
	m.index.mu.Lock()
	for k, h := range p.entries {
		if h.intent == a {
			parts = append(parts, h)
			delete(p.entries, k)
			subHeld = subHeld || k.bucket != wallet
		}
	}
	m.index.mu.Unlock()
	for _, id := range a.uncertain {
		parts = append(parts, liveHold{id: id})
	}
	m.discard(ctx, parts)
	// A release is also the handoff boundary for consumers that settled via
	// another store instance. Never let a queued grant outlive it.
	if subHeld {
		m.changed(p, false)
	}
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
	for _, h := range parts {
		var err error
		if store, ok := m.store.(RenewableHolds); ok {
			err = store.ReleaseOwned(cleanup, h.id)
		} else {
			err = m.store.Release(cleanup, h.id.Bucket, h.id.RequestID)
		}
		if err != nil {
			m.warnStoreError("release", h.id.Bucket, err)
		}
	}
}

// changed runs under the payer's exclusive gate. Invalidation outlives the
// current entries so a waiter with an older subscription must refresh it.
func (m *CostHoldManager) changed(p *payerHolds, refreshWallet bool) {
	m.index.mu.Lock()
	defer m.index.mu.Unlock()
	p.changedAt = time.Now()
	if refreshWallet {
		p.freshUntil = p.changedAt.Add(defaultCostHoldTTL)
	}
	p.replan = len(p.entries) > 0 && m.index.subs != nil
}

// allocate walks the same expiry order and per-plan rates as admission.
// Already accepted work can overflow its original grant, even in pinned
// mode. Protect the full remainder on the wallet until that work settles.
func (a *holdIntent) allocate(payer int64, grants []grantBudget) map[string]float64 {
	left := a.base
	next := map[string]float64{}
	for i := range grants {
		if left <= 0 || a.mode == APIKeyBillingModeBalance {
			break
		}
		g := &grants[i]
		sub := &g.grant
		if (a.preferred != 0 && sub.ID != a.preferred) || !SubscriptionAllowsGroup(sub, a.group) {
			continue
		}
		rate := SettlementSubscriptionRateMultiplier(SettlementSubscription{PlanGroupRateMultipliers: sub.Plan.GroupRateMultipliers}, &a.group, a.rate, 1)
		if !sub.HasQuotaLimit() || rate == 0 {
			left = 0
			break
		}
		amount, covered := AllocateShare(left, rate, g.available)
		if amount > 0 {
			next[costHoldSubscriptionBucket(sub.ID)] = amount
			g.available -= amount
			left = max(0, left-covered)
		}
	}
	if amount := left * a.rate; amount > costHoldEpsilon {
		next[costHoldUserBucket(payer)] = amount
	}
	return next
}

// rebalance is lazy: a settlement never waits for Redis. The next admission
// under the exclusive gate loads all grants once and projects every live
// request in admission order. Unchanged requests cause no Redis writes.
// @project-doc docs/domains/routing_and_billing.md#api_cost_guard
func (m *CostHoldManager) rebalance(ctx context.Context, p *payerHolds, payer int64) error {
	if !p.replan {
		return nil
	}
	m.index.mu.Lock()
	current := map[*holdIntent][]liveHold{}
	for _, h := range p.entries {
		if h.intent.mode != APIKeyBillingModeBalance {
			current[h.intent] = append(current[h.intent], h)
		}
	}
	m.index.mu.Unlock()
	if len(current) == 0 {
		p.replan = false
		return nil
	}
	subs, err := m.index.subs.userSubRepo.ListActiveByUserID(ctx, payer)
	if err != nil {
		return ErrBillingServiceUnavailable.WithCause(err)
	}
	sortFundingGrants(subs)
	grants := make([]grantBudget, 0, len(subs))
	for i := range subs {
		sub, err := m.effectiveSubscriptionCopy(&subs[i])
		if err == nil && sub.UserID == payer && sub.Plan != nil {
			grants = append(grants, grantBudget{sub, sub.AvailableQuotaUSD()})
		}
	}
	ordered := slices.Collect(maps.Keys(current))
	slices.SortFunc(ordered, func(a, b *holdIntent) int { return cmp.Compare(a.order, b.order) })
	var moves []HoldReplacement
	var owners []*holdIntent
	for _, a := range ordered {
		next := a.allocate(payer, grants)
		before := map[string]float64{}
		var ids []HoldIdentity
		for _, h := range current[a] {
			before[h.id.Bucket] = h.amount
			ids = append(ids, h.id)
		}
		if maps.EqualFunc(before, next, func(x, y float64) bool { return math.Abs(x-y) < costHoldEpsilon }) {
			continue
		}
		slices.SortFunc(ids, func(a, b HoldIdentity) int { return cmp.Compare(a.Bucket, b.Bucket) })
		moves = append(moves, HoldReplacement{Previous: ids, Amounts: next})
		owners = append(owners, a)
	}
	if len(moves) > 0 {
		store, ok := m.store.(HoldReallocator)
		if !ok {
			return ErrBillingServiceUnavailable
		}
		applied, err := store.Reallocate(ctx, moves)
		if err != nil {
			// Redis may have executed some moves before losing the reply.
			// Cleanup must fence and release both possible sets of owners.
			for i, mv := range moves {
				a := owners[i]
				for bucket := range mv.Amounts {
					id := HoldIdentity{Bucket: bucket, RequestID: a.request, Owner: mv.Previous[0].Owner}
					if !slices.Contains(a.uncertain, id) {
						a.uncertain = append(a.uncertain, id)
					}
				}
			}
			m.warnStoreError("reallocate", "active", err)
			return ErrBillingServiceUnavailable.WithCause(err)
		}
		m.index.mu.Lock()
		for i, mv := range moves {
			a := owners[i]
			expiry := current[a][0].expires
			for _, h := range current[a] {
				delete(p.entries, holdKey{h.id.Bucket, a.request})
				if h.expires.Before(expiry) {
					expiry = h.expires
				}
			}
			if !applied[i] {
				continue
			}
			a.uncertain = nil
			for bucket, amount := range mv.Amounts {
				id := HoldIdentity{Bucket: bucket, RequestID: a.request, Owner: mv.Previous[0].Owner}
				p.entries[holdKey{bucket, a.request}] = liveHold{id: id, intent: a, expires: expiry, amount: amount}
			}
		}
		m.index.mu.Unlock()
	}
	p.replan = false
	return nil
}
