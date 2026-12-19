package pricing

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// catalog_service_tier_test.go verifies display service-tier quote calculation
// ordering against token settlement arithmetic using self-contained catalog
// pricing fixtures.

// TestDisplayServiceTierQuote_UltrafastMultiplierAppliesAfterFixedCalendarAmount
// pairs a fixed-amount calendar rule with an explicit UltrafastMultiplier.
// Display quotes must apply the calendar amount first and then scale by
// UltrafastMultiplier so displayed rates match ComputeTokenBreakdownAtWithFamily.
func TestDisplayServiceTierQuote_UltrafastMultiplierAppliesAfterFixedCalendarAmount(t *testing.T) {
	ultrafastMult := 4.0
	modelPrice := &ModelPricing{
		InputPricePerToken:  2e-6,
		OutputPricePerToken: 10e-6,
		UltrafastMultiplier: &ultrafastMult,
		ServiceTierPrices: []CatalogServicePrice{
			{
				After:   "2026-01-01",
				Zone:    "UTC",
				Amounts: map[string]float64{"input": 3e-6, "output": 15e-6},
			},
		},
	}

	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	quote := displayServiceTierQuote(modelPrice, "ultrafast", 1, at)
	require.NotNil(t, quote)
	require.InDelta(t, 12e-6, quote.Input, 1e-12)
	require.InDelta(t, 60e-6, quote.Output, 1e-12)

	breakdown := ComputeTokenBreakdownAtWithFamily(
		modelPrice,
		UsageTokens{
			InputTokens:  1_000_000,
			OutputTokens: 1_000_000,
		},
		1,
		"ultrafast",
		false,
		at,
		CacheWriteFamilyClaude,
	)
	require.InDelta(t, quote.Input*1_000_000, breakdown.InputCost, 1e-9)
	require.InDelta(t, quote.Output*1_000_000, breakdown.OutputCost, 1e-9)
}

// TestBuildTokenDisplayPricingAt_FastMultiplierAppliesAfterFixedCalendarAmount
// pairs a fixed-amount calendar rule with FastMultiplier and legacy priority
// rates. Displayed Fast rates must match ComputeTokenBreakdownAtWithFamily.
func TestBuildTokenDisplayPricingAt_FastMultiplierAppliesAfterFixedCalendarAmount(t *testing.T) {
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	t.Run("fast multiplier scales calendar-adjusted amounts", func(t *testing.T) {
		fastMult := 2.0
		modelPrice := &ModelPricing{
			InputPricePerToken:  2e-6,
			OutputPricePerToken: 10e-6,
			FastMultiplier:      &fastMult,
			ServiceTierPrices: []CatalogServicePrice{
				{
					After:   "2026-01-01",
					Zone:    "UTC",
					Amounts: map[string]float64{"input": 3e-6, "output": 15e-6},
				},
			},
		}

		display := BuildTokenDisplayPricingAt(modelPrice, 1, at)
		require.InDelta(t, 6e-6, display.FastInputPricePerToken, 1e-12)
		require.InDelta(t, 30e-6, display.FastOutputPricePerToken, 1e-12)

		breakdown := ComputeTokenBreakdownAtWithFamily(
			modelPrice,
			UsageTokens{InputTokens: 1_000_000, OutputTokens: 1_000_000},
			1,
			"priority",
			false,
			at,
			CacheWriteFamilyClaude,
		)
		require.InDelta(t, display.FastInputPricePerToken*1_000_000, breakdown.InputCost, 1e-9)
		require.InDelta(t, display.FastOutputPricePerToken*1_000_000, breakdown.OutputCost, 1e-9)
	})

	t.Run("legacy priority amounts override calendar-adjusted base", func(t *testing.T) {
		modelPrice := &ModelPricing{
			InputPricePerToken:          2e-6,
			OutputPricePerToken:         10e-6,
			InputPricePerTokenPriority:  5e-6,
			OutputPricePerTokenPriority: 25e-6,
			ServiceTierPrices: []CatalogServicePrice{
				{
					After:   "2026-01-01",
					Zone:    "UTC",
					Amounts: map[string]float64{"input": 3e-6, "output": 15e-6},
				},
			},
		}

		display := BuildTokenDisplayPricingAt(modelPrice, 1, at)
		require.InDelta(t, 5e-6, display.FastInputPricePerToken, 1e-12)
		require.InDelta(t, 25e-6, display.FastOutputPricePerToken, 1e-12)

		breakdown := ComputeTokenBreakdownAtWithFamily(
			modelPrice,
			UsageTokens{InputTokens: 1_000_000, OutputTokens: 1_000_000},
			1,
			"priority",
			false,
			at,
			CacheWriteFamilyClaude,
		)
		require.InDelta(t, display.FastInputPricePerToken*1_000_000, breakdown.InputCost, 1e-9)
		require.InDelta(t, display.FastOutputPricePerToken*1_000_000, breakdown.OutputCost, 1e-9)
	})
}

// TestRetainFixedCalendarRates_DropsConfiguredAmountsWithoutMutatingSource
// verifies that configured token buckets are removed from cloned Amounts maps
// so they do not override the card's explicit rates or mutate the catalog slice.
func TestRetainFixedCalendarRates_DropsConfiguredAmountsWithoutMutatingSource(t *testing.T) {
	sourceAmounts := map[string]float64{"input": 3e-6, "output": 15e-6}
	pricing := &ModelPricing{
		ServiceTierPrices: []CatalogServicePrice{{
			After:   "2026-01-01",
			Zone:    "UTC",
			Amounts: sourceAmounts,
		}},
	}
	customInput := 1e-6
	retainFixedCalendarRates(pricing, &ModelPricingEntry{InputPrice: &customInput})
	require.Len(t, pricing.ServiceTierPrices, 1)
	require.NotContains(t, pricing.ServiceTierPrices[0].Amounts, "input")
	require.InDelta(t, 15e-6, pricing.ServiceTierPrices[0].Amounts["output"], 1e-12)
	require.Contains(t, sourceAmounts, "input", "source catalog Amounts must remain intact")
}
