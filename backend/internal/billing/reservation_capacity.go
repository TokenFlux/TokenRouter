package billing

import (
	"context"
	"math"
	"time"
)

// reservation_capacity.go classifies a denial without making any refundable
// amount available for spending. Read durable task shares only on rejection.
// Stored windows, plan coverage and current rates all matter: the original
// price of a task is not necessarily today's available base amount.

// SubscriptionHoldReader supplies outstanding subscription reservations for
// one payer, including tasks admitted before this process started.
type SubscriptionHoldReader interface {
	ReservedSubscriptionHolds(context.Context, int64) ([]BillingAllocation, error)
}

// HasReservedSubscriptionCapacity distinguishes temporary pressure at the
// authorization stage, before a request has a price. Actual admission always
// checks the full estimated amount.
func (s *SubscriptionService) HasReservedSubscriptionCapacity(ctx context.Context, payer, group int64) (bool, error) {
	amount, err := s.reservedBase(ctx, CostHoldRequest{PayerID: payer, GroupID: group, BillingMode: APIKeyBillingModeAuto})
	return amount > 0, err
}

// reservedBase sums only the additional base coverage that releasing the
// payer's open reservations would restore in the selected group.
func (s *SubscriptionService) reservedBase(ctx context.Context, req CostHoldRequest) (float64, error) {
	if s == nil || req.BillingMode == APIKeyBillingModeBalance || req.GroupID <= 0 {
		return 0, nil
	}
	reader, ok := s.userSubRepo.(SubscriptionHoldReader)
	if !ok {
		return 0, nil
	}
	held, err := reader.ReservedSubscriptionHolds(ctx, req.PayerID)
	if err != nil || len(held) == 0 {
		return 0, err
	}
	grants, err := s.userSubRepo.ListActiveByUserID(ctx, req.PayerID)
	if err != nil {
		return 0, err
	}
	grants, err = s.filterSubscriptionsByGroup(ctx, grants, req.GroupID)
	if err != nil {
		return 0, err
	}
	byID := make(map[int64][]BillingAllocation)
	for _, a := range held {
		if a.Type == BillingAllocationTypeSubscription && a.SubscriptionID != nil && a.Windows != nil && a.AmountUSD > 0 {
			byID[*a.SubscriptionID] = append(byID[*a.SubscriptionID], a)
		}
	}
	var base float64
	for _, g := range grants {
		if req.BillingMode == APIKeyBillingModeSubscription && (req.Subscription == nil || g.ID != req.Subscription.ID) {
			continue
		}
		shares := byID[g.ID]
		if len(shares) == 0 || !g.HasQuotaLimit() {
			continue
		}
		if _, err := s.ValidateAndCheckLimits(&g); err != nil && !IsSubscriptionQuotaExceeded(err) {
			continue
		}
		before := g.AvailableQuotaUSD()
		for _, a := range shares {
			g.DailyUsageUSD = usageWithoutHold(g.DailyUsageUSD, g.DailyWindowStart, a.Windows.Daily, a.AmountUSD)
			g.WeeklyUsageUSD = usageWithoutHold(g.WeeklyUsageUSD, g.WeeklyWindowStart, a.Windows.Weekly, a.AmountUSD)
			g.MonthlyUsageUSD = usageWithoutHold(g.MonthlyUsageUSD, g.MonthlyWindowStart, a.Windows.Monthly, a.AmountUSD)
		}
		if delta := g.AvailableQuotaUSD() - before; delta > 0 {
			rate := req.subscriptionRate(&g)
			if rate == 0 {
				return math.Inf(1), nil
			}
			base += delta / rate
		}
	}
	return base, nil
}

func usageWithoutHold(used float64, current, reserved *time.Time, amount float64) float64 {
	if current == nil || reserved == nil || !current.Equal(*reserved) {
		return used
	}
	return max(0, used-amount)
}
