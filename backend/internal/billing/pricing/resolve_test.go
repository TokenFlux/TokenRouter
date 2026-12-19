package pricing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRequestPriceSeparatesLabelsAndContext combines a free size label with
// paid context tiers. Known context selects its tier, the free label wins
// independently, and an unknown unmatched label remains unavailable.
func TestRequestPriceSeparatesLabelsAndContext(t *testing.T) {
	zero, low, high := 0.0, 0.03, 0.1
	maxTokens := 128000
	resolved := &ResolvedPricing{Mode: BillingModePerRequest, RequestTiers: []PricingInterval{
		{TierLabel: "1K", PerRequestPrice: &zero},
		{MinTokens: 0, MaxTokens: &maxTokens, PerRequestPrice: &low},
		{MinTokens: maxTokens, PerRequestPrice: &high},
	}}
	_, ok := GetRequestTierPriceValue(resolved, "")
	require.False(t, ok)
	count := 200000
	value, ok := ResolveRequestUnitPrice(resolved, "2K", &count)
	require.True(t, ok)
	require.Equal(t, high, value)
	value, ok = ResolveRequestUnitPrice(resolved, "1K", nil)
	require.True(t, ok)
	require.Zero(t, value)
	_, ok = ResolveRequestUnitPrice(resolved, "2K", nil)
	require.False(t, ok)
}

// TestRequestMissingDefaultIsNotFree compares an absent default, a present zero
// default, and a zero-scaled paid default. Only the latter two must return a
// present free price.
func TestRequestMissingDefaultIsNotFree(t *testing.T) {
	count := 0
	_, ok := ResolveRequestUnitPrice(&ResolvedPricing{Mode: BillingModePerRequest}, "", &count)
	require.False(t, ok)
	price, ok := ResolveRequestUnitPrice(&ResolvedPricing{Mode: BillingModePerRequest, DefaultPerRequestPricePresent: true}, "", &count)
	require.True(t, ok)
	require.Zero(t, price)
	unit, multiplier := 0.2, 0.0
	resolved := ResolvePriceCards(&ModelPricingEntry{BillingMode: BillingModePerRequest, PerRequestPrice: &unit, PriceMultiplier: &multiplier}, nil, PricingSourceUnpriced, true)
	price, ok = ResolveRequestUnitPrice(resolved, "", &count)
	require.True(t, ok)
	require.Zero(t, price)
}

// TestConstantRequestIntervalsKeepExplicitFreeQuote scales different default
// and context amounts by zero. The resulting equal free prices must permit a
// fixed quote when context is unknown.
func TestConstantRequestIntervalsKeepExplicitFreeQuote(t *testing.T) {
	base, tier, multiplier := 0.2, 0.4, 0.0
	resolved := ResolvePriceCards(&ModelPricingEntry{BillingMode: BillingModePerRequest, PerRequestPrice: &base, PriceMultiplier: &multiplier, Intervals: []PricingInterval{{MinTokens: 0, PerRequestPrice: &tier}}}, nil, PricingSourceUnpriced, true)
	price, ok := ResolveRequestUnitPrice(resolved, "2K", nil)
	require.True(t, ok)
	require.Zero(t, price)
}

// TestApplyPricingModifiers_ClearsBaseTimePricing ensures a multiplier-only
// card carrying its own TimePricing does not leave the catalog's TimePricing
// attached to the base copy where it would be applied twice.
func TestApplyPricingModifiers_ClearsBaseTimePricing(t *testing.T) {
	mult := 0.5
	base := &ModelPricing{
		InputPricePerToken: 1.0,
		TimePricing: &TimePricingConfig{
			Timezone: "UTC",
			Periods:  []TimePricingPeriod{{StartTime: "00:00", EndTime: "24:00", Multiplier: 0.5}},
		},
	}
	config := &ModelPricingEntry{
		BillingMode:     BillingModeToken,
		PriceMultiplier: &mult,
		TimePricing: &TimePricingConfig{
			Timezone: "UTC",
			Periods:  []TimePricingPeriod{{StartTime: "00:00", EndTime: "24:00", Multiplier: 0.8}},
		},
	}
	resolved := &ResolvedPricing{Mode: BillingModeToken, BasePricing: base}
	ApplyPricingModifiers(resolved, config)
	require.NotNil(t, resolved.BasePricing)
	require.Nil(t, resolved.BasePricing.TimePricing)
	require.NotNil(t, resolved.ConfigPricing)
	require.Equal(t, config.TimePricing, resolved.ConfigPricing.TimePricing)
	require.NotNil(t, base.TimePricing, "original catalog pricing must not be mutated")
}

// TestMultiplyModelPricing_ScalesServiceTierAmounts checks that scaling a model
// pricing entry clones ServiceTierPrices and multiplies their fixed Amounts
// without mutating the source map.
func TestMultiplyModelPricing_ScalesServiceTierAmounts(t *testing.T) {
	orig := &ModelPricing{
		InputPricePerToken: 2e-6,
		ServiceTierPrices: []CatalogServicePrice{{
			After:   "2026-01-01",
			Zone:    "UTC",
			Amounts: map[string]float64{"input": 3e-6, "output": 9e-6},
		}},
	}
	scaled := MultiplyModelPricing(orig, 2.0)
	require.InDelta(t, 6e-6, scaled.ServiceTierPrices[0].Amounts["input"], 1e-12)
	require.InDelta(t, 18e-6, scaled.ServiceTierPrices[0].Amounts["output"], 1e-12)
	require.InDelta(t, 3e-6, orig.ServiceTierPrices[0].Amounts["input"], 1e-12)
}
