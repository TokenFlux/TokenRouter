package pricing

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// calculate_test.go verifies configured and catalog token charges across
// cache, image, service-tier, and context rules. Explicit prices and reported
// token counts let the assertions distinguish absent amounts, zero prices, and
// overlapping input subsets.

// TestPriorityCacheTTLUsesPricesRegardlessOfSource supplies identical prices
// with two source labels. Both TTL cost cases and Fast display rates must
// agree, while the standard 5m price remains unchanged.
func TestPriorityCacheTTLUsesPricesRegardlessOfSource(t *testing.T) {
	for _, source := range []string{"models.dev", "local_supplement"} {
		t.Run(source, func(t *testing.T) {
			entries, diagnostics, err := ParsePricingEntries(map[string]json.RawMessage{"custom": json.RawMessage(`{"source":"` + source + `","input_cost_per_token":0.000001,"output_cost_per_token":0.000002,"input_cost_per_token_priority":0.000002,"output_cost_per_token_priority":0.000004,"cache_write_multiplier":1.25,"cache_write_1h_multiplier":2}`)})
			require.NoError(t, err)
			require.NoError(t, diagnostics.ValidationError())
			price, err := ResolveModelPricing("custom", entries["custom"])
			require.NoError(t, err)
			for _, tc := range []struct {
				tokens UsageTokens // reported token-bucket test usage
				cost   float64     // expected USD cache-creation cost
			}{
				{UsageTokens{CacheCreationTokens: 100, CacheCreation5mTokens: 100}, 0.00025},
				{UsageTokens{CacheCreationTokens: 100, CacheCreation1hTokens: 100}, 0.0004},
				{UsageTokens{CacheCreationTokens: 200, CacheCreation5mTokens: 100, CacheCreation1hTokens: 100}, 0.00065},
			} {
				cost := ComputeTokenBreakdown(price, tc.tokens, 1, "priority", true)
				// Derived TTL rates include the priority input ratio; allow binary rounding
				// when comparing their USD costs and display amounts.
				require.InDelta(t, tc.cost, cost.TotalCost, 1e-12)
			}
			fast, ok := FastModeDisplayPricing(price)
			require.True(t, ok)
			require.InDelta(t, 2.5e-6, fast.CacheCreation5mPrice, 1e-12)
			require.InDelta(t, 4e-6, fast.CacheCreation1hPrice, 1e-12)
			require.InDelta(t, 1.25e-6, price.CacheCreation5mPrice, 1e-12, "不得修改标准档")
		})
	}
}

// TestPartialImageCardDoesNotDeclareMissingSizesFree configures only a free 1K
// image tier. The display result must list that single priced size and retain
// its zero amount.
func TestPartialImageCardDoesNotDeclareMissingSizesFree(t *testing.T) {
	zero := 0.0
	resolved := ResolvePriceCards(&ModelPricingEntry{BillingMode: BillingModeImage, Intervals: []PricingInterval{{TierLabel: "1K", PerRequestPrice: &zero}}}, nil, PricingSourceUnpriced, true)
	shown, ok := DisplayPricingFromResolved("custom-image", 1, resolved)
	require.True(t, ok)
	require.Equal(t, []string{"1K"}, shown.ImagePriceSizes)
	require.Zero(t, shown.ImagePrice1K)
}

// TestContextTierImageOverrides applies custom, scaled, zero, and omitted image
// prices across catalog tiers. Charges and displayed intervals must use the
// selected image rules, with the supplied base retaining its values.
func TestContextTierImageOverrides(t *testing.T) {
	input, imageInput, imageOutput, zero, multiplier := 2e-6, 1e-6, 3e-6, 0.0, 2.0
	base := &ModelPricing{
		InputPricePerToken:       2e-6,
		OutputPricePerToken:      5e-6,
		ImageInputPricePerToken:  9e-6,
		ImageOutputPricePerToken: 10e-6,
		ContextPrices: []ContextModelPrice{
			{
				Threshold: 100,
				Pricing: &ModelPricing{
					InputPricePerToken:       4e-6,
					OutputPricePerToken:      10e-6,
					ImageInputPricePerToken:  18e-6,
					ImageOutputPricePerToken: 20e-6,
				},
			},
			{
				Threshold: 200,
				Pricing: &ModelPricing{
					InputPricePerToken:       8e-6,
					OutputPricePerToken:      20e-6,
					ImageInputPricePerToken:  36e-6,
					ImageOutputPricePerToken: 40e-6,
				},
			},
		},
	}
	before := MultiplyModelPricing(base, 1)
	for _, tc := range []struct {
		name   string            // subtest display case label
		config ModelPricingEntry // supplied model-card price overrides
		// imageInput and imageOutput are expected displayed image-token prices for
		// the same card case. Cost assertions use ordinary input pricing when
		// imageInput is zero, while imageOutput zero expects no image-output charge.
		// imageInput: expected image-input display rate.
		// imageOutput: expected image-output display rate.
		imageInput,
		imageOutput float64
	}{
		{"custom", ModelPricingEntry{ImageInputPrice: &imageInput, ImageOutputPrice: &imageOutput}, 1e-6, 3e-6},
		{"scaled", ModelPricingEntry{ImageInputPrice: &imageInput, ImageOutputPrice: &imageOutput, PriceMultiplier: &multiplier}, 2e-6, 6e-6},
		{"zero", ModelPricingEntry{InputPrice: &input, ImageInputPrice: &zero, ImageOutputPrice: &zero}, 0, 0},
		{"omitted", ModelPricingEntry{InputPrice: &input}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved := ResolvePriceCards(&tc.config, base, PricingSourceCatalog, true)
			for _, tokens := range []int{100, 101, 200, 201} {
				cost, err := CalculateTokenCost(resolved, CostInput{
					Model: "test",
					Tokens: UsageTokens{
						InputTokens:       tokens,
						ImageInputTokens:  10,
						OutputTokens:      10,
						ImageOutputTokens: 10,
					},
					RateMultiplier: 1,
				})
				require.NoError(t, err)
				inputPrice := tc.imageInput
				// A zero displayed image-input rate still charges the reported image-input
				// tokens at the configured ordinary input rate in this card scenario.
				if inputPrice == 0 {
					inputPrice = input
				}
				// Tier charges and displayed overrides share decimal amounts; permit binary
				// representation residue at the checked catalog boundaries.
				require.InDelta(t, 10*inputPrice, cost.ImageInputCost, 1e-12)
				require.InDelta(t, 10*tc.imageOutput, cost.ImageOutputCost, 1e-12)
			}
			for _, value := range []*ModelPricing{resolved.BasePricing, ApplyConfigPrice(base, &tc.config)} {
				intervals := LongContextDisplayPricingIntervals(value, 1)
				require.Len(t, intervals, 3)
				for _, interval := range intervals {
					require.InDelta(t, tc.imageInput, interval.ImageInputPricePerToken, 1e-12)
					require.InDelta(t, tc.imageOutput, interval.ImageOutputPricePerToken, 1e-12)
				}
				for _, tier := range value.ContextPrices {
					require.True(t, tier.Pricing.ImageOutputPriceExplicit)
				}
			}
			require.Equal(t, before, MultiplyModelPricing(base, 1))
		})
	}
}

// TestPriceCardsPreserveInputsAndPricePresence resolves a modifier card with
// and without catalog prices. It checks the inherited Fast charge, unchanged
// inputs, a missing-price error, and successful zero-price configuration.
func TestPriceCardsPreserveInputsAndPricePresence(t *testing.T) {
	base := &ModelPricing{InputPricePerToken: 0.000001, SupportsServiceTier: true}
	pricingConfigMultiplier := 1.5
	configPricing := &ModelPricingEntry{BillingMode: BillingModeToken, FastMultiplier: &pricingConfigMultiplier}
	resolved := ResolvePriceCards(configPricing, base, PricingSourceCatalog, true)
	cost, err := CalculateCost(resolved, CostInput{Model: "custom", Tokens: UsageTokens{InputTokens: 100}, RateMultiplier: 1, ServiceTier: "priority"})
	require.NoError(t, err)
	// The Fast charge combines one hundred tokens and a decimal rate; allow binary
	// rounding in its USD comparison.
	require.InDelta(t, 0.00015, cost.ActualCost, 1e-12)
	require.Nil(t, base.FastMultiplier)
	require.Equal(t, 1.5, *configPricing.FastMultiplier)
	require.Equal(t, PricingSourceCatalog, resolved.Source)

	missing := ResolvePriceCards(configPricing, nil, PricingSourceUnpriced, true)
	_, err = CalculateCost(missing, CostInput{Model: "missing", Tokens: UsageTokens{InputTokens: 100}, RateMultiplier: 1})
	require.True(t, errors.Is(err, ErrModelPricingUnavailable))
	zero := 0.0
	free := ResolvePriceCards(&ModelPricingEntry{InputPrice: &zero}, nil, PricingSourceUnpriced, true)
	cost, err = CalculateCost(free, CostInput{Model: "free", Tokens: UsageTokens{InputTokens: 100}, RateMultiplier: 1})
	require.NoError(t, err)
	require.Zero(t, cost.ActualCost)
	require.Equal(t, PricingSourceConfig, free.Source)
}

// TestZeroPricingTimeDoesNotEnablePricingTimeMultiplier supplies a clock
// instant separately from the card's PricingAt. The charge remains standard
// until PricingAt is set inside the card period, then doubles.
func TestZeroPricingTimeDoesNotEnablePricingTimeMultiplier(t *testing.T) {
	at := time.Date(2026, 6, 29, 2, 0, 0, 0, time.UTC)
	card := &ModelPricingEntry{TimePricing: &TimePricingConfig{Timezone: "UTC", Periods: []TimePricingPeriod{{StartTime: "01:00", EndTime: "04:00", Multiplier: 2}}}}
	resolved := ResolvePriceCards(card, &ModelPricing{InputPricePerToken: 0.000001}, PricingSourceCatalog, true)
	input := CostInput{Model: "custom", Tokens: UsageTokens{InputTokens: 100}, RateMultiplier: 1, ModelPricingAt: at, TimePricingLocation: time.UTC}
	cost, err := CalculateCost(resolved, input)
	require.NoError(t, err)
	// Compare both base and scheduled USD charges within a tolerance for their
	// decimal per-token amounts.
	require.InDelta(t, 0.0001, cost.ActualCost, 1e-12)
	input.PricingAt = at
	cost, err = CalculateCost(resolved, input)
	require.NoError(t, err)
	require.InDelta(t, 0.0002, cost.ActualCost, 1e-12)
}

// TestDefaultBillingModeIgnoresModelSpelling supplies identical token and
// incidental image prices under unrelated model names. Names cannot switch
// the published billing dimension; an explicit image price table still can.
func TestDefaultBillingModeIgnoresModelSpelling(t *testing.T) {
	price := &CatalogModelPricing{Source: "models.dev", Mode: "chat", InputCostPerToken: 0.000001, OutputCostPerToken: 0.000002, InputPricePresent: true, OutputCostPerImage: 0.04}
	for _, model := range []string{"plain", "company-image-helper", "grok-imagine-video", "imagen-custom"} {
		if got := DefaultBillingMode(model, "chat", price); got != "token" {
			t.Fatalf("%s changed token classification to %s", model, got)
		}
	}
	price.ImagePrices = map[string]float64{"1K": 0}
	if got := DefaultBillingMode("plain", "chat", price); got != "image" {
		t.Fatalf("explicit free image dimension classified as %s", got)
	}
}

// TestPerRequestDisplayQuotesLabeledUnits covers unit-priced cards. A labeled
// per-request card displays each fixed unit, an unlabeled amount appears only
// when an explicit default exists and every unlabeled amount equals it, a
// default repeating a single labeled amount does not duplicate that row, and
// explicit image dimensions keep the image display so existing dimension quotes
// are unchanged.
func TestPerRequestDisplayQuotesLabeledUnits(t *testing.T) {
	zero := 0.0
	page := 0.0015
	call := 0.005
	generic := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig,
		RequestTiers: []PricingInterval{
			{TierLabel: " 页 ", PerRequestPrice: &page},
			{TierLabel: "次", PerRequestPrice: &call},
		}}
	result, ok := DisplayPricingFromResolved("deepseek-ocr", 1, generic)
	if !ok || result.PricingMode != "per_request" || result.PriceStatus != "priced" {
		t.Fatalf("labeled per-request card lost its display: %+v", result)
	}
	if len(result.RequestUnits) != 2 {
		t.Fatalf("expected two units, got %+v", result.RequestUnits)
	}
	if result.RequestUnits[0].Label != "页" || result.RequestUnits[0].USDPerUnit != page {
		t.Fatalf("label was not trimmed and priced: %+v", result.RequestUnits[0])
	}

	scaled, ok := DisplayPricingFromResolved("deepseek-ocr", 0.5, generic)
	if !ok || scaled.RequestUnits[0].USDPerUnit != page*0.5 {
		t.Fatalf("display rate was not applied: %+v", scaled.RequestUnits)
	}

	// A card that also sets the default to the single labeled amount describes
	// one unit, so the labeled row is the only one displayed.
	only := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig,
		DefaultPerRequestPrice: page, DefaultPerRequestPricePresent: true,
		RequestTiers: []PricingInterval{{TierLabel: "页", PerRequestPrice: &page}}}
	deduped, ok := DisplayPricingFromResolved("deepseek-ocr", 1, only)
	if !ok || len(deduped.RequestUnits) != 1 || deduped.RequestUnits[0].Label != "页" {
		t.Fatalf("a default repeating the labeled amount produced a duplicate row: %+v", deduped.RequestUnits)
	}

	image := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig, RequestTiers: []PricingInterval{{TierLabel: "1k", PerRequestPrice: &zero}}}
	imageResult, ok := DisplayPricingFromResolved("canvas", 1, image)
	if !ok || imageResult.PricingMode != "image" || len(imageResult.ImagePriceSizes) != 1 || imageResult.ImagePriceSizes[0] != "1K" || imageResult.ImagePrice1K != 0 {
		t.Fatalf("explicit free image tier lost its dimension or zero price: %+v", imageResult)
	}

	unpriced := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig}
	if _, ok := DisplayPricingFromResolved("deepseek-ocr", 1, unpriced); ok {
		t.Fatal("a card without any unit amount reported a priced display")
	}
}

// TestPerRequestDisplayKeepsContextAmountsSeparate covers the fixed-quote rule
// for unlabeled amounts. A default that every unlabeled tier matches is
// presentable, while tiers that vary by context advertise no single unit price
// even when a default exists.
func TestPerRequestDisplayKeepsContextAmountsSeparate(t *testing.T) {
	base, low, high := 0.05, 0.03, 0.10
	maxTokens := 128000
	matching := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig,
		DefaultPerRequestPrice: base, DefaultPerRequestPricePresent: true,
		RequestTiers: []PricingInterval{{MinTokens: 0, PerRequestPrice: &base}}}
	result, ok := DisplayPricingFromResolved("flat-unit", 1, matching)
	if !ok || len(result.RequestUnits) != 1 || result.RequestUnits[0].Label != "" || result.RequestUnits[0].USDPerUnit != base {
		t.Fatalf("a default matching every unlabeled tier was not presentable: %+v", result)
	}

	varying := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig,
		DefaultPerRequestPrice: base, DefaultPerRequestPricePresent: true,
		RequestTiers: []PricingInterval{
			{MinTokens: 0, MaxTokens: &maxTokens, PerRequestPrice: &low},
			{MinTokens: maxTokens, PerRequestPrice: &high},
		}}
	if _, ok := DisplayPricingFromResolved("context-unit", 1, varying); ok {
		t.Fatal("context-dependent unlabeled amounts reported a fixed unit price")
	}
}

// TestComputeTokenBreakdownImageCache prices an explicit image-cache subdivision.
// Cached image input is removed from both ordinary image input and aggregate
// cache input before applying its separate rate, preventing overlapping charges.
func TestComputeTokenBreakdownImageCache(t *testing.T) {
	pricing := &ModelPricing{InputPricePerToken: 5e-6, ImageInputPricePerToken: 8e-6, CacheReadPricePerToken: 1.25e-6, ImageCacheReadPricePerToken: 2e-6, ImageCacheReadPriceExplicit: true}
	cost := ComputeTokenBreakdown(pricing, UsageTokens{InputTokens: 100, ImageInputTokens: 80, CacheReadTokens: 50, ImageCacheReadTokens: 30}, 1, "", false)
	require.InDelta(t, 50*5e-6, cost.InputCost, 1e-12)
	require.InDelta(t, 50*8e-6, cost.ImageInputCost, 1e-12)
	require.InDelta(t, 20*1.25e-6+30*2e-6, cost.CacheReadCost, 1e-12)
	cost = ComputeTokenBreakdown(pricing, UsageTokens{CacheReadTokens: 50}, 1, "", false)
	require.InDelta(t, 50*1.25e-6, cost.CacheReadCost, 1e-12)
	pricing.ImageCacheReadPricePerToken = 0
	cost = ComputeTokenBreakdown(pricing, UsageTokens{CacheReadTokens: 50, ImageCacheReadTokens: 50}, 1, "", false)
	require.Zero(t, cost.CacheReadCost)
}

// TestComputeTokenBreakdownProgressiveImageCache prices identical complete and
// streamed observations. Explicit cached image input must survive a terminal
// event without usage so its cache discount and uncached input split stay equal.
func TestComputeTokenBreakdownProgressiveImageCache(t *testing.T) {
	event := []byte(`{"type":"response.in_progress","response":{"usage":{"input_tokens":150,"input_tokens_details":{"image_tokens":80,"cached_tokens":50,"cached_tokens_details":{"image_tokens":30}}}}}`)
	direct, ok := openai.ExtractOpenAIUsageFromJSONBytes(event)
	require.True(t, ok)
	var streamed openai.ForwardUsage
	openai.ParseSSEUsageBytes(event, &streamed)
	openai.ParseSSEUsageBytes([]byte(`{"type":"response.completed","response":{"output":[]}}`), &streamed)
	prices := &ModelPricing{InputPricePerToken: 5e-6, ImageInputPricePerToken: 8e-6, CacheReadPricePerToken: 1.25e-6, ImageCacheReadPricePerToken: 2e-6, ImageCacheReadPriceExplicit: true}
	for _, usage := range []openai.ForwardUsage{direct, streamed} {
		cost := ComputeTokenBreakdown(prices, UsageTokens{
			InputTokens: usage.InputTokens - usage.CacheReadInputTokens, ImageInputTokens: usage.ImageInputTokens,
			CacheReadTokens: usage.CacheReadInputTokens, ImageCacheReadTokens: usage.ImageCacheReadTokens,
		}, 1, "", false)
		require.Equal(t, 30, usage.ImageCacheReadTokens)
		// Permit binary arithmetic residue beneath the monetary storage precision.
		require.InDelta(t, 0.000735, cost.ActualCost, 1e-12)
	}
}
