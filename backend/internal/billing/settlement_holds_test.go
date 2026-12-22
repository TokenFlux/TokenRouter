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
