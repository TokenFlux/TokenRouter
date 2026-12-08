package billing

import (
	"context"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// cost_hold.go enforces estimated-cost admission and manages per-request soft
// holds across user balances and subscription quotas.
// Chat requests settle asynchronously after streaming completes, so checking
// only whether a balance is positive allows high concurrency or a single large
// prompt to drive balances deeply negative. CostHoldManager coordinates atomic
// soft-hold reservations in a backing store across balance, locked subscription,
// and auto spillover modes without holding PostgreSQL row locks.
//
// In auto mode, a bounded active subscription absorbs as much of the estimate
// as its remaining quota permits, and only the uncovered remainder spills onto
// the payer's balance bucket. If balance admission then fails, the partial
// subscription hold is rolled back immediately. Backing-store failures degrade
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

// CostHoldReserveResult reports the outcome of one atomic bucket reservation.
type CostHoldReserveResult struct {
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
	// Release removes requestID from bucket. Missing entries succeed so cleanup
	// callbacks remain idempotent.
	Release(ctx context.Context, bucket, requestID string) error
}

// CostHoldRequest describes one chat request's funding scope and estimated cost.
type CostHoldRequest struct {
	RequestID   string // unique request or turn identifier
	PayerID     int64  // paying user identifier
	GroupID     int64  // final authorized group identifier
	BillingMode string // API Key funding mode (auto, subscription, balance)
	// Subscription is the resolved active or preferred grant for this request.
	// Nil selects balance funding in auto mode and fails locked subscription mode.
	Subscription *UserSubscription // optional resolved subscription grant
	// EstimatedCost is the positive estimated user charge in site balance units.
	// Nonpositive or nonfinite values skip reservation.
	EstimatedCost float64 // site balance units
	// OverdraftTolerance expands the admission ceiling for already-positive
	// accounts so low-balance users can finish a turn without enabling large
	// concurrent bursts. Negative values are clamped to zero.
	OverdraftTolerance float64 // site balance units
}

// CostHoldLease owns the acquired bucket holds for one request until released.
type CostHoldLease struct {
	store     CostHoldStore // backing store for release calls
	requestID string        // held request identifier
	buckets   []string      // bucket keys currently holding requestID
	once      sync.Once     // guarantees single release execution
}

// CostHoldManager evaluates estimated-cost affordability and coordinates holds.
type CostHoldManager struct {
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
	if l == nil || l.store == nil || len(l.buckets) == 0 {
		return
	}
	l.once.Do(func() {
		base := context.Background()
		if ctx != nil {
			base = context.WithoutCancel(ctx)
		}
		releaseCtx, cancel := context.WithTimeout(base, costHoldReleaseTimeout)
		defer cancel()
		for _, bucket := range l.buckets {
			_ = l.store.Release(releaseCtx, bucket, l.requestID)
		}
	})
}

// BucketReleases returns an independent, idempotent release callback keyed by
// each logical bucket owned by the lease so callers can diff and drop stale
// buckets across failover attempts without deleting freshly updated entries.
func (l *CostHoldLease) BucketReleases() map[string]func(context.Context) {
	if l == nil || l.store == nil || len(l.buckets) == 0 {
		return nil
	}
	out := make(map[string]func(context.Context), len(l.buckets))
	store := l.store
	requestID := l.requestID
	for _, bucket := range l.buckets {
		b := bucket
		var once sync.Once
		out[b] = func(ctx context.Context) {
			once.Do(func() {
				base := context.Background()
				if ctx != nil {
					base = context.WithoutCancel(ctx)
				}
				releaseCtx, cancel := context.WithTimeout(base, costHoldReleaseTimeout)
				defer cancel()
				_ = store.Release(releaseCtx, b, requestID)
			})
		}
	}
	return out
}

// Acquire verifies that the payer's selected funding source can cover
// req.EstimatedCost after accounting for concurrent in-flight holds and returns
// a lease releasing every acquired bucket. Nonpositive or nonfinite estimates
// return (nil, nil).
//
// Locked subscription mode checks only the preferred subscription without
// spilling to balance. Auto mode reserves as much as possible from a bounded
// covering subscription and spills any remainder to payer balance, rolling back
// the partial subscription hold if balance admission fails. Store failures
// degrade to stateless affordability checks, while balance load failures return
// ErrBillingServiceUnavailable.
func (m *CostHoldManager) Acquire(ctx context.Context, req CostHoldRequest) (*CostHoldLease, error) {
	if m == nil || req.EstimatedCost <= 0 || math.IsNaN(req.EstimatedCost) || math.IsInf(req.EstimatedCost, 0) {
		return nil, nil
	}
	tolerance := max(req.OverdraftTolerance, 0)
	mode, ok := NormalizeAPIKeyBillingMode(req.BillingMode)
	if !ok {
		mode = APIKeyBillingModeAuto
	}

	switch mode {
	case APIKeyBillingModeSubscription:
		return m.acquireLockedSubscription(ctx, req)
	case APIKeyBillingModeBalance:
		return m.acquireBalance(ctx, req.RequestID, req.PayerID, req.EstimatedCost, tolerance)
	default:
		return m.acquireAuto(ctx, req, tolerance)
	}
}

// acquireLockedSubscription checks and holds estimated cost solely against the
// key's preferred subscription quota without applying wallet overdraft
// tolerance. Unlimited grants pass without creating a hold; missing,
// ineffective, or group-excluded grants return their domain errors.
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

	limit := effective.AvailableQuotaUSD()
	bucket := costHoldSubscriptionBucket(effective.ID)
	if m.store == nil || req.RequestID == "" {
		if req.EstimatedCost > limit+costHoldEpsilon {
			return nil, ErrPreferredSubscriptionInsufficient
		}
		return nil, nil
	}

	res, err := m.store.Reserve(ctx, bucket, req.RequestID, req.EstimatedCost, limit, m.ttl, false)
	if err != nil {
		// Degrade to stateless check when Redis is unavailable so transient store
		// errors do not reject traffic that fits within the subscription snapshot.
		m.warnStoreError("reserve subscription hold", bucket, err)
		if req.EstimatedCost > limit+costHoldEpsilon {
			return nil, ErrPreferredSubscriptionInsufficient
		}
		return nil, nil
	}
	if !res.Allowed {
		if res.HeldBefore > costHoldEpsilon && req.EstimatedCost <= limit+costHoldEpsilon {
			return nil, ErrConcurrentCostLimitExceeded
		}
		return nil, ErrPreferredSubscriptionInsufficient
	}
	return &CostHoldLease{store: m.store, requestID: req.RequestID, buckets: []string{bucket}}, nil
}

// acquireAuto prefers an active covering subscription and spills any uncovered
// remainder onto payer balance. When a partial subscription hold succeeds but
// balance admission fails, the partial subscription hold is rolled back before
// returning the error.
func (m *CostHoldManager) acquireAuto(ctx context.Context, req CostHoldRequest, tolerance float64) (*CostHoldLease, error) {
	sub := req.Subscription
	if sub == nil || (req.GroupID > 0 && !SubscriptionAllowsGroup(sub, req.GroupID)) {
		return m.acquireBalance(ctx, req.RequestID, req.PayerID, req.EstimatedCost, tolerance)
	}
	effective, err := m.effectiveSubscriptionCopy(sub)
	if err != nil {
		// An inactive or expired grant cannot fund the request; fall back to wallet
		// balance just like Eligibility.CheckBillingEligibility in auto mode.
		return m.acquireBalance(ctx, req.RequestID, req.PayerID, req.EstimatedCost, tolerance)
	}
	if !effective.HasQuotaLimit() {
		return nil, nil
	}

	subRemaining := effective.AvailableQuotaUSD()
	subBucket := costHoldSubscriptionBucket(effective.ID)
	if m.store == nil || req.RequestID == "" {
		uncovered := req.EstimatedCost - subRemaining
		if uncovered <= costHoldEpsilon {
			return nil, nil
		}
		return m.acquireBalance(ctx, "", req.PayerID, uncovered, tolerance)
	}

	subRes, err := m.store.Reserve(ctx, subBucket, req.RequestID, req.EstimatedCost, subRemaining, m.ttl, true)
	if err != nil {
		// Fall back to stateless subscription subtraction before checking balance so
		// Redis errors cannot bypass balance protection for large spillover requests.
		m.warnStoreError("reserve auto subscription hold", subBucket, err)
		uncovered := req.EstimatedCost - subRemaining
		if uncovered <= costHoldEpsilon {
			return nil, nil
		}
		return m.acquireBalance(ctx, req.RequestID, req.PayerID, uncovered, tolerance)
	}

	uncovered := req.EstimatedCost - subRes.Reserved
	if uncovered <= costHoldEpsilon {
		return &CostHoldLease{store: m.store, requestID: req.RequestID, buckets: []string{subBucket}}, nil
	}

	balLease, balErr := m.acquireBalanceWithPriorHold(ctx, req.RequestID, req.PayerID, uncovered, req.EstimatedCost, subRemaining, tolerance, subRes.HeldBefore)
	if balErr != nil {
		// Roll back the partial subscription hold immediately when balance cannot
		// absorb the spillover so rejected requests never pin subscription headroom.
		if subRes.Allowed && subRes.Reserved > costHoldEpsilon {
			m.releaseBucketDetached(ctx, subBucket, req.RequestID)
		}
		return nil, balErr
	}

	buckets := make([]string, 0, 2)
	if subRes.Allowed && subRes.Reserved > costHoldEpsilon {
		buckets = append(buckets, subBucket)
	}
	if balLease != nil {
		buckets = append(buckets, balLease.buckets...)
	}
	if len(buckets) == 0 {
		return nil, nil
	}
	return &CostHoldLease{store: m.store, requestID: req.RequestID, buckets: buckets}, nil
}

// acquireBalance loads the payer's available balance above reserve and holds
// amount against the user's balance bucket.
func (m *CostHoldManager) acquireBalance(ctx context.Context, requestID string, payerID int64, amount, tolerance float64) (*CostHoldLease, error) {
	return m.acquireBalanceWithPriorHold(ctx, requestID, payerID, amount, amount, 0, tolerance, 0)
}

// acquireBalanceWithPriorHold reserves amount on the payer balance bucket while
// using totalEstimated and subRemaining to decide whether a rejection was caused
// by concurrent in-flight holds (429) or insufficient total funds (403).
func (m *CostHoldManager) acquireBalanceWithPriorHold(ctx context.Context, requestID string, payerID int64, amount, totalEstimated, subRemaining, tolerance, priorSubHeld float64) (*CostHoldLease, error) {
	if m.eligibility == nil || payerID <= 0 {
		return nil, nil
	}
	balance, err := m.eligibility.GetUserBalance(ctx, payerID)
	if err != nil {
		return nil, ErrBillingServiceUnavailable.WithCause(err)
	}
	// Only accounts strictly above minimum reserve receive overdraft tolerance
	// so already-empty or negative balances cannot accumulate further holds.
	available := balance - m.eligibility.MinimumBalanceReserve()
	if available <= 0 {
		if priorSubHeld > costHoldEpsilon && totalEstimated <= subRemaining+costHoldEpsilon {
			return nil, ErrConcurrentCostLimitExceeded
		}
		return nil, ErrInsufficientBalance
	}
	limit := available + tolerance

	if m.store == nil || requestID == "" {
		if amount > limit+costHoldEpsilon {
			return nil, ErrInsufficientBalance
		}
		return nil, nil
	}

	bucket := costHoldUserBucket(payerID)
	res, err := m.store.Reserve(ctx, bucket, requestID, amount, limit, m.ttl, false)
	if err != nil {
		// Degrade to stateless balance check when Redis hold storage fails so
		// single-request balance protection remains active without causing 503s.
		m.warnStoreError("reserve balance hold", bucket, err)
		if amount > limit+costHoldEpsilon {
			return nil, ErrInsufficientBalance
		}
		return nil, nil
	}
	if !res.Allowed {
		if (res.HeldBefore > costHoldEpsilon || priorSubHeld > costHoldEpsilon) && totalEstimated <= subRemaining+limit+costHoldEpsilon {
			return nil, ErrConcurrentCostLimitExceeded
		}
		return nil, ErrInsufficientBalance
	}
	return &CostHoldLease{store: m.store, requestID: requestID, buckets: []string{bucket}}, nil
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

// releaseBucketDetached removes a single bucket entry with a detached timeout
// so rollback succeeds even if the caller context was canceled.
func (m *CostHoldManager) releaseBucketDetached(ctx context.Context, bucket, requestID string) {
	if m.store == nil || requestID == "" {
		return
	}
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	releaseCtx, cancel := context.WithTimeout(base, costHoldReleaseTimeout)
	defer cancel()
	_ = m.store.Release(releaseCtx, bucket, requestID)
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
