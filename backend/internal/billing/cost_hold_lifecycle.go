package billing

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"
)

// cost_hold_lifecycle.go coordinates durable task admission with overlapping
// soft holds in the single gateway instance. The local index tracks ownership,
// while Redis determines the amounts still held by live requests.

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
	ReleaseOwned(context.Context, HoldIdentity) error
	HeldAmounts(context.Context, []string) ([]float64, error)
}

type payerHolds struct {
	gate       *semaphore.Weighted
	users      int
	freshUntil time.Time
	entries    map[holdKey]liveHold
}

type (
	holdKey  struct{ bucket, request string }
	liveHold struct {
		id      HoldIdentity
		expires time.Time
	}
)

type holdIndex struct {
	mu     sync.Mutex
	payers map[int64]*payerHolds
	subs   *SubscriptionService
	cancel context.CancelFunc
	done   chan struct{}
}

// enterPayer allows overlapping API admissions but serializes task writes
// against admission. No lock is held across a model call or queue wait.
func (m *CostHoldManager) enterPayer(ctx context.Context, id, weight int64) (*payerHolds, func(), error) {
	idx := &m.index
	idx.mu.Lock()
	if idx.payers == nil {
		idx.payers = make(map[int64]*payerHolds)
	}
	p := idx.payers[id]
	if p == nil {
		p = &payerHolds{gate: semaphore.NewWeighted(payerExclusive), entries: make(map[holdKey]liveHold)}
		idx.payers[id] = p
	}
	p.users++
	idx.mu.Unlock()
	drop := func() {
		idx.mu.Lock()
		p.users--
		if p.users == 0 && len(p.entries) == 0 && time.Now().After(p.freshUntil) {
			delete(idx.payers, id)
		}
		idx.mu.Unlock()
	}
	wait, cancel := context.WithTimeout(ctx, costHoldReleaseTimeout)
	defer cancel()
	if err := p.gate.Acquire(wait, weight); err != nil {
		drop()
		return nil, nil, ErrBillingServiceUnavailable.WithCause(err)
	}
	return p, func() { p.gate.Release(weight); drop() }, nil
}

// track registers only successfully written buckets. The returned closure is
// handed from the handler to completion without extending the request context.
func (m *CostHoldManager) track(payer int64, bucket, request string, res CostHoldReserveResult) func(context.Context) {
	id := HoldIdentity{Bucket: bucket, RequestID: request, Owner: res.Owner}
	key := holdKey{bucket, request}
	idx := &m.index
	idx.mu.Lock()
	p := idx.payers[payer]
	p.entries[key] = liveHold{id, time.Now().Add(m.ttl)}
	idx.mu.Unlock()
	var once sync.Once
	return func(ctx context.Context) {
		once.Do(func() {
			idx.mu.Lock()
			current := p.entries[key].id == id
			if current {
				delete(p.entries, key)
			}
			idx.mu.Unlock()
			if !current {
				return
			}
			if ctx == nil {
				ctx = context.Background()
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), costHoldReleaseTimeout)
			defer cancel()
			var err error
			if store, ok := m.store.(RenewableHolds); ok {
				err = store.ReleaseOwned(cleanup, id)
			} else {
				err = m.store.Release(cleanup, bucket, request)
			}
			if err != nil {
				m.warnStoreError("release", bucket, err)
			}
		})
	}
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
		if p.users == 0 && len(p.entries) == 0 && now.After(p.freshUntil) {
			delete(idx.payers, id)
			continue
		}
		for _, h := range p.entries {
			if !h.expires.After(now.Add(renewalLead)) {
				ids = append(ids, h.id)
				payers = append(payers, p)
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
			k := holdKey{id.Bucket, id.RequestID}
			entries := payers[offset+i].entries
			if entries[k].id != id {
				continue
			}
			if renewed[i] {
				entries[k] = liveHold{id, now.Add(m.ttl)}
			} else {
				delete(entries, k)
			}
		}
		idx.mu.Unlock()
	}
}

func (m *CostHoldManager) snapshot(ctx context.Context, p *payerHolds, payer int64) (SoftHolds, error) {
	var pressure SoftHolds
	if m.store == nil {
		return pressure, nil
	}
	wallet := costHoldUserBucket(payer)
	buckets := map[string]bool{wallet: true}
	m.index.mu.Lock()
	for k := range p.entries {
		buckets[k.bucket] = true
	}
	m.index.mu.Unlock()
	keys := slices.Collect(maps.Keys(buckets))
	values := make([]float64, len(keys))
	if store, ok := m.store.(RenewableHolds); ok {
		var err error
		values, err = store.HeldAmounts(ctx, keys)
		if err != nil {
			return pressure, err
		}
	} else {
		for i, k := range keys {
			v, err := m.store.HeldByOthers(ctx, k, "")
			if err != nil {
				return pressure, err
			}
			values[i] = v
		}
	}
	for i, k := range keys {
		if values[i] <= 0 {
			continue
		}
		if k == wallet {
			pressure.Wallet = values[i]
			continue
		}
		sub, err := strconv.ParseInt(strings.TrimPrefix(k, "s:"), 10, 64)
		if err != nil {
			return pressure, err
		}
		if pressure.Subscriptions == nil {
			pressure.Subscriptions = map[int64]float64{}
		}
		pressure.Subscriptions[sub] = values[i]
	}
	return pressure, nil
}

// refreshFunding replaces stale authentication evidence only for payers
// recently changed by a durable task. Existing Redis holds remain separate.
func (m *CostHoldManager) refreshFunding(ctx context.Context, req *CostHoldRequest) error {
	req.freshBalance = m.eligibility != nil && m.eligibility.userRepo != nil
	reader := m.index.subs
	if reader == nil || req.BillingMode == APIKeyBillingModeBalance {
		return nil
	}
	if req.BillingMode == APIKeyBillingModeSubscription {
		if req.Subscription == nil {
			return ErrPreferredSubscriptionInvalid
		}
		sub, err := reader.GetSubscriptionForAPIKey(ctx, req.PayerID, req.Subscription.ID)
		if err != nil {
			return ErrPreferredSubscriptionInvalid
		}
		req.Subscription = sub
		return nil
	}
	sub, _, err := reader.GetUsableSubscription(ctx, req.PayerID, req.GroupID)
	if err != nil && !errors.Is(err, ErrSubscriptionNotFound) {
		return ErrBillingServiceUnavailable.WithCause(err)
	}
	req.Subscription = sub
	return nil
}
