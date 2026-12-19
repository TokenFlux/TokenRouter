package billing

import (
	"maps"
	"slices"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// default_catalog.go builds administrator price displays from catalog rates
// and the charging arithmetic.
// Administrator catalog display needs unit prices that follow the same token
// and service-tier arithmetic as charging. Synthetic token usage selects
// long-context rules, and the resulting input cost is normalized back to one
// token before million-token display conversion. Optional buckets keep their
// absent values separate from configured or catalog free amounts.
//
// Media tables expose recognized image sizes and video resolutions with
// per-unit source labels. Token context intervals inherit root multipliers and
// use their own absolute prices and directory rules, while root catalog presence flags still identify
// optional buckets. WithPriceCatalog fixes one clock instant for a catalog
// query, keeping current-time quotes within that result on the same
// observation.

// WithPriceCatalog returns a calculator copy bound to the supplied catalog and
// one captured clock instant. The receiver and supplied catalog remain
// available to their owners; the copy shares the existing location loader and
// uses that frozen instant for every later current-time pricing observation.
func (s *Calculator) WithPriceCatalog(catalog PriceCatalog) *Calculator {
	out := *s
	out.catalog = catalog
	now := s.options.Now()
	out.options.Now = func() time.Time { return now }
	return &out
}

// DefaultModelPrice builds catalog display amounts for the full model with the
// supplied platform/mode metadata. Known video tables return every valid
// resolution quote first; eligible image prices can coexist with token
// quotes. Source maps and displayed amount storage are built for this
// response.
//
// Token display uses the calculation rules for standard, Fast, Ultrafast, and
// long-context amounts, preserving missing optional buckets as absent values
// and known zero amounts as priced. Context intervals combine their absolute amounts with
// the root multipliers used by settlement. Valid video tables expose all their dimensions, while
// conflicting or invalid video tables retain an unpriced result.
func (s *Calculator) DefaultModelPrice(model, platform, mode string) pricing.DefaultModelPrice {
	result := pricing.DefaultModelPrice{Model: model, Platform: platform, BillingMode: "token", PriceStatus: "unpriced", Prices: []pricing.DefaultPriceValue{}}
	add := func(key string, value float64, unit string) {
		result.Prices = append(result.Prices, pricing.DefaultPriceValue{Key: key, Value: &value, Unit: unit})
	}
	raw := s.RawModelPricing(model)
	result.BillingMode = pricing.DefaultBillingMode(model, mode, raw)
	if raw != nil {
		result.Source = raw.Source
		result.PriceSources = maps.Clone(raw.PriceSources)
	}
	knownVideo := raw != nil && len(raw.VideoPrices) > 0
	if knownVideo {
		if result.PriceSources == nil {
			result.PriceSources = map[string]string{}
		}
		prices, err := pricing.NormalizeVideoPrices(raw.VideoPrices)
		if err != nil {
			// An invalid table cannot establish default-price availability; keep this
			// row unpriced so administrators can identify its missing usable amounts.
			return result
		}
		for _, size := range slices.Sorted(maps.Keys(prices)) {
			add(size, prices[size], "USD/s")
			source := raw.PriceSources["video_prices"]
			if source == "" {
				source = raw.Source
			}
			result.PriceSources[size] = source
		}
		result.PriceStatus = "priced"
		return result
	}
	knownImage := raw != nil && (len(raw.ImagePrices) > 0 || len(raw.ImagePricesByQuality) > 0)
	imageModel := mode == "image" || pricing.HasExplicitImageGenerationPricing(raw)
	// Chat metadata can mention a per-image amount while retaining token pricing;
	// select image display units when catalog media tables or image/token-absence
	// classification establish that path.
	hasImagePrice := knownImage || pricing.HasImageUnitPrice(raw) && (imageModel || raw.TokenPricingAbsent)
	if hasImagePrice {
		if result.PriceSources == nil {
			result.PriceSources = map[string]string{}
		}
		imageSource := result.PriceSources["image"]
		if imageSource == "" {
			imageSource = result.Source
		}
		if knownImage {
			if source := raw.PriceSources["image_prices"]; source != "" {
				imageSource = source
			}
		}
		// Quote recognized image dimensions independently; missing size-map entries
		// remain absent instead of borrowing a flat amount outside that table's
		// available dimensions. Optional 512 and 8K tiers appear only when the
		// catalog entry explicitly declares them in ImagePrices.
		candidateSizes := make([]string, 0, 5)
		if raw != nil {
			if _, has512 := raw.ImagePrices[pricing.ImageBillingSize512]; has512 {
				candidateSizes = append(candidateSizes, pricing.ImageBillingSize512)
			}
		}
		candidateSizes = append(candidateSizes, "1K", "2K", "4K")
		if raw != nil {
			if _, has8K := raw.ImagePrices[pricing.ImageBillingSize8K]; has8K {
				candidateSizes = append(candidateSizes, pricing.ImageBillingSize8K)
			}
		}
		if raw.InputPricePerImage != nil {
			add("input_price_per_image", *raw.InputPricePerImage, "USD/image")
		}
		if len(raw.ImagePricesByQuality) > 0 {
			for _, q := range slices.Sorted(maps.Keys(raw.ImagePricesByQuality)) {
				for _, sz := range slices.Sorted(maps.Keys(raw.ImagePricesByQuality[q])) {
					add(q+"."+sz, raw.ImagePricesByQuality[q][sz], "USD/image")
				}
			}
			candidateSizes = nil
		}
		for _, size := range candidateSizes {
			price, ok := pricing.DefaultImagePrice(raw, size)
			if !ok {
				continue
			}
			add(size, price, "USD/image")
			if imageSource != "" {
				result.PriceSources[size] = imageSource
			}
		}
		result.PriceStatus = "priced"
	}
	base, err := pricing.ResolveModelPricing(model, raw)
	if err != nil || base == nil {
		// Token conversion can fail while independent image amounts are already
		// available; retain those collected media quotes and their current
		// availability status.
		return result
	}
	result.PriceStatus = "priced"
	at := s.options.Now()
	base = s.applyCatalogTimePricing(base, at)
	result.Prices = append(result.Prices, defaultTokenPrices(base, raw, "", "", false, at)...)
	tiers := pricing.DisplayServiceTiersAt(base, at)
	if tiers.Fast {
		result.Prices = append(result.Prices, defaultTokenPrices(base, raw, "fast_", "priority", false, at)...)
	}
	if tiers.Ultrafast {
		result.Prices = append(result.Prices, defaultTokenPrices(base, raw, "ultrafast_", "ultrafast", false, at)...)
	}
	if base.MaxReasoningEffortMultiplier != nil {
		add("max_reasoning", *base.MaxReasoningEffortMultiplier, "multiplier")
	}
	// Publish long-context quotes only for a positive threshold and an increased
	// input or output factor; each service-tier quote then evaluates that same
	// long-context choice.
	if base.LongContextInputThreshold > 0 && (base.LongContextInputMultiplier > 1 || base.LongContextOutputMultiplier > 1) {
		result.LongContextThreshold = base.LongContextInputThreshold
		result.LongContextThresholdInclusive = base.LongContextThresholdInclusive
		result.Prices = append(result.Prices, defaultTokenPrices(base, raw, "long_", "", true, at)...)
		if tiers.Fast {
			result.Prices = append(result.Prices, defaultTokenPrices(base, raw, "long_fast_", "priority", true, at)...)
		}
		if tiers.Ultrafast {
			result.Prices = append(result.Prices, defaultTokenPrices(base, raw, "long_ultrafast_", "ultrafast", true, at)...)
		}
	}

	if len(base.ContextPrices) > 0 {
		start := 0
		for i := 0; i <= len(base.ContextPrices); i++ {
			var end *int
			if i < len(base.ContextPrices) {
				threshold := base.ContextPrices[i].Threshold
				end = &threshold
			}
			intervalPricing := base
			if i > 0 {
				intervalPricing = base.ContextTierPricing(base.ContextPrices[i-1].Pricing)
			}
			prices := defaultTokenPrices(intervalPricing, raw, "", "", false, at)
			bandTiers := pricing.DisplayServiceTiersAt(intervalPricing, at)
			if bandTiers.Fast {
				prices = append(prices, defaultTokenPrices(intervalPricing, raw, "fast_", "priority", false, at)...)
			}
			if bandTiers.Ultrafast {
				prices = append(prices, defaultTokenPrices(intervalPricing, raw, "ultrafast_", "ultrafast", false, at)...)
			}
			result.ContextIntervals = append(result.ContextIntervals, pricing.DefaultPriceInterval{MinTokens: start, MaxTokens: end, Prices: prices})
			if end != nil {
				start = *end
			}
		}
	}
	return result
}

// defaultTokenPrices returns token-unit display amounts from a non-nil
// normalized price record. raw supplies root presence and modality hints,
// prefix labels the returned keys, and tier selects service pricing at the
// supplied quote instant. Caller
// thresholds and synthetic token sums must fit int.
//
// For long-context quotes, synthetic input reaches the configured threshold
// and crosses an exclusive threshold by one extra token. Input cost is divided
// by the complete synthetic count before conversion to USD per million tokens.
// Optional cache/image buckets retain absent versus known-zero amounts using
// both calculated rates and raw presence hints.
func defaultTokenPrices(base *pricing.ModelPricing, raw *pricing.CatalogModelPricing, prefix, tier string, applyLongCtx bool, at time.Time) []pricing.DefaultPriceValue {
	prices := make([]pricing.DefaultPriceValue, 0, 7)
	add := func(key string, value float64, unit string) {
		prices = append(prices, pricing.DefaultPriceValue{Key: key, Value: &value, Unit: unit})
	}
	// Synthetic input selects the long-context tier before other bucket quotes;
	// an exclusive threshold needs an extra token so the displayed rates exercise
	// that increased-price rule.
	gate := 0
	if applyLongCtx && base.LongContextInputThreshold > 0 {
		gate = base.LongContextInputThreshold
		if !base.LongContextThresholdInclusive {
			gate++
		}
	}
	quote := func(tokens pricing.UsageTokens) *pricing.CostBreakdown {
		tokens.InputTokens += gate
		return pricing.ComputeTokenBreakdownAt(base, tokens, 1, tier, applyLongCtx, at)
	}
	perMTok := func(cost float64, tokens int) float64 {
		// Average the synthetic input charge before million-token display
		// conversion.
		return cost / float64(tokens) * 1e6
	}
	addOptional := func(key string, value float64, applicable bool) {
		if applicable {
			// Display the single-token amount in million-token units.
			add(prefix+key, value*1e6, "USD/MTok")
		} else {
			// An unavailable optional bucket retains a nil Value in JSON,
			// distinguishing missing amounts from explicit zero prices in administrator
			// display.
			prices = append(prices, pricing.DefaultPriceValue{Key: prefix + key, Unit: "USD/MTok"})
		}
	}
	add(prefix+"input", perMTok(quote(pricing.UsageTokens{InputTokens: 1}).InputCost, 1+gate), "USD/MTok")
	// Output display uses the same million-token amount unit.
	addOptional("output", quote(pricing.UsageTokens{OutputTokens: 1}).OutputCost, raw == nil || raw.OutputPricePresent || base.OutputPricePerToken > 0)
	readPresent := base.CacheReadPricePerToken > 0 || raw != nil && raw.CacheReadPricePresent
	writePresent := base.CacheCreationPricePerToken > 0 || base.SupportsCacheBreakdown || raw != nil && raw.CacheCreationPricePresent
	addOptional("cache_read", quote(pricing.UsageTokens{CacheReadTokens: 1}).CacheReadCost, readPresent)
	addOptional("cache_write", quote(pricing.UsageTokens{CacheCreationTokens: 1, CacheCreation5mTokens: 1}).CacheCreationCost, writePresent)
	addOptional("cache_write_1h", quote(pricing.UsageTokens{CacheCreationTokens: 1, CacheCreation1hTokens: 1}).CacheCreationCost, base.SupportsCacheBreakdown)
	if base.CacheCreation30mPrice != nil || base.CacheCreation12hPrice != nil {
		addOptional("cache_write_30m", quote(pricing.UsageTokens{CacheCreationTokens: 1, CacheCreation30mTokens: new(1), CacheCreation12hTokens: new(0)}).CacheCreationCost, true)
		addOptional("cache_write_12h", quote(pricing.UsageTokens{CacheCreationTokens: 1, CacheCreation30mTokens: new(0), CacheCreation12hTokens: new(1)}).CacheCreationCost, true)
	}
	addOptional("image_input", quote(pricing.UsageTokens{InputTokens: 1, ImageInputTokens: 1}).ImageInputCost, base.ImageInputPricePerToken > 0 || raw != nil && (raw.SupportsVision || raw.ImageInputPricePresent))
	if raw != nil && raw.ImageCacheReadPricePresent {
		addOptional("image_cache_read", quote(pricing.UsageTokens{CacheReadTokens: 1, ImageCacheReadTokens: 1}).CacheReadCost, true)
	}
	addOptional("image_output", quote(pricing.UsageTokens{OutputTokens: 1, ImageOutputTokens: 1}).ImageOutputCost, base.ImageOutputPricePerToken > 0 || raw != nil && raw.ImageOutputPricePresent)
	return prices
}
