package billing

import "time"

// allocation.go defines funding-source allocations and the plan terms captured
// at checkout.
// An allocation records the funding source and the USD amount charged or
// reserved against it. Checkout snapshots separately retain purchased plan
// terms so fulfillment can grant the recorded duration and quotas after
// the current plan configuration has changed.

// Funding-source labels distinguish subscription quota from wallet balance
// when settlement persists allocations or task capture reads recorded holds.
const (
	BillingAllocationTypeSubscription BillingAllocationType = "subscription" // subscription quota funding
	BillingAllocationTypeBalance      BillingAllocationType = "balance"      // user wallet funding
)

// SubscriptionPlanSnapshot retains checkout plan display, price, duration, and quota terms.
type SubscriptionPlanSnapshot struct {
	Locale       string  `json:"locale,omitempty"`       // checkout display language
	ProductName  string  `json:"product_name,omitempty"` // checkout product display name
	Name         string  `json:"name"`                   // checkout plan display name
	Price        float64 `json:"price"`                  // checkout plan base price
	Currency     string  `json:"currency,omitempty"`     // checkout plan price currency
	ValidityDays int     `json:"validity_days"`          // issued validity in days
	// DailyLimitUSD, WeeklyLimitUSD, and MonthlyLimitUSD retain the quota
	// ceilings used when subscription fulfillment issues an entitlement.
	// Consumers treat absent or nonpositive ceilings as unlimited for the
	// corresponding window.
	DailyLimitUSD   *float64 `json:"daily_limit_usd,omitempty"`   // USD daily quota
	WeeklyLimitUSD  *float64 `json:"weekly_limit_usd,omitempty"`  // USD weekly quota
	MonthlyLimitUSD *float64 `json:"monthly_limit_usd,omitempty"` // USD monthly quota
}

// BillingAllocationType names the source consumed by one recorded funding allocation.
type BillingAllocationType string

// BillingAllocation retains a source charge or hold and its optional subscription identity.
type BillingAllocation struct {
	Windows   *ReservationWindows   `json:"windows,omitempty"` // only recorded on task holds
	Type      BillingAllocationType `json:"type"`              // recorded funding source
	AmountUSD float64               `json:"amount_usd"`        // USD source charge
	// BaseAmountUSD and RateMultiplier retain source-specific pricing
	// details for task snapshots. AmountUSD is the reserved or charged value.
	BaseAmountUSD  float64 `json:"base_amount_usd,omitempty"` // USD source pricing base
	RateMultiplier float64 `json:"rate_multiplier,omitempty"` // source pricing multiplier
	// SubscriptionID and PlanID identify the entitlement behind subscription
	// funding when the producing flow has those identities. Wallet allocations
	// written by settlement omit both identifiers and retain their balance
	// source and amount.
	SubscriptionID *int64 `json:"subscription_id,omitempty"` // funded user subscription
	PlanID         *int64 `json:"plan_id,omitempty"`         // funded subscription plan
}

// TaskFundingReceipt is the durable result of a terminal funding action.
// Never store wallet snapshots or request data in a receipt.
type TaskFundingReceipt struct {
	UsageCosts             *TaskUsageCosts     `json:"usage_costs,omitempty"`
	ReservationFingerprint string              `json:"reservation_fingerprint"`
	RequestID              string              `json:"request_id"`
	Fingerprint            string              `json:"fingerprint"`
	BaseAmountUSD          float64             `json:"base_amount_usd"`
	ActualAmountUSD        float64             `json:"actual_amount_usd"`
	SubscriptionAmountUSD  float64             `json:"subscription_amount_usd"`
	BalanceAmountUSD       float64             `json:"balance_amount_usd"`
	Allocations            []BillingAllocation `json:"allocations"`
}

// TaskUsageCosts keeps the price components used for provider limits and
// usage reporting together so a later price change cannot alter a retry.
type TaskUsageCosts struct {
	ProviderType              string   `json:"provider_type"`
	ProviderQuotaCost         float64  `json:"provider_quota_cost"`
	ProviderRateMultiplier    *float64 `json:"provider_rate_multiplier,omitempty"`
	ProviderStatsCost         *float64 `json:"provider_stats_cost,omitempty"`
	InputCost                 float64  `json:"input_cost"`
	ImageInputCost            float64  `json:"image_input_cost"`
	OutputCost                float64  `json:"output_cost"`
	ImageOutputCost           float64  `json:"image_output_cost"`
	CacheCreationCost         float64  `json:"cache_creation_cost"`
	CacheReadCost             float64  `json:"cache_read_cost"`
	LongContextBillingApplied bool     `json:"long_context_billing_applied"`
}

// ReservationWindows binds a refund to the actual counters incremented at
// reservation. Creation time alone may precede an intervening window reset.
type ReservationWindows struct {
	Daily   *time.Time `json:"daily,omitempty"`
	Weekly  *time.Time `json:"weekly,omitempty"`
	Monthly *time.Time `json:"monthly,omitempty"`
}
