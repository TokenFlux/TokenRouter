package creative

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// token_pricing_test.go verifies Creative Studio multimodal token benchmark
// estimation and base USD cost arithmetic across OpenAI and Gemini image models.
// Test cases cover reserve upper-bound versus display estimates, custom pixel
// area scaling, Gemini 512 thinking overhead, and non-overlapping six-bucket cost.

// TestCreativeImageInputPricePresence compares a blank image rate with an
// explicit zero. Public estimates and holds must agree while cached images
// and ordinary text input retain their own charges.
func TestCreativeImageInputPricePresence(t *testing.T) {
	rates := &CreativeTokenPricingRates{InputPerToken: 2, CacheReadPerToken: 1}
	quote := CreativeModelPricingQuote{Mode: CreativePricingModeToken, TokenRates: rates}
	usage := CreativeTokenUsage{InputTokens: 10, ImageInputTokens: 8, CacheReadTokens: 2, ImageCacheReadTokens: 2}

	require.Equal(t, 2e6, *quote.ToPublic(1).ImageInputPricePer1M)
	require.Equal(t, 22.0, EstimateCreativeTokenBaseCostUSD(rates, usage))
	rates.ImageInputExplicit = true
	require.Zero(t, *quote.ToPublic(1).ImageInputPricePer1M)
	require.Equal(t, 10.0, EstimateCreativeTokenBaseCostUSD(rates, usage))
}

// TestEstimateCreativeTokensAndBaseCost exercises OpenAI GPT Image 1/2 and
// Gemini 3.1 Flash Image benchmark estimation across reserve upper-bound and
// display modes. Assertions verify six-bucket subset invariants, custom pixel
// area scaling, and non-overlapping base USD arithmetic.
func TestEstimateCreativeTokensAndBaseCost(t *testing.T) {
	rates := &CreativeTokenPricingRates{
		InputPerToken:       5e-6,
		OutputPerToken:      10e-6,
		CacheReadPerToken:   1.25e-6,
		ImageInputPerToken:  8e-6,
		ImageOutputPerToken: 30e-6,
		PeakMultiplier:      1,
	}

	// Reserve mode treats auto quality as high (7024 scaled by 1536x1024 area),
	// while display mode treats auto quality as medium (1756 scaled by area).
	reserveUsage := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:       "gpt-image-2.5",
		Prompt:      "A cozy cabin in winter snow",
		ImageSize:   "auto",
		Quality:     "auto",
		SourceCount: 1,
		HasMask:     true,
	}, true)
	displayUsage := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:       "gpt-image-2.5",
		Prompt:      "A cozy cabin in winter snow",
		ImageSize:   "auto",
		Quality:     "auto",
		SourceCount: 1,
		HasMask:     true,
	}, false)
	require.Greater(t, reserveUsage.ImageOutputTokens, displayUsage.ImageOutputTokens)
	require.Equal(t, 2200, reserveUsage.ImageInputTokens)
	require.Greater(t, reserveUsage.InputTokens, reserveUsage.ImageInputTokens)
	require.Equal(t, reserveUsage.ImageOutputTokens, reserveUsage.OutputTokens)

	// Custom 2048x2048 dimensions have 4x the pixel area of 1024x1024 (1756 * 4 = 7024).
	custom2K := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:     "gpt-image-2",
		Prompt:    "Architectural blueprint",
		ImageSize: "2048x2048",
		Quality:   "medium",
	}, false)
	require.Equal(t, 1756*4, custom2K.ImageOutputTokens)

	cost := EstimateCreativeTokenBaseCostUSD(rates, custom2K)
	textIn := custom2K.InputTokens - custom2K.ImageInputTokens
	wantCost := float64(textIn)*5e-6 + float64(custom2K.ImageOutputTokens)*30e-6
	require.InDelta(t, wantCost, cost, 1e-12)

	// Gemini 3.1 Flash Image at 512 with high thinking adds thinking text output
	// above the 747 image output tokens.
	gemini512 := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:         "gemini-3.1-flash-image",
		Prompt:        "Watercolor mountain",
		ImageSize:     "512",
		ThinkingLevel: "high",
		SourceCount:   1,
	}, false)
	require.Equal(t, 560, gemini512.ImageInputTokens)
	require.Equal(t, 747, gemini512.ImageOutputTokens)
	require.Equal(t, 747+2048, gemini512.OutputTokens)

	// Nano Banana 3 scales image output tokens to 1120 (1K), 1680 (2K), 3780 (4K), and 11340 (8K).
	banana32K := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:         "gemini-nano-banana-3",
		Prompt:        "Layered vector sticker",
		ImageSize:     "2K",
		ThinkingLevel: "medium",
	}, false)
	banana34K := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:         "gemini-nano-banana-3",
		Prompt:        "Layered vector sticker",
		ImageSize:     "4K",
		ThinkingLevel: "medium",
	}, false)
	banana38K := EstimateCreativeTokens(CreativeTokenEstimateInput{
		Model:         "gemini-nano-banana-3",
		Prompt:        "Layered vector sticker",
		ImageSize:     "8K",
		ThinkingLevel: "medium",
	}, false)
	require.Equal(t, 1680, banana32K.ImageOutputTokens)
	require.Equal(t, 3780, banana34K.ImageOutputTokens)
	require.Equal(t, 11340, banana38K.ImageOutputTokens)
}
