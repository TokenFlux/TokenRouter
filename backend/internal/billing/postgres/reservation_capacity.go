package postgres

import (
	"context"
	"encoding/json"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// ReservedSubscriptionHolds reads only unsettled shares through the funding
// projection. Its payer index avoids scanning completed task history.
func (r *SubscriptionStore) ReservedSubscriptionHolds(ctx context.Context, payer int64) ([]billing.BillingAllocation, error) {
	rows, err := clientFromContext(ctx, r.client).QueryContext(ctx, "SELECT allocations FROM billing_reserved_subscription_holds WHERE user_id = $1", payer)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var holds []billing.BillingAllocation
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var shares []billing.BillingAllocation
		if err := json.Unmarshal(raw, &shares); err != nil {
			return nil, err
		}
		holds = append(holds, shares...)
	}
	return holds, rows.Err()
}
