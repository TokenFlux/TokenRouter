package billing

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// settlement_holds_test.go checks that consuming another request's quota
// never leaves that request without enough funding to finish.

func TestSettlementPreservesCoverage(t *testing.T) {
	now := time.Now()
	// Two requests have already passed admission. Vary both rates, the
	// division of a grant, the committed fraction, and who finishes first.
	rates := []float64{0.25, 0.5, 1, 1.5, 2, 4}
	for _, first := range rates {
		for _, other := range rates {
			for _, own := range []float64{0, 2, 5, 10} {
				for _, fraction := range []float64{0.25, 0.75, 1} {
					for _, pinned := range []bool{false, true} {
						quota := 10 - own
						wallet := 10.
						available := 10.
						row := SettlementSubscription{ID: 1, DailyLimitUSD: &available, ExpiresAt: now.Add(72 * time.Hour)}
						holds := SoftHolds{Subscriptions: map[int64]float64{1: quota}, owned: map[int64]float64{1: own}, budget: wallet}
						if !pinned && quota > 0 {
							holds.offers = map[int64][]quotaOffer{1: {{request: "other", amount: quota, walletPerQuota: 1 / other}}}
						}
						cmd := UsageBillingCommand{APIKeyBillingMode: APIKeyBillingModeAuto, BaseAmountUSD: (own/first + wallet) * fraction, SubscriptionRateMultiplier: first, BalanceRateMultiplier: 1, SoftHolds: holds}
						plan, err := AllocateSubscriptions(&cmd, []SettlementSubscription{row}, now)
						require.NoError(t, err)
						var moved, cost float64
						for _, swap := range plan.Exchanges {
							moved += swap.quota
							cost += swap.wallet
						}
						require.LessOrEqual(t, plan.SubscriptionAmount, own+moved+1e-9)
						require.LessOrEqual(t, moved, quota+1e-9)
						require.GreaterOrEqual(t, cost, QuantizeUsageBillingAmount(moved/other))
						require.LessOrEqual(t, WalletCharge(&cmd, plan.Remaining)+cost, wallet+1e-8)
						require.InDelta(t, cmd.BaseAmountUSD, plan.SubscriptionAmount/first+plan.Remaining, 1e-9)
						if pinned {
							require.Zero(t, moved)
						}
						if !pinned && first == other && fraction == 1 {
							require.InDelta(t, min(10., cmd.BaseAmountUSD*first), plan.SubscriptionAmount, 1e-8)
						}
					}
				}
			}
		}
	}
}

// TestEarlierSavingsUsesOnlySpareQuota preserves another request's shares
// and never trades into a more expensive or later grant.
func TestEarlierSavingsUsesOnlySpareQuota(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		earlierRate, held, expectEarly, expectLate float64
	}{
		{"partial", .5, 4, 1, 6},
		{"fully occupied", .5, 5, 0, 8},
		{"more expensive", 2, 0, 0, 8},
		{"same price", 1, 0, 0, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			grants := []SettlementSubscription{
				{ID: 1, PlanID: 1, DailyLimitUSD: new(5.), ExpiresAt: now.Add(72 * time.Hour), PlanGroupRateMultipliers: map[int64]float64{7: tc.earlierRate}},
				{ID: 2, PlanID: 2, DailyLimitUSD: new(10.), ExpiresAt: now.Add(144 * time.Hour)},
			}
			cmd := UsageBillingCommand{BaseAmountUSD: 8, GroupID: new(int64(7)), APIKeyBillingMode: APIKeyBillingModeAuto, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, IncludeAllocationPricing: true, SoftHolds: SoftHolds{owned: map[int64]float64{2: 8}, Subscriptions: map[int64]float64{1: tc.held}}}
			result, err := AllocateSubscriptions(&cmd, grants, now)
			require.NoError(t, err)
			require.Empty(t, result.Exchanges)
			require.Zero(t, result.Remaining)
			var total float64
			byGrant := map[int64]float64{}
			for _, a := range result.Allocations {
				byGrant[*a.SubscriptionID] = a.AmountUSD
				total += a.BaseAmountUSD
			}
			require.Equal(t, 8., total)
			require.Equal(t, tc.expectEarly, byGrant[1])
			require.Equal(t, tc.expectLate, byGrant[2])
		})
	}
}
