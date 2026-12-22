//go:build integration

package billing_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpg "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	billingredis "github.com/TokenFlux/TokenRouter/internal/billing/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/billing/testkit"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	creativepg "github.com/TokenFlux/TokenRouter/internal/creative/postgres"
	creativeredis "github.com/TokenFlux/TokenRouter/internal/creative/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

type reservationFixture struct {
	ctx           context.Context
	t             *testing.T
	uid, gid, kid int64
	repo          creative.CreativeRunRepository
	f             creative.Funding
	m             *billing.CostHoldManager
	svc           *billing.SubscriptionService
	store         *billingredis.CostHoldStore
}

func newReservationFixture(t *testing.T, balance, quota, rate float64) *reservationFixture {
	client := committedEntitlementClient(t)
	u := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@example.com", Balance: balance})
	g := mustCreateGroup(t, client, &routing.Group{Name: uuid.NewString(), RateMultiplier: 1})
	k := mustCreateApiKey(t, client, &apikey.APIKey{UserID: u.ID, GroupID: &g.ID, Key: "sk-" + uuid.NewString(), Name: "studio", Quota: 200})
	if quota > 0 {
		plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{g.ID}, GroupRateMultipliers: map[int64]float64{g.ID: rate}, DailyLimitUSD: &quota})
		require.NoError(t, client.SubscriptionPlan.UpdateOneID(plan.ID).SetGroupRateMultipliers(plan.GroupRateMultipliers).Exec(t.Context()))
		mustCreateSubscription(t, client, &billing.UserSubscription{UserID: u.ID, PlanID: plan.ID, DailyLimitUSD: &quota, ExpiresAt: time.Now().Add(72 * time.Hour)})
	}
	rdb := rediscontainer.New(t)
	cache := billingredis.NewBillingCache(rdb)
	eligibility := billing.NewEligibility(cache, fundingBalanceReader{}, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil)
	store := billingredis.NewCostHoldStore(rdb)
	manager := billing.NewCostHoldManager(store, eligibility, 0, nil)
	subs := billing.NewSubscriptionService(nil, billingpg.NewUserSubscriptionRepository(client), nil)
	funds := creative.Funding{Store: billing.NewCoordinatedFunds(newSettlementFixture(integrationDB), manager, subs)}
	return &reservationFixture{
		ctx: t.Context(), t: t, uid: u.ID, gid: g.ID, kid: k.ID,
		repo: creativepg.NewCreativeRunRepository(client), f: funds, m: manager, svc: subs, store: store,
	}
}

func (s *reservationFixture) reserve(base float64) (*creative.CreativeRun, error) {
	run, err := s.repo.CreateCreativeRun(s.ctx, creative.CreateCreativeRunParams{
		UserID: s.uid, GroupID: s.gid, APIKeyID: s.kid,
		Model: "gpt-image-2.6-flare", RequestedModel: "gpt-image-2.6-flare", Operation: "generate", PricingMode: "token",
		RequestedOutputCount: 1, ImageSize: "1024x1024", ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: uuid.NewString(),
		EstimatedCost: base, HoldAmount: base, EstimatedBaseAmountUSD: base, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1,
	})
	require.NoError(s.t, err)
	return run, s.f.Reserve(s.ctx, run)
}

func (s *reservationFixture) checkWallet(available, frozen float64) {
	s.t.Helper()
	user, err := fundingBalanceReader{}.GetByID(s.ctx, s.uid)
	require.NoError(s.t, err)
	require.Equal(s.t, available, user.Balance)
	require.Equal(s.t, frozen, user.FrozenBalance)
}

// TestCreativeReservationRoundTrip checks that half-way quotes remain releasable after a database read.
func TestCreativeReservationRoundTrip(t *testing.T) {
	s := newReservationFixture(t, 10, 0, 1)
	for _, base := range []float64{0.12345678905, 0.12345678915, 0.00100000005, 0.12345678895, 0.00004363005, 0.00000435785, 0.00543578915, 0.12345678945} {
		run, err := s.reserve(base)
		require.NoError(t, err)
		saved, err := s.repo.GetCreativeRunByRunID(s.ctx, run.RunID)
		require.NoError(t, err)
		require.NoError(t, s.repo.TransitionCreativeRunStatus(s.ctx, saved.RunID, creative.CreativeRunStatusReleasePending, creative.CreativeRunTransitionOptions{ReleaseTargetStatus: creative.CreativeRunStatusFailed}))
		require.Equal(t, run.EstimatedBaseAmountUSD, saved.EstimatedBaseAmountUSD)
		require.NoError(t, s.f.Release(s.ctx, saved), "release after reload of %g", base)
		s.checkWallet(10, 0)
	}
}

// TestCreativeAllowancePrecision checks Key and rolling usage after subscription adjustments.
func TestCreativeAllowancePrecision(t *testing.T) {
	for _, actual := range []float64{0.1, 0.100000006, 0.123456783, 0.1234567899, 0.123456793} {
		s := newReservationFixture(t, 10, 10, 1)
		run, err := s.reserve(.123456786)
		require.NoError(t, err)
		confirmTaskOutcome(t, run.RunID)
		run.ActualBaseAmountUSD = &actual
		_, err = s.f.Capture(s.ctx, run, 1)
		require.NoError(t, err)
		var key, hour, day, week, sub float64
		require.NoError(t, integrationDB.QueryRowContext(s.ctx, `SELECT quota_used,usage_5h,usage_1d,usage_7d FROM api_keys WHERE id=$1`, s.kid).Scan(&key, &hour, &day, &week))
		want := billing.QuantizeUsageBillingAmount(actual)
		require.Equal(t, []float64{want, want, want, want}, []float64{key, hour, day, week})
		require.NoError(t, integrationDB.QueryRowContext(s.ctx, "SELECT daily_usage_usd FROM user_subscriptions WHERE user_id=$1", s.uid).Scan(&sub))
		require.Equal(t, actual, sub)
		s.checkWallet(10, 0)
	}
}

// TestCreativeReservationChangesAPICap prices the cap after the earlier grant is exhausted.
func TestCreativeReservationChangesAPICap(t *testing.T) {
	s := newReservationFixture(t, 10, 4, .5)
	ctx, handle := requeststate.WithCostHoldHandle(s.ctx)
	defer handle.Release(ctx)
	sub, _, err := s.svc.GetUsableSubscription(ctx, s.uid, s.gid)
	require.NoError(t, err)
	require.NotNil(t, sub)
	settings := billing.NewCostGuardSettingsRuntime(nil, nil)
	settings.Publish(billing.APICostGuardSettings{Enabled: true, MaxRequestCost: 5, EstimateMultiplier: 1})
	guard := admission.NewAPICostGuard(s.m, settings)
	prices := testkit.SharedPriceResolver(testkit.ResolverCalculator(), s.gid, pricing.BillingSettings{}, []pricing.ModelPricingEntry{{Models: []string{"gpt-image-2.6-flare"}, BillingMode: pricing.BillingModeImage, PerRequestPrice: new(8.0)}})
	input := admission.APICostGuardInput{RequestID: "admission", Key: &apikey.APIKey{UserID: s.uid, GroupID: &s.gid, BillingMode: billing.APIKeyBillingModeAuto, Group: &routing.Group{ID: s.gid, RateMultiplier: 1}}, Subscription: sub}
	run, err := s.reserve(8)
	require.NoError(t, err)
	require.Zero(t, run.BalanceHoldAmount)
	quote := billing.ImageEstimate{PricingInput: billing.PricingInput{Model: "gpt-image-2.6-flare"}, Usage: pricing.ImageTokenEstimateInput{OutputCount: 1, ImageSize: "1K"}}
	err = guard.CheckImage(ctx, input, prices, quote)
	held, readErr := s.store.HeldByOthers(ctx, fmt.Sprintf("u:%d", s.uid), "")
	require.NoError(t, readErr)
	require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
	require.ErrorContains(t, err, "8.00")
	require.Zero(t, held)
	input.Subscription = nil
	err = guard.CheckImage(ctx, input, prices, quote)
	require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
}

// TestCreativeSubscriptionContention checks both arrival orders against the same limited grant.
func TestCreativeSubscriptionContention(t *testing.T) {
	s := newReservationFixture(t, 0, 10, 1)
	sub, _, err := s.svc.GetUsableSubscription(s.ctx, s.uid, s.gid)
	require.NoError(t, err)
	run, err := s.reserve(8)
	require.NoError(t, err)
	req := billing.CostHoldRequest{PayerID: s.uid, RequestID: "gateway", GroupID: s.gid, Subscription: sub, EstimatedCost: 8, BillingMode: billing.APIKeyBillingModeAuto}
	_, err = s.m.Acquire(s.ctx, req)
	require.ErrorIs(t, err, billing.ErrConcurrentCostLimitExceeded)
	// A larger request cannot fit even after releasing every pending share.
	req.EstimatedCost = 11
	_, err = s.m.Acquire(s.ctx, req)
	require.ErrorIs(t, err, billing.ErrInsufficientBalance)
	req.EstimatedCost = 8
	require.NoError(t, s.f.Release(s.ctx, run))
	lease, err := s.m.Acquire(s.ctx, req)
	require.NoError(t, err)
	defer lease.Release(s.ctx)
	_, err = s.reserve(8)
	require.ErrorIs(t, err, billing.ErrConcurrentCostLimitExceeded)
}

// TestCreativeTokenHalfwayCapture charges confirmed output after a fractional quote is reloaded.
func TestCreativeTokenHalfwayCapture(t *testing.T) {
	s := newReservationFixture(t, 10, 0, 1)
	client := committedEntitlementClient(t)
	upstream := mustCreateProvider(t, client, &provider.Record{Name: "studio-" + uuid.NewString(), Platform: "openai", Type: "apikey"})
	tokens := pricing.ImageTokenRules("gpt-image-2.6-flare").Estimate(pricing.ImageTokenEstimateInput{Prompt: "A red mug", Quality: "medium", ImageSize: "1024x1024", OutputCount: 1})
	cost := pricing.ComputeTokenBreakdownAtWithFamily(&pricing.ModelPricing{InputPricePerToken: 5e-6, ImageOutputPricePerToken: 0.00003000075}, tokens, 1, "", false, time.Now(), pricing.CacheWriteFamilyOpenAI).TotalCost
	require.Equal(t, 1449, tokens.ImageOutputTokens)
	run, err := s.reserve(cost)
	require.NoError(t, err)
	require.NoError(t, s.repo.MarkCreativeRunRunning(s.ctx, run.RunID, upstream.ID, time.Now()))
	outcomes, ok := s.repo.(creative.ProviderOutcomeStore)
	require.True(t, ok)
	require.NoError(t, outcomes.RecordProviderOutcome(s.ctx, run.RunID, upstream.ID, []creative.CreativeRunOutput{{OutputIndex: 0, Status: creative.CreativeRunOutputStatusSucceeded}}, time.Now(), creative.CreativeOutcomeMetadata{UsageSource: "upstream", ActualBaseAmountUSD: new(.07)}))
	saved, err := s.repo.GetCreativeRunByRunID(s.ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, 0.0436310868, saved.EstimatedBaseAmountUSD)
	charge, err := s.f.Capture(s.ctx, saved, 1)
	require.NoError(t, err)
	s.checkWallet(9.93, 0)
	require.Equal(t, 0.07, charge.BalanceAmountUSD)
}

// TestCreativeRunningRetryRecovery loses a delayed notification after a safe requeue.
func TestCreativeRunningRetryRecovery(t *testing.T) {
	s := newReservationFixture(t, 10, 0, 1)
	ctx := s.ctx
	outbox := creativepg.NewCreativeRunOutboxRepository(integrationDB)
	rdb := rediscontainer.New(t)
	q := creativeredis.NewCreativeQueue(rdb, nil)
	rs := creative.Results{Queue: q, Repo: s.repo, Outbox: outbox, Funding: s.f}
	backdate := func(id string) {
		_, err := integrationDB.ExecContext(ctx, `UPDATE creative_runs SET updated_at=NOW()-INTERVAL '1 hour' WHERE run_id=$1`, id)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, `UPDATE creative_run_outbox SET updated_at=NOW()-INTERVAL '1 hour' WHERE run_id=$1`, id)
		require.NoError(t, err)
	}
	run, err := s.reserve(8)
	require.NoError(t, err)
	id := run.RunID
	require.NoError(t, q.Enqueue(ctx, id))
	require.NoError(t, s.repo.SetCreativeRunProvisioningPhase(ctx, id, creative.CreativeProvisioningPhaseEnqueued))
	require.NoError(t, outbox.CompleteByRunOperation(ctx, id, creative.CreativeRunOutboxProvision))
	job, err := q.Reserve(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, id, job.RunID)
	require.NoError(t, s.repo.MarkCreativeRunRunning(ctx, id, 0, time.Now()))
	require.NoError(t, s.repo.SetDispatchPending(ctx, id, true))
	require.NoError(t, s.repo.SetDispatchPending(ctx, id, false))
	require.NoError(t, q.RequeueAfter(ctx, id, job.LeaseToken, time.Second))
	removed, err := rdb.Del(ctx, "creative:queue:delayed").Result()
	require.NoError(t, err)
	require.Equal(t, int64(1), removed)
	backdate(id)
	n, err := q.RecoverStaleActive(ctx, time.Second, 50)
	require.NoError(t, err)
	m, err := rs.ReconcileCreativeOutboxOnce(ctx)
	require.NoError(t, err)
	saved, err := s.repo.GetCreativeRunByRunID(ctx, id)
	require.NoError(t, err)
	require.Zero(t, n)
	require.Positive(t, m)
	require.Equal(t, creative.CreativeRunStatusRunning, saved.Status)
	require.False(t, saved.DispatchPending)
	s.checkWallet(2, 8)
	ready, err := rdb.LRange(ctx, "creative:queue:ready", 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{id}, ready)
}

// TestCreativeReservationCapacityExcludesOtherWindows verifies durable
// classification after a process restart, with a restricted discounted grant.
func TestCreativeReservationCapacityExcludesOtherWindows(t *testing.T) {
	s := newReservationFixture(t, 0, 4, 0.5)
	ctx := s.ctx
	run, err := s.reserve(8)
	require.NoError(t, err)
	// New admission sees a fully spent grant and has no local payer history.
	reader := billingpg.NewUserSubscriptionRepository(committedEntitlementClient(t))
	subs := billing.NewSubscriptionService(nil, reader, nil)
	holds := billing.NewCostHoldManager(s.store, billing.NewEligibility(nil, fundingBalanceReader{}, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil), 0, nil)
	billing.NewCoordinatedFunds(newSettlementFixture(integrationDB), holds, subs)
	req := billing.CostHoldRequest{PayerID: s.uid, GroupID: s.gid, RequestID: "cold", EstimatedCost: 8, BillingMode: billing.APIKeyBillingModeAuto}
	_, err = holds.Acquire(ctx, req)
	require.ErrorIs(t, err, billing.ErrConcurrentCostLimitExceeded)
	req.EstimatedCost = 8.1
	_, err = holds.Acquire(ctx, req)
	require.ErrorIs(t, err, billing.ErrInsufficientBalance)
	req.EstimatedCost = 8
	req.GroupID = s.gid + 1
	_, err = holds.Acquire(ctx, req)
	require.ErrorIs(t, err, billing.ErrInsufficientBalance)
	req.GroupID = s.gid
	_, err = integrationDB.ExecContext(ctx, "UPDATE user_subscriptions SET daily_window_start = daily_window_start + INTERVAL '1 day' WHERE user_id=$1", s.uid)
	require.NoError(t, err)
	_, err = holds.Acquire(ctx, req)
	require.ErrorIs(t, err, billing.ErrInsufficientBalance)
	require.NoError(t, s.f.Release(ctx, run))
}

// TestCreativeRetryFenceAndDeadline checks the dispatch marker and the
// backoff boundary independently of Redis notification lifetime.
func TestCreativeRetryFenceAndDeadline(t *testing.T) {
	s := newReservationFixture(t, 10, 0, 1)
	ctx := s.ctx
	run, err := s.reserve(8)
	require.NoError(t, err)
	id := run.RunID
	outbox := creativepg.NewCreativeRunOutboxRepository(integrationDB)
	require.NoError(t, outbox.CompleteByRunOperation(ctx, id, creative.CreativeRunOutboxProvision))
	require.NoError(t, s.repo.MarkCreativeRunRunning(ctx, id, 0, time.Now()))
	require.NoError(t, s.repo.SetDispatchPending(ctx, id, true))
	checkPending := func(want bool) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, `UPDATE creative_runs SET updated_at=NOW()-INTERVAL '1 hour' WHERE run_id=$1`, id)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, `UPDATE creative_run_outbox SET updated_at=NOW()-INTERVAL '1 hour' WHERE run_id=$1`, id)
		require.NoError(t, err)
		events, err := outbox.Claim(ctx, "retry-test", 100, time.Minute)
		require.NoError(t, err)
		found := false
		for _, event := range events {
			if event.RunID == id {
				found = true
				require.Equal(t, creative.CreativeRunOutboxProvision, event.Operation)
				require.NoError(t, outbox.Complete(ctx, event.ID, event.LeaseToken))
			} else {
				require.NoError(t, outbox.Retry(ctx, event.ID, event.LeaseToken, time.Now(), ""))
			}
		}
		require.Equal(t, want, found)
	}
	checkPending(false)
	require.NoError(t, s.repo.ScheduleCreativeRunRetry(ctx, id, 0, true, time.Now().Add(time.Hour)))
	require.ErrorIs(t, s.repo.ScheduleCreativeRunRetry(ctx, id, 0, true, time.Now()), creative.ErrCreativeInvalidTransition)
	checkPending(false)
	_, err = integrationDB.ExecContext(ctx, "UPDATE creative_runs SET next_reconcile_at=NOW()-INTERVAL '1 minute' WHERE run_id=$1", id)
	require.NoError(t, err)
	checkPending(true)
	require.NoError(t, s.repo.SetDispatchPending(ctx, id, true))
	require.NoError(t, s.repo.TransitionCreativeRunStatus(ctx, id, creative.CreativeRunStatusReleasePending, creative.CreativeRunTransitionOptions{CountAttempt: true}))
	saved, err := s.repo.GetCreativeRunByRunID(ctx, id)
	require.NoError(t, err)
	require.False(t, saved.DispatchPending)
	require.Nil(t, saved.NextReconcileAt)
	require.Equal(t, 2, saved.AttemptCount)
	require.NoError(t, s.f.Release(ctx, saved))
	s.checkWallet(10, 0)
}
