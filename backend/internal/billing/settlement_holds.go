package billing

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

// settlement_holds.go protects accepted work while allocating one payment.
// The planner consumes only locked SQL capacities and an immutable snapshot
// of live claims. No Redis changes are possible until the transaction commits.

// A changed grant must be repriced under exclusive coordination. Only this
// pre-write refusal allows another attempt at the same financial operation.
var errCoverageChanged = errors.New("reserved subscription coverage changed")

// HoldExchange transfers one other request's reserved quota to the payer's
// current charge and compensates that request from the released wallet hold.
// It has no financial identity of its own and must never be persisted.
type HoldExchange struct {
	request       string
	grant         int64
	quota, wallet float64
}

type quotaOffer struct {
	request                string
	amount, walletPerQuota float64
}

type grantShare struct {
	row              SettlementSubscription
	rate, free, held float64
	amount, base     float64
}

// take returns the newly allocated quota. A free grant needs no quota record.
func (g *grantShare) take(left *float64, limit float64) float64 {
	if g.rate <= 0 {
		*left = 0
		return 0
	}
	amount, covered := AllocateShare(*left, g.rate, limit)
	g.amount += amount
	g.base += covered
	*left = max(0, *left-covered)
	return amount
}

// fundShares preserves the caller's own coverage before using newly free
// grants. An exchange is optional. Every other request retains either its
// original quota or enough wallet to cover exactly the same base amount.
func fundShares(cmd *UsageBillingCommand, grants []grantShare, left float64) (float64, []HoldExchange) {
	holds := cmd.SoftHolds
	if len(holds.owned) > 0 {
		for i := range grants {
			g := &grants[i]
			if own := holds.owned[g.row.ID]; own > 0 {
				g.free -= g.take(&left, min(g.free, own))
			}
		}
	}
	if !holds.restricted {
		for i := range grants {
			if left <= 0 {
				break
			}
			g := &grants[i]
			g.free -= g.take(&left, g.free)
		}
	}
	if left <= 0 && len(holds.owned) > 0 && cmd.APIKeyBillingMode == APIKeyBillingModeAuto {
		preferEarlierSavings(grants)
	}
	if holds.restricted || left <= 0 || len(holds.offers) == 0 || holds.budget <= 0 || !UsesBaseAmount(cmd) || cmd.APIKeyBillingMode != APIKeyBillingModeAuto {
		return left, nil
	}
	// An overrun gets any unclaimed quota but cannot displace another lease.
	if WalletCharge(cmd, left) > holds.budget {
		return left, nil
	}
	var swaps []HoldExchange
	budget := holds.budget
	for i := range grants {
		g := &grants[i]
		if g.held <= 0 || left <= 0 || g.rate <= 0 {
			continue
		}
		offers := holds.offers[g.row.ID]
		if len(offers) > 1 {
			// Choose the least expensive replacement first. A stable tie break
			// keeps transaction retries independent of map iteration order.
			offers = slices.SortedFunc(slices.Values(offers), func(a, b quotaOffer) int {
				return cmp.Or(cmp.Compare(a.walletPerQuota, b.walletPerQuota), cmp.Compare(a.request, b.request))
			})
		}
		for _, o := range offers {
			if left <= 0 || g.held <= 0 {
				break
			}
			// The released wallet must buy at least as much coverage for the
			// displaced request as the charge saves by using this grant.
			if o.walletPerQuota > cmd.BalanceRateMultiplier/g.rate {
				continue
			}
			quota, covered := AllocateShare(left, g.rate, min(g.held, o.amount))
			wallet := QuantizeUsageBillingAmount(quota * o.walletPerQuota)
			if quota <= 0 || wallet <= 0 || WalletCharge(cmd, max(0, left-covered))+wallet > budget+costHoldEpsilon || math.IsNaN(wallet) {
				continue
			}
			g.take(&left, quota)
			g.held -= quota
			budget -= wallet
			swaps = append(swaps, HoldExchange{request: o.request, grant: g.row.ID, quota: quota, wallet: wallet})
		}
	}
	return left, swaps
}

// preferEarlierSavings is run only after the request is fully funded. A
// newly available earlier grant can substitute its free portion for a
// later, more costly one. No protected quota or wallet funds are touched.
// The base covered across both grants stays constant at each substitution.
func preferEarlierSavings(grants []grantShare) {
	// Ignore the unused tail. In the common case only the first grant
	// was charged and there is no earlier alternative to inspect.
	for len(grants) > 0 && grants[len(grants)-1].base <= 0 {
		grants = grants[:len(grants)-1]
	}
	for i := range grants {
		earlier := &grants[i]
		if earlier.free <= 0 || earlier.rate <= 0 {
			continue
		}
		for j := len(grants) - 1; j > i && earlier.free > 0; j-- {
			later := &grants[j]
			if later.base <= 0 || later.rate <= earlier.rate {
				continue
			}
			before := later.amount
			earlier.free -= earlier.take(&later.base, earlier.free)
			later.amount = later.base * later.rate
			later.free += max(0, before-later.amount)
		}
	}
}
