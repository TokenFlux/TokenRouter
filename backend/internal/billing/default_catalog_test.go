package billing

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// TestDefaultPriceUsesCatalogAndPreservesZero supplies free input and priced
// output with Fast, Ultrafast, and long-context rules. It checks displayed
// amounts follow those factors and unknown full model identities remain
// unpriced.
func TestDefaultPriceUsesCatalogAndPreservesZero(t *testing.T) {
	catalog := defaultCatalogStub{entries: map[string]*pricing.CatalogModelPricing{
		"custom": {CatalogRules: pricing.CatalogRules{UltrafastMultiplier: newFloatForCatalogTest(4)}, InputCostPerToken: 0, OutputCostPerToken: 0.000004, SupportsServiceTier: true, InputCostPerTokenPriority: 0, OutputCostPerTokenPriority: 0.000008, LongContextInputTokenThreshold: 100000, LongContextInputCostMultiplier: 2, LongContextOutputCostMultiplier: 1.5},
	}}
	calculator := NewCalculator(catalog, CalculatorOptions{})
	row := calculator.DefaultModelPrice("custom", "openai", "token")
	require.Equal(t, "priced", row.PriceStatus)
	require.Equal(t, 100000, row.LongContextThreshold)
	values := make(map[string]float64)
	for _, price := range row.Prices {
		if price.Value != nil {
			values[price.Key] = *price.Value
		}
	}
	require.Contains(t, values, "input")
	require.Zero(t, values["input"])
	require.Equal(t, 4.0, values["output"])
	require.Equal(t, 8.0, values["fast_output"])
	require.Equal(t, 16.0, values["ultrafast_output"])
	// Long-context rates apply the multiplier: output 4x1.5, fast 8x1.5, ultrafast 16x1.5.
	require.Zero(t, values["long_input"])
	require.Equal(t, 6.0, values["long_output"])
	require.Equal(t, 12.0, values["long_fast_output"])
	require.Equal(t, 24.0, values["long_ultrafast_output"])
	require.NotContains(t, values, "long_context_input")
	require.NotContains(t, values, "long_context_output")
	require.Equal(t, "unpriced", calculator.DefaultModelPrice("unknown-model", "openai", "token").PriceStatus)
	require.Equal(t, "unpriced", calculator.DefaultModelPrice("claude-sonnet-4", "anthropic", "token").PriceStatus)
}

// TestDefaultPriceContextIntervalsUseInclusiveBoundary supplies an xAI
// absolute context tier. It checks shifted display endpoints, unchanged raw
// threshold data and identical repeated queries for that catalog fixture.
func TestDefaultPriceContextIntervalsUseInclusiveBoundary(t *testing.T) {
	catalog := defaultCatalogStub{entries: map[string]*pricing.CatalogModelPricing{
		"grok-test": {
			Source:             "models.dev",
			Provider:           "xai",
			InputCostPerToken:  2e-6,
			OutputCostPerToken: 6e-6,
			ContextPrices: []pricing.CatalogContextPrice{
				{Threshold: 200000, Pricing: &pricing.CatalogModelPricing{InputCostPerToken: 4e-6, OutputCostPerToken: 12e-6}},
			},
		},
	}}
	calculator := NewCalculator(catalog, CalculatorOptions{})
	row := calculator.DefaultModelPrice("grok-test", "xai", "token")
	require.Len(t, row.ContextIntervals, 2)
	require.Equal(t, 199999, *row.ContextIntervals[0].MaxTokens)
	require.Equal(t, 199999, row.ContextIntervals[1].MinTokens)
	// The catalog threshold remains 200000; repeated queries return the same intervals.
	require.Equal(t, 200000, catalog.entries["grok-test"].ContextPrices[0].Threshold)
	require.Equal(t, row, calculator.DefaultModelPrice("grok-test", "xai", "token"))
}

// TestDefaultMediaPriceRequiresKnownUnits supplies free and priced image
// entries plus text-priced chat metadata. It checks known media units/source
// labels, unknown-media unpriced results and retained token classification for
// the chat entry.
func TestDefaultMediaPriceRequiresKnownUnits(t *testing.T) {
	entries, _, err := pricing.ParsePricingEntries(map[string]json.RawMessage{
		"free-image":   json.RawMessage(`{"source":"local_override","mode":"image_generation","output_cost_per_image":0}`),
		"custom-image": json.RawMessage(`{"source":"models.dev","mode":"chat","output_cost_per_image":0.1,"price_sources":{"image":"local_override"}}`),
		"vision-chat":  json.RawMessage(`{"source":"models.dev","mode":"chat","input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"output_cost_per_image":0.1}`),
	})
	require.NoError(t, err)
	calculator := NewCalculator(defaultCatalogStub{entries: entries}, CalculatorOptions{})
	for _, model := range []string{"free-image", "custom-image"} {
		row := calculator.DefaultModelPrice(model, "other", entries[model].Mode)
		require.Equal(t, "image", row.BillingMode)
		require.Equal(t, "priced", row.PriceStatus)
		require.Len(t, row.Prices, 3)
		for _, price := range row.Prices {
			require.NotNil(t, price.Value)
			require.Equal(t, "USD/image", price.Unit)
			require.Equal(t, "local_override", row.PriceSources[price.Key])
			unit, err := calculator.DefaultImagePrice(model, price.Key)
			require.NoError(t, err)
			require.Equal(t, unit, *price.Value)
			if model == "free-image" {
				require.Zero(t, *price.Value)
			}
		}
	}
	for _, mode := range []string{"video", "image"} {
		row := calculator.DefaultModelPrice("unknown-media", "other", mode)
		require.Equal(t, mode, row.BillingMode)
		require.Equal(t, "unpriced", row.PriceStatus)
		require.Empty(t, row.Prices)
	}
	row := calculator.DefaultModelPrice("vision-chat", "other", "chat")
	require.Equal(t, "token", row.BillingMode)
	for _, price := range row.Prices {
		require.NotEqual(t, "USD/image", price.Unit)
	}
}

// TestDefaultPriceContextIntervalsInheritRootModifiers combines
// different root and interval service-tier rules. It checks inherited quote
// values, then mutates one interval to verify root, other intervals and later
// results retain their amounts.
func TestDefaultPriceContextIntervalsInheritRootModifiers(t *testing.T) {
	for _, rootSupportsTier := range []bool{false, true} {
		name := "root_ultrafast_multiplier"
		var rootUltrafast *float64
		if rootSupportsTier {
			name = "root_service_tier_without_ultrafast_multiplier"
		} else {
			rootUltrafast = newFloatForCatalogTest(4)
		}
		t.Run(name, func(t *testing.T) {
			raw := &pricing.CatalogModelPricing{
				CatalogRules: pricing.CatalogRules{
					FastMultiplier:               newFloatForCatalogTest(2),
					UltrafastMultiplier:          rootUltrafast,
					MaxReasoningEffortMultiplier: newFloatForCatalogTest(1.5),
				},
				InputCostPerToken:     2e-6,
				OutputCostPerToken:    8e-6,
				SupportsServiceTier:   rootSupportsTier,
				CacheReadPricePresent: true,
				SupportsVision:        true,
				ContextPrices: []pricing.CatalogContextPrice{
					{Threshold: 100, Pricing: &pricing.CatalogModelPricing{
						CatalogRules:                pricing.CatalogRules{FastMultiplier: newFloatForCatalogTest(3), UltrafastMultiplier: newFloatForCatalogTest(5)},
						InputCostPerToken:           4e-6,
						OutputCostPerToken:          12e-6,
						CacheCreationInputTokenCost: 5e-6,
						OutputCostPerImageToken:     9e-6,
						SupportsServiceTier:         true,
					}},
					{Threshold: 200, Pricing: &pricing.CatalogModelPricing{
						CatalogRules:            pricing.CatalogRules{FastMultiplier: newFloatForCatalogTest(4)},
						InputCostPerToken:       8e-6,
						OutputCostPerToken:      20e-6,
						CacheReadInputTokenCost: 1e-6,
						SupportsServiceTier:     true,
					}},
				},
			}
			calculator := NewCalculator(defaultCatalogStub{entries: map[string]*pricing.CatalogModelPricing{"custom": raw}}, CalculatorOptions{})
			row := calculator.DefaultModelPrice("custom", "openai", "token")
			rootValues := []*float64{newFloatForCatalogTest(2), newFloatForCatalogTest(8), newFloatForCatalogTest(0), nil, nil, newFloatForCatalogTest(2), nil}
			rootPrices := expectedCatalogTokenQuotes("", 1, rootValues)
			rootPrices = append(rootPrices, expectedCatalogTokenQuotes("fast_", 2, rootValues)...)
			firstIntervalPrices := append([]pricing.DefaultPriceValue(nil), rootPrices...)
			if rootUltrafast != nil {
				ultrafastQuotes := expectedCatalogTokenQuotes("ultrafast_", 4, rootValues)
				rootPrices = append(rootPrices, ultrafastQuotes...)
				firstIntervalPrices = append(firstIntervalPrices, ultrafastQuotes...)
			}
			rootPrices = append(rootPrices, pricing.DefaultPriceValue{Key: "max_reasoning", Value: newFloatForCatalogTest(1.5), Unit: "multiplier"})
			middleValues := []*float64{newFloatForCatalogTest(4), newFloatForCatalogTest(12), newFloatForCatalogTest(0), newFloatForCatalogTest(5), nil, newFloatForCatalogTest(4), newFloatForCatalogTest(9)}
			middlePrices := expectedCatalogTokenQuotes("", 1, middleValues)
			middlePrices = append(middlePrices, expectedCatalogTokenQuotes("fast_", 2, middleValues)...)
			if rootUltrafast != nil {
				middlePrices = append(middlePrices, expectedCatalogTokenQuotes("ultrafast_", *rootUltrafast, middleValues)...)
			}
			lastValues := []*float64{newFloatForCatalogTest(8), newFloatForCatalogTest(20), newFloatForCatalogTest(1), nil, nil, newFloatForCatalogTest(8), nil}
			lastPrices := expectedCatalogTokenQuotes("", 1, lastValues)
			lastPrices = append(lastPrices, expectedCatalogTokenQuotes("fast_", 2, lastValues)...)
			if rootUltrafast != nil {
				lastPrices = append(lastPrices, expectedCatalogTokenQuotes("ultrafast_", *rootUltrafast, lastValues)...)
			}
			assertCatalogTokenQuotes(t, rootPrices, row.Prices)
			require.Len(t, row.ContextIntervals, 3)
			for i, want := range [][]pricing.DefaultPriceValue{firstIntervalPrices, middlePrices, lastPrices} {
				interval := row.ContextIntervals[i]
				require.Equal(t, i*100, interval.MinTokens)
				if i < 2 {
					require.NotNil(t, interval.MaxTokens)
					require.Equal(t, (i+1)*100, *interval.MaxTokens)
				} else {
					require.Nil(t, interval.MaxTokens)
				}
				assertCatalogTokenQuotes(t, want, interval.Prices)
			}
			base, err := pricing.ResolveModelPricing("custom", raw)
			require.NoError(t, err)
			if rootUltrafast != nil {
				// The last band has no local multiplier. Charge an input above its
				// threshold to compare the displayed multiplier with actual settlement.
				const inputTokens = 201
				cost := pricing.ComputeTokenBreakdownAt(base, pricing.UsageTokens{InputTokens: inputTokens}, 1, "ultrafast", true, time.Now())
				for _, price := range row.ContextIntervals[2].Prices {
					if price.Key == "ultrafast_input" {
						require.InDelta(t, cost.InputCost, *price.Value*inputTokens/1e6, 1e-14)
					}
				}
			}
			row.ContextIntervals[0].Prices[0].Key = "changed"
			*row.ContextIntervals[0].Prices[0].Value = -1
			assertCatalogTokenQuotes(t, rootPrices, row.Prices)
			assertCatalogTokenQuotes(t, middlePrices, row.ContextIntervals[1].Prices)
			assertCatalogTokenQuotes(t, lastPrices, row.ContextIntervals[2].Prices)
			assertCatalogTokenQuotes(t, rootPrices, calculator.DefaultModelPrice("custom", "openai", "token").Prices)
		})
	}
}

// TestDefaultPriceLongContextQuotesCrossProviderThreshold exercises exclusive
// OpenAI and inclusive xAI context gates. It checks standard, Fast, and
// Ultrafast display buckets receive the expected input/cache and output
// long-context factors.
func TestDefaultPriceLongContextQuotesCrossProviderThreshold(t *testing.T) {
	for _, provider := range []string{"openai", "xai"} {
		t.Run(provider, func(t *testing.T) {
			raw := &pricing.CatalogModelPricing{
				CatalogRules:                        pricing.CatalogRules{FastMultiplier: newFloatForCatalogTest(2), UltrafastMultiplier: newFloatForCatalogTest(4)},
				Provider:                            provider,
				InputCostPerToken:                   2e-6,
				OutputCostPerToken:                  8e-6,
				CacheReadInputTokenCost:             0.5e-6,
				CacheCreationInputTokenCost:         1e-6,
				CacheCreationInputTokenCostAbove1hr: 2e-6,
				SupportsVision:                      true,
				LongContextInputTokenThreshold:      100,
				LongContextInputCostMultiplier:      2,
				LongContextOutputCostMultiplier:     3,
			}
			calculator := NewCalculator(defaultCatalogStub{entries: map[string]*pricing.CatalogModelPricing{"custom": raw}}, CalculatorOptions{})
			row := calculator.DefaultModelPrice("custom", provider, "token")
			require.Equal(t, 100, row.LongContextThreshold)
			require.Equal(t, provider == "xai", row.LongContextThresholdInclusive)
			baseValues := []*float64{newFloatForCatalogTest(2), newFloatForCatalogTest(8), newFloatForCatalogTest(0.5), newFloatForCatalogTest(1), newFloatForCatalogTest(2), newFloatForCatalogTest(2), nil}
			longValues := []*float64{newFloatForCatalogTest(4), newFloatForCatalogTest(24), newFloatForCatalogTest(1), newFloatForCatalogTest(2), newFloatForCatalogTest(4), newFloatForCatalogTest(4), nil}
			want := expectedCatalogTokenQuotes("", 1, baseValues)
			want = append(want, expectedCatalogTokenQuotes("fast_", 2, baseValues)...)
			want = append(want, expectedCatalogTokenQuotes("ultrafast_", 4, baseValues)...)
			want = append(want, expectedCatalogTokenQuotes("long_", 1, longValues)...)
			want = append(want, expectedCatalogTokenQuotes("long_fast_", 2, longValues)...)
			want = append(want, expectedCatalogTokenQuotes("long_ultrafast_", 4, longValues)...)
			assertCatalogTokenQuotes(t, want, row.Prices)
		})
	}
}

// expectedCatalogTokenQuotes builds expected seven-bucket rows for the
// supplied prefix and factor. values must contain seven entries in
// token/cache/image order; nil entries remain missing, and present amounts
// receive freshly allocated scaled values.
func expectedCatalogTokenQuotes(prefix string, multiplier float64, values []*float64) []pricing.DefaultPriceValue {
	keys := []string{"input", "output", "cache_read", "cache_write", "cache_write_1h", "image_input", "image_output"}
	prices := make([]pricing.DefaultPriceValue, len(keys))
	for i, key := range keys {
		prices[i] = pricing.DefaultPriceValue{Key: prefix + key, Unit: "USD/MTok"}
		if values[i] != nil {
			prices[i].Value = newFloatForCatalogTest(*values[i] * multiplier)
		}
	}
	return prices
}

// assertCatalogTokenQuotes checks ordered keys, units, amount presence and
// numeric quote values. It requires equal lengths before indexing; present
// amounts use a small floating-point tolerance, while missing expected buckets
// require nil values.
func assertCatalogTokenQuotes(t *testing.T, expected, actual []pricing.DefaultPriceValue) {
	t.Helper()
	require.Len(t, actual, len(expected))
	for i, want := range expected {
		got := actual[i]
		require.Equal(t, want.Key, got.Key)
		require.Equal(t, want.Unit, got.Unit)
		if want.Value == nil {
			require.Nil(t, got.Value, want.Key)
		} else {
			require.NotNil(t, got.Value, want.Key)
			// Decimal rates and multiplicative quote factors use binary floating point;
			// this tolerance distinguishes arithmetic rounding from a changed unit
			// amount.
			require.InDelta(t, *want.Value, *got.Value, 1e-12, want.Key)
		}
	}
}

// newFloatForCatalogTest returns separately allocated storage for a catalog
// display amount.
func newFloatForCatalogTest(value float64) *float64 { return &value }

// TestDefaultPriceV2ServiceTierUltrafastVisibility verifies that v2 directory
// ultrafast rules emit ultrafast_* quotes on flat and interval models while
// priority-only interval bands omit ultrafast_* quotes.
func TestDefaultPriceV2ServiceTierUltrafastVisibility(t *testing.T) {
	fastFactor := 2.0
	ultrafastFactor := 4.0
	catalog := defaultCatalogStub{entries: map[string]*pricing.CatalogModelPricing{
		"flat-v2-ultrafast": {
			Source:              "models.dev",
			InputCostPerToken:   1e-6,
			OutputCostPerToken:  4e-6,
			SupportsServiceTier: true,
			CatalogRules: pricing.CatalogRules{
				ServiceTierPrices: []pricing.CatalogServicePrice{{Tier: "ultrafast", Factor: &ultrafastFactor}},
			},
		},
		"interval-v2-mixed": {
			Source:              "models.dev",
			InputCostPerToken:   2e-6,
			OutputCostPerToken:  8e-6,
			SupportsServiceTier: true,
			CatalogRules: pricing.CatalogRules{
				ServiceTierPrices: []pricing.CatalogServicePrice{
					{Tier: "priority", Factor: &fastFactor},
					{Tier: "ultrafast", Factor: &ultrafastFactor},
				},
			},
			ContextPrices: []pricing.CatalogContextPrice{
				{
					Threshold: 200000,
					Pricing: &pricing.CatalogModelPricing{
						Source:              "models.dev",
						InputCostPerToken:   4e-6,
						OutputCostPerToken:  16e-6,
						SupportsServiceTier: true,
						CatalogRules: pricing.CatalogRules{
							ServiceTierPrices: []pricing.CatalogServicePrice{{Tier: "priority", Factor: &fastFactor}},
						},
					},
				},
			},
		},
	}}
	calculator := NewCalculator(catalog, CalculatorOptions{})

	flat := calculator.DefaultModelPrice("flat-v2-ultrafast", "openai", "token")
	flatValues := make(map[string]float64)
	for _, price := range flat.Prices {
		if price.Value != nil {
			flatValues[price.Key] = *price.Value
		}
	}
	require.InDelta(t, 4.0, flatValues["ultrafast_input"], 1e-12)
	require.InDelta(t, 16.0, flatValues["ultrafast_output"], 1e-12)
	require.NotContains(t, flatValues, "fast_input")

	intervalRow := calculator.DefaultModelPrice("interval-v2-mixed", "openai", "token")
	rootValues := make(map[string]float64)
	for _, price := range intervalRow.Prices {
		if price.Value != nil {
			rootValues[price.Key] = *price.Value
		}
	}
	require.InDelta(t, 8.0, rootValues["ultrafast_input"], 1e-12)
	require.Len(t, intervalRow.ContextIntervals, 2)
	band0 := make(map[string]float64)
	for _, price := range intervalRow.ContextIntervals[0].Prices {
		if price.Value != nil {
			band0[price.Key] = *price.Value
		}
	}
	require.InDelta(t, 8.0, band0["ultrafast_input"], 1e-12)
	band1 := make(map[string]float64)
	for _, price := range intervalRow.ContextIntervals[1].Prices {
		if price.Value != nil {
			band1[price.Key] = *price.Value
		}
	}
	require.NotContains(t, band1, "ultrafast_input")
}

// TestDefaultAndMarketplaceQuotesShareDatedTierAvailability exercises both
// sides of midnight in the rule's market timezone. Each quote must use its
// calculator clock for tier availability and for all displayed amounts.
func TestDefaultAndMarketplaceQuotesShareDatedTierAvailability(t *testing.T) {
	const boundary = "2032-07-01"
	catalog := defaultCatalogStub{entries: map[string]*pricing.CatalogModelPricing{
		"dated": {
			Source:             "models.dev",
			InputCostPerToken:  2e-6,
			OutputCostPerToken: 8e-6,
			CatalogRules: pricing.CatalogRules{ServiceTierPrices: []pricing.CatalogServicePrice{
				{Tier: "ultrafast", Before: boundary, Zone: "America/Los_Angeles", Factor: new(4.0)},
				{Tier: "priority", After: boundary, Zone: "America/Los_Angeles", Factor: new(2.0)},
			}},
		},
	}}
	midnight := time.Date(2032, 7, 1, 7, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{midnight.Add(-time.Second), midnight} {
		calculator := NewCalculator(catalog, CalculatorOptions{Now: func() time.Time { return at }})
		admin := calculator.DefaultModelPrice("dated", "openai", "token")
		amounts := map[string]float64{}
		for _, item := range admin.Prices {
			if item.Value != nil {
				amounts[item.Key] = *item.Value
			}
		}
		market := NewPriceResolver(nil, calculator, nil, nil).PublicQuote(t.Context(),
			PublicQuoteInput{PricingInput: PricingInput{Model: "dated"}, RateMultiplier: 1})
		if at.Before(midnight) {
			require.NotContains(t, amounts, "fast_input")
			require.Equal(t, 8.0, amounts["ultrafast_input"])
			require.Zero(t, market.FastInputPricePerToken)
			require.NotNil(t, market.Ultrafast)
			require.Equal(t, 8e-6, market.Ultrafast.Input)
		} else {
			require.NotContains(t, amounts, "ultrafast_input")
			require.Equal(t, 4.0, amounts["fast_input"])
			require.Nil(t, market.Ultrafast)
			require.Equal(t, 4e-6, market.FastInputPricePerToken)
		}
	}
}
