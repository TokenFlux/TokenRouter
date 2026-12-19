package creative

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// token_pricing_test.go verifies that separate image rates survive public
// quote construction and base cost computation. A cached portion of the
// image input must stay out of the uncached charge even when one rate is zero.

// TestCreativeImageInputPricePresence compares a blank image rate with an
// explicit zero. Public estimates and holds must agree while cached images
// and ordinary text input retain their own charges.
func TestCreativeImageInputPricePresence(t *testing.T) {
	rates := &CreativeTokenPricingRates{InputPerToken: 2, CacheReadPerToken: 1}
	quote := CreativeModelPricingQuote{Mode: string(pricing.BillingModeToken), TokenRates: rates}
	usage := image.TokenUsage{InputTokens: 10, ImageInputTokens: 8, CacheReadTokens: 2, ImageCacheReadTokens: 2}

	require.Equal(t, 2e6, *quote.ToPublic(1).ImageInputPricePer1M)
	require.Equal(t, 22.0, EstimateCreativeTokenBaseCostUSD(rates, usage))
	rates.ImageInputExplicit = true
	require.Zero(t, *quote.ToPublic(1).ImageInputPricePer1M)
	require.Equal(t, 10.0, EstimateCreativeTokenBaseCostUSD(rates, usage))
}
