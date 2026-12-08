package admission

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// stubCostHoldStore records in-memory bucket holds for ChatCostGuard unit tests.
type stubCostHoldStore struct {
	mu       sync.Mutex
	holds    map[string]map[string]float64
	releases atomic.Int64
}

// stubBalanceCache serves a fixed balance to billing.Eligibility in tests.
type stubBalanceCache struct {
	balance float64
}

// Reserve enforces a single-bucket limit in memory for ChatCostGuard tests.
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
	var held float64
	for id, v := range b {
		if id != requestID {
			held += v
		}
	}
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
func (c *stubBalanceCache) DeductUserBalance(context.Context, int64, float64) error {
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
	require.GreaterOrEqual(t, inTokens, estimatedTokensPerMediaBlob)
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

// TestChatCostGuardEnforcesMaxCapHoldsAndHandoff verifies global max-request
// rejection, concurrent soft-hold rejection, and request-handle release/handoff.
func TestChatCostGuardEnforcesMaxCapHoldsAndHandoff(t *testing.T) {
	elig := billing.NewEligibility(&stubBalanceCache{balance: 1.0}, nil, nil, func() billing.EligibilityOptions {
		return billing.EligibilityOptions{}
	}, nil)
	store := &stubCostHoldStore{}
	holds := billing.NewCostHoldManager(store, elig, 5*time.Minute, nil)
	settingsRT := billing.NewCostGuardSettingsRuntime(nil, nil)
	settingsRT.Publish(billing.ChatCostGuardSettings{
		Enabled:            true,
		MaxRequestCost:     5.0,
		OverdraftTolerance: 0.0,
		EstimateMultiplier: 1.0,
	})
	guard := NewChatCostGuard(holds, settingsRT)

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
	err := guard.CheckAndHold(ctx1, ChatCostGuardInput{
		RequestID:       "req-1",
		Key:             key,
		ResolvedPricing: resolved,
		BillingModel:    "flat-model",
		Body:            []byte(`{"input":"hi"}`),
		RateMultiplier:  1.0,
	})
	require.NoError(t, err)

	// Request 2 fails concurrently (0.8 + 0.8 > 1.0) with ErrConcurrentCostLimitExceeded.
	ctx2, handle2 := requeststate.WithCostHoldHandle(context.Background())
	err = guard.CheckAndHold(ctx2, ChatCostGuardInput{
		RequestID:       "req-2",
		Key:             key,
		ResolvedPricing: resolved,
		BillingModel:    "flat-model",
		Body:            []byte(`{"input":"hi"}`),
		RateMultiplier:  1.0,
	})
	require.True(t, IsChatCostRejected(err))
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
	err = guard.CheckAndHold(context.Background(), ChatCostGuardInput{
		RequestID:       "req-cap",
		Key:             key,
		ResolvedPricing: expensive,
		BillingModel:    "expensive-model",
		Body:            []byte(`{"input":"hi"}`),
		RateMultiplier:  1.0,
	})
	require.True(t, IsChatCostRejected(err))
	require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)

	// Disabling chat_cost_guard_enabled skips both single-request cap and holds.
	settingsRT.Publish(billing.ChatCostGuardSettings{
		Enabled:            false,
		MaxRequestCost:     5.0,
		OverdraftTolerance: 0.0,
		EstimateMultiplier: 1.0,
	})
	err = guard.CheckAndHold(context.Background(), ChatCostGuardInput{
		RequestID:       "req-disabled",
		Key:             key,
		ResolvedPricing: expensive,
		BillingModel:    "expensive-model",
		Body:            []byte(`{"input":"hi"}`),
		RateMultiplier:  1.0,
	})
	require.NoError(t, err)
}

// TestChatCostGuardFailoverShrinkReleasesDroppedBuckets checks that an auto-mode
// request spilling across subscription and balance releases the dropped balance
// bucket immediately when failover re-estimates to a cheaper provider covered
// solely by subscription headroom.
func TestChatCostGuardFailoverShrinkReleasesDroppedBuckets(t *testing.T) {
	elig := billing.NewEligibility(&stubBalanceCache{balance: 10.0}, nil, nil, func() billing.EligibilityOptions {
		return billing.EligibilityOptions{}
	}, nil)
	store := &stubCostHoldStore{}
	holds := billing.NewCostHoldManager(store, elig, 5*time.Minute, nil)
	settingsRT := billing.NewCostGuardSettingsRuntime(nil, nil)
	settingsRT.Publish(billing.ChatCostGuardSettings{
		Enabled:            true,
		MaxRequestCost:     0,
		OverdraftTolerance: 0,
		EstimateMultiplier: 1.0,
	})
	guard := NewChatCostGuard(holds, settingsRT)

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
	err := guard.CheckAndHold(ctx, ChatCostGuardInput{
		RequestID:       "req-failover",
		Key:             key,
		Subscription:    sub,
		ResolvedPricing: attempt1Pricing,
		BillingModel:    "expensive-provider",
		Body:            []byte(`{"input":"hi"}`),
		RateMultiplier:  1.0,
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
	err = guard.CheckAndHold(ctx, ChatCostGuardInput{
		RequestID:       "req-failover",
		Key:             key,
		Subscription:    sub,
		ResolvedPricing: attempt2Pricing,
		BillingModel:    "cheap-provider",
		Body:            []byte(`{"input":"hi"}`),
		RateMultiplier:  1.0,
	})
	require.NoError(t, err)
	require.InDelta(t, 4.0, store.holds["s:99"]["req-failover"], 1e-8)
	require.Zero(t, store.holds["u:100"]["req-failover"])

	// Final release clears the remaining s:99 bucket.
	handle.Release(ctx)
	require.Zero(t, store.holds["s:99"]["req-failover"])
}
