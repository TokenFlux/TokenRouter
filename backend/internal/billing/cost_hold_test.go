package billing

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// cost_hold_test.go verifies hold allocation, rollback and available quota on denial.

// memoryCostHoldStore is an in-memory CostHoldStore test double that enforces
// full and partial reservations and optional injected errors.
type memoryCostHoldStore struct {
	mu      sync.Mutex                    // guards entries and error injection
	entries map[string]map[string]float64 // bucket -> requestID -> held amount
	failErr error                         // optional error returned by Reserve
	failFor map[string]error              // per-bucket error override
}

// renewalStore records scheduled batches and simulates a transient outage.
type renewalStore struct {
	*memoryCostHoldStore
	renewals int
	missing  bool
}

// newMemoryCostHoldStore constructs an initialized in-memory CostHoldStore for tests.
func newMemoryCostHoldStore() *memoryCostHoldStore {
	return &memoryCostHoldStore{
		entries: make(map[string]map[string]float64),
		failFor: make(map[string]error),
	}
}

// Reserve simulates atomic full and partial bucket reservations in memory.
func (s *memoryCostHoldStore) Reserve(_ context.Context, bucket, requestID string, amount, limit float64, _ time.Duration, allowPartial bool) (CostHoldReserveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failFor[bucket]; err != nil {
		return CostHoldReserveResult{}, err
	}
	if s.failErr != nil {
		return CostHoldReserveResult{}, s.failErr
	}
	b := s.entries[bucket]
	if b == nil {
		b = make(map[string]float64)
		s.entries[bucket] = b
	}
	held := s.heldLocked(bucket, requestID)
	remaining := max(limit-held, 0)
	if allowPartial {
		reserved := min(amount, remaining)
		if reserved <= costHoldEpsilon {
			delete(b, requestID)
			return CostHoldReserveResult{Allowed: false, Reserved: 0, HeldBefore: held}, nil
		}
		b[requestID] = reserved
		return CostHoldReserveResult{Allowed: true, Reserved: reserved, HeldBefore: held}, nil
	}
	if held+amount > limit+costHoldEpsilon {
		return CostHoldReserveResult{Allowed: false, Reserved: 0, HeldBefore: held}, nil
	}
	b[requestID] = amount
	return CostHoldReserveResult{Allowed: true, Reserved: amount, HeldBefore: held}, nil
}

// HeldByOthers reads the other active fixture entries.
func (s *memoryCostHoldStore) HeldByOthers(_ context.Context, bucket, requestID string) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldLocked(bucket, requestID), nil
}

// heldLocked excludes the current request from both lookup and reservation.
func (s *memoryCostHoldStore) heldLocked(bucket, requestID string) float64 {
	b := s.entries[bucket]
	var held float64
	for id, v := range b {
		if id != requestID {
			held += v
		}
	}
	return held
}

// Release removes requestID from bucket in memory.
func (s *memoryCostHoldStore) Release(_ context.Context, bucket, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.entries[bucket]; b != nil {
		delete(b, requestID)
	}
	return nil
}

// totalHeld returns the current sum held in bucket for test assertions.
func (s *memoryCostHoldStore) totalHeld(bucket string) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum float64
	for _, v := range s.entries[bucket] {
		sum += v
	}
	return sum
}

// TestCostHoldManagerBalanceDistinguishesSingleVsConcurrentRejection tests
// single-request balance exhaustion (ErrInsufficientBalance), overdraft
// tolerance allowance, and concurrent saturation (ErrConcurrentCostLimitExceeded).
func TestCostHoldManagerBalanceDistinguishesSingleVsConcurrentRejection(t *testing.T) {
	cache := &balanceEligibilityCacheStub{balance: 10.0}
	cfg := &EligibilityOptions{}
	cfg.Billing.MinimumBalanceReserve = 0.01
	elig := newEligibilityForTest(cache, nil, nil, cfg)

	store := newMemoryCostHoldStore()
	mgr := NewCostHoldManager(store, elig, 5*time.Minute, nil)
	ctx := context.Background()

	// Single request exceeding balance (12 > 9.99) returns ErrInsufficientBalance.
	lease, err := mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-big",
		PayerID:       1,
		BillingMode:   APIKeyBillingModeBalance,
		EstimatedCost: 12.0,
	})
	require.Nil(t, lease)
	require.ErrorIs(t, err, ErrInsufficientBalance)

	// With overdraft tolerance 5.0, one 8.0 request succeeds (8 <= 9.99 + 5).
	lease1, err := mgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-1",
		PayerID:            1,
		BillingMode:        APIKeyBillingModeBalance,
		EstimatedCost:      8.0,
		OverdraftTolerance: 5.0,
	})
	require.NoError(t, err)
	require.NotNil(t, lease1)

	// A second concurrent 8.0 request fits alone (8 <= 14.99) but fails due to req-1 -> 429.
	lease2, err := mgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-2",
		PayerID:            1,
		BillingMode:        APIKeyBillingModeBalance,
		EstimatedCost:      8.0,
		OverdraftTolerance: 5.0,
	})
	require.Nil(t, lease2)
	require.ErrorIs(t, err, ErrConcurrentCostLimitExceeded)
	var rejection *CostHoldRejection
	require.ErrorAs(t, err, &rejection)
	require.InDelta(t, 1.99, rejection.Available, 1e-8, "exclude reserve, competing hold and overdraft credit")

	// Releasing req-1 allows req-2 to acquire.
	lease1.Release(ctx)
	lease2, err = mgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-2",
		PayerID:            1,
		BillingMode:        APIKeyBillingModeBalance,
		EstimatedCost:      8.0,
		OverdraftTolerance: 5.0,
	})
	require.NoError(t, err)
	require.NotNil(t, lease2)
	lease2.Release(ctx)
	require.InDelta(t, 0.0, store.totalHeld("u:1"), 1e-8)
}

// TestCostHoldManagerAutoModeSpilloverAndRollback verifies that auto mode splits
// an estimate across subscription headroom and wallet balance, rolls back the
// partial subscription hold when balance fails, and releases both buckets on finish.
func TestCostHoldManagerAutoModeSpilloverAndRollback(t *testing.T) {
	cache := &balanceEligibilityCacheStub{balance: 6.0}
	elig := newEligibilityForTest(cache, nil, nil, &EligibilityOptions{})
	store := newMemoryCostHoldStore()
	mgr := NewCostHoldManager(store, elig, 5*time.Minute, nil)
	ctx := context.Background()

	dailyLimit := 10.0
	now := time.Now()
	sub := &UserSubscription{
		ID:            99,
		UserID:        7,
		Status:        SubscriptionStatusActive,
		StartsAt:      now.Add(-time.Hour),
		ExpiresAt:     now.Add(24 * time.Hour),
		DailyLimitUSD: &dailyLimit,
		DailyUsageUSD: 7.0, // 3.0 remaining
		Plan:          &SubscriptionPlan{ID: 1, GroupIDs: []int64{5}},
	}

	// Estimate 10.0 > 3.0 sub + 6.0 balance -> rejected and partial sub hold rolled back.
	lease, err := mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-fail",
		PayerID:       7,
		GroupID:       5,
		BillingMode:   APIKeyBillingModeAuto,
		Subscription:  sub,
		EstimatedCost: 10.0,
	})
	require.Nil(t, lease)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.InDelta(t, 0.0, store.totalHeld("s:99"), 1e-8)
	require.InDelta(t, 0.0, store.totalHeld("u:7"), 1e-8)

	// Estimate 8.0 splits 3.0 onto s:99 and 5.0 onto u:7.
	lease, err = mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-ok",
		PayerID:       7,
		GroupID:       5,
		BillingMode:   APIKeyBillingModeAuto,
		Subscription:  sub,
		EstimatedCost: 8.0,
	})
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.InDelta(t, 3.0, store.totalHeld("s:99"), 1e-8)
	require.InDelta(t, 5.0, store.totalHeld("u:7"), 1e-8)

	// Concurrent 4.0 request sees 0 sub left and 1.0 balance left -> 429.
	lease2, err := mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-burst",
		PayerID:       7,
		GroupID:       5,
		BillingMode:   APIKeyBillingModeAuto,
		Subscription:  sub,
		EstimatedCost: 4.0,
	})
	require.Nil(t, lease2)
	require.ErrorIs(t, err, ErrConcurrentCostLimitExceeded)

	lease.Release(ctx)
	require.InDelta(t, 0.0, store.totalHeld("s:99"), 1e-8)
	require.InDelta(t, 0.0, store.totalHeld("u:7"), 1e-8)
}

// TestCostHoldManagerAutoPricesEachGrant verifies the reservation amounts
// across two plan overrides and wallet spillover. A rejected request must
// leave every bucket available for the next one.
func TestCostHoldManagerAutoPricesEachGrant(t *testing.T) {
	ctx := t.Context()
	req := multiGrantHoldRequest()
	store := newMemoryCostHoldStore()
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{balance: 3}, nil, nil, &EligibilityOptions{})
	manager := NewCostHoldManager(store, eligibility, 0, nil)

	// Both grants together cover four base dollars. A fifth costs three
	// wallet dollars, while a sixth exceeds the payer's entire balance.
	req.EstimatedCost = 6
	lease, err := manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	var rejection *CostHoldRejection
	require.ErrorAs(t, err, &rejection)
	// (2/2 + 12/4 + 3/3) at the initial rate of two.
	require.Equal(t, 10.0, rejection.Available)
	require.Equal(t, 12.0, req.EstimatedCharge())
	require.Nil(t, lease)
	require.Zero(t, store.totalHeld("s:11"))
	require.Zero(t, store.totalHeld("s:12"))
	require.Zero(t, store.totalHeld("u:7"))

	req.EstimatedCost = 5
	lease, err = manager.Acquire(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 2.0, store.totalHeld("s:11"))
	require.Equal(t, 12.0, store.totalHeld("s:12"))
	require.Equal(t, 3.0, store.totalHeld("u:7"))
	lease.Release(ctx)
	require.Zero(t, store.totalHeld("s:11"))
	require.Zero(t, store.totalHeld("s:12"))
	require.Zero(t, store.totalHeld("u:7"))

	req.BillingMode = APIKeyBillingModeSubscription
	_, err = manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrPreferredSubscriptionInsufficient)
	req.BillingMode = APIKeyBillingModeBalance
	_, err = manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Zero(t, store.totalHeld("s:12"))
}

// TestCostHoldManagerAutoSkipsIneligibleGrants puts an exhausted period,
// another group and a refund hold before a usable grant. Only the last
// grant can absorb the remaining base dollar.
func TestCostHoldManagerAutoSkipsIneligibleGrants(t *testing.T) {
	ctx := t.Context()
	req := multiGrantHoldRequest()
	req.EstimatedCost = 2
	tail := req.Subscription.continuation
	last := tail.grants[0]
	exhausted := last
	exhausted.ID = 21
	exhausted.WeeklyWindowStart = exhausted.MonthlyWindowStart
	exhausted.WeeklyLimitUSD = new(3.0)
	exhausted.WeeklyUsageUSD = 3
	otherGroup := last
	otherGroup.ID = 22
	otherGroup.Plan = &SubscriptionPlan{GroupIDs: []int64{6}}
	held := last
	held.ID = 23
	held.RefundHoldOperationID = new("refund")
	tail.grants = []UserSubscription{exhausted, otherGroup, held, last}

	store := newMemoryCostHoldStore()
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{}, nil, nil, &EligibilityOptions{})
	manager := NewCostHoldManager(store, eligibility, 0, nil)
	lease, err := manager.Acquire(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 2.0, store.totalHeld("s:11"))
	require.Zero(t, store.totalHeld("s:21"))
	require.Zero(t, store.totalHeld("s:22"))
	require.Zero(t, store.totalHeld("s:23"))
	require.Equal(t, 4.0, store.totalHeld("s:12"))
	lease.Release(ctx)
}

// TestCostHoldManagerAutoDistinguishesCombinedContention occupies part of the
// second grant. Only requests that fit both grants without that hold should
// receive a retryable error, and the first lease must survive a denial.
func TestCostHoldManagerAutoDistinguishesCombinedContention(t *testing.T) {
	ctx := t.Context()
	req := multiGrantHoldRequest()
	store := newMemoryCostHoldStore()
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{}, nil, nil, &EligibilityOptions{})
	manager := NewCostHoldManager(store, eligibility, 0, nil)

	req.EstimatedCost = 2
	lease, err := manager.Acquire(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 2.0, store.totalHeld("s:11"))
	require.Equal(t, 4.0, store.totalHeld("s:12"))

	req.RequestID = "competing"
	req.EstimatedCost = 4
	_, err = manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrConcurrentCostLimitExceeded)
	var rejection *CostHoldRejection
	require.ErrorAs(t, err, &rejection)
	require.Equal(t, 4.0, rejection.Available)
	req.EstimatedCost = 5
	_, err = manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.ErrorAs(t, err, &rejection)
	require.Equal(t, 8.0, rejection.Available)
	require.Equal(t, 4.0, store.totalHeld("s:12"))

	req.EstimatedCost = 2
	second, err := manager.Acquire(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 12.0, store.totalHeld("s:12"))
	second.Release(ctx)
	lease.Release(ctx)
	require.Zero(t, store.totalHeld("s:12"))
}

// TestCostHoldManagerConcurrentWalletAndGrant checks wallet availability
// when the grant shortfall alone determines that the request cannot fit.
func TestCostHoldManagerConcurrentWalletAndGrant(t *testing.T) {
	req := multiGrantHoldRequest()
	req.EstimatedCost = 5
	store := newMemoryCostHoldStore()
	store.entries["s:12"] = map[string]float64{"other": 8}
	store.entries["u:7"] = map[string]float64{"other": 1.5, req.RequestID: 1}
	elig := newEligibilityForTest(&balanceEligibilityCacheStub{balance: 3}, nil, nil, &EligibilityOptions{})
	manager := NewCostHoldManager(store, elig, 0, nil)
	_, err := manager.Acquire(t.Context(), req)
	require.ErrorIs(t, err, ErrConcurrentCostLimitExceeded)
	var denial *CostHoldRejection
	require.ErrorAs(t, err, &denial)
	// (2/2 + 4/4 + 1.5/3) expressed in the first grant's units.
	require.Equal(t, 5.0, denial.Available)
	require.Equal(t, 2.5, store.totalHeld("u:7"))
	require.Equal(t, 8.0, store.totalHeld("s:12"))
	require.Zero(t, store.totalHeld("s:11"))
}

// TestCostHoldManagerAutoDegradedAndUnlimited checks that missing Redis
// reservations still respect aggregate capacity. An unlimited later grant
// covers the rest without dropping the bounded grant's release callback.
func TestCostHoldManagerAutoDegradedAndUnlimited(t *testing.T) {
	ctx := t.Context()
	req := multiGrantHoldRequest()
	req.EstimatedCost = 4
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{}, nil, nil, &EligibilityOptions{})
	stateless := NewCostHoldManager(nil, eligibility, 0, nil)
	lease, err := stateless.Acquire(ctx, req)
	require.NoError(t, err)
	require.Nil(t, lease)

	store := newMemoryCostHoldStore()
	manager := NewCostHoldManager(store, eligibility, 0, nil)
	store.failFor["s:12"] = errors.New("reservation unavailable")
	lease, err = manager.Acquire(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 2.0, store.totalHeld("s:11"))
	lease.Release(ctx)
	req.EstimatedCost = 5
	_, err = manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Zero(t, store.totalHeld("s:11"))

	delete(store.failFor, "s:12")
	second := &req.Subscription.continuation.grants[0]
	second.MonthlyLimitUSD = nil
	lease, err = manager.Acquire(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 2.0, store.totalHeld("s:11"))
	require.Zero(t, store.totalHeld("s:12"))
	lease.Release(ctx)
	require.Zero(t, store.totalHeld("s:11"))

	second.Status = SubscriptionStatusSuspended
	_, err = manager.Acquire(ctx, req)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.Zero(t, store.totalHeld("s:11"))
}

// multiGrantHoldRequest supplies one and three base dollars of coverage.
// Each call owns fresh snapshots so scenarios can change the later grant
// without mutating another request's quota or plan.
func multiGrantHoldRequest() CostHoldRequest {
	now := time.Now()
	first := UserSubscription{
		ID:                 11,
		UserID:             7,
		Status:             SubscriptionStatusActive,
		StartsAt:           now.Add(-time.Hour),
		ExpiresAt:          now.Add(24 * time.Hour),
		MonthlyWindowStart: &now,
		MonthlyLimitUSD:    new(2.0),
		Plan:               &SubscriptionPlan{GroupRateMultipliers: map[int64]float64{5: 2}},
	}
	second := first
	second.ID = 12
	second.MonthlyLimitUSD = new(12.0)
	second.Plan = &SubscriptionPlan{GroupRateMultipliers: map[int64]float64{5: 4}}
	first.continuation = &subscriptionContinuation{groupID: 5, grants: []UserSubscription{second}}
	return CostHoldRequest{
		RequestID:           "first",
		PayerID:             7,
		GroupID:             5,
		BillingMode:         APIKeyBillingModeAuto,
		Subscription:        &first,
		GroupRateMultiplier: new(3.0),
	}
}

// TestCostHoldManagerLockedSubscriptionAndStoreDegradation verifies that locked
// subscription mode never spills onto balance, unlimited grants skip holds, and
// Redis store failures degrade to stateless affordability checks.
func TestCostHoldManagerLockedSubscriptionAndStoreDegradation(t *testing.T) {
	cache := &balanceEligibilityCacheStub{balance: 100.0}
	elig := newEligibilityForTest(cache, nil, nil, &EligibilityOptions{})
	store := newMemoryCostHoldStore()
	mgr := NewCostHoldManager(store, elig, 5*time.Minute, nil)
	ctx := context.Background()

	dailyLimit := 5.0
	now := time.Now()
	boundedSub := &UserSubscription{
		ID:            11,
		UserID:        2,
		Status:        SubscriptionStatusActive,
		StartsAt:      now.Add(-time.Hour),
		ExpiresAt:     now.Add(24 * time.Hour),
		DailyLimitUSD: &dailyLimit,
		DailyUsageUSD: 3.0, // 2.0 remaining
		Plan:          &SubscriptionPlan{ID: 1, GroupIDs: []int64{3}},
	}

	// Locked subscription mode rejects 4.0 even though balance is 100.0.
	lease, err := mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-locked",
		PayerID:       2,
		GroupID:       3,
		BillingMode:   APIKeyBillingModeSubscription,
		Subscription:  boundedSub,
		EstimatedCost: 4.0,
	})
	require.Nil(t, lease)
	require.ErrorIs(t, err, ErrPreferredSubscriptionInsufficient)

	// Unlimited subscription skips holds entirely.
	unlimitedSub := &UserSubscription{
		ID:        12,
		UserID:    2,
		Status:    SubscriptionStatusActive,
		StartsAt:  now.Add(-time.Hour),
		ExpiresAt: now.Add(24 * time.Hour),
		Plan:      &SubscriptionPlan{ID: 2},
	}
	lease, err = mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-unlimited",
		PayerID:       2,
		GroupID:       3,
		BillingMode:   APIKeyBillingModeSubscription,
		Subscription:  unlimitedSub,
		EstimatedCost: 999.0,
	})
	require.NoError(t, err)
	require.Nil(t, lease)

	// Redis store failure degrades to stateless balance check (50 <= 100 passes, 150 > 100 fails).
	store.failErr = errors.New("redis down")
	lease, err = mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-degraded-ok",
		PayerID:       2,
		BillingMode:   APIKeyBillingModeBalance,
		EstimatedCost: 50.0,
	})
	require.NoError(t, err)
	require.Nil(t, lease)

	lease, err = mgr.Acquire(ctx, CostHoldRequest{
		RequestID:     "req-degraded-fail",
		PayerID:       2,
		BillingMode:   APIKeyBillingModeBalance,
		EstimatedCost: 150.0,
	})
	require.Nil(t, lease)
	require.ErrorIs(t, err, ErrInsufficientBalance)
}

// TestCostHoldManagerRejectsNonPositiveBalanceAndSubscriptionTolerance verifies
// that overdraft tolerance applies only to strictly positive wallet balances
// and never expands zero/negative balances or locked subscription quotas.
func TestCostHoldManagerRejectsNonPositiveBalanceAndSubscriptionTolerance(t *testing.T) {
	ctx := context.Background()

	// Negative balance must not receive overdraft tolerance.
	negElig := newEligibilityForTest(&balanceEligibilityCacheStub{balance: -5.0}, nil, nil, &EligibilityOptions{})
	store := newMemoryCostHoldStore()
	negMgr := NewCostHoldManager(store, negElig, 5*time.Minute, nil)

	lease, err := negMgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-neg",
		PayerID:            9,
		BillingMode:        APIKeyBillingModeBalance,
		EstimatedCost:      1.0,
		OverdraftTolerance: 10.0,
	})
	require.Nil(t, lease)
	require.ErrorIs(t, err, ErrInsufficientBalance)
	require.InDelta(t, 0.0, store.totalHeld("u:9"), 1e-8)

	// Zero balance in auto mode with concurrent subscription saturation returns 429,
	// whereas a single request exceeding total subscription headroom returns 403.
	zeroElig := newEligibilityForTest(&balanceEligibilityCacheStub{balance: 0.0}, nil, nil, &EligibilityOptions{})
	zeroMgr := NewCostHoldManager(store, zeroElig, 5*time.Minute, nil)
	dailyLimit := 5.0
	now := time.Now()
	sub := &UserSubscription{
		ID:            21,
		UserID:        9,
		Status:        SubscriptionStatusActive,
		StartsAt:      now.Add(-time.Hour),
		ExpiresAt:     now.Add(24 * time.Hour),
		DailyLimitUSD: &dailyLimit,
		DailyUsageUSD: 0,
		Plan:          &SubscriptionPlan{ID: 1, GroupIDs: []int64{4}},
	}
	lease1, err := zeroMgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-sub-1",
		PayerID:            9,
		GroupID:            4,
		BillingMode:        APIKeyBillingModeAuto,
		Subscription:       sub,
		EstimatedCost:      4.0,
		OverdraftTolerance: 10.0,
	})
	require.NoError(t, err)
	require.NotNil(t, lease1)

	lease2, err := zeroMgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-sub-2",
		PayerID:            9,
		GroupID:            4,
		BillingMode:        APIKeyBillingModeAuto,
		Subscription:       sub,
		EstimatedCost:      2.0,
		OverdraftTolerance: 10.0,
	})
	require.Nil(t, lease2)
	require.ErrorIs(t, err, ErrConcurrentCostLimitExceeded)
	lease1.Release(ctx)

	// Locked subscription mode ignores wallet OverdraftTolerance.
	leaseLocked, err := zeroMgr.Acquire(ctx, CostHoldRequest{
		RequestID:          "req-sub-locked",
		PayerID:            9,
		GroupID:            4,
		BillingMode:        APIKeyBillingModeSubscription,
		Subscription:       sub,
		EstimatedCost:      6.0,
		OverdraftTolerance: 10.0,
	})
	require.Nil(t, leaseLocked)
	require.ErrorIs(t, err, ErrPreferredSubscriptionInsufficient)
}

func (s *renewalStore) Renew(_ context.Context, ids []HoldIdentity, _ time.Duration) ([]bool, error) {
	s.renewals += len(ids)
	if s.renewals == 1 {
		return nil, errors.New("temporary timeout")
	}
	return []bool{!s.missing}, nil
}

func (s *renewalStore) ReleaseOwned(ctx context.Context, id HoldIdentity) error {
	return s.Release(ctx, id.Bucket, id.RequestID)
}

func (*renewalStore) HeldAmounts(context.Context, []string) ([]float64, error) {
	return nil, errors.New("unexpected snapshot")
}

// TestCostHoldRenewalSchedule checks lead time, retry, loss and release with
// a controlled scheduler tick instead of waiting for production deadlines.
func TestCostHoldRenewalSchedule(t *testing.T) {
	store := &renewalStore{memoryCostHoldStore: newMemoryCostHoldStore()}
	eligibility := newEligibilityForTest(&balanceEligibilityCacheStub{balance: 10}, nil, nil, &EligibilityOptions{})
	m := NewCostHoldManager(store, eligibility, 0, nil)
	ctx := t.Context()
	req := CostHoldRequest{RequestID: "test", PayerID: 1, BillingMode: APIKeyBillingModeBalance, EstimatedCost: 8}
	lease, err := m.Acquire(ctx, req)
	require.NoError(t, err)
	now := time.Now()
	tick := func(seconds int) { m.renewDue(ctx, now.Add(time.Duration(seconds)*time.Second)) }
	tick(150)
	require.Zero(t, store.renewals)
	tick(180)
	tick(210)
	tick(300)
	require.Equal(t, 2, store.renewals)
	store.missing = true
	tick(390)
	tick(420)
	require.Equal(t, 3, store.renewals)
	lease.Release(ctx)
	lease, err = m.Acquire(ctx, req)
	require.NoError(t, err)
	lease.Release(ctx)
	tick(620)
	require.Equal(t, 3, store.renewals)
}

// TestHoldIntentAllocation prices a displaced share at each next grant's
// rate. Ineligible grants remain untouched and pinned work never borrows
// quota from a sibling plan.
func TestHoldIntentAllocation(t *testing.T) {
	makeGrants := func() []grantBudget {
		return []grantBudget{
			{grant: UserSubscription{ID: 11, MonthlyLimitUSD: new(20.0), Plan: &SubscriptionPlan{GroupIDs: []int64{5}, GroupRateMultipliers: map[int64]float64{5: 0.5}}}, available: 1},
			{grant: UserSubscription{ID: 12, MonthlyLimitUSD: new(20.0), Plan: &SubscriptionPlan{GroupIDs: []int64{6}}}, available: 20},
			{grant: UserSubscription{ID: 13, MonthlyLimitUSD: new(20.0), Plan: &SubscriptionPlan{GroupIDs: []int64{5}, GroupRateMultipliers: map[int64]float64{5: 2}}}, available: 4},
		}
	}
	grants := makeGrants()
	active := holdIntent{mode: APIKeyBillingModeAuto, group: 5, base: 5, rate: 3}
	require.Equal(t, map[string]float64{"s:11": 1, "s:13": 4, "u:7": 3}, active.allocate(7, grants))
	require.Equal(t, map[string]float64{"u:7": 15}, active.allocate(7, grants))
	require.Equal(t, 20.0, grants[1].available)
	active.mode, active.preferred = APIKeyBillingModeSubscription, 11
	require.Equal(t, map[string]float64{"s:11": 1, "u:7": 9}, active.allocate(7, makeGrants()))
}
