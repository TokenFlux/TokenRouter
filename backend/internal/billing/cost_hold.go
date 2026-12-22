package billing

import (
	"context"
	"maps"
	"math"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// cost_hold.go enforces estimated-cost admission and manages per-request soft
// holds across user balances and subscription quotas.
// API requests settle asynchronously after streaming completes, so checking
// only whether a balance is positive allows high concurrency or a single large
// prompt to drive balances deeply negative. CostHoldManager coordinates atomic
// soft-hold reservations in a backing store across balance, locked subscription,
// and auto spillover modes without holding PostgreSQL row locks.
//
// In auto mode, grants share the estimate in settlement order. Each hold uses
// the grant's own rate, so the next grant receives the remaining base amount.
// Only the uncovered part reaches the wallet. A failed balance check releases
// every partial subscription hold. Backing-store failures degrade
// to stateless allowance checks with throttled warnings so transient Redis
// errors do not block traffic, while authoritative balance load failures still
// return ErrBillingServiceUnavailable.

const (
	// defaultCostHoldTTL bounds how long an unreleased hold can survive after an
	// unexpected process crash without requiring per-request heartbeat goroutines.
	defaultCostHoldTTL = 5 * time.Minute

	// costHoldEpsilon tolerates minor binary floating-point rounding differences
	// when comparing reserved, held, and limit amounts.
	costHoldEpsilon = 1e-9

	// The store encodes both quota limits and reservations at eight decimal
	// places. One unit covers rounding across a partial grant and its successor.
	costHoldUnit = 1e-8

	// costHoldReleaseTimeout bounds detached cleanup writes when rolling back a
	// partial subscription hold or releasing holds after request cancellation.
	costHoldReleaseTimeout = 2 * time.Second

	// costHoldWarnThrottleInterval limits repeated warning logs when the Redis
	// hold store is unavailable during a burst of requests.
	costHoldWarnThrottleInterval = 5 * time.Second
)

var (
	// ErrRequestCostLimitExceeded rejects a request whose estimated cost exceeds
	// the configured global single-request ceiling before forwarding upstream.
	ErrRequestCostLimitExceeded = apperror.BadRequest("REQUEST_COST_LIMIT_EXCEEDED", "estimated request cost exceeds the configured single-request limit")

	// ErrConcurrentCostLimitExceeded rejects a request that would fit within the
	// payer's available funds alone but exceeds remaining headroom after counting
	// concurrent in-flight holds, allowing clients to retry with backoff.
	ErrConcurrentCostLimitExceeded = apperror.TooManyRequests("CONCURRENT_COST_LIMIT_EXCEEDED", "insufficient available balance for concurrent in-flight requests")
)

// CostHoldRejection carries the funding snapshot behind a rejected preflight.
// Available uses the estimate's initial rate and excludes overdraft credit.
// Concurrent failures subtract competing holds. Permanent failures report
// the capacity available even after every competing request finishes.
type CostHoldRejection struct {
	Estimated     float64 // at the same rate and instant as the decision
	cause         error   // original billing sentinel
	Available     float64 // comparable quota in site units
	CanSelfRevoke bool    // the payer owns an eligible pinned grant
}

// CostHoldReserveResult reports the outcome of one atomic bucket reservation.
type CostHoldReserveResult struct {
	Owner string // unique Redis writer identity for conditional renewal
	// Allowed reports whether the store recorded a positive reservation for this
	// request under the bucket's ceiling.
	Allowed bool // reservation succeeded flag
	// Reserved holds the amount recorded in the bucket. In partial mode this can
	// be less than the requested amount so callers can spill the remainder.
	Reserved float64 // USD recorded in bucket
	// HeldBefore holds the sum of other active requests' holds before this call.
	// Callers inspect it to distinguish concurrent saturation (429) from a single
	// request exceeding total funds (403).
	HeldBefore float64 // USD held by other requests
}

// CostHoldStore persists and releases short-lived per-request holds by bucket.
type CostHoldStore interface {
	// Reserve atomically prunes expired entries in bucket, checks held amounts
	// excluding requestID against limit, and records up to amount for ttl. When
	// allowPartial is true, any positive remaining headroom is reserved.
	Reserve(ctx context.Context, bucket, requestID string, amount, limit float64, ttl time.Duration, allowPartial bool) (CostHoldReserveResult, error)
	// HeldByOthers reads active competing holds without changing any reservation.
	HeldByOthers(ctx context.Context, bucket, requestID string) (float64, error)
	// Release removes requestID from bucket. Missing entries succeed so cleanup
	// callbacks remain idempotent.
	Release(ctx context.Context, bucket, requestID string) error
}

// CostHoldRequest describes one API request's funding scope and estimated cost.
type CostHoldRequest struct {
	MaxRequestCost float64 // zero disables the per-request cap
	RefreshFunding bool    // a retry can outlive its initial funding source
	freshBalance   bool
	RequestID      string // unique request or turn identifier
	PayerID        int64  // paying user identifier
	GroupID        int64  // final authorized group identifier
	BillingMode    string // API Key funding mode (auto, subscription, balance)
	// Subscription carries the selected grant and any later candidates for the
	// final group. Pinned mode ignores the continuation. Nil selects the wallet
	// in auto mode and fails pinned admission.
	Subscription *UserSubscription // selected funding grant
	// EstimatedCost includes estimate scaling but excludes funding rates.
	// Nonpositive or nonfinite values skip reservation. GroupRateMultiplier
	// prices wallet charges and grants without a plan override. A nil rate
	// gives callers with unit pricing the identity multiplier.
	EstimatedCost       float64  // estimated base USD
	GroupRateMultiplier *float64 // default funding factor
	// OverdraftTolerance expands the admission ceiling for already-positive
	// accounts so low-balance users can finish a turn without enabling large
	// concurrent bursts. Negative values are clamped to zero.
	OverdraftTolerance float64 // site balance units
}

// CostHoldLease owns the acquired bucket holds for one request until released.
type CostHoldLease struct {
	releases map[string]func(context.Context)
}

// CostHoldManager evaluates estimated-cost affordability and coordinates holds.
type CostHoldManager struct {
	index       holdIndex
	store       CostHoldStore // optional Redis hold store; nil uses stateless checks
	eligibility *Eligibility  // balance reader and reserve/calendar source
	ttl         time.Duration // per-entry hold expiration lifetime
	observe     Observe       // optional throttled warning logger
	lastWarnAt  atomic.Int64  // Unix nanoseconds of last store-error warning
}

// NewCostHoldManager constructs a CostHoldManager backed by store and
// eligibility. A nil store disables concurrent tracking while retaining
// stateless affordability checks; a nil eligibility disables balance lookups.
// Nonpositive ttl values fall back to defaultCostHoldTTL.
func NewCostHoldManager(store CostHoldStore, eligibility *Eligibility, ttl time.Duration, observe Observe) *CostHoldManager {
	if ttl <= 0 {
		ttl = defaultCostHoldTTL
	}
	return &CostHoldManager{
		store:       store,
		eligibility: eligibility,
		ttl:         ttl,
		observe:     observe,
	}
}

// Release removes all bucket holds owned by the lease using a detached timeout
// so request cancellation cannot abandon Redis holds. Repeated or nil calls are
// safe no-ops.
func (l *CostHoldLease) Release(ctx context.Context) {
	if l == nil {
		return
	}
	for _, release := range l.releases {
		release(ctx)
	}
}

// BucketReleases transfers each idempotent callback to a request owner.
func (l *CostHoldLease) BucketReleases() map[string]func(context.Context) {
	if l == nil {
		return nil
	}
	return maps.Clone(l.releases)
}

// Error preserves the existing diagnostic without exposing funding details.
func (e *CostHoldRejection) Error() string { return e.cause.Error() }

// Unwrap retains the domain error used by admission and retry classifiers.
func (e *CostHoldRejection) Unwrap() error { return e.cause }

// EstimatedCharge prices the entire estimate at the initially selected rate.
// The single-request cap and pinned checks use this amount. Automatic holds
// reprice the remaining base cost whenever the funding source changes.
func (r CostHoldRequest) EstimatedCharge() float64 {
	return r.EstimatedCost * r.initialRate()
}

// initialRate gives both sides of a client-facing comparison the same units.
func (r CostHoldRequest) initialRate() float64 {
	mode, _ := NormalizeAPIKeyBillingMode(r.BillingMode)
	if mode != APIKeyBillingModeBalance && r.Subscription != nil {
		return r.subscriptionRate(r.Subscription)
	}
	return r.groupRate()
}

// groupRate supplies the default charge factor for this request.
func (r CostHoldRequest) groupRate() float64 {
	if r.GroupRateMultiplier == nil {
		return 1
	}
	return NonNegativeRate(*r.GroupRateMultiplier)
}

// subscriptionRate applies the same positive plan override as settlement.
// The estimate already includes any common pricing scale, so each override
// applies once to the remaining base amount.
func (r CostHoldRequest) subscriptionRate(grant *UserSubscription) float64 {
	if grant.Plan == nil {
		return r.groupRate()
	}
	row := SettlementSubscription{PlanGroupRateMultipliers: grant.Plan.GroupRateMultipliers}
	return SettlementSubscriptionRateMultiplier(row, &r.GroupID, r.groupRate(), 1)
}

// Acquire reserves the estimated charge and returns a lease covering every
// stored bucket. Nonpositive or nonfinite estimates skip the hold. Callers
// release the lease on exit or transfer its callbacks to completion.
//
// Pinned funding checks only the selected grant. Automatic funding visits
// applicable grants in settlement order before using the wallet. Store failures
// degrade to stateless checks for the affected bucket, while a failed balance
// read rejects the request and rolls back earlier reservations.
func (m *CostHoldManager) Acquire(ctx context.Context, req CostHoldRequest) (*CostHoldLease, error) {
	if req.EstimatedCost <= 0 || math.IsNaN(req.EstimatedCost) || math.IsInf(req.EstimatedCost, 0) {
		return nil, nil
	}
	if m != nil {
		payer, leave, err := m.enterPayer(ctx, req.PayerID, 1)
		if err != nil {
			return nil, err
		}
		defer leave()
		// The payer invalidation record is bounded. An older grant may predate
		// an already evicted record, even if its Redis hold is still renewing.
		now := time.Now()
		stale := req.Subscription != nil && now.Sub(req.Subscription.fundingReadAt) >= defaultCostHoldTTL
		if req.RefreshFunding || stale || now.Before(payer.freshUntil) {
			if err := m.refreshFunding(ctx, &req); err != nil {
				return nil, err
			}
		}
	}
	estimated := req.EstimatedCharge()
	if req.MaxRequestCost > 0 && estimated > req.MaxRequestCost {
		return nil, &CostHoldRejection{cause: ErrRequestCostLimitExceeded, Estimated: estimated}
	}
	if m == nil || estimated <= 0 || math.IsNaN(estimated) || math.IsInf(estimated, 0) {
		return nil, nil
	}
	lease, err := m.acquireSources(ctx, req)
	if denial, ok := err.(*CostHoldRejection); ok {
		denial.Estimated = estimated
		if denial.cause == ErrPreferredSubscriptionInsufficient {
			restored, readErr := m.index.subs.reservedBase(ctx, req)
			if readErr != nil {
				return nil, ErrBillingServiceUnavailable.WithCause(readErr)
			}
			if restored > 0 && estimated <= denial.Available+restored*req.initialRate()+costHoldEpsilon {
				denial.cause = ErrConcurrentCostLimitExceeded
				denial.CanSelfRevoke = false
			}
		}
	}
	return lease, err
}

// acquireSources uses exactly the grants that passed the cap check. The
// caller owns the payer gate through every bucket write and rollback.
func (m *CostHoldManager) acquireSources(ctx context.Context, req CostHoldRequest) (*CostHoldLease, error) {
	mode, _ := NormalizeAPIKeyBillingMode(req.BillingMode)
	if mode == APIKeyBillingModeSubscription {
		return m.acquireLockedSubscription(ctx, req)
	}
	if mode == APIKeyBillingModeBalance || req.Subscription == nil {
		return m.acquireBalance(ctx, req, req.EstimatedCost, req.EstimatedCost)
	}
	return m.acquireAuto(ctx, req)
}

// acquireLockedSubscription checks and holds estimated cost solely against the
// key's preferred subscription quota without applying wallet overdraft
// tolerance. Unlimited grants pass without creating a hold. Missing,
// ineffective, or group-excluded grants return their domain errors.
//
// When the stored reservation fails, a positive competing hold explains
// rejection only if the full estimate would fit this grant alone. Otherwise
// the caller receives a preferred subscription quota error.
func (m *CostHoldManager) acquireLockedSubscription(ctx context.Context, req CostHoldRequest) (*CostHoldLease, error) {
	sub := req.Subscription
	if sub == nil {
		return nil, ErrPreferredSubscriptionInvalid
	}
	if req.GroupID > 0 && !SubscriptionAllowsGroup(sub, req.GroupID) {
		return nil, ErrPreferredSubscriptionGroup
	}
	effective, err := m.effectiveSubscriptionCopy(sub)
	if err != nil {
		return nil, ErrPreferredSubscriptionInvalid
	}
	if !effective.HasQuotaLimit() {
		return nil, nil
	}

	amount := req.EstimatedCharge()
	limit := effective.AvailableQuotaUSD()
	bucket := costHoldSubscriptionBucket(effective.ID)
	if m.store != nil && req.RequestID != "" {
		res, reserveErr := m.store.Reserve(ctx, bucket, req.RequestID, amount, limit, m.ttl, false)
		if reserveErr == nil && res.Allowed {
			return &CostHoldLease{releases: map[string]func(context.Context){bucket: m.track(req.PayerID, bucket, req.RequestID, res)}}, nil
		}
		if reserveErr != nil {
			// A failed store still permits a request covered by the snapshot.
			m.warnStoreError("reserve subscription hold", bucket, reserveErr)
		} else if res.HeldBefore > costHoldEpsilon && amount <= limit+costHoldEpsilon {
			return nil, &CostHoldRejection{
				cause:     ErrConcurrentCostLimitExceeded,
				Available: max(0, limit-res.HeldBefore),
			}
		} else {
			return nil, req.subscriptionRejection(effective, limit)
		}
	}
	if amount > limit+costHoldEpsilon {
		return nil, req.subscriptionRejection(effective, limit)
	}
	return nil, nil
}

// subscriptionRejection uses the same maintained snapshot as the quota check.
// The gateway additionally verifies that the actor is the payer.
func (r CostHoldRequest) subscriptionRejection(sub UserSubscription, limit float64) error {
	return &CostHoldRejection{
		cause:         ErrPreferredSubscriptionInsufficient,
		Available:     max(0, limit),
		CanSelfRevoke: r.PayerID > 0 && sub.UserID == r.PayerID && sub.MeetsSelfRevokeThreshold(),
	}
}

// acquireAuto reserves across the captured grants before charging the wallet.
// Both remainders start in base USD. Each grant converts only what is left
// into its quota units, then converts the amount actually covered back to
// base USD. Unlimited or free coverage ends the walk without a new hold.
//
// The uncontended remainder ignores other requests' reservations. Comparing
// its wallet cost with the actual shortfall distinguishes retryable contention
// from a request that could never fit, even when plan rates differ.
func (m *CostHoldManager) acquireAuto(ctx context.Context, req CostHoldRequest) (*CostHoldLease, error) {
	first := req.Subscription
	var later []UserSubscription
	if next := first.continuation; next != nil && next.groupID == req.GroupID {
		later = next.grants
	}
	lease := &CostHoldLease{releases: make(map[string]func(context.Context))}
	remaining, uncontended := req.EstimatedCost, req.EstimatedCost
	for i := 0; i <= len(later); i++ {
		grant := first
		if i > 0 {
			grant = &later[i-1]
		}
		if grant.UserID != req.PayerID ||
			(req.GroupID > 0 && !SubscriptionAllowsGroup(grant, req.GroupID)) {
			continue
		}
		effective, err := m.effectiveSubscriptionCopy(grant)
		if err != nil {
			// The captured grant can expire during a wait. Other grants can
			// still fund this request without spending the payer's balance.
			continue
		}
		rate := req.subscriptionRate(grant)
		if !effective.HasQuotaLimit() || rate == 0 {
			remaining = 0
			break
		}

		limit := effective.AvailableQuotaUSD()
		if limit <= 0 {
			continue
		}
		// A grant's quota is denominated at its own plan rate. Deduct its
		// base coverage before pricing the shortfall at the next plan's rate.
		amount := remaining * rate
		covered := m.reserveAutoGrant(ctx, lease, req, effective.ID, amount, limit)
		uncontended = max(0, uncontended-limit/rate)
		if amount-covered <= costHoldEpsilon {
			remaining = 0
			break
		}
		_, base := AllocateShare(remaining, rate, covered)
		remaining = max(0, remaining-base)
	}

	if remaining > 0 {
		wallet, err := m.acquireBalance(ctx, req, remaining, uncontended)
		if err != nil {
			// No completion worker will take this rejected request. Roll back all
			// successful grant reservations even if the request was canceled.
			lease.Release(ctx)
			return nil, err
		}
		if wallet != nil {
			maps.Copy(lease.releases, wallet.releases)
		}
	}
	if len(lease.releases) == 0 {
		return nil, nil
	}
	return lease, nil
}

// reserveAutoGrant returns the quota covered by one bounded subscription.
// Only a stored hold gets a release callback. A missing or failed store uses
// the same snapshot limit without assuming that any Redis write succeeded.
func (m *CostHoldManager) reserveAutoGrant(ctx context.Context, lease *CostHoldLease, req CostHoldRequest, id int64, amount, limit float64) float64 {
	if m.store == nil || req.RequestID == "" {
		return min(amount, limit)
	}
	bucket := costHoldSubscriptionBucket(id)
	res, err := m.store.Reserve(ctx, bucket, req.RequestID, amount, limit, m.ttl, true)
	if err != nil {
		// Degrade only this grant so earlier holds remain in force and later
		// grants still account for other requests whenever Redis is available.
		m.warnStoreError("reserve auto subscription hold", bucket, err)
		return min(amount, limit)
	}
	if !res.Allowed {
		return 0
	}
	lease.releases[bucket] = m.track(req.PayerID, bucket, req.RequestID, res)
	// Recover sub-cent precision only within one storage unit. Propagating
	// rounded partial holds can create a fictitious spill into an empty wallet.
	coverage := min(amount, max(0, limit-res.HeldBefore))
	if math.Abs(coverage-res.Reserved) <= costHoldUnit {
		return coverage
	}
	return res.Reserved
}

// acquireBalance reserves a wallet amount above the configured minimum.
// An already depleted wallet receives no overdraft allowance. A missing
// eligibility service disables wallet checks, and balance read failures stop
// admission before the reservation store is consulted.
//
// Both remainders are in base USD. Remaining includes any shortfall caused
// by in-flight subscription holds. Uncontended excludes those holds. If
// even that amount exceeds the wallet ceiling, releasing concurrent requests
// cannot help and the caller receives a permanent funds rejection.
func (m *CostHoldManager) acquireBalance(ctx context.Context, req CostHoldRequest, remaining, uncontended float64) (*CostHoldLease, error) {
	// Wallet funding uses the group rate independently of the last plan.
	amount := remaining * req.groupRate()
	if amount <= costHoldEpsilon || m.eligibility == nil || req.PayerID <= 0 {
		return nil, nil
	}
	var balance, frozen float64
	if req.freshBalance {
		user, err := m.eligibility.userRepo.GetByID(ctx, req.PayerID)
		if err != nil || user == nil {
			return nil, ErrBillingServiceUnavailable.WithCause(err)
		}
		balance, frozen = user.Balance, user.FrozenBalance
	} else {
		var err error
		balance, err = m.eligibility.GetUserBalance(ctx, req.PayerID)
		if err != nil {
			return nil, ErrBillingServiceUnavailable.WithCause(err)
		}
	}
	// Only positive spendable balances receive the buffer. Zero balances
	// cannot absorb even a small spill from the last subscription.
	available := balance - m.eligibility.MinimumBalanceReserve()
	ceiling := func(spendable float64) float64 {
		if spendable <= 0 {
			return 0
		}
		return spendable + max(req.OverdraftTolerance, 0)
	}
	limit := ceiling(available)
	if uncontended*req.groupRate() > limit+costHoldEpsilon {
		// A cold cache or process restart may not yet have observed a freeze.
		if !req.freshBalance && m.eligibility.userRepo != nil {
			user, err := m.eligibility.userRepo.GetByID(ctx, req.PayerID)
			if err != nil || user == nil {
				return nil, ErrBillingServiceUnavailable.WithCause(err)
			}
			frozen = user.FrozenBalance
		}
		restored, err := m.index.subs.reservedBase(ctx, req)
		if err != nil {
			return nil, ErrBillingServiceUnavailable.WithCause(err)
		}
		if max(0, uncontended-restored)*req.groupRate() <= ceiling(available+frozen)+costHoldEpsilon {
			return nil, req.walletRejection(ErrConcurrentCostLimitExceeded, remaining, available)
		}
		return nil, req.walletRejection(ErrInsufficientBalance, uncontended, available)
	}
	if amount > limit+costHoldEpsilon {
		// Competing subscription holds already forced a denial before a wallet
		// reservation. Read its other holds only for the displayed headroom.
		if available > 0 && m.store != nil && req.RequestID != "" {
			bucket := costHoldUserBucket(req.PayerID)
			held, readErr := m.store.HeldByOthers(ctx, bucket, req.RequestID)
			if readErr != nil {
				m.warnStoreError("read competing balance holds", bucket, readErr)
			} else {
				available -= held
			}
		}
		return nil, req.walletRejection(ErrConcurrentCostLimitExceeded, remaining, available)
	}
	if m.store == nil || req.RequestID == "" {
		return nil, nil
	}

	bucket := costHoldUserBucket(req.PayerID)
	res, err := m.store.Reserve(ctx, bucket, req.RequestID, amount, limit, m.ttl, false)
	if err != nil {
		// The snapshot already covers the full wallet amount. Keep that decision
		// when Redis cannot report competing wallet reservations for this request.
		m.warnStoreError("reserve balance hold", bucket, err)
		return nil, nil
	}
	if !res.Allowed {
		if res.HeldBefore > costHoldEpsilon {
			return nil, req.walletRejection(ErrConcurrentCostLimitExceeded, remaining, available-res.HeldBefore)
		}
		return nil, req.walletRejection(ErrInsufficientBalance, uncontended, available)
	}
	return &CostHoldLease{releases: map[string]func(context.Context){bucket: m.track(req.PayerID, bucket, req.RequestID, res)}}, nil
}

// walletRejection converts the grants' coverage and spendable wallet balance
// to the same initial rate as EstimatedCharge. The remaining base amount already
// reflects the individual grant rates used by the allocation loop.
func (r CostHoldRequest) walletRejection(cause error, remaining, wallet float64) error {
	covered := max(0, r.EstimatedCost-remaining)
	available := (covered + max(0, wallet)/r.groupRate()) * r.initialRate()
	return &CostHoldRejection{cause: cause, Available: available}
}

// effectiveSubscriptionCopy validates active status and clears elapsed quota
// windows on a value copy using Eligibility's configured calendar.
func (m *CostHoldManager) effectiveSubscriptionCopy(sub *UserSubscription) (UserSubscription, error) {
	if sub == nil {
		return UserSubscription{}, ErrSubscriptionInvalid
	}
	switch sub.EffectiveStatus(time.Now()) {
	case SubscriptionStatusExpired, SubscriptionStatusSuspended, SubscriptionStatusPending, SubscriptionStatusRevoked:
		return UserSubscription{}, ErrSubscriptionInvalid
	}
	effective := *sub
	calendar := m.eligibility.dateRuntime().calendar()
	if effective.NeedsDailyReset(calendar) {
		effective.DailyUsageUSD = 0
	}
	if effective.NeedsWeeklyReset() {
		effective.WeeklyUsageUSD = 0
	}
	if effective.NeedsMonthlyReset() {
		effective.MonthlyUsageUSD = 0
	}
	return effective, nil
}

// warnStoreError emits a throttled warning when Redis hold operations fail and
// fall back to stateless checks.
func (m *CostHoldManager) warnStoreError(action, bucket string, err error) {
	if m.observe == nil {
		return
	}
	now := time.Now().UnixNano()
	last := m.lastWarnAt.Load()
	if now-last < int64(costHoldWarnThrottleInterval) {
		return
	}
	if !m.lastWarnAt.CompareAndSwap(last, now) {
		return
	}
	m.observe.Printf("billing.cost_hold", "Warning: %s failed for %s (degraded to stateless check): %v", action, bucket, err)
}

// costHoldUserBucket formats the logical bucket suffix for a payer's wallet balance.
func costHoldUserBucket(payerID int64) string {
	return "u:" + strconv.FormatInt(payerID, 10)
}

// costHoldSubscriptionBucket formats the logical bucket suffix for a subscription grant.
func costHoldSubscriptionBucket(subscriptionID int64) string {
	return "s:" + strconv.FormatInt(subscriptionID, 10)
}
