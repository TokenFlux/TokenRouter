package admission

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// cost_guard_test.go exercises admission, hold handoff and rejection details.

// stubCostHoldStore records in-memory bucket holds for APICostGuard unit tests.
type stubCostHoldStore struct {
	mu       sync.Mutex
	holds    map[string]map[string]float64
	releases atomic.Int64
}

// stubBalanceCache serves a fixed balance to billing.Eligibility in tests.
type stubBalanceCache struct {
	balance float64
}

// guardSubscriptions supplies active grants with their fixture plan coverage.
type guardSubscriptions struct {
	billing.UserSubscriptionRepository                            // unused repository operations
	grants                             []billing.UserSubscription // active fixture grants
}

type grantReservationStore struct {
	billing.FundsStore
	repo *guardSubscriptions
}

type guardWalletRate struct {
	user, group int64
	value       float64
}

// ListActiveByUserID returns a separate slice for the single fixture owner.
func (s guardSubscriptions) ListActiveByUserID(context.Context, int64) ([]billing.UserSubscription, error) {
	return append([]billing.UserSubscription(nil), s.grants...), nil
}

// GetByID returns a fresh stored snapshot without request-specific selection data.
func (s guardSubscriptions) GetByID(_ context.Context, id int64) (*billing.UserSubscription, error) {
	for _, grant := range s.grants {
		if grant.ID == id {
			return &grant, nil
		}
	}
	return nil, billing.ErrSubscriptionNotFound
}

// FilterByGroup uses the hydrated fixture plans to emulate repository coverage.
// It preserves the original order so the service still determines grant priority.
func (guardSubscriptions) FilterByGroup(_ context.Context, grants []billing.UserSubscription, groupID int64) ([]billing.UserSubscription, error) {
	var allowed []billing.UserSubscription
	for i := range grants {
		if billing.SubscriptionAllowsGroup(&grants[i], groupID) {
			allowed = append(allowed, grants[i])
		}
	}
	return allowed, nil
}

// Reserve enforces a single-bucket limit in memory for APICostGuard tests.
func (s *stubCostHoldStore) Reserve(_ context.Context, bucket, requestID string, amount, limit float64, _ time.Duration, allowPartial bool) (billing.CostHoldReserveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holds == nil {
		s.holds = make(map[string]map[string]float64)
	}
	b := s.holds[bucket]
	if b == nil {
		b = make(map[string]float64)
		s.holds[bucket] = b
	}
	held := s.heldLocked(bucket, requestID)
	rem := max(limit-held, 0)
	if allowPartial {
		res := min(amount, rem)
		if res <= 1e-9 {
			delete(b, requestID)
			return billing.CostHoldReserveResult{Allowed: false, HeldBefore: held}, nil
		}
		b[requestID] = res
		return billing.CostHoldReserveResult{Allowed: true, Reserved: res, HeldBefore: held}, nil
	}
	if held+amount > limit+1e-9 {
		return billing.CostHoldReserveResult{Allowed: false, HeldBefore: held}, nil
	}
	b[requestID] = amount
	return billing.CostHoldReserveResult{Allowed: true, Reserved: amount, HeldBefore: held}, nil
}

// HeldByOthers reads the other active fixture entries.
func (s *stubCostHoldStore) HeldByOthers(_ context.Context, bucket, requestID string) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldLocked(bucket, requestID), nil
}

// heldLocked excludes the current request from both lookup and reservation.
func (s *stubCostHoldStore) heldLocked(bucket, requestID string) float64 {
	b := s.holds[bucket]
	var held float64
	for id, v := range b {
		if id != requestID {
			held += v
		}
	}
	return held
}

// Release deletes requestID from bucket and counts releases for assertions.
func (s *stubCostHoldStore) Release(_ context.Context, bucket, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases.Add(1)
	if b := s.holds[bucket]; b != nil {
		delete(b, requestID)
	}
	return nil
}

func (c *stubBalanceCache) GetUserBalance(context.Context, int64) (float64, error) {
	return c.balance, nil
}
func (c *stubBalanceCache) SetUserBalance(context.Context, int64, float64) error { return nil }

func (c *stubBalanceCache) BeginBalanceFill(_ context.Context, id int64) (billing.BalanceFill, error) {
	return func(ctx context.Context, balance float64) error { return c.SetUserBalance(ctx, id, balance) }, nil
}

func (c *stubBalanceCache) ReconcileUserBalance(context.Context, int64, float64, float64) error {
	return nil
}
func (c *stubBalanceCache) InvalidateUserBalance(context.Context, int64) error { return nil }
func (c *stubBalanceCache) GetAPIKeyRateLimit(context.Context, int64) (*billing.APIKeyRateLimitCacheData, error) {
	return &billing.APIKeyRateLimitCacheData{}, nil
}

func (c *stubBalanceCache) SetAPIKeyRateLimit(context.Context, int64, *billing.APIKeyRateLimitCacheData) error {
	return nil
}

func (c *stubBalanceCache) UpdateAPIKeyRateLimitUsage(context.Context, int64, float64) error {
	return nil
}
func (c *stubBalanceCache) InvalidateAPIKeyRateLimit(context.Context, int64) error { return nil }

// TestEstimateBodyTokensSkipsBase64AndExtractsSmallOutputCap checks that inline
// base64 images are replaced by a flat media token allowance, CJK text counts
// conservatively, and only declared max_tokens smaller than 1024 tighten output.
func TestEstimateBodyTokensSkipsBase64AndExtractsSmallOutputCap(t *testing.T) {
	imgPayload := "data:image/png;base64," + strings.Repeat("A", 100_000)
	body := []byte(`{"model":"claude-opus-5-5","max_tokens":64000,"messages":[{"role":"user","content":[{"type":"text","text":"hello world"},{"type":"image_url","image_url":{"url":"` + imgPayload + `"}}]}]}`)
	inTokens, maxOut := EstimateBodyTokens(body)
	require.Less(t, inTokens, 2000)
	require.GreaterOrEqual(t, inTokens, openai.InlineMediaTokens)
	require.Equal(t, 64000, maxOut)

	smallBody := []byte(`{"model":"gpt-6.2-sol","max_output_tokens":256,"input":"你好世界你好世界"}`)
	inTokens, maxOut = EstimateBodyTokens(smallBody)
	require.Greater(t, inTokens, 10)
	require.Equal(t, 256, maxOut)
}

// TestEstimateChatRequestCostBlendsCacheReadAndAppliesMultiplier verifies that
// cache-capable models blend 70% cache-read with 30% fresh input while non-cache
// models price 100% as fresh input and cap output tokens at 1024.
func TestEstimateChatRequestCostBlendsCacheReadAndAppliesMultiplier(t *testing.T) {
	// 4000 ASCII chars -> ~1000 input tokens; output capped at 1024.
	body := []byte(`{"max_tokens":32000,"input":"` + strings.Repeat("a", 4000) + `"}`)

	withCache := &pricing.ResolvedPricing{
		Mode: pricing.BillingModeToken,
		BasePricing: &pricing.ModelPricing{
			InputPricePerToken:     10.0 / 1_000_000,
			CacheReadPricePerToken: 1.0 / 1_000_000,
			OutputPricePerToken:    20.0 / 1_000_000,
		},
	}
	costWithCache := EstimateChatRequestCost(withCache, "claude-opus-5-5", body, 1.0, "", "", time.Now())

	withoutCache := &pricing.ResolvedPricing{
		Mode: pricing.BillingModeToken,
		BasePricing: &pricing.ModelPricing{
			InputPricePerToken:  10.0 / 1_000_000,
			OutputPricePerToken: 20.0 / 1_000_000,
		},
	}
	costWithoutCache := EstimateChatRequestCost(withoutCache, "plain-model", body, 1.0, "", "", time.Now())

	require.Greater(t, costWithCache, 0.0)
	require.Greater(t, costWithoutCache, costWithCache)
	// Output cap is 1024 (~$0.02048), not 32000 ($0.64).
	require.Less(t, costWithoutCache, 0.05)
}

// TestAPICostGuardEnforcesMaxCapHoldsAndHandoff verifies global max-request
// rejection, concurrent soft-hold rejection, and request-handle release/handoff.
func TestAPICostGuardEnforcesMaxCapHoldsAndHandoff(t *testing.T) {
	elig := billing.NewEligibility(&stubBalanceCache{balance: 1.0}, nil, nil, func() billing.EligibilityOptions {
		return billing.EligibilityOptions{}
	}, nil)
	store := &stubCostHoldStore{}
	holds := billing.NewCostHoldManager(store, elig, 5*time.Minute, nil)
	settingsRT := billing.NewCostGuardSettingsRuntime(nil, nil)
	settingsRT.Publish(billing.APICostGuardSettings{
		Enabled:            true,
		MaxRequestCost:     5.0,
		OverdraftTolerance: 0.0,
		EstimateMultiplier: 1.0,
	})
	guard := NewAPICostGuard(holds, settingsRT)

	gid := int64(1)
	key := &apikey.APIKey{
		ID:          10,
		UserID:      100,
		GroupID:     &gid,
		BillingMode: billing.APIKeyBillingModeBalance,
		Group:       &routing.Group{ID: gid, RateMultiplier: 1.0},
	}
	resolved := &pricing.ResolvedPricing{
		Mode:                          pricing.BillingModePerRequest,
		DefaultPerRequestPrice:        0.8,
		DefaultPerRequestPricePresent: true,
	}

	// Request 1 succeeds (0.8 <= 1.0) and registers its release callback on CostHoldHandle.
	ctx1, handle1 := requeststate.WithCostHoldHandle(context.Background())
	err := guard.CheckAndHold(ctx1, APICostGuardInput{
		RequestID:       "req-1",
		Key:             key,
		ResolvedPricing: resolved,
		BillingModel:    "flat-model",
		Body:            []byte(`{"input":"hi"}`),
	})
	require.NoError(t, err)

	// Request 2 fails concurrently (0.8 + 0.8 > 1.0) with ErrConcurrentCostLimitExceeded.
	ctx2, handle2 := requeststate.WithCostHoldHandle(context.Background())
	err = guard.CheckAndHold(ctx2, APICostGuardInput{
		RequestID:       "req-2",
		Key:             key,
		ResolvedPricing: resolved,
		BillingModel:    "flat-model",
		Body:            []byte(`{"input":"hi"}`),
	})
	require.True(t, IsAPICostRejected(err))
	require.ErrorIs(t, err, billing.ErrConcurrentCostLimitExceeded)
	handle2.Release(ctx2)

	// Handoff transfers release to completion; deferred handle1.Release becomes a no-op.
	releaseFromCompletion := handle1.Handoff()
	require.NotNil(t, releaseFromCompletion)
	handle1.Release(ctx1)
	require.Equal(t, int64(0), store.releases.Load())

	releaseFromCompletion(context.Background())
	require.Equal(t, int64(1), store.releases.Load())

	// Global max_request_cost rejects requests above 5.0 when Enabled is true.
	expensive := &pricing.ResolvedPricing{
		Mode:                          pricing.BillingModePerRequest,
		DefaultPerRequestPrice:        6.0,
		DefaultPerRequestPricePresent: true,
	}
	err = guard.CheckAndHold(context.Background(), APICostGuardInput{
		RequestID:       "req-cap",
		Key:             key,
		ResolvedPricing: expensive,
		BillingModel:    "expensive-model",
		Body:            []byte(`{"input":"hi"}`),
	})
	require.True(t, IsAPICostRejected(err))
	require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)

	// Disabling api_cost_guard_enabled skips both single-request cap and holds.
	settingsRT.Publish(billing.APICostGuardSettings{
		Enabled:            false,
		MaxRequestCost:     5.0,
		OverdraftTolerance: 0.0,
		EstimateMultiplier: 1.0,
	})
	err = guard.CheckAndHold(context.Background(), APICostGuardInput{
		RequestID:       "req-disabled",
		Key:             key,
		ResolvedPricing: expensive,
		BillingModel:    "expensive-model",
		Body:            []byte(`{"input":"hi"}`),
	})
	require.NoError(t, err)
}

// TestAPICostGuardAutoUsesLaterSubscriptions reproduces an empty wallet with
// two applicable plans and a nearly exhausted first grant. Admission must hold
// the same split as settlement and drop the second hold on a cheaper retry.
func TestAPICostGuardAutoUsesLaterSubscriptions(t *testing.T) {
	ctx, handle := requeststate.WithCostHoldHandle(t.Context())
	now := time.Now()
	groupID := int64(5)
	var repo guardSubscriptions
	// The repository supplies equal dates in reverse ID order to exercise
	// the tie-breaker used when settlement locks both grants.
	firstLimit, secondLimit := 3300.0, 5000.0
	rows := []billing.SettlementSubscription{
		{ID: 11, MonthlyLimitUSD: &firstLimit, MonthlyUsageUSD: 3289.516227925},
		{ID: 12, MonthlyLimitUSD: &secondLimit},
	}
	for i := len(rows) - 1; i >= 0; i-- {
		row := &rows[i]
		row.StartsAt = now.Add(-time.Hour)
		row.ExpiresAt = now.Add(28 * 24 * time.Hour)
		row.MonthlyWindowStart = &now
		repo.grants = append(repo.grants, billing.UserSubscription{
			ID:                 row.ID,
			UserID:             7,
			PlanID:             row.ID,
			Plan:               &billing.SubscriptionPlan{ID: row.ID},
			StartsAt:           row.StartsAt,
			ExpiresAt:          row.ExpiresAt,
			Status:             billing.SubscriptionStatusActive,
			MonthlyWindowStart: &now,
			MonthlyLimitUSD:    row.MonthlyLimitUSD,
			MonthlyUsageUSD:    row.MonthlyUsageUSD,
		})
	}
	key := &apikey.APIKey{
		UserID:      7,
		GroupID:     &groupID,
		Group:       &routing.Group{ID: groupID, RateMultiplier: 25},
		BillingMode: billing.APIKeyBillingModeAuto,
	}
	service := billing.NewSubscriptionService(nil, repo, nil)
	sub, _, err := service.GetUsableSubscription(ctx, key.UserID, groupID)
	require.NoError(t, err)
	require.Equal(t, int64(11), sub.ID)
	// The mandatory reread can replace the selected grant after activation.
	// Later candidates must remain available when admission uses the stored row.
	sub, err = service.EnsureWindowMaintenance(ctx, sub)
	require.NoError(t, err)

	eligibility := billing.NewEligibility(&stubBalanceCache{}, nil, nil, func() billing.EligibilityOptions {
		return billing.EligibilityOptions{}
	}, nil)
	store := &stubCostHoldStore{}
	guard := NewAPICostGuard(billing.NewCostHoldManager(store, eligibility, 0, nil), nil)
	input := APICostGuardInput{
		Key:          key,
		Subscription: sub,
		RequestID:    "auto",
		BillingModel: "fixed-price",
		ResolvedPricing: &pricing.ResolvedPricing{
			Mode:                          pricing.BillingModePerRequest,
			DefaultPerRequestPrice:        2.201838,
			DefaultPerRequestPricePresent: true,
		},
	}
	plan, err := billing.AllocateSubscriptions(&billing.UsageBillingCommand{
		GroupID:                    key.GroupID,
		APIKeyBillingMode:          key.BillingMode,
		BaseAmountUSD:              input.ResolvedPricing.DefaultPerRequestPrice,
		SubscriptionRateMultiplier: key.Group.RateMultiplier,
	}, rows, now)
	require.NoError(t, err)
	require.Len(t, plan.Allocations, 2)
	require.NoError(t, guard.CheckAndHold(ctx, input))
	require.InDelta(t, plan.Allocations[0].AmountUSD, store.holds["s:11"]["auto"], 1e-8)
	require.InDelta(t, plan.Allocations[1].AmountUSD, store.holds["s:12"]["auto"], 1e-8)
	require.Empty(t, store.holds["u:7"])

	input.ResolvedPricing.DefaultPerRequestPrice = 0.2
	require.NoError(t, guard.CheckAndHold(ctx, input))
	require.Equal(t, 5.0, store.holds["s:11"]["auto"])
	require.Empty(t, store.holds["s:12"])
	handle.Release(ctx)
	require.Empty(t, store.holds["s:11"])
}

// TestAPICostGuardFailoverShrinkReleasesDroppedBuckets checks that an auto-mode
// request spilling across subscription and balance releases the dropped balance
// bucket immediately when failover re-estimates to a cheaper provider covered
// solely by subscription headroom.
func TestAPICostGuardFailoverShrinkReleasesDroppedBuckets(t *testing.T) {
	elig := billing.NewEligibility(&stubBalanceCache{balance: 10.0}, nil, nil, func() billing.EligibilityOptions {
		return billing.EligibilityOptions{}
	}, nil)
	store := &stubCostHoldStore{}
	holds := billing.NewCostHoldManager(store, elig, 5*time.Minute, nil)
	settingsRT := billing.NewCostGuardSettingsRuntime(nil, nil)
	settingsRT.Publish(billing.APICostGuardSettings{
		Enabled:            true,
		MaxRequestCost:     0,
		OverdraftTolerance: 0,
		EstimateMultiplier: 1.0,
	})
	guard := NewAPICostGuard(holds, settingsRT)

	gid := int64(5)
	dailyLimit := 5.0
	now := time.Now()
	sub := &billing.UserSubscription{
		ID:            99,
		UserID:        100,
		Status:        billing.SubscriptionStatusActive,
		StartsAt:      now.Add(-time.Hour),
		ExpiresAt:     now.Add(24 * time.Hour),
		DailyLimitUSD: &dailyLimit,
		Plan:          &billing.SubscriptionPlan{ID: 1, GroupIDs: []int64{gid}},
	}
	key := &apikey.APIKey{
		ID:          10,
		UserID:      100,
		GroupID:     &gid,
		BillingMode: billing.APIKeyBillingModeAuto,
		Group:       &routing.Group{ID: gid, RateMultiplier: 1.0},
	}

	ctx, handle := requeststate.WithCostHoldHandle(context.Background())

	// Attempt 1 costs 8.0 -> holds 5.0 on s:99 and 3.0 on u:100.
	attempt1Pricing := &pricing.ResolvedPricing{
		Mode:                          pricing.BillingModePerRequest,
		DefaultPerRequestPrice:        8.0,
		DefaultPerRequestPricePresent: true,
	}
	err := guard.CheckAndHold(ctx, APICostGuardInput{
		RequestID:       "req-failover",
		Key:             key,
		Subscription:    sub,
		ResolvedPricing: attempt1Pricing,
		BillingModel:    "expensive-provider",
		Body:            []byte(`{"input":"hi"}`),
	})
	require.NoError(t, err)
	require.InDelta(t, 5.0, store.holds["s:99"]["req-failover"], 1e-8)
	require.InDelta(t, 3.0, store.holds["u:100"]["req-failover"], 1e-8)

	// Attempt 2 fails over to a cheaper model costing 4.0 -> fits entirely in s:99;
	// dropped u:100 hold must be released immediately while s:99 stays updated at 4.0.
	attempt2Pricing := &pricing.ResolvedPricing{
		Mode:                          pricing.BillingModePerRequest,
		DefaultPerRequestPrice:        4.0,
		DefaultPerRequestPricePresent: true,
	}
	err = guard.CheckAndHold(ctx, APICostGuardInput{
		RequestID:       "req-failover",
		Key:             key,
		Subscription:    sub,
		ResolvedPricing: attempt2Pricing,
		BillingModel:    "cheap-provider",
		Body:            []byte(`{"input":"hi"}`),
	})
	require.NoError(t, err)
	require.InDelta(t, 4.0, store.holds["s:99"]["req-failover"], 1e-8)
	require.Zero(t, store.holds["u:100"]["req-failover"])

	// Final release clears the remaining s:99 bucket.
	handle.Release(ctx)
	require.Zero(t, store.holds["s:99"]["req-failover"])
}

// TestAudioAdmissionDuration compares PCM clips of different lengths and a
// video soundtrack. Each identified clip replaces exactly one generic blob
// allowance while unknown compressed data keeps that allowance.
func TestAudioAdmissionDuration(t *testing.T) {
	estimate := func(minutes int) int {
		// Mono 16-bit samples encode to four base64 bytes for every three input bytes.
		data := strings.Repeat("A", minutes*16000*2*60/3*4)
		body := []byte(`{"input":[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/pcm;base64,` + data + `","format":{"type":"audio/pcm","sample_rate":16000}}]}]}`)
		n, _ := EstimateBodyTokens(body)
		return n
	}
	require.Equal(t, 10800, estimate(10)-estimate(1))
	raw := []byte(`{"input":[{"type":"video_read_call_output","output":{"audio":{"audio_url":"data:audio/wav;base64,AA=="}}}]}`)
	n, _ := EstimateBodyTokens(raw)
	require.InDelta(t, 1000, n, 50)
}

// TestAPICostGuardClientDenials exercises the real admission path with
// non-unit estimate, group and plan rates. Only the grant owner may receive
// the dashboard suggestion, and the longest quota determines eligibility.
func TestAPICostGuardClientDenials(t *testing.T) {
	const (
		subscription = "Insufficient remaining quota on the selected subscription. Estimated cost: 10.00 Credits. Remaining subscription quota: 0.035 Credits. Please shorten your conversation or switch to another subscription."
		advice       = " You can also revoke this subscription from the dashboard."
		quota        = "Insufficient quota for the estimated request cost. Estimated cost: 10.00 Credits. Available quota: 5.00 Credits. "
	)
	for _, tc := range []struct {
		name, mode                string  // funding scenario
		price, cap, balance, held float64 // base price, guard ceiling, wallet and active holds
		teamMember, atThreshold   bool    // conditions that disallow the revoke hint
		code, message             string  // exact wire values without the shared suffix
	}{
		{
			name: "cap", mode: "auto", price: 2.5, cap: 10, code: "request_cost_limit_exceeded",
			message: "Estimated request cost (12.50 Credits) exceeds the per-request limit (10.00 Credits). Please shorten your conversation or use a less expensive model.",
		},
		{
			name: "wallet contention", mode: "balance", price: 1.7, balance: 10, held: 6.8, code: "concurrent_quota_exceeded",
			message: "Insufficient available quota due to other ongoing requests. Estimated cost: 8.50 Credits. Currently available: 3.20 Credits. Please wait for other requests to finish and try again.",
		},
		{name: "automatic", mode: "auto", price: 2, balance: 5, code: "insufficient_estimated_quota", message: quota + "Please shorten your conversation, recharge your account, or purchase a subscription."},
		{name: "wallet only", mode: "balance", price: 2, balance: 5, code: "insufficient_estimated_quota", message: quota + "Please shorten your conversation or recharge your account."},
		{name: "selected subscription", mode: "subscription", price: 1, code: "insufficient_subscription_quota", message: subscription + advice},
		{name: "team member", mode: "subscription", price: 1, teamMember: true, code: "insufficient_subscription_quota", message: subscription},
		{name: "monthly exactly 90 percent", mode: "subscription", price: 1, atThreshold: true, code: "insufficient_subscription_quota", message: subscription},
	} {
		t.Run(tc.name, func(t *testing.T) {
			elig := billing.NewEligibility(&stubBalanceCache{balance: tc.balance}, nil, nil, func() billing.EligibilityOptions {
				return billing.EligibilityOptions{}
			}, nil)
			store := &stubCostHoldStore{holds: map[string]map[string]float64{"u:7": {"other": tc.held}}}
			settings := billing.NewCostGuardSettingsRuntime(nil, nil)
			settings.Publish(billing.APICostGuardSettings{Enabled: true, EstimateMultiplier: 2, MaxRequestCost: tc.cap, BalanceUnitName: "Credits"})
			guard := NewAPICostGuard(billing.NewCostHoldManager(store, elig, 0, nil), settings)
			key := &apikey.APIKey{UserID: 7, User: &identity.User{ID: 7}, GroupID: new(int64(5)), Group: &routing.Group{ID: 5, RateMultiplier: 2.5}, BillingMode: tc.mode}
			if tc.teamMember {
				key.TeamID = new(int64(42))
				key.UserID = 8
				key.ActorUser = &identity.User{ID: 8}
			}
			input := APICostGuardInput{RequestID: "test", Key: key, BillingModel: "fixed-price", ResolvedPricing: &pricing.ResolvedPricing{
				Mode: pricing.BillingModePerRequest, DefaultPerRequestPrice: tc.price, DefaultPerRequestPricePresent: true,
			}}
			if tc.mode == "subscription" {
				now := time.Now()
				input.Subscription = &billing.UserSubscription{
					ID: 9, UserID: 7, Status: billing.SubscriptionStatusActive,
					StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(24 * time.Hour),
					Plan:            &billing.SubscriptionPlan{GroupRateMultipliers: map[int64]float64{5: 5}},
					MonthlyLimitUSD: new(100.0), MonthlyUsageUSD: 95, MonthlyWindowStart: &now,
					DailyLimitUSD: new(1.0), DailyUsageUSD: 0.965, DailyWindowStart: &now,
				}
				if tc.atThreshold {
					input.Subscription.MonthlyUsageUSD = 90
				}
			}
			err := guard.CheckAndHold(t.Context(), input)
			require.True(t, IsAPICostRejected(err))
			var denial *APICostRejection
			require.ErrorAs(t, err, &denial)
			require.Equal(t, tc.code, denial.Code)
			require.Equal(t, tc.message+" No charges were incurred.", denial.Message)
		})
	}
}

// TestEstimateChatRequestCostUsesCardIANATimezone checks that time-of-day
// pricing evaluates the instant in the pricing card's IANA timezone rather than
// the location attached to now, and ignores disallowed/invalid zone names.
func TestEstimateChatRequestCostUsesCardIANATimezone(t *testing.T) {
	// 2026-01-05 14:00:00 UTC is 09:00:00 in America/New_York (inside 08:00-10:00)
	// and 22:00:00 in Asia/Shanghai (outside 08:00-10:00).
	utc := time.Date(2026, 1, 5, 14, 0, 0, 0, time.UTC)
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	body := []byte(`{"max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)

	baseModel := &pricing.ModelPricing{
		InputPricePerToken:  0.001,
		OutputPricePerToken: 0.001,
	}
	plainCard := pricing.ResolvePriceCards(nil, baseModel, pricing.PricingSourceCatalog, true)
	baseCost := EstimateChatRequestCost(plainCard, "token-model", body, 1, "", "", utc)
	require.Positive(t, baseCost)

	card := pricing.ResolvePriceCards(&pricing.ModelPricingEntry{
		TimePricing: &pricing.TimePricingConfig{
			Timezone: "America/New_York",
			Periods:  []pricing.TimePricingPeriod{{StartTime: "08:00", EndTime: "10:00", Multiplier: 2}},
		},
	}, baseModel, pricing.PricingSourceCatalog, true)
	costUTC := EstimateChatRequestCost(card, "token-model", body, 1, "", "", utc)
	costShanghai := EstimateChatRequestCost(card, "token-model", body, 1, "", "", utc.In(shanghai))
	require.InDelta(t, baseCost*2, costUTC, 1e-12)
	require.InDelta(t, baseCost*2, costShanghai, 1e-12)

	// Disallowed "Local" and invalid zone names must not fall back to host location.
	for _, badZone := range []string{"Local", "Invalid/Zone", ""} {
		badCard := pricing.ResolvePriceCards(&pricing.ModelPricingEntry{
			TimePricing: &pricing.TimePricingConfig{
				Timezone: badZone,
				Periods:  []pricing.TimePricingPeriod{{StartTime: "00:00", EndTime: "23:59", Multiplier: 3}},
			},
		}, baseModel, pricing.PricingSourceCatalog, true)
		require.InDelta(t, baseCost, EstimateChatRequestCost(badCard, "token-model", body, 1, "", "", utc), 1e-12, "zone=%q", badZone)
	}
}

func (s grantReservationStore) Reserve(_ context.Context, c *billing.TaskFundsCommand) (*billing.TaskFundsResult, error) {
	s.repo.grants[0].MonthlyUsageUSD += c.BaseAmountUSD
	return &billing.TaskFundsResult{Applied: true, SubscriptionAmountUSD: c.BaseAmountUSD}, nil
}

// TestAPICostGuardLongRequestRefresh rechecks the funding of a later attempt after the initial hold TTL.
func TestAPICostGuardLongRequestRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		now := time.Now()
		repo := &guardSubscriptions{grants: []billing.UserSubscription{{ID: 11, UserID: 7, PlanID: 11, Plan: &billing.SubscriptionPlan{ID: 11}, StartsAt: now.Add(-time.Hour), ExpiresAt: now.Add(28 * 24 * time.Hour), Status: billing.SubscriptionStatusActive, MonthlyWindowStart: &now, MonthlyLimitUSD: new(10.0)}}}
		subs := billing.NewSubscriptionService(nil, repo, nil)
		cached, _, err := subs.GetUsableSubscription(ctx, 7, 5)
		require.NoError(t, err)
		store := &stubCostHoldStore{holds: make(map[string]map[string]float64)}
		eligibility := billing.NewEligibility(&stubBalanceCache{balance: 0}, nil, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil)
		m := billing.NewCostHoldManager(store, eligibility, 0, nil)
		f := billing.NewCoordinatedFunds(grantReservationStore{repo: repo}, m, subs)
		req := billing.CostHoldRequest{PayerID: 7, GroupID: 5, RequestID: "api-original", EstimatedCost: 1, BillingMode: billing.APIKeyBillingModeAuto, Subscription: cached}
		lease, err := m.Acquire(ctx, req)
		require.NoError(t, err)
		defer lease.Release(ctx)
		_, err = f.Reserve(ctx, &billing.TaskFundsCommand{UserID: 7, BaseAmountUSD: 8, Task: billing.TaskReference{Scope: "creative", ID: "one", ReserveRequestID: "hold"}})
		require.NoError(t, err)
		require.Equal(t, 0., cached.MonthlyUsageUSD)
		require.Equal(t, 8., repo.grants[0].MonthlyUsageUSD)
		req.EstimatedCost = 8
		earlier := req
		earlier.RequestID = "control"
		_, err = m.Acquire(ctx, earlier)
		require.Error(t, err)
		t.Logf("control shortly after reservation: %v", err)
		time.Sleep(301 * time.Second)
		later, err := m.Acquire(ctx, req)
		defer later.Release(ctx)
		held, readErr := store.HeldByOthers(ctx, "s:11", "")
		require.NoError(t, readErr)
		t.Logf("after 301s: held=%g used=%g limit=10 error=%v", held, repo.grants[0].MonthlyUsageUSD, err)
		require.Error(t, err, "stale failover must not spend an 8-unit hold against 2 units of remaining quota")
	})
}

func (r *guardWalletRate) Resolve(_ context.Context, user, group int64, _ float64) float64 {
	r.user, r.group = user, group
	return r.value
}

func TestGuardUsesWalletAndTokenPeakRates(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		rate, peak, cap, want float64
		mode                  pricing.BillingMode
	}{
		{"premium", 2, 1, 10, 16, pricing.BillingModeToken},
		{"peak", 1, 2, 10, 16, pricing.BillingModeToken},
		{"discount", .5, 1, 5, 4, pricing.BillingModeToken},
		{"combined", .5, 2, 10, 8, pricing.BillingModeToken},
		{"fixed ignores peak", .5, 2, 5, 4, pricing.BillingModePerRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, handle := requeststate.WithCostHoldHandle(t.Context())
			defer handle.Release(ctx)
			store := &stubCostHoldStore{}
			elig := billing.NewEligibility(&stubBalanceCache{balance: 10}, nil, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil)
			cfg := billing.NewCostGuardSettingsRuntime(nil, nil)
			cfg.Publish(billing.APICostGuardSettings{Enabled: true, MaxRequestCost: tc.cap, EstimateMultiplier: 1})
			guard := NewAPICostGuard(billing.NewCostHoldManager(store, elig, 0, nil), cfg)
			rates := &guardWalletRate{value: tc.rate}
			guard.WalletRates = rates
			guard.now = func() time.Time { return time.Date(2026, 1, 1, 12, 15, 0, 0, time.Local) }
			settings := pricing.BillingSettings{PeakRateEnabled: true, PeakStart: "12:00", PeakEnd: "13:00", PeakRateMultiplier: tc.peak}
			key := &apikey.APIKey{UserID: 8, User: &identity.User{ID: 7}, GroupID: new(int64(5)), Group: &routing.Group{ID: 5, RateMultiplier: 1}, BillingMode: billing.APIKeyBillingModeAuto}
			card := &pricing.ResolvedPricing{Mode: tc.mode, Peak: settings.PeakWindow(), BasePricing: &pricing.ModelPricing{OutputPricePerToken: .01}, DefaultPerRequestPrice: 8, DefaultPerRequestPricePresent: true}
			err := guard.CheckAndHold(ctx, APICostGuardInput{RequestID: "rate", Key: key, BillingModel: "rate-test", ResolvedPricing: card, Body: []byte(`{"max_tokens":800}`)})
			require.Equal(t, int64(7), rates.user)
			require.Equal(t, int64(5), rates.group)
			if tc.want > tc.cap {
				require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
				require.Empty(t, store.holds)
			} else {
				require.NoError(t, err)
				require.Equal(t, tc.want, store.holds["u:7"]["rate"])
			}
		})
	}
}
