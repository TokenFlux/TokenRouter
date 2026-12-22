package billing

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// TestMediaExplicitFreeCardWins supplies an explicit zero image price with
// no catalog entry. It protects both zero unit-price acceptance and a
// priced public quote that remains free after the display multiplier.
func TestMediaExplicitFreeCardWins(t *testing.T) {
	zero := 0.0
	groupID := int64(1)
	resolver := NewPriceResolver(mediaPriceCards{card: &pricing.ModelPricingEntry{
		BillingMode: pricing.BillingModeImage, PerRequestPrice: &zero,
	}}, NewCalculator(nil, CalculatorOptions{}), nil, nil)
	input := PricingInput{Model: "custom-image", GroupID: &groupID}
	unit, err := resolver.ResolveImageUnitPrice(context.Background(), input, "1K")
	require.NoError(t, err)
	require.Zero(t, unit)
	quote := resolver.PublicQuote(context.Background(), PublicQuoteInput{PricingInput: input, RateMultiplier: 2})
	require.Equal(t, "priced", quote.PriceStatus)
	require.Zero(t, quote.ImagePrice1K)
}

// TestAllowsCatalogCompositeImageFallback_DisablesOnCustomCard checks that any
// config-level pricing card disables catalog composite image fallback uniformly.
func TestAllowsCatalogCompositeImageFallback_DisablesOnCustomCard(t *testing.T) {
	require.True(t, pricing.AllowsCatalogCompositeImageFallback(nil))
	require.True(t, pricing.AllowsCatalogCompositeImageFallback(&pricing.ResolvedPricing{}))
	require.False(t, pricing.AllowsCatalogCompositeImageFallback(&pricing.ResolvedPricing{
		ConfigPricing: &pricing.ModelPricingEntry{BillingMode: pricing.BillingModeImage},
	}))
}

// TestTokenEstimationReceipts prices eight anonymized calls at their effective
// group rate. Automatic options have separate expected and observed counts
// because the upstream provider can choose its own rendering settings.
func TestTokenEstimationReceipts(t *testing.T) {
	data, err := os.ReadFile("pricing/testdata/token_estimates.json")
	require.NoError(t, err)
	var samples []struct {
		Model    string  // requested model name
		Size     string  // submitted image geometry
		Quality  string  // submitted quality setting
		Tokens   int     // expected output estimate
		Hold     float64 // expected group reservation
		Observed int     // upstream image token count
		Actual   float64 // corresponding wallet charge
	}
	require.NoError(t, json.Unmarshal(data, &samples))
	require.Len(t, samples, 8)
	rates := &pricing.ModelPricing{InputPricePerToken: 5e-6, ImageOutputPricePerToken: 30e-6}
	cost := func(u pricing.UsageTokens) float64 {
		return pricing.ComputeTokenBreakdownAtWithFamily(rates, u, 1, "", false, time.Time{}, pricing.CacheWriteFamilyOpenAI).TotalCost
	}
	// The sampled group billed eighty credits per base dollar.
	const rate = 80
	for _, sample := range samples {
		t.Run(sample.Model+"/"+sample.Size+"/"+sample.Quality, func(t *testing.T) {
			rule := pricing.ImageTokenRules(sample.Model, "draw")
			usage := rule.Estimate(pricing.ImageTokenEstimateInput{Prompt: "A red mug", ImageSize: sample.Size, Quality: sample.Quality})
			require.Equal(t, sample.Tokens, usage.ImageOutputTokens)
			require.Equal(t, 32, usage.InputTokens)
			if sample.Quality != "auto" && sample.Size != "auto" {
				require.Equal(t, sample.Observed, usage.ImageOutputTokens)
			}
			// Compare rounded decimal receipts while ignoring binary floating point noise.
			require.InDelta(t, sample.Hold, cost(usage)*rate, 1e-10)
			actual := pricing.UsageTokens{InputTokens: 19, OutputTokens: sample.Observed, ImageOutputTokens: sample.Observed}
			require.InDelta(t, sample.Actual, cost(actual)*rate, 1e-10)
		})
	}
}

// TestTokenEstimationWire checks the exact parameters consumed by the browser.
// Serialized values must remain compatible even when a provider maps a public
// alias to a model with different quality coefficients.
func TestTokenEstimationWire(t *testing.T) {
	data, err := os.ReadFile("pricing/testdata/token_rules.json")
	require.NoError(t, err)
	var fixtures map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fixtures))
	require.NotEmpty(t, fixtures)
	for model, want := range fixtures {
		got, err := json.Marshal(pricing.ImageTokenRules(model, "custom"))
		require.NoError(t, err)
		require.JSONEq(t, string(want), string(got), model)
	}
}
