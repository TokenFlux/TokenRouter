package pricing

import (
	"encoding/json"
	"errors"
	"math"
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
				cost := ComputeTokenBreakdownAt(price, tc.tokens, 1, "priority", true, time.Now())
				// Derived TTL rates include the priority input ratio; allow binary rounding
				// when comparing their USD costs and display amounts.
				require.InDelta(t, tc.cost, cost.TotalCost, 1e-12)
			}
			fast, ok := selectFastModeDisplayPricing(price, time.Now())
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
	shown, ok := DisplayPricingFromResolvedAt("custom-image", 1, resolved, time.Now())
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
		name        string            // subtest display case label
		config      ModelPricingEntry // supplied model-card price overrides
		imageInput  float64           // displayed image input rate
		imageOutput float64           // displayed image output rate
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
				// Only the omitted card follows text input. Both cases store a zero
				// amount, so check presence independently of the displayed number.
				if tc.config.ImageInputPrice == nil {
					inputPrice = input
				}
				// Tier charges and displayed overrides share decimal amounts; permit binary
				// representation residue at the checked catalog boundaries.
				require.InDelta(t, 10*inputPrice, cost.ImageInputCost, 1e-12)
				require.InDelta(t, 10*tc.imageOutput, cost.ImageOutputCost, 1e-12)
			}
			for _, value := range []*ModelPricing{resolved.BasePricing, ApplyConfigPrice(base, &tc.config)} {
				intervals := longContextDisplayPricingIntervalsAt(value, 1, time.Now())
				require.Len(t, intervals, 3)
				for _, interval := range intervals {
					require.InDelta(t, tc.imageInput, interval.ImageInputPricePerToken, 1e-12)
					require.InDelta(t, tc.imageOutput, interval.ImageOutputPricePerToken, 1e-12)
				}
				for _, tier := range value.ContextPrices {
					require.Equal(t, tc.config.ImageInputPrice != nil, tier.Pricing.ImageInputPriceExplicit)
					require.True(t, tier.Pricing.ImageOutputPriceExplicit)
				}
			}
			require.Equal(t, before, MultiplyModelPricing(base, 1))
		})
	}
}

// TestImageInputPricePresence starts with free catalog image input and a paid
// text rate. Clearing the card field must follow the interval's text price,
// while an explicit zero preserves the cache charge and only frees images.
func TestImageInputPricePresence(t *testing.T) {
	base, err := ResolveModelPricing("vision", &CatalogModelPricing{
		InputCostPerToken:       2,
		ImageInputPricePresent:  true,
		CacheReadInputTokenCost: 1,
	})
	require.NoError(t, err)
	tokens := UsageTokens{InputTokens: 10, ImageInputTokens: 8, CacheReadTokens: 2, ImageCacheReadTokens: 2}
	require.Equal(t, 10.0, ComputeTokenBreakdownAt(base, tokens, 1, "", false, time.Now()).TotalCost)

	card := ModelPricingEntry{Intervals: []PricingInterval{{MinTokens: 5, InputPrice: new(3.0)}}}
	for _, tc := range []struct {
		price *float64 // manual image input rate
		want  float64  // expected uncached image charge
	}{
		{nil, 18},
		{new(0.0), 0},
		{new(4.0), 24},
	} {
		card.ImageInputPrice = tc.price
		resolved := ResolvePriceCards(&card, base, PricingSourceCatalog, true)
		cost, err := CalculateTokenCost(resolved, CostInput{Model: "vision", Tokens: tokens, RateMultiplier: 1})
		require.NoError(t, err)
		require.Equal(t, 12.0, cost.InputCost)
		require.Equal(t, tc.want, cost.ImageInputCost)
		require.Equal(t, 14+tc.want, cost.ActualCost)
	}
}

// TestImageInputTierPricePresence exercises standalone catalog prices for
// Fast and Ultrafast. A manual card must preserve inheritance or free input
// while a later catalog lookup still sees both original tier prices.
func TestImageInputTierPricePresence(t *testing.T) {
	base := &ModelPricing{
		InputPricePerToken: 2,
		ServiceTierPrices: []CatalogServicePrice{
			{Tier: "priority", Amounts: map[string]float64{"input": 4, "image_input": 9}},
			{Tier: "ultrafast", Amounts: map[string]float64{"image_input": 0}},
		},
	}
	tokens := UsageTokens{InputTokens: 1, ImageInputTokens: 1}
	card := &ModelPricingEntry{InputPrice: new(2.0)}
	inherited := ApplyConfigPrice(base, card)
	require.Equal(t, 4.0, ComputeTokenBreakdownAt(inherited, tokens, 1, "priority", false, time.Now()).ImageInputCost)
	card.ImageInputPrice = new(0.0)
	free := ApplyConfigPrice(base, card)
	require.Zero(t, ComputeTokenBreakdownAt(free, tokens, 1, "priority", false, time.Now()).ImageInputCost)
	require.Equal(t, 9.0, ComputeTokenBreakdownAt(base, tokens, 1, "priority", false, time.Now()).ImageInputCost)
	require.Zero(t, ComputeTokenBreakdownAt(base, tokens, 1, "ultrafast", false, time.Now()).ImageInputCost)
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

// TestPerRequestDisplayQuotesLabeledAndDefaultUnits supplies non-image
// per-request cards with labeled tiers, uniform default request amounts, and
// isolated 512 labels. Those cards must stay in per_request display mode, while
// pure 1K/2K/4K dimension cards retain legacy image display mode.
func TestPerRequestDisplayQuotesLabeledAndDefaultUnits(t *testing.T) {
	zero := 0.0
	generic := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig, DefaultPerRequestPricePresent: true}
	genericDisplay, ok := DisplayPricingFromResolvedAt("gpt-image-unregistered", 1, generic, time.Now())
	require.True(t, ok)
	require.Equal(t, "per_request", genericDisplay.PricingMode)
	require.Empty(t, genericDisplay.ImagePriceSizes)
	require.Equal(t, []ModelDisplayRequestUnit{{Unit: "request", USDPerUnit: 0}}, genericDisplay.RequestUnits)

	page := 0.0015
	call := 0.005
	labeled := &ResolvedPricing{
		Mode:   BillingModePerRequest,
		Source: PricingSourceConfig,
		RequestTiers: []PricingInterval{
			{TierLabel: " 页 ", PerRequestPrice: &page},
			{TierLabel: "次", PerRequestPrice: &call},
		},
	}
	labeledDisplay, ok := DisplayPricingFromResolvedAt("custom-doc-parser", 0.5, labeled, time.Now())
	require.True(t, ok)
	require.Equal(t, "per_request", labeledDisplay.PricingMode)
	require.Len(t, labeledDisplay.RequestUnits, 2)
	require.Equal(t, "页", labeledDisplay.RequestUnits[0].Label)
	require.InDelta(t, page*0.5, labeledDisplay.RequestUnits[0].USDPerUnit, 1e-12)

	halfK := 0.02
	only512 := &ResolvedPricing{
		Mode:         BillingModePerRequest,
		Source:       PricingSourceConfig,
		RequestTiers: []PricingInterval{{TierLabel: "512", PerRequestPrice: &halfK}},
	}
	res512, ok := DisplayPricingFromResolvedAt("custom-512", 1, only512, time.Now())
	require.True(t, ok)
	require.Equal(t, "per_request", res512.PricingMode)
	require.Equal(t, []ModelDisplayRequestUnit{{Label: "512", USDPerUnit: halfK}}, res512.RequestUnits)

	image := &ResolvedPricing{Mode: BillingModePerRequest, Source: PricingSourceConfig, RequestTiers: []PricingInterval{{TierLabel: "1k", PerRequestPrice: &zero}}}
	result, ok := DisplayPricingFromResolvedAt("canvas", 1, image, time.Now())
	if !ok || result.PricingMode != "image" || result.PriceStatus != "priced" || len(result.ImagePriceSizes) != 1 || result.ImagePriceSizes[0] != "1K" || result.ImagePrice1K != 0 {
		t.Fatalf("explicit free image tier lost its dimension or zero price: %+v", result)
	}
}

// TestPerRequestDisplayContextVaryingAndScaledOperations supplies context-bound
// unlabeled intervals alongside scaled, free, missing, and nonfinite operation
// rates. Context-varying intervals must omit fixed defaults, while operation
// pricing must preserve explicit zero and reject nil or nonfinite inputs.
func TestPerRequestDisplayContextVaryingAndScaledOperations(t *testing.T) {
	base, low, high := 0.05, 0.03, 0.10
	maxTokens := 128000
	varying := &ResolvedPricing{
		Mode:                          BillingModePerRequest,
		Source:                        PricingSourceConfig,
		DefaultPerRequestPrice:        base,
		DefaultPerRequestPricePresent: true,
		RequestTiers: []PricingInterval{
			{MinTokens: 0, MaxTokens: &maxTokens, PerRequestPrice: &low},
			{MinTokens: maxTokens, PerRequestPrice: &high},
		},
	}
	_, ok := DisplayPricingFromResolvedAt("context-unit", 1, varying, time.Now())
	require.False(t, ok)

	ocrRate := 0.225
	ocrCost := CalculateScaledOperationCost(3, 1000, &ocrRate, 1.5)
	require.Equal(t, string(BillingModePerRequest), ocrCost.BillingMode)
	require.InDelta(t, 3*(0.225/1000), ocrCost.TotalCost, 1e-12)
	require.InDelta(t, 3*(0.225/1000)*1.5, ocrCost.ActualCost, 1e-12)

	zero := 0.0
	freeCost := CalculateScaledOperationCost(120, 10000, &zero, 2.0)
	require.Equal(t, string(BillingModePerRequest), freeCost.BillingMode)
	require.Zero(t, freeCost.TotalCost)
	require.Zero(t, freeCost.ActualCost)

	missingCost := CalculateScaledOperationCost(120, 10000, nil, 1.0)
	require.Empty(t, missingCost.BillingMode)
	require.Zero(t, missingCost.TotalCost)

	for _, bad := range []*CostBreakdown{
		CalculateScaledOperationCost(math.NaN(), 1000, &ocrRate, 1.0),
		CalculateScaledOperationCost(math.Inf(1), 1000, &ocrRate, 1.0),
		CalculateScaledOperationCost(10, 1000, &ocrRate, math.NaN()),
		CalculateScaledOperationCost(10, 1000, &ocrRate, math.Inf(1)),
	} {
		require.Empty(t, bad.BillingMode)
		require.Zero(t, bad.TotalCost)
	}

	// Mixed 1K + 8K cards and case-folded duplicate labels stay in per_request
	// display while preserving explicit default request fallback rows.
	oneK, eightK := 0.04, 0.32
	mixed := &ResolvedPricing{
		Mode:                          BillingModePerRequest,
		Source:                        PricingSourceConfig,
		DefaultPerRequestPrice:        oneK,
		DefaultPerRequestPricePresent: true,
		RequestTiers: []PricingInterval{
			{TierLabel: "1K", PerRequestPrice: &oneK},
			{TierLabel: "1k", PerRequestPrice: &eightK},
			{TierLabel: "8K", PerRequestPrice: &eightK},
		},
	}
	mixedDisplay, ok := DisplayPricingFromResolvedAt("mixed-res", 1.0, mixed, time.Now())
	require.True(t, ok)
	require.Equal(t, "per_request", mixedDisplay.PricingMode)
	require.Equal(t, []ModelDisplayRequestUnit{
		{Label: "1K", USDPerUnit: oneK},
		{Label: "8K", USDPerUnit: eightK},
		{Unit: "request", USDPerUnit: oneK},
	}, mixedDisplay.RequestUnits)

	_, ok = BuildPerRequestDisplayPricing(mixed, math.NaN())
	require.False(t, ok)
}

// TestComputeTokenBreakdownImageCache prices an explicit image-cache subdivision.
// Cached image input is removed from both ordinary image input and aggregate
// cache input before applying its separate rate, preventing overlapping charges.
func TestComputeTokenBreakdownImageCache(t *testing.T) {
	pricing := &ModelPricing{InputPricePerToken: 5e-6, ImageInputPricePerToken: 8e-6, CacheReadPricePerToken: 1.25e-6, ImageCacheReadPricePerToken: 2e-6, ImageCacheReadPriceExplicit: true}
	cost := ComputeTokenBreakdownAt(pricing, UsageTokens{InputTokens: 100, ImageInputTokens: 80, CacheReadTokens: 50, ImageCacheReadTokens: 30}, 1, "", false, time.Now())
	require.InDelta(t, 50*5e-6, cost.InputCost, 1e-12)
	require.InDelta(t, 50*8e-6, cost.ImageInputCost, 1e-12)
	require.InDelta(t, 20*1.25e-6+30*2e-6, cost.CacheReadCost, 1e-12)
	cost = ComputeTokenBreakdownAt(pricing, UsageTokens{CacheReadTokens: 50}, 1, "", false, time.Now())
	require.InDelta(t, 50*1.25e-6, cost.CacheReadCost, 1e-12)
	pricing.ImageCacheReadPricePerToken = 0
	cost = ComputeTokenBreakdownAt(pricing, UsageTokens{CacheReadTokens: 50, ImageCacheReadTokens: 50}, 1, "", false, time.Now())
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
		cost := ComputeTokenBreakdownAt(prices, UsageTokens{
			InputTokens: usage.InputTokens - usage.CacheReadInputTokens, ImageInputTokens: usage.ImageInputTokens,
			CacheReadTokens: usage.CacheReadInputTokens, ImageCacheReadTokens: usage.ImageCacheReadTokens,
		}, 1, "", false, time.Now())
		require.Equal(t, 30, usage.ImageCacheReadTokens)
		// Permit binary arithmetic residue beneath the monetary storage precision.
		require.InDelta(t, 0.000735, cost.ActualCost, 1e-12)
	}
}
