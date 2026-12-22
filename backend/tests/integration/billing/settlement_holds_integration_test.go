//go:build integration

package billing_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingredis "github.com/TokenFlux/TokenRouter/internal/billing/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// settlement_holds_integration_test.go verifies ordered and concurrent
// settlement against actual PostgreSQL allocations and active Redis leases.

type interruptedTransfer struct {
	*billingredis.CostHoldStore
	calls int
}

// Reallocate loses the first reply after Redis has executed the move.
func (s *interruptedTransfer) Reallocate(ctx context.Context, moves []billing.HoldReplacement) ([]bool, error) {
	s.calls++
	applied, err := s.CostHoldStore.Reallocate(ctx, moves)
	if s.calls == 1 && err == nil {
		return nil, context.DeadlineExceeded
	}
	return applied, err
}

func (s *reservationFixture) acquire(group int64, mode string, amount float64) (billing.CostHoldRequest, *billing.CostHoldLease) {
	s.t.Helper()
	sub, _, err := s.svc.GetUsableSubscription(s.ctx, s.uid, group)
	require.NoError(s.t, err)
	r := billing.CostHoldRequest{RequestID: uuid.NewString(), PayerID: s.uid, GroupID: group, BillingMode: mode, Subscription: sub, EstimatedCost: amount}
	l, err := s.m.Acquire(s.ctx, r)
	require.NoError(s.t, err)
	require.NotNil(s.t, l)
	s.t.Cleanup(func() { l.Release(context.Background()) })
	return r, l
}

func (s *reservationFixture) payment(r billing.CostHoldRequest, key int64) *billing.UsageBillingCommand {
	cmd := &billing.UsageBillingCommand{
		HoldRequestID: r.RequestID, RequestID: uuid.NewString(), UserID: s.uid, ActorUserID: s.uid, APIKeyID: key, GroupID: &r.GroupID, APIKeyBillingMode: r.BillingMode,
		BaseAmountUSD: r.EstimatedCost, BillableAmountUSD: r.EstimatedCost, SubscriptionRateMultiplier: 1, SubscriptionRateMultiplierScale: 1, BalanceRateMultiplier: 1,
		APIKeyQuotaCost: r.EstimatedCost, APIKeyRateLimitCost: r.EstimatedCost, Model: "image", ImageCount: 1,
	}
	if r.BillingMode == billing.APIKeyBillingModeSubscription {
		cmd.PreferredSubscriptionID = &r.Subscription.ID
	}
	return cmd
}

func (s *reservationFixture) settle(r billing.CostHoldRequest, key int64) *billing.UsageBillingApplyResult {
	s.t.Helper()
	result, err := s.funds.Apply(s.ctx, s.payment(r, key))
	require.NoError(s.t, err)
	require.True(s.t, result.Applied)
	return result
}

func TestPinnedGrantSurvivesReverseSettlement(t *testing.T) {
	s := newReservationFixture(t, 0, 10, 1)
	client := committedEntitlementClient(t)
	q := 10.
	plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{s.gid}, DailyLimitUSD: &q})
	later := mustCreateSubscription(t, client, &billing.UserSubscription{UserID: s.uid, PlanID: plan.ID, DailyLimitUSD: &q, ExpiresAt: time.Now().Add(144 * time.Hour)})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: s.uid, GroupID: &s.gid, Key: "sk-" + uuid.NewString(), Name: "pinned", Quota: 200})
	pinned, _ := s.acquire(s.gid, billing.APIKeyBillingModeSubscription, 10)
	auto, _ := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 10)
	for _, tc := range []struct {
		req        billing.CostHoldRequest
		key, grant int64
	}{{auto, s.kid, later.ID}, {pinned, key.ID, pinned.Subscription.ID}} {
		result := s.settle(tc.req, tc.key)
		require.Zero(t, result.BalanceAmountUSD)
		require.Len(t, result.BillingAllocations, 1)
		require.Equal(t, tc.grant, *result.BillingAllocations[0].SubscriptionID)
		require.Equal(t, q, result.SubscriptionAmountUSD)
	}
	s.checkWallet(0, 0)
}

// Giving the full grant to the second request first would lose the first
// group's discount. The missing five dollars cannot be recovered later.
func TestDiscountedCoverageAcrossCompletionOrders(t *testing.T) {
	for _, order := range []string{"discount-first", "standard-first", "studio-first"} {
		t.Run(order, func(t *testing.T) {
			s := newReservationFixture(t, 10, 0, 1)
			client := committedEntitlementClient(t)
			discount := mustCreateGroup(t, client, &routing.Group{Name: uuid.NewString(), RateMultiplier: 1})
			key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: s.uid, GroupID: &discount.ID, Key: "sk-" + uuid.NewString(), Name: "discount", Quota: 200})
			q := 10.
			plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{s.gid, discount.ID}, GroupRateMultipliers: map[int64]float64{discount.ID: 0.5, s.gid: 1}, DailyLimitUSD: &q})
			require.NoError(t, client.SubscriptionPlan.UpdateOneID(plan.ID).SetGroupRateMultipliers(plan.GroupRateMultipliers).Exec(t.Context()))
			mustCreateSubscription(t, client, &billing.UserSubscription{UserID: s.uid, PlanID: plan.ID, DailyLimitUSD: &q, ExpiresAt: time.Now().Add(144 * time.Hour)})
			first, _ := s.acquire(discount.ID, billing.APIKeyBillingModeAuto, 10)
			if order == "studio-first" {
				task, err := s.reserve(15)
				require.NoError(t, err)
				confirmTaskOutcome(t, task.RunID)
				task.ActualBaseAmountUSD = new(15.)
				result, err := s.f.Capture(s.ctx, task, 1)
				require.NoError(t, err)
				require.Equal(t, 5., result.SubscriptionAmountUSD)
				require.Equal(t, 10., result.BalanceAmountUSD)
				require.Equal(t, 5., s.settle(first, key.ID).SubscriptionAmountUSD)
			} else {
				second, _ := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 15)
				if order == "discount-first" {
					require.Zero(t, s.settle(first, key.ID).BalanceAmountUSD)
				}
				result := s.settle(second, s.kid)
				require.Equal(t, 5., result.SubscriptionAmountUSD)
				require.Equal(t, 10., result.BalanceAmountUSD)
				if order == "standard-first" {
					require.Zero(t, s.settle(first, key.ID).BalanceAmountUSD)
				}
			}
			s.checkWallet(0, 0)
		})
	}
}

func TestSettlementRetiresBeforeCompletionCallback(t *testing.T) {
	s := newReservationFixture(t, 10, 10, 1)
	first, lease := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 8)
	require.Equal(t, 8., s.settle(first, s.kid).SubscriptionAmountUSD)
	second, next := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 8)
	lease.Release(s.ctx)
	keys := []string{fmt.Sprintf("s:%d", second.Subscription.ID), fmt.Sprintf("u:%d", s.uid)}
	held, err := s.store.HeldAmounts(s.ctx, keys)
	require.NoError(t, err)
	require.Equal(t, []float64{2, 6}, held)
	next.Release(s.ctx)
	task, err := s.reserve(8)
	require.NoError(t, err)
	require.NoError(t, s.f.Release(s.ctx, task))
}

func TestExchangeLostReplyAndReplay(t *testing.T) {
	s := newReservationFixture(t, 10, 10, 1)
	store := &interruptedTransfer{CostHoldStore: s.store}
	s.m = billing.NewCostHoldManager(store, s.elig, 0, nil)
	s.funds = billing.NewCoordinatedFunds(newSettlementFixture(integrationDB), s.m, s.svc)
	s.f = creative.Funding{Store: s.funds}
	first, lease := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 8)
	second, _ := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 8)
	cmd := s.payment(second, s.kid)
	result, err := s.funds.Apply(s.ctx, cmd)
	require.NoError(t, err)
	require.Equal(t, 8., result.SubscriptionAmountUSD)
	require.Equal(t, 1, store.calls)
	replay, err := s.funds.Apply(s.ctx, cmd)
	require.NoError(t, err)
	require.False(t, replay.Applied)
	require.Equal(t, 1, store.calls)
	_, err = s.reserve(5)
	require.ErrorIs(t, err, billing.ErrConcurrentCostLimitExceeded)
	require.Equal(t, 2, store.calls)
	require.Equal(t, 6., s.settle(first, s.kid).BalanceAmountUSD)
	lease.Release(s.ctx)
	s.checkWallet(4, 0)
}

func TestConcurrentReservedPayments(t *testing.T) {
	const count = 12
	s := newReservationFixture(t, 0, count, 1)
	commands := make([]*billing.UsageBillingCommand, count)
	for i := range commands {
		r, _ := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 1)
		commands[i] = s.payment(r, s.kid)
	}
	type payment struct {
		result *billing.UsageBillingApplyResult
		err    error
	}
	done := make(chan payment, count)
	for _, c := range commands {
		go func() { v, err := s.funds.Apply(s.ctx, c); done <- payment{v, err} }()
	}
	for range count {
		p := <-done
		require.NoError(t, p.err)
		require.Equal(t, 1., p.result.SubscriptionAmountUSD)
		require.Zero(t, p.result.BalanceAmountUSD)
	}
	s.checkWallet(0, 0)
}

// TestReservedPaymentRechecksLockedGrant changes the stored quota after
// admission. The restricted attempt must roll back its claim before full
// settlement, leaving just one debit even after a replay.
func TestReservedPaymentRechecksLockedGrant(t *testing.T) {
	s := newReservationFixture(t, 10, 10, 1)
	r, _ := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 8)
	_, err := integrationDB.ExecContext(s.ctx, "UPDATE user_subscriptions SET daily_limit_usd=4 WHERE id=$1", r.Subscription.ID)
	require.NoError(t, err)
	cmd := s.payment(r, s.kid)
	result, err := s.funds.Apply(s.ctx, cmd)
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.Equal(t, 4., result.SubscriptionAmountUSD)
	require.Equal(t, 4., result.BalanceAmountUSD)
	repeat, err := s.funds.Apply(s.ctx, cmd)
	require.NoError(t, err)
	require.False(t, repeat.Applied)
	s.checkWallet(6, 0)
}

// TestAutomaticSubscriptionFallback covers both the preflight split and
// the actual charge when an earlier discount becomes available again.
func TestAutomaticSubscriptionFallback(t *testing.T) {
	s := newReservationFixture(t, 0, 5, .5)
	client := committedEntitlementClient(t)
	q := 10.
	plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{s.gid}, DailyLimitUSD: &q})
	later := mustCreateSubscription(t, client, &billing.UserSubscription{UserID: s.uid, PlanID: plan.ID, DailyLimitUSD: &q, ExpiresAt: time.Now().Add(144 * time.Hour)})
	blocker, lease := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 10)
	req := blocker
	req.RequestID = uuid.NewString()
	req.EstimatedCost = 8
	req.MaxRequestCost = 5
	_, err := s.m.Acquire(s.ctx, req)
	require.ErrorIs(t, err, billing.ErrRequestCostLimitExceeded)
	refusal, ok := errors.AsType[*billing.CostHoldRejection](err)
	require.True(t, ok)
	require.Equal(t, 8., refusal.Estimated)
	keys := []string{fmt.Sprintf("s:%d", req.Subscription.ID), fmt.Sprintf("s:%d", later.ID)}
	held, err := s.store.HeldAmounts(s.ctx, keys)
	require.NoError(t, err)
	require.Equal(t, []float64{5, 0}, held)
	req.MaxRequestCost = 8
	current, err := s.m.Acquire(s.ctx, req)
	require.NoError(t, err)
	defer current.Release(s.ctx)
	held, err = s.store.HeldAmounts(s.ctx, keys)
	require.NoError(t, err)
	require.Equal(t, []float64{5, 8}, held)
	lease.Release(s.ctx)
	result := s.settle(req, s.kid)
	require.Equal(t, 4., result.SubscriptionAmountUSD)
	require.Zero(t, result.BalanceAmountUSD)
	require.Len(t, result.BillingAllocations, 1)
	require.Equal(t, req.Subscription.ID, *result.BillingAllocations[0].SubscriptionID)
	s.checkWallet(0, 0)
}

// A durable hold may have hidden the cheaper grant entirely from the
// gateway's initial lookup. SQL must still notice it after the task refunds.
func TestTaskRefundRestoresEarlierDiscount(t *testing.T) {
	s := newReservationFixture(t, 0, 5, .5)
	client := committedEntitlementClient(t)
	q := 10.
	plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{s.gid}, DailyLimitUSD: &q})
	later := mustCreateSubscription(t, client, &billing.UserSubscription{UserID: s.uid, PlanID: plan.ID, DailyLimitUSD: &q, ExpiresAt: time.Now().Add(144 * time.Hour)})
	task, err := s.reserve(10)
	require.NoError(t, err)
	req, _ := s.acquire(s.gid, billing.APIKeyBillingModeAuto, 8)
	require.Equal(t, later.ID, req.Subscription.ID)
	require.NoError(t, s.f.Release(s.ctx, task))
	result := s.settle(req, s.kid)
	require.Equal(t, 4., result.SubscriptionAmountUSD)
	require.Zero(t, result.BalanceAmountUSD)
	require.Len(t, result.BillingAllocations, 1)
	require.NotEqual(t, later.ID, *result.BillingAllocations[0].SubscriptionID)
}

// TestWalletFillCannotUndoSettlement captures the exact deferred publisher
// before a debit. Its later execution must not restore the pre-debit amount.
func TestWalletFillCannotUndoSettlement(t *testing.T) {
	s := newReservationFixture(t, 10, 0, 1)
	client := rediscontainer.New(t)
	cache := billingredis.NewBillingCache(client)
	s.elig = billing.NewEligibility(cache, fundingBalanceReader{}, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil)
	s.m = billing.NewCostHoldManager(billingredis.NewCostHoldStore(client), s.elig, 0, nil)
	s.funds = billing.NewCoordinatedFunds(newSettlementFixture(integrationDB), s.m, s.svc)
	require.NoError(t, cache.SetUserBalance(s.ctx, s.uid, 10))
	req := billing.CostHoldRequest{RequestID: uuid.NewString(), PayerID: s.uid, GroupID: s.gid, BillingMode: billing.APIKeyBillingModeBalance, EstimatedCost: 8}
	lease, err := s.m.Acquire(s.ctx, req)
	require.NoError(t, err)
	defer lease.Release(s.ctx)
	require.NoError(t, cache.InvalidateUserBalance(s.ctx, s.uid))
	fill, err := cache.BeginBalanceFill(s.ctx, s.uid)
	require.NoError(t, err)
	require.Equal(t, 8., s.settle(req, s.kid).BalanceAmountUSD)
	require.NoError(t, fill(s.ctx, 10))
	balance, err := s.elig.GetUserBalance(s.ctx, s.uid)
	require.NoError(t, err)
	require.Equal(t, 2., balance)
	req.RequestID = uuid.NewString()
	_, err = s.m.Acquire(s.ctx, req)
	require.ErrorIs(t, err, billing.ErrInsufficientBalance)
	s.checkWallet(2, 0)
}
