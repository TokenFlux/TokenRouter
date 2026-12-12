package pricing

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// calculate.go calculates usage charges and builds display prices from
// resolved pricing.
// Token amounts depend on the selected context range, service tier, cache
// detail, and reported image subsets. A request can contain overlapping
// representations, such as image input inside aggregate input or TTL details
// inside cache creation, so adding every reported count independently would
// charge those tokens twice.
//
// ComputeTokenBreakdown chooses the applicable price record and splits the
// overlapping image counts before totaling USD component amounts. Catalog tiers
// or eligible built-in multipliers price the whole usage, while configured
// intervals suppress those built-in rules. Display construction uses the same
// price selection inputs and preserves unpriced gaps rather than flattening
// them into free ranges. Time and effort factors are applied to token costs
// separately from request or media-unit charging.

// These OpenAI wire labels identify Fast service tiers for billing consumers;
// priority is used when querying the calculated Fast display view.
const (
	OpenAIFastTierPriority  = openai.ServiceTierPriority  // priority service-tier wire label
	OpenAIFastTierUltrafast = openai.ServiceTierUltrafast // ultrafast service-tier wire label
)

// ErrModelPricingUnavailable lets callers identify that the chosen model or
// requested pricing bucket has no usable amount available.
var ErrModelPricingUnavailable = errors.New("pricing not found")

// ResolvedTokenPriceRange contains one positive context range and its effective
// token prices. Nil pricing retains a missing-price gap for uniformity checks,
// while minTokens and maxTokens use the same excluded-lower, included-upper
// ranges as interval selection.
type ResolvedTokenPriceRange struct {
	minTokens int // excluded lower context-token endpoint
	// maxTokens is the included upper endpoint, with nil denoting an unbounded
	// range. Range construction can retain a configured interval's endpoint
	// storage.
	maxTokens *int // included upper context-token endpoint
	// pricing is nil for an unavailable range, including a gap lacking default
	// prices. Uniform display checks keep that absence distinct from a free
	// amount.
	pricing *ModelPricing // effective token-price range record
}

// NormalizeBillingServiceTier trims surrounding whitespace and lowercases the
// supplied tier.
func NormalizeBillingServiceTier(serviceTier string) string {
	return strings.ToLower(strings.TrimSpace(serviceTier))
}

// UsePriorityServiceTierPricing reports whether this request selects catalog
// priority amounts. The normalized tier must be priority or fast, and either
// Fast multiplier pointer disables this path, including a pointer to zero.
//
// At least one priority presence flag or positive legacy priority amount
// enables selection. Presence flags retain explicit free buckets; an individual
// bucket with neither presence nor a positive amount continues to use its
// standard price during calculation.
func UsePriorityServiceTierPricing(serviceTier string, pricing *ModelPricing) bool {
	if pricing == nil {
		return false
	}
	tier := NormalizeBillingServiceTier(serviceTier)
	if tier != "priority" && tier != "fast" {
		return false
	}
	if pricing.FastModeMultiplier != nil || pricing.FastMultiplier != nil {
		return false
	}
	return pricing.PriorityInputPresent || pricing.PriorityOutputPresent || pricing.PriorityCacheReadPresent || pricing.PriorityCacheWritePresent || pricing.InputPricePerTokenPriority > 0 || pricing.OutputPricePerTokenPriority > 0 ||
		pricing.CacheCreationPricePerTokenPriority > 0 || pricing.CacheReadPricePerTokenPriority > 0
}

// NormalizedFastModeMultiplier returns a Fast factor and whether it was
// configured. FastModeMultiplier takes precedence over FastMultiplier. Nil
// pricing or absent pointers yield one with false; a supplied negative value
// yields zero with true. Callers validate finiteness.
func NormalizedFastModeMultiplier(pricing *ModelPricing) (float64, bool) {
	if pricing == nil {
		return 1, false
	}
	configured := pricing.FastModeMultiplier
	if configured == nil {
		configured = pricing.FastMultiplier
	}
	if configured == nil {
		return 1, false
	}
	// Keep the configured factor present after clamping so negative cached values
	// cannot reactivate catalog priority amounts through an absent-factor path.
	if *configured < 0 {
		return 0, true
	}
	return *configured, true
}

// ConfiguredServiceTierMultiplier returns the configured Fast or Ultrafast
// factor for serviceTier. Priority and fast use NormalizedFastModeMultiplier;
// ultrafast reads UltrafastMultiplier directly. Absent settings and other tiers
// return one, and callers validate supplied factors.
func ConfiguredServiceTierMultiplier(serviceTier string, pricing *ModelPricing) float64 {
	if pricing != nil {
		switch NormalizeBillingServiceTier(serviceTier) {
		case "priority", "fast":
			if multiplier, configured := NormalizedFastModeMultiplier(pricing); configured {
				return multiplier
			}
		case "ultrafast":
			if pricing.UltrafastMultiplier != nil {
				return *pricing.UltrafastMultiplier
			}
		}
	}
	return 1
}

// ApplyConfigFastModeMultiplier copies the selected card Fast factor into
// pricing. FastMultiplier takes precedence over the legacy FastModeMultiplier,
// negative values become zero, and both resolved pointer fields share the newly
// allocated factor. Nil inputs leave pricing unchanged.
func ApplyConfigFastModeMultiplier(pricing *ModelPricing, configPricing *ModelPricingEntry) {
	if pricing == nil || configPricing == nil {
		return
	}
	multiplierPtr := configPricing.FastMultiplier
	if multiplierPtr == nil {
		multiplierPtr = configPricing.FastModeMultiplier
	}
	if multiplierPtr == nil {
		return
	}
	multiplier := *multiplierPtr
	// Store a zero factor for a negative card amount while keeping its presence,
	// so later tier selection continues to use the configured Fast path.
	if multiplier < 0 {
		multiplier = 0
	}
	pricing.FastModeMultiplier = &multiplier
	pricing.FastMultiplier = &multiplier
}

// ApplyConfigUltrafastMultiplier copies a supplied card Ultrafast factor into
// pricing. Nil inputs or an omitted factor leave pricing unchanged; a negative
// factor becomes zero. The resolved field receives separate value storage.
func ApplyConfigUltrafastMultiplier(pricing *ModelPricing, configPricing *ModelPricingEntry) {
	if pricing == nil || configPricing == nil || configPricing.UltrafastMultiplier == nil {
		return
	}
	multiplier := *configPricing.UltrafastMultiplier
	// Keep the supplied Ultrafast factor present while clamping so later
	// ultrafast calculation remains a configured free path.
	if multiplier < 0 {
		multiplier = 0
	}
	pricing.UltrafastMultiplier = &multiplier
}

// ApplyCostBreakdownMultiplier scales all six component costs and both totals
// in place. Nil breakdowns and a factor of one are unchanged. Callers validate
// the factor; BillingMode and LongContextBillingApplied retain their existing
// values.
func ApplyCostBreakdownMultiplier(cost *CostBreakdown, multiplier float64) {
	if cost == nil || multiplier == 1 {
		return
	}
	cost.InputCost *= multiplier
	cost.ImageInputCost *= multiplier
	cost.OutputCost *= multiplier
	cost.ImageOutputCost *= multiplier
	cost.CacheCreationCost *= multiplier
	if cost.CacheWrite != nil {
		cost.CacheWrite.Cost *= multiplier
	}
	cost.CacheReadCost *= multiplier
	cost.TotalCost *= multiplier
	cost.ActualCost *= multiplier
}

// MaxReasoningEffortBillingMultiplier returns a positive configured factor for
// normalized max effort. Other efforts, absent pricing, absent factors, and
// nonpositive factors return one. The model argument does not participate in
// selection, and callers validate finiteness.
func MaxReasoningEffortBillingMultiplier(model, effort string, pricing *ModelPricing) float64 {
	if protocol.NormalizeClaudeOutputEffort(effort) == nil || !strings.EqualFold(strings.TrimSpace(effort), "max") {
		return 1
	}
	if pricing != nil && pricing.MaxReasoningEffortMultiplier != nil && *pricing.MaxReasoningEffortMultiplier > 0 {
		return *pricing.MaxReasoningEffortMultiplier
	}
	return 1
}

// ConfigTierOverridePrice derives a priority amount from a replaced standard
// amount. Both catalog amounts must be positive to supply a tier-to-standard
// ratio. Otherwise the result is zero, including when the standard amount is
// free or absent.
//
// The configured standard amount is multiplied by that ratio, so an explicit
// free override also produces a free priority amount. Callers retain presence
// information separately and supply finite validated amounts.
func ConfigTierOverridePrice(baseStandard, baseTier, configStandard float64) float64 {
	if baseStandard > 0 && baseTier > 0 {
		return configStandard * (baseTier / baseStandard)
	}
	return 0
}

// ApplyConfigTokenPriceOverrides replaces supplied text and cache defaults
// throughout pricing. It allocates new context-tier records before recursion,
// so scalar overrides do not mutate the supplied tier records. Callers supply
// non-nil tier prices and validated card amounts; nil top-level inputs are
// ignored.
//
// Omitted text and cache buckets retain their selected base values, while
// replaced standard buckets derive priority amounts from the previous ratio. A
// cache-write override covers both TTLs unless a separate hourly amount is
// supplied. Each tier uses its text input rate for omitted image input.
// Explicit zero image input and omitted image output are free.
func ApplyConfigTokenPriceOverrides(pricing *ModelPricing, configPricing *ModelPricingEntry) {
	if pricing == nil || configPricing == nil {
		return
	}
	// Context tiers hold independent absolute amounts; copy each tier record
	// before applying card defaults so omitted buckets retain that tier's own
	// catalog values.
	if len(pricing.ContextPrices) > 0 {
		tiers := make([]ContextModelPrice, len(pricing.ContextPrices))
		for i, tier := range pricing.ContextPrices {
			value := *tier.Pricing
			ApplyConfigTokenPriceOverrides(&value, configPricing)
			tiers[i] = ContextModelPrice{Threshold: tier.Threshold, Pricing: &value}
		}
		pricing.ContextPrices = tiers
	}
	if configPricing.InputPrice != nil {
		priority := ConfigTierOverridePrice(pricing.InputPricePerToken, pricing.InputPricePerTokenPriority, *configPricing.InputPrice)
		pricing.InputPricePerToken = *configPricing.InputPrice
		pricing.InputPricePerTokenPriority = priority
	}
	if configPricing.OutputPrice != nil {
		priority := ConfigTierOverridePrice(pricing.OutputPricePerToken, pricing.OutputPricePerTokenPriority, *configPricing.OutputPrice)
		pricing.OutputPricePerToken = *configPricing.OutputPrice
		pricing.OutputPricePerTokenPriority = priority
	}
	applyCacheWriteCardOverrides(
		pricing,
		configPricing.CacheWritePrice,
		configPricing.CacheWrite5mPrice,
		configPricing.CacheWrite1hPrice,
		configPricing.CacheWrite30mPrice,
		configPricing.CacheWrite12hPrice,
	)
	if configPricing.CacheReadPrice != nil {
		priority := ConfigTierOverridePrice(pricing.CacheReadPricePerToken, pricing.CacheReadPricePerTokenPriority, *configPricing.CacheReadPrice)
		pricing.CacheReadPricePerToken = *configPricing.CacheReadPrice
		// A manual aggregate cache price also owns the image subset; retaining the
		// catalog image rate would partially bypass this administrator override.
		pricing.ImageCacheReadPriceExplicit = false
		pricing.CacheReadPricePerTokenPriority = priority
	}
	applyConfigImagePriceOverrides(pricing, configPricing)
	retainFixedCalendarRates(pricing, configPricing)
}

// CalculateTokenCost prices reported usage with the matching configured context
// interval. Context counts input, cache creation, and cache reads; callers
// supply a non-nil resolved record, valid counts whose sum fits int, and finite
// amounts. Missing effective pricing returns ErrModelPricingUnavailable.
//
// Configured intervals suppress built-in long-context charging.
// ComputeTokenBreakdown selects the service tier and applies the user rate;
// catalog time rules then apply only for catalog-source resolution. Card time
// rules use their separate instant and location, and final max effort scales
// the resulting components and totals.
func CalculateTokenCost(resolved *ResolvedPricing, input CostInput) (*CostBreakdown, error) {
	totalContext := input.Tokens.InputTokens + EffectiveCacheWriteTotal(input.Tokens) + input.Tokens.CacheReadTokens

	pricing := GetIntervalPricing(resolved, totalContext)
	if pricing == nil {
		return nil, fmt.Errorf("no pricing available for model: %s: %w", input.Model, ErrModelPricingUnavailable)
	}

	// A nonempty configured interval list owns context pricing even for unmatched
	// ranges, so built-in thresholds are suppressed while defaults handle those
	// gaps.
	applyLongCtx := len(resolved.Intervals) == 0 && resolved.LongContextPricingEnabled

	at := input.PricingAt
	if at.IsZero() {
		at = input.ModelPricingAt
	}
	breakdown := ComputeTokenBreakdownAtWithFamily(pricing, input.Tokens, input.RateMultiplier, input.ServiceTier, applyLongCtx, at, input.DefaultCacheWriteFamily)
	if resolved.Source == PricingSourceCatalog && pricing.TimePricing != nil {
		ApplyCostBreakdownMultiplier(breakdown, pricing.TimePricing.MultiplierAt(input.ModelPricingAt, input.ModelTimeLocation))
	}
	ApplyCostBreakdownMultiplier(breakdown, ResolvedTimeMultiplier(resolved, input.PricingAt, input.TimePricingLocation))
	ApplyCostBreakdownMultiplier(breakdown, MaxReasoningEffortBillingMultiplier(input.Model, input.ReasoningEffort, pricing))
	return breakdown, nil
}

// ComputeTokenBreakdown returns token component costs and a rate-scaled total.
// Callers supply non-nil prices, nonnegative counts whose context sums fit int,
// and finite amounts. Context tiers are ordered by ascending threshold with
// non-nil prices; the last exceeded tier prices the entire usage.
//
// A configured Fast factor scales standard buckets; otherwise available
// priority buckets replace their standard counterparts. Built-in long-context
// multipliers apply when enabled and eligible, with input-side scaling also
// passed to cache creation. Absolute context tiers inherit the base
// service-tier modifiers before recursive calculation.
//
// Image input is split from InputTokens and capped there; image output is
// charged separately while text output is reduced to at least zero. Cache
// creation is partitioned into billed TTL buckets by SettleCacheWrite. Negative
// user rates become zero, and LongContextBillingApplied records an increase over
// the corresponding base-rate charge.
func ComputeTokenBreakdown(
	pricing *ModelPricing, tokens UsageTokens,
	rateMultiplier float64, serviceTier string,
	applyLongCtx bool,
) *CostBreakdown {
	return ComputeTokenBreakdownAt(pricing, tokens, rateMultiplier, serviceTier, applyLongCtx, time.Now())
}

// ComputeTokenBreakdownAt selects context and dated service pricing before
// splitting the input and cache buckets. A selected directory tier transforms
// rates once and leaves no legacy tier adjustment to apply again. Both sides
// of long-context comparisons use the same request time.
func ComputeTokenBreakdownAt(pricing *ModelPricing, tokens UsageTokens, rateMultiplier float64, serviceTier string, applyLongCtx bool, at time.Time) *CostBreakdown {
	return ComputeTokenBreakdownAtWithFamily(pricing, tokens, rateMultiplier, serviceTier, applyLongCtx, at, "")
}

// ComputeTokenBreakdownAtWithFamily prices the same usage as ComputeTokenBreakdownAt
// and passes the caller's fallback cache-write family to SettleCacheWrite.
// The selected context and service tier determine the text rate before any
// unpriced image input inherits it.
//
// Only uncached image tokens split out of ordinary input. A free image rate
// still removes that subset from the text charge, while reported image cache
// hits remain subject to cache pricing.
func ComputeTokenBreakdownAtWithFamily(
	pricing *ModelPricing,
	tokens UsageTokens,
	rateMultiplier float64,
	serviceTier string,
	applyLongCtx bool,
	at time.Time,
	defaultFamily CacheWriteFamily,
) *CostBreakdown {
	if applyLongCtx && len(pricing.ContextPrices) > 0 {
		input := tokens.InputTokens + tokens.CacheReadTokens + EffectiveCacheWriteTotal(tokens)
		selected := pricing
		for _, tier := range pricing.ContextPrices {
			if input > tier.Threshold {
				selected = tier.Pricing
			}
		}
		// The absolute tier supplies bucket amounts, while the base keeps current
		// Fast, Ultrafast, and effort choices. Copy that selected tier before
		// recursive calculation and comparison with the base charge.
		if selected != pricing {
			value := pricing.ContextTierPricing(selected)
			cost := ComputeTokenBreakdownAtWithFamily(value, tokens, rateMultiplier, serviceTier, false, at, defaultFamily)
			cost.LongContextBillingApplied = cost.ActualCost > ComputeTokenBreakdownAtWithFamily(pricing, tokens, rateMultiplier, serviceTier, false, at, defaultFamily).ActualCost
			return cost
		}
	}
	// A negative user rate would reverse a positive token charge; normalize that
	// rate to zero while retaining the calculated base component costs.
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}

	baselinePricing, baselineTier := pricing, serviceTier
	if selected, ok := catalogServiceTierPricing(pricing, serviceTier, at); ok {
		pricing, serviceTier = selected, ""
	}
	pricing = applyCatalogCalendarPricing(pricing, at)
	inputPrice := pricing.InputPricePerToken
	outputPrice := pricing.OutputPricePerToken
	cacheReadPrice := pricing.CacheReadPricePerToken
	cacheCreationPrice := pricing.CacheCreationPricePerToken
	cacheCreationMultiplier := 1.0
	imageCacheMultiplier := 1.0
	tierMultiplier := 1.0

	tier := NormalizeBillingServiceTier(serviceTier)
	if tier == "priority" || tier == "fast" {
		if fastMultiplier, configured := NormalizedFastModeMultiplier(pricing); configured {
			// A configured Fast factor scales standard amounts as one selected path;
			// applying catalog priority amounts too would charge two service-tier
			// adjustments.
			tierMultiplier = fastMultiplier
		} else if UsePriorityServiceTierPricing(serviceTier, pricing) {
			if pricing.InputPricePerTokenPriority > 0 || pricing.PriorityInputPresent {
				inputPrice = pricing.InputPricePerTokenPriority
			}
			if pricing.OutputPricePerTokenPriority > 0 || pricing.PriorityOutputPresent {
				outputPrice = pricing.OutputPricePerTokenPriority
			}
			if pricing.CacheReadPricePerTokenPriority > 0 || pricing.PriorityCacheReadPresent {
				cacheReadPrice = pricing.CacheReadPricePerTokenPriority
			}
			if pricing.CacheCreationPricePerTokenPriority > 0 || pricing.PriorityCacheWritePresent {
				cacheCreationPrice = pricing.CacheCreationPricePerTokenPriority
			}
		} else {
			tierMultiplier = ConfiguredServiceTierMultiplier(serviceTier, pricing)
		}
	} else {
		tierMultiplier = ConfiguredServiceTierMultiplier(serviceTier, pricing)
	}

	longContextPricingEligible := applyLongCtx && ShouldApplySessionLongContextPricing(tokens, pricing)
	var baselineCost *CostBreakdown
	if longContextPricingEligible {
		baselineCost = ComputeTokenBreakdownAtWithFamily(baselinePricing, tokens, rateMultiplier, baselineTier, false, at, defaultFamily)
		// A partial long-context rule can supply one side alone; using a unit factor
		// for the other side retains its selected standard or priority amount.
		longContextInputMultiplier := LongContextMultiplierOrOne(pricing.LongContextInputMultiplier)
		inputPrice *= longContextInputMultiplier
		outputPrice *= LongContextMultiplierOrOne(pricing.LongContextOutputMultiplier)
		// Cache-read usage participates in the input-context threshold and receives
		// the selected input factor, so cached input follows that same long-context
		// amount rule.
		cacheReadPrice *= longContextInputMultiplier
		imageCacheMultiplier = longContextInputMultiplier
		// SettleCacheWrite selects default or TTL rates from pricing directly; pass
		// the input factor separately so whichever cache rate is chosen receives the
		// long-context adjustment.
		cacheCreationMultiplier = longContextInputMultiplier
	}

	bd := &CostBreakdown{}
	imageInputPrice := pricing.ImageInputPricePerToken
	// Defer inheritance until the text rate includes priority and context
	// adjustments. An explicit zero already prices the entire image subset.
	if imageInputPrice == 0 && !pricing.ImageInputPriceExplicit {
		imageInputPrice = inputPrice
	}
	bd.InputCost, bd.ImageInputCost = tokens.inputCosts(inputPrice, imageInputPrice)

	// Keep text and image output in distinct recorded buckets; remove the image
	// count from aggregate output and cap the remaining text count at zero.
	textOutputTokens := max(tokens.OutputTokens-tokens.ImageOutputTokens, 0)
	bd.OutputCost = float64(textOutputTokens) * outputPrice

	// Image output has its own amount and presence marker; an omitted zero amount
	// can inherit text pricing, while an explicitly present zero remains free.
	if tokens.ImageOutputTokens > 0 {
		imgPrice := pricing.ImageOutputPricePerToken
		if imgPrice == 0 && !pricing.ImageOutputPriceExplicit {
			imgPrice = outputPrice
		}
		bd.ImageOutputCost = float64(tokens.ImageOutputTokens) * imgPrice
	}

	// When priority cache creation is present and standard pricing is positive,
	// its ratio scales every TTL and fallback rate once, so reset the base
	// fallback parameter to standard before calling SettleCacheWrite.
	if UsePriorityServiceTierPricing(serviceTier, pricing) &&
		(pricing.SupportsCacheBreakdown || pricing.CacheCreation5mPriceExplicit || pricing.CacheCreation30mPrice != nil || pricing.CacheCreation12hPrice != nil) &&
		pricing.CacheCreationPricePerToken > 0 && (pricing.PriorityCacheWritePresent || pricing.CacheCreationPricePerTokenPriority > 0) {
		cacheCreationMultiplier *= cacheCreationPrice / pricing.CacheCreationPricePerToken
		cacheCreationPrice = pricing.CacheCreationPricePerToken
	}
	cacheSettlement := SettleCacheWrite(modelCacheWriteRates(pricing, cacheCreationPrice), tokens, defaultFamily, cacheCreationMultiplier)
	bd.CacheCreationCost = cacheSettlement.Cost
	bd.CacheWrite = &cacheSettlement

	imageCached := min(max(tokens.ImageCacheReadTokens, 0), max(tokens.CacheReadTokens, 0))
	imageCachePrice := cacheReadPrice
	if pricing.ImageCacheReadPriceExplicit {
		imageCachePrice = pricing.ImageCacheReadPricePerToken * imageCacheMultiplier
	}
	bd.CacheReadCost = float64(tokens.CacheReadTokens-imageCached)*cacheReadPrice + float64(imageCached)*imageCachePrice

	if tierMultiplier != 1.0 {
		bd.InputCost *= tierMultiplier
		bd.ImageInputCost *= tierMultiplier
		bd.OutputCost *= tierMultiplier
		bd.ImageOutputCost *= tierMultiplier
		bd.CacheCreationCost *= tierMultiplier
		bd.CacheWrite.Cost *= tierMultiplier
		bd.CacheReadCost *= tierMultiplier
	}

	bd.TotalCost = bd.InputCost + bd.ImageInputCost + bd.OutputCost + bd.ImageOutputCost +
		bd.CacheCreationCost + bd.CacheReadCost
	bd.ActualCost = bd.TotalCost * rateMultiplier
	bd.LongContextBillingApplied = baselineCost != nil && bd.ActualCost > baselineCost.ActualCost

	return bd
}

// inputCosts returns separate text and image charges at the selected
// per-token rates. InputTokens already excludes cache hits. ImageInputTokens
// can include cached images, so only its uncached portion is eligible for
// the image rate.
//
// For example, with ten ordinary inputs, eight images and two image cache
// hits, six inputs use the image rate and four use the text rate. The
// caller charges the two cache hits separately.
func (tokens UsageTokens) inputCosts(textRate, imageRate float64) (textCost, imageCost float64) {
	// Cap the image subset at ordinary input so excessive modality counts
	// cannot produce a negative text charge or additional billable tokens.
	images := min(tokens.InputTokens, max(tokens.ImageInputTokens-tokens.ImageCacheReadTokens, 0))
	text := tokens.InputTokens - images
	return float64(text) * textRate, float64(images) * imageRate
}

// ComputeCacheCreationCost returns cache-creation cost from SettleCacheWrite
// with multiplier applied to the selected rates. Callers supply non-nil pricing
// and finite amounts and factors.
func ComputeCacheCreationCost(pricing *ModelPricing, tokens UsageTokens, price, multiplier float64) float64 {
	return SettleCacheWrite(modelCacheWriteRates(pricing, price), tokens, "", multiplier).Cost
}

// CalculatePerRequestCost returns a unit-priced total for requests or media
// usage. Positive UsageUnits takes precedence over RequestCount; otherwise a
// nonpositive count becomes one. Callers provide non-nil resolution, finite
// rates, and token counts whose context sum fits int.
//
// Label selection precedes unlabeled context intervals and the explicit
// default. Context is supplied here, so request tiers can vary with actual
// input and cache usage. An unavailable price returns
// ErrModelPricingUnavailable; an explicit zero remains available. This helper
// multiplies the rate as supplied, while CalculateCost performs negative-rate
// normalization.
func CalculatePerRequestCost(resolved *ResolvedPricing, input CostInput) (*CostBreakdown, error) {
	units := input.UsageUnits
	if units <= 0 {
		count := input.RequestCount
		if count <= 0 {
			count = 1
		}
		units = float64(count)
	}

	cacheTotal := EffectiveCacheWriteTotal(input.Tokens)
	totalContext := input.Tokens.InputTokens + cacheTotal + input.Tokens.CacheReadTokens
	unitPrice, found := ResolveRequestUnitPrice(resolved, input.SizeTier, &totalContext)
	if !found {
		return nil, fmt.Errorf("%w for request price: %s", ErrModelPricingUnavailable, input.Model)
	}

	totalCost := unitPrice * units
	actualCost := totalCost * input.RateMultiplier

	out := &CostBreakdown{
		TotalCost:  totalCost,
		ActualCost: actualCost,
	}
	if cacheTotal > 0 || input.Tokens.CacheCreationTokens < 0 ||
		input.Tokens.CacheCreation5mTokens != 0 || input.Tokens.CacheCreation1hTokens != 0 ||
		input.Tokens.CacheCreation30mTokens != nil || input.Tokens.CacheCreation12hTokens != nil {
		settlement := SettleCacheWrite(CacheWriteRates{}, input.Tokens, input.DefaultCacheWriteFamily, 0)
		out.CacheWrite = &settlement
	}
	return out, nil
}

// LongContextMultiplierOrOne returns a positive multiplier or the unit factor.
// Nonpositive values select one so an omitted long-context input or output
// factor leaves its corresponding base prices chargeable. Callers validate
// finiteness.
func LongContextMultiplierOrOne(multiplier float64) float64 {
	if multiplier <= 0 {
		return 1
	}
	return multiplier
}

// ShouldApplySessionLongContextPricing reports eligibility for a built-in
// multiplier tier. Pricing needs a positive threshold and at least one input or
// output factor above one. Callers supply nonnegative usage whose
// input-plus-cache sum fits int.
//
// Eligibility counts InputTokens, CacheCreationTokens, and CacheReadTokens,
// excluding output and duplicate image subsets. Inclusive thresholds admit the
// threshold itself; other thresholds require a larger total. Absolute catalog
// context tiers are selected separately by ComputeTokenBreakdown.
func ShouldApplySessionLongContextPricing(tokens UsageTokens, pricing *ModelPricing) bool {
	if pricing == nil || pricing.LongContextInputThreshold <= 0 {
		return false
	}
	if pricing.LongContextInputMultiplier <= 1 && pricing.LongContextOutputMultiplier <= 1 {
		return false
	}
	totalInputTokens := tokens.InputTokens + EffectiveCacheWriteTotal(tokens) + tokens.CacheReadTokens
	if pricing.LongContextThresholdInclusive {
		return totalInputTokens >= pricing.LongContextInputThreshold
	}
	return totalInputTokens > pricing.LongContextInputThreshold
}

// DisplayPricingFromResolved uses the current time for all service and calendar
// rules in one quote. The supplied prices and resulting display use the same
// availability and ownership rules as DisplayPricingFromResolvedAt.
func DisplayPricingFromResolved(model string, rateMultiplier float64, resolved *ResolvedPricing) (ModelDisplayPricing, bool) {
	return DisplayPricingFromResolvedAt(model, rateMultiplier, resolved, time.Now())
}

// DisplayPricingFromResolvedAt returns a priced display snapshot and whether it
// is usable. Token mode tries one complete uniform price first, then separate
// priced intervals; disabled built-in context rules are removed from the
// displayed base copy. Unpriced gaps are omitted, and configured effort and
// valid time rules are attached separately.
//
// Image and per-request displays require configuration-source prices. Image
// mode and per-request cards carrying 1K, 2K, or 4K dimension tiers quote fixed
// image dimensions; other per-request cards quote labeled units and uniform
// default request amounts. Video mode exposes configured per-second labels and
// its optional default; unsupported modes return false. Callers supply a finite
// rate already normalized for display.
func DisplayPricingFromResolvedAt(model string, rateMultiplier float64, resolved *ResolvedPricing, at time.Time) (ModelDisplayPricing, bool) {
	if resolved == nil {
		return ModelDisplayPricing{}, false
	}

	switch resolved.Mode {
	case BillingModeVideo:
		return BuildVideoDisplayPricing(resolved, nil, rateMultiplier)
	case BillingModeToken:
		pricing := ResolvedDisplayTokenPricing(resolved, at)
		if pricing != nil && !resolved.LongContextPricingEnabled {
			pricing = WithoutLongContextDisplayPricing(pricing)
		}
		if pricing != nil && (HasAnyDisplayTokenPricing(pricing) || resolved.HasEffectiveOverridePricing()) {
			return withTokenDisplayModifiers(BuildTokenDisplayPricingAt(pricing, rateMultiplier, at), resolved), true
		}
		intervals := ResolvedDisplayPricingIntervals(resolved, rateMultiplier, at)
		if len(intervals) > 0 {
			return withTokenDisplayModifiers(BuildTokenIntervalDisplayPricing(intervals), resolved), true
		}
		return ModelDisplayPricing{}, false
	case BillingModeImage:
		if resolved.Source != PricingSourceConfig {
			return ModelDisplayPricing{}, false
		}
		return buildConfiguredImageDisplayPricing(resolved, rateMultiplier)
	case BillingModePerRequest:
		if resolved.Source != PricingSourceConfig {
			return ModelDisplayPricing{}, false
		}
		// Cards whose labeled tiers consist solely of 1K, 2K, or 4K image dimensions
		// keep quoting image output sizes, while mixed or custom unit cards stay in
		// per_request display so non-image labels are never dropped.
		if isImageDimensionRequestCard(resolved.RequestTiers) {
			return buildConfiguredImageDisplayPricing(resolved, rateMultiplier)
		}
		return BuildPerRequestDisplayPricing(resolved, rateMultiplier)
	default:
		return ModelDisplayPricing{}, false
	}
}

// isImageDimensionRequestCard reports whether tiers contain at least one 1K,
// 2K, or 4K label and no other non-empty tier labels that image display would drop.
func isImageDimensionRequestCard(tiers []PricingInterval) bool {
	sizes := []string{"1K", "2K", "4K"}
	hasImageDimension := false
	for _, tier := range tiers {
		label := strings.TrimSpace(tier.TierLabel)
		if label == "" {
			continue
		}
		if !slices.ContainsFunc(sizes, func(size string) bool { return strings.EqualFold(label, size) }) {
			return false
		}
		hasImageDimension = true
	}
	return hasImageDimension
}

// HasExplicitImageTierLabel reports whether resolved carries an explicit
// RequestTiers entry whose classified image billing tier matches targetTier.
func HasExplicitImageTierLabel(resolved *ResolvedPricing, targetTier string) bool {
	if resolved == nil || strings.TrimSpace(targetTier) == "" {
		return false
	}
	for _, tier := range resolved.RequestTiers {
		if tier.PerRequestPrice == nil {
			continue
		}
		if cardTier, ok := ClassifyImageBillingTier(tier.TierLabel); ok && strings.EqualFold(cardTier, targetTier) {
			return true
		}
	}
	return false
}

// buildConfiguredImageDisplayPricing quotes configured 1K, 2K, 4K, and explicit
// 8K amounts from an image or dimension-labeled per-request card. Declared zero
// prices remain visible as free dimensions, while negative or nonfinite prices
// and rates are rejected.
func buildConfiguredImageDisplayPricing(resolved *ResolvedPricing, rateMultiplier float64) (ModelDisplayPricing, bool) {
	if resolved == nil || math.IsNaN(rateMultiplier) || math.IsInf(rateMultiplier, 0) {
		return ModelDisplayPricing{}, false
	}
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}
	result := ModelDisplayPricing{PricingMode: "image", PriceStatus: "priced"}
	prices := []*float64{&result.ImagePrice1K, &result.ImagePrice2K, &result.ImagePrice4K, &result.ImagePrice8K}
	sizes := []string{"1K", "2K", "4K"}
	if HasExplicitImageTierLabel(resolved, ImageBillingSize8K) {
		sizes = append(sizes, ImageBillingSize8K)
	}
	for i, size := range sizes {
		value, found := ConfiguredImageUnitPrice(resolved, size)
		if !found {
			continue
		}
		validated, err := ValidateImageUnitPrice(value)
		if err != nil {
			continue
		}
		scaled := validated * rateMultiplier
		if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
			continue
		}
		*prices[i] = scaled
		result.ImagePriceSizes = append(result.ImagePriceSizes, size)
	}
	return result, len(result.ImagePriceSizes) > 0
}

// BuildPerRequestDisplayPricing constructs a per_request display snapshot from
// configured unit tiers and uniform default request amounts.
//
// Labeled tiers appear in card order with the first case-insensitive match of
// each trimmed label winning so display matches GetRequestTierPriceValue. An
// explicit default price appears with Unit "request" whenever every unlabeled
// tier matches that default; context-varying unlabeled intervals omit the
// default row because no single fixed price holds across unknown contexts.
func BuildPerRequestDisplayPricing(resolved *ResolvedPricing, rateMultiplier float64) (ModelDisplayPricing, bool) {
	if resolved == nil || math.IsNaN(rateMultiplier) || math.IsInf(rateMultiplier, 0) {
		return ModelDisplayPricing{}, false
	}
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}
	units := make([]ModelDisplayRequestUnit, 0, len(resolved.RequestTiers)+1)
	seen := make(map[string]struct{}, len(resolved.RequestTiers)+1)
	for _, tier := range resolved.RequestTiers {
		if tier.PerRequestPrice == nil {
			continue
		}
		tierPrice := *tier.PerRequestPrice
		if math.IsNaN(tierPrice) || math.IsInf(tierPrice, 0) || tierPrice < 0 {
			continue
		}
		label := strings.TrimSpace(tier.TierLabel)
		if label == "" {
			continue
		}
		// Match GetRequestTierPriceValue's case-insensitive first-match lookup so
		// shadowed uppercase/lowercase duplicate labels are not displayed.
		labelKey := strings.ToLower(label)
		if _, duplicate := seen[labelKey]; duplicate {
			continue
		}
		scaled := tierPrice * rateMultiplier
		if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
			continue
		}
		seen[labelKey] = struct{}{}
		units = append(units, ModelDisplayRequestUnit{
			Label:      label,
			USDPerUnit: scaled,
		})
	}
	if defaultPrice, present := requestDisplayDefault(resolved); present && !math.IsNaN(defaultPrice) && !math.IsInf(defaultPrice, 0) && defaultPrice >= 0 {
		contextVarying := false
		for _, tier := range resolved.RequestTiers {
			if strings.TrimSpace(tier.TierLabel) != "" || tier.PerRequestPrice == nil {
				continue
			}
			tierPrice := *tier.PerRequestPrice
			if math.IsNaN(tierPrice) || math.IsInf(tierPrice, 0) || tierPrice < 0 || tierPrice != defaultPrice {
				contextVarying = true
			}
		}
		scaledDefault := defaultPrice * rateMultiplier
		if !contextVarying && !math.IsNaN(scaledDefault) && !math.IsInf(scaledDefault, 0) {
			units = append(units, ModelDisplayRequestUnit{
				Unit:       "request",
				USDPerUnit: scaledDefault,
			})
		}
	}
	if len(units) == 0 {
		return ModelDisplayPricing{}, false
	}
	return ModelDisplayPricing{
		PricingMode:  "per_request",
		PriceStatus:  "priced",
		RequestUnits: units,
	}, true
}

// requestDisplayDefault returns a card's explicit default per-request price and
// whether it was declared. Positive DefaultPerRequestPrice values also qualify
// alongside DefaultPerRequestPricePresent so display matches ResolveRequestUnitPrice.
func requestDisplayDefault(resolved *ResolvedPricing) (float64, bool) {
	if resolved == nil {
		return 0, false
	}
	if resolved.DefaultPerRequestPricePresent || resolved.DefaultPerRequestPrice > 0 {
		return resolved.DefaultPerRequestPrice, true
	}
	if resolved.ConfigPricing != nil && resolved.ConfigPricing.PerRequestPrice != nil {
		return *resolved.ConfigPricing.PerRequestPrice, true
	}
	return 0, false
}

// withTokenDisplayModifiers adds the base effort factor and card schedules with
// valid periods. It requires non-nil resolution, copies the positive non-unit
// effort amount, and clones nonempty card time rules after period validation.
// The billing facade loads the timezone; existing display collections keep
// their references.
func withTokenDisplayModifiers(display ModelDisplayPricing, resolved *ResolvedPricing) ModelDisplayPricing {
	if resolved.BasePricing != nil {
		multiplier := resolved.BasePricing.MaxReasoningEffortMultiplier
		if multiplier != nil && *multiplier > 0 && *multiplier != 1 {
			value := *multiplier
			display.MaxReasoningEffortMultiplier = &value
		}
	}
	if resolved.ConfigPricing != nil {
		config := resolved.ConfigPricing.TimePricing
		// Omit an invalid or empty schedule from display metadata while keeping the
		// available token amounts. Timezone loading remains separate from this
		// period-validity check.
		if config != nil && len(config.Periods) > 0 && ValidateTimePricingConfig(config) == nil {
			display.TimePricing = resolved.ConfigPricing.Clone().TimePricing
		}
	}
	return display
}

// WithoutLongContextDisplayPricing returns a shallow price copy with built-in
// context rules cleared. Nil input returns nil; amount fields retain their
// values. Remaining multiplier and time pointers stay shared and require stable
// source data.
func WithoutLongContextDisplayPricing(pricing *ModelPricing) *ModelPricing {
	if pricing == nil {
		return nil
	}
	cloned := *pricing
	cloned.LongContextInputThreshold = 0
	cloned.ContextPrices = nil
	cloned.LongContextInputMultiplier = 0
	cloned.LongContextOutputMultiplier = 0
	return &cloned
}

// ResolvedTokenPriceRanges builds positive context ranges around configured
// token intervals. Callers supply validated, nonoverlapping ranges. Nil
// resolution or absent intervals returns nil. It sorts a copied interval
// slice and fills gaps with available defaults, retaining nil
// pricing where a default is unavailable.
//
// The final unbounded interval ends construction; otherwise an unbounded
// default range follows the last endpoint. Each configured range uses the same
// inherited price conversion as settlement. Endpoint pointers and default-price
// references can remain shared with the resolved inputs, which callers keep
// stable during display construction.
func ResolvedTokenPriceRanges(resolved *ResolvedPricing) []ResolvedTokenPriceRange {
	if resolved == nil || len(resolved.Intervals) == 0 {
		return nil
	}
	intervals := append([]PricingInterval(nil), resolved.Intervals...)
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].MinTokens < intervals[j].MinTokens })
	ranges := make([]ResolvedTokenPriceRange, 0, len(intervals)*2+1)
	cursor := 0
	for i := range intervals {
		interval := &intervals[i]
		// A gap uses the available default with built-in tiers cleared; an absent
		// default remains nil so the display can retain unpriced context coverage.
		if interval.MinTokens > cursor {
			maxTokens := interval.MinTokens
			ranges = append(ranges, ResolvedTokenPriceRange{cursor, &maxTokens, WithoutLongContextDisplayPricing(resolved.tokenPricingForInterval(nil))})
		}
		ranges = append(ranges, ResolvedTokenPriceRange{interval.MinTokens, interval.MaxTokens, resolved.tokenPricingForInterval(interval)})
		if interval.MaxTokens == nil {
			return ranges
		}
		cursor = *interval.MaxTokens
	}
	// The remaining unbounded context uses the same available default, retaining
	// nil pricing when no default can cover usage beyond the last configured
	// interval.
	return append(ranges, ResolvedTokenPriceRange{cursor, nil, WithoutLongContextDisplayPricing(resolved.tokenPricingForInterval(nil))})
}

// ResolvedDisplayTokenPricing returns one token price when every positive range
// is equally priced. Absent intervals use available base pricing directly. With
// intervals, any unpriced gap or unequal displayed service-tier bucket
// prevents a uniform result.
//
// Comparison uses unit-rate display intervals, so separate TTL cache prices
// participate together with text and image buckets. The result is the first
// range's price reference and may remain shared with resolution; callers treat
// it as read-only or copy it before mutation.
func ResolvedDisplayTokenPricing(resolved *ResolvedPricing, at time.Time) *ModelPricing {
	if resolved == nil {
		return nil
	}
	if len(resolved.Intervals) == 0 {
		return resolved.tokenPricingForInterval(nil)
	}
	ranges := ResolvedTokenPriceRanges(resolved)
	pricing := ranges[0].pricing
	// A flat display promises one amount across every positive context; an
	// unpriced gap or unequal service-tier bucket prevents that promise from
	// covering all ranges.
	for _, priceRange := range ranges {
		if priceRange.pricing == nil || !SameDisplayTokenPricing(pricing, priceRange.pricing, at) {
			return nil
		}
	}
	return pricing
}

// ResolvedDisplayPricingIntervals converts available positive context ranges
// into display records. Unpriced ranges are omitted, retaining their absence
// rather than inventing zero prices. Amounts include rateMultiplier, and
// upper-endpoint pointers can remain shared with resolution.
func ResolvedDisplayPricingIntervals(resolved *ResolvedPricing, rateMultiplier float64, at time.Time) []ModelDisplayPricingInterval {
	var intervals []ModelDisplayPricingInterval
	for _, priceRange := range ResolvedTokenPriceRanges(resolved) {
		if priceRange.pricing != nil {
			intervals = append(intervals, ModelPricingDisplayInterval(priceRange.minTokens, priceRange.maxTokens, priceRange.pricing, rateMultiplier, at))
		}
	}
	return intervals
}

// PricingIntervalHasEffectiveTokenPricing reports whether any token amount
// pointer is supplied.
func PricingIntervalHasEffectiveTokenPricing(interval PricingInterval) bool {
	return interval.InputPrice != nil ||
		interval.OutputPrice != nil ||
		interval.CacheWritePrice != nil ||
		interval.CacheWrite5mPrice != nil || interval.CacheWrite1hPrice != nil || interval.CacheWrite30mPrice != nil || interval.CacheWrite12hPrice != nil ||
		interval.CacheReadPrice != nil
}

// SameDisplayTokenPricing compares all token rates visible at the quote instant.
// Two nil inputs are equal and one nil input differs. It compares unit-rate
// intervals, including displayed TTL cache rates, rather than their underlying
// metadata or context rules.
func SameDisplayTokenPricing(a *ModelPricing, b *ModelPricing, at time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	// Uniform ranges must agree across all displayed service tiers, so equality
	// includes their displayed TTL buckets and cannot hide a tier-specific
	// difference.
	return reflect.DeepEqual(ModelPricingDisplayInterval(0, nil, a, 1, at), ModelPricingDisplayInterval(0, nil, b, 1, at))
}

// BuildTokenDisplayPricing uses the current time for all service and calendar
// rules in one quote. The supplied prices and resulting display use the same
// availability and ownership rules as BuildTokenDisplayPricingAt.
func BuildTokenDisplayPricing(pricing *ModelPricing, rateMultiplier float64) ModelDisplayPricing {
	return BuildTokenDisplayPricingAt(pricing, rateMultiplier, time.Now())
}

// BuildTokenDisplayPricingAt returns active service-tier token amounts scaled by
// rateMultiplier. Built-in absolute tiers or eligible long-context multipliers
// produce interval display instead of flat amounts. Callers supply non-nil
// prices, valid ordered tier records, and a finite normalized rate.
func BuildTokenDisplayPricingAt(pricing *ModelPricing, rateMultiplier float64, at time.Time) ModelDisplayPricing {
	if intervals := longContextDisplayPricingIntervalsAt(pricing, rateMultiplier, at); len(intervals) > 0 {
		return BuildTokenIntervalDisplayPricing(intervals)
	}

	standard := applyCatalogCalendarPricing(pricing, at)
	cacheWritePrice, _ := CacheCreationDisplayPrices(standard)
	displayPricing := ModelDisplayPricing{
		PricingMode:              "token",
		PriceStatus:              "priced",
		InputPricePerToken:       standard.InputPricePerToken * rateMultiplier,
		ImageInputPricePerToken:  standard.ImageInputPricePerToken * rateMultiplier,
		OutputPricePerToken:      standard.OutputPricePerToken * rateMultiplier,
		CacheWritePricePerToken:  cacheWritePrice * rateMultiplier,
		CacheReadPricePerToken:   standard.CacheReadPricePerToken * rateMultiplier,
		ImageOutputPricePerToken: standard.ImageOutputPricePerToken * rateMultiplier,
	}
	displayPricing.CacheWrite5mPricePerToken, displayPricing.CacheWrite1hPricePerToken = displayClaudeWriteRates(standard, rateMultiplier)
	displayPricing.CacheWrite30mPricePerToken, displayPricing.CacheWrite12hPricePerToken = displayOpenAIWriteRates(standard, rateMultiplier)
	displayPricing.Ultrafast = displayServiceTierQuote(pricing, "ultrafast", rateMultiplier, at)
	if fastPricing, ok := selectFastModeDisplayPricing(pricing, at); ok {
		displayPricing.FastCacheWrite5mPricePerToken, displayPricing.FastCacheWrite1hPricePerToken = displayClaudeWriteRates(fastPricing, rateMultiplier)
		displayPricing.FastCacheWrite30mPricePerToken, displayPricing.FastCacheWrite12hPricePerToken = displayOpenAIWriteRates(fastPricing, rateMultiplier)
		displayPricing.FastInputPricePerToken = fastPricing.InputPricePerToken * rateMultiplier
		displayPricing.FastImageInputPricePerToken = fastPricing.ImageInputPricePerToken * rateMultiplier
		displayPricing.FastOutputPricePerToken = fastPricing.OutputPricePerToken * rateMultiplier
		fastCacheWritePrice, _ := CacheCreationDisplayPrices(fastPricing)
		displayPricing.FastCacheWritePricePerToken = fastCacheWritePrice * rateMultiplier
		displayPricing.FastCacheReadPricePerToken = fastPricing.CacheReadPricePerToken * rateMultiplier
		displayPricing.FastImageOutputPricePerToken = fastPricing.ImageOutputPricePerToken * rateMultiplier
	}
	return displayPricing
}

// CacheCreationDisplayPrices returns the short and hourly cache amounts shown
// in token price views. Nil pricing returns two zeros. The aggregate creation
// amount is the initial short price; breakdown support replaces it only when
// the stored 5m amount is positive.
//
// Breakdown support also controls whether the stored hourly amount is exposed;
// otherwise hourly display is zero. A zero 5m field therefore keeps the
// aggregate short amount, even when the hourly field is available. This helper
// selects display units while cost calculation separately normalizes reported
// usage details.
func CacheCreationDisplayPrices(pricing *ModelPricing) (float64, float64) {
	if pricing == nil {
		return 0, 0
	}
	short := pricing.CacheCreationPricePerToken
	// Keep aggregate short pricing when neither explicit 5m pricing nor positive
	// breakdown 5m pricing is present; the hourly field alone does not change it.
	if pricing.CacheCreation5mPriceExplicit || (pricing.SupportsCacheBreakdown && pricing.CacheCreation5mPrice > 0) {
		short = pricing.CacheCreation5mPrice
	}
	if !pricing.SupportsCacheBreakdown {
		return short, 0
	}
	return short, pricing.CacheCreation1hPrice
}

// LongContextDisplayPricingIntervals quotes built-in context bands at the
// current instant. A model with no absolute bands or eligible long-context
// multiplier returns an empty slice so the caller can display a flat rate.
func LongContextDisplayPricingIntervals(pricing *ModelPricing, rateMultiplier float64) []ModelDisplayPricingInterval {
	return longContextDisplayPricingIntervalsAt(pricing, rateMultiplier, time.Now())
}

// longContextDisplayPricingIntervalsAt builds displayed ranges for built-in
// catalog context pricing. Absolute tiers use their ordered thresholds and
// complete price records, with the final range unbounded. Base service-tier
// modifier pointers are applied to each selected tier's shallow copy.
//
// If no absolute tiers exist, an eligible positive threshold and increased
// multiplier produce base and long-context ranges. This multiplier path uses
// the stored threshold as the range endpoint; it does not shift inclusive
// thresholds here. Callers provide non-nil tier records and a finite normalized
// rate.
func longContextDisplayPricingIntervalsAt(pricing *ModelPricing, rateMultiplier float64, at time.Time) []ModelDisplayPricingInterval {
	if pricing != nil && len(pricing.ContextPrices) > 0 {
		var intervals []ModelDisplayPricingInterval
		start := 0
		current := pricing
		for _, tier := range pricing.ContextPrices {
			end := tier.Threshold
			intervals = append(intervals, ModelPricingDisplayInterval(start, &end, current, rateMultiplier, at))
			start, current = end, pricing.ContextTierPricing(tier.Pricing)
		}
		return append(intervals, ModelPricingDisplayInterval(start, nil, current, rateMultiplier, at))
	}
	if !HasLongContextDisplayPricing(pricing) {
		return nil
	}

	// Use the stored multiplier threshold as this display endpoint.
	maxTokens := pricing.LongContextInputThreshold
	baseInterval := ModelPricingDisplayInterval(0, &maxTokens, pricing, rateMultiplier, at)

	longContextPricing := ApplyLongContextDisplayMultipliers(pricing)
	longContextInterval := ModelPricingDisplayInterval(pricing.LongContextInputThreshold, nil, longContextPricing, rateMultiplier, at)

	return []ModelDisplayPricingInterval{baseInterval, longContextInterval}
}

// ContextTierPricing returns a copy of an absolute context band's token rates
// with the root model's effective service and reasoning multipliers. Callers
// supply a non-nil root and band. The band's bucket prices and dated directory
// rules still apply at that context length. Keeping the overlay on a copy lets
// public quotes, admin prices, and settlement reuse the same catalog snapshot.
func (root *ModelPricing) ContextTierPricing(band *ModelPricing) *ModelPricing {
	out := *band
	out.FastModeMultiplier = root.FastModeMultiplier
	out.FastMultiplier = root.FastMultiplier
	out.UltrafastMultiplier = root.UltrafastMultiplier
	out.MaxReasoningEffortMultiplier = root.MaxReasoningEffortMultiplier
	return &out
}

// ApplyLongContextDisplayMultipliers returns a shallow copy with text and cache
// amounts scaled. Nonpositive input or output factors become one. Standard,
// priority, and both TTL cache-write amounts use the input factor; image amount
// fields and shared metadata references retain their supplied values.
func ApplyLongContextDisplayMultipliers(pricing *ModelPricing) *ModelPricing {
	if pricing == nil {
		return nil
	}
	adjusted := *pricing
	// Use the calculation's unit default for a missing input or output factor,
	// keeping the corresponding displayed text and cache amounts at their selected
	// base rate.
	inputMultiplier := LongContextMultiplierOrOne(pricing.LongContextInputMultiplier)
	outputMultiplier := LongContextMultiplierOrOne(pricing.LongContextOutputMultiplier)
	adjusted.InputPricePerToken *= inputMultiplier
	adjusted.InputPricePerTokenPriority *= inputMultiplier
	adjusted.OutputPricePerToken *= outputMultiplier
	adjusted.OutputPricePerTokenPriority *= outputMultiplier
	adjusted.CacheCreationPricePerToken *= inputMultiplier
	adjusted.CacheCreationPricePerTokenPriority *= inputMultiplier
	adjusted.CacheCreation5mPrice *= inputMultiplier
	adjusted.CacheCreation1hPrice *= inputMultiplier
	adjusted.CacheCreation30mPrice = MultiplyPricePointer(adjusted.CacheCreation30mPrice, inputMultiplier)
	adjusted.CacheCreation12hPrice = MultiplyPricePointer(adjusted.CacheCreation12hPrice, inputMultiplier)
	adjusted.CacheReadPricePerToken *= inputMultiplier
	adjusted.CacheReadPricePerTokenPriority *= inputMultiplier
	return &adjusted
}

// HasLongContextDisplayPricing reports whether multiplier-based context tiers
// can be displayed. It requires displayable prices, a positive context
// threshold, and at least one input or output multiplier above one. Absolute
// tiers are handled separately.
func HasLongContextDisplayPricing(pricing *ModelPricing) bool {
	return HasAnyDisplayTokenPricing(pricing) &&
		pricing.LongContextInputThreshold > 0 &&
		(pricing.LongContextInputMultiplier > 1 || pricing.LongContextOutputMultiplier > 1)
}

// ModelPricingDisplayInterval returns one displayed range with rate-scaled
// all applicable service-tier prices at the supplied instant. Pricing must be
// non-nil. The supplied maxTokens
// pointer is retained, and nil marks an unbounded range; callers keep endpoint
// storage stable.
func ModelPricingDisplayInterval(minTokens int, maxTokens *int, pricing *ModelPricing, rateMultiplier float64, at time.Time) ModelDisplayPricingInterval {
	standard := applyCatalogCalendarPricing(pricing, at)
	cacheWritePrice, _ := CacheCreationDisplayPrices(standard)
	interval := ModelDisplayPricingInterval{
		MinTokens:                minTokens,
		MaxTokens:                maxTokens,
		InputPricePerToken:       standard.InputPricePerToken * rateMultiplier,
		ImageInputPricePerToken:  standard.ImageInputPricePerToken * rateMultiplier,
		OutputPricePerToken:      standard.OutputPricePerToken * rateMultiplier,
		CacheWritePricePerToken:  cacheWritePrice * rateMultiplier,
		CacheReadPricePerToken:   standard.CacheReadPricePerToken * rateMultiplier,
		ImageOutputPricePerToken: standard.ImageOutputPricePerToken * rateMultiplier,
	}
	interval.CacheWrite5mPricePerToken, interval.CacheWrite1hPricePerToken = displayClaudeWriteRates(standard, rateMultiplier)
	interval.CacheWrite30mPricePerToken, interval.CacheWrite12hPricePerToken = displayOpenAIWriteRates(standard, rateMultiplier)
	interval.Ultrafast = displayServiceTierQuote(pricing, "ultrafast", rateMultiplier, at)
	if fastPricing, ok := selectFastModeDisplayPricing(pricing, at); ok {
		interval.FastCacheWrite5mPricePerToken, interval.FastCacheWrite1hPricePerToken = displayClaudeWriteRates(fastPricing, rateMultiplier)
		interval.FastCacheWrite30mPricePerToken, interval.FastCacheWrite12hPricePerToken = displayOpenAIWriteRates(fastPricing, rateMultiplier)
		interval.FastInputPricePerToken = fastPricing.InputPricePerToken * rateMultiplier
		interval.FastImageInputPricePerToken = fastPricing.ImageInputPricePerToken * rateMultiplier
		interval.FastOutputPricePerToken = fastPricing.OutputPricePerToken * rateMultiplier
		fastCacheWritePrice, _ := CacheCreationDisplayPrices(fastPricing)
		interval.FastCacheWritePricePerToken = fastCacheWritePrice * rateMultiplier
		interval.FastCacheReadPricePerToken = fastPricing.CacheReadPricePerToken * rateMultiplier
		interval.FastImageOutputPricePerToken = fastPricing.ImageOutputPricePerToken * rateMultiplier
	}
	return interval
}

// FastModeDisplayPricing returns the Fast amount view and whether Fast prices
// are displayable. Configured Fast factors scale a recursive price copy first,
// including an explicit zero factor. Otherwise a shallow copy substitutes
// present or positive legacy priority amounts into corresponding standard
// buckets.
//
// A priority cache-write amount also scales both TTL prices by the ratio of
// priority amount to standard amount when the standard price is positive.
// Unavailable buckets retain their selected values, and copied metadata
// pointers remain shared. The original scalar prices are left available for
// standard display.
func FastModeDisplayPricing(pricing *ModelPricing) (*ModelPricing, bool) {
	return selectFastModeDisplayPricing(pricing, time.Now())
}

// selectFastModeDisplayPricing chooses the calendar-adjusted Fast rates at a
// fixed instant. Catalog tier rules compose with date-only calendar adjustments
// afterward, while manual Fast multipliers and legacy priority overrides apply
// on top of calendar-adjusted base prices to match ComputeTokenBreakdownAtWithFamily.
func selectFastModeDisplayPricing(pricing *ModelPricing, at time.Time) (*ModelPricing, bool) {
	if selected, ok := catalogServiceTierPricing(pricing, OpenAIFastTierPriority, at); ok {
		return applyCatalogCalendarPricing(selected, at), true
	}
	if !hasLegacyFastDisplayPricing(pricing) {
		return nil, false
	}
	base := applyCatalogCalendarPricing(pricing, at)
	if multiplier, configured := NormalizedFastModeMultiplier(base); configured {
		fastPricing := MultiplyModelPricing(base, multiplier)
		fastPricing.FastModeMultiplier = nil
		return fastPricing, true
	}

	fastPricing := *base
	if UsePriorityServiceTierPricing(OpenAIFastTierPriority, base) {
		if base.InputPricePerTokenPriority > 0 || base.PriorityInputPresent {
			fastPricing.InputPricePerToken = base.InputPricePerTokenPriority
		}
		if base.OutputPricePerTokenPriority > 0 || base.PriorityOutputPresent {
			fastPricing.OutputPricePerToken = base.OutputPricePerTokenPriority
		}
		if base.CacheCreationPricePerTokenPriority > 0 || base.PriorityCacheWritePresent {
			fastPricing.CacheCreationPricePerToken = base.CacheCreationPricePerTokenPriority
			if (base.SupportsCacheBreakdown || base.CacheCreation5mPriceExplicit || base.CacheCreation30mPrice != nil || base.CacheCreation12hPrice != nil) && base.CacheCreationPricePerToken > 0 {
				// Use the priority amount divided by the standard amount to scale both TTL
				// display rates, retaining explicit free priority cache pricing.
				ratio := base.CacheCreationPricePerTokenPriority / base.CacheCreationPricePerToken
				fastPricing.CacheCreation5mPrice *= ratio
				fastPricing.CacheCreation1hPrice *= ratio
				fastPricing.CacheCreation30mPrice = MultiplyPricePointer(fastPricing.CacheCreation30mPrice, ratio)
				fastPricing.CacheCreation12hPrice = MultiplyPricePointer(fastPricing.CacheCreation12hPrice, ratio)
			}
		}
		if base.CacheReadPricePerTokenPriority > 0 || base.PriorityCacheReadPresent {
			fastPricing.CacheReadPricePerToken = base.CacheReadPricePerTokenPriority
		}
		return &fastPricing, true
	}

	multiplier := ConfiguredServiceTierMultiplier(OpenAIFastTierPriority, base)
	fastPricing.InputPricePerToken *= multiplier
	fastPricing.ImageInputPricePerToken *= multiplier
	fastPricing.ImageCacheReadPricePerToken *= multiplier
	fastPricing.OutputPricePerToken *= multiplier
	fastPricing.CacheCreationPricePerToken *= multiplier
	fastPricing.CacheCreation5mPrice *= multiplier
	fastPricing.CacheCreation1hPrice *= multiplier
	fastPricing.CacheCreation30mPrice = MultiplyPricePointer(fastPricing.CacheCreation30mPrice, multiplier)
	fastPricing.CacheCreation12hPrice = MultiplyPricePointer(fastPricing.CacheCreation12hPrice, multiplier)
	fastPricing.CacheReadPricePerToken *= multiplier
	fastPricing.ImageOutputPricePerToken *= multiplier
	return &fastPricing, true
}

// hasLegacyFastDisplayPricing reports whether a displayable base has a Fast
// factor or priority bucket independent of the dated directory. An explicit
// zero factor or a priority presence flag keeps a free Fast price visible.
func hasLegacyFastDisplayPricing(pricing *ModelPricing) bool {
	return HasAnyDisplayTokenPricing(pricing) && (pricing.FastModeMultiplier != nil ||
		pricing.FastMultiplier != nil || UsePriorityServiceTierPricing(OpenAIFastTierPriority, pricing))
}

// BuildTokenIntervalDisplayPricing returns a token display result containing
// the supplied interval slice. The slice and its endpoint pointers remain
// shared, so callers keep them stable while the display result is consumed.
func BuildTokenIntervalDisplayPricing(intervals []ModelDisplayPricingInterval) ModelDisplayPricing {
	return ModelDisplayPricing{
		PricingMode:      "token",
		PriceStatus:      "priced",
		ContextIntervals: intervals,
	}
}

// BuildImageDisplayPricing returns a priced image display containing all three
// size amounts. Every size is declared available, including a supplied zero.
// Callers use ImagePriceSizes to restrict availability when constructing a
// partial quote.
func BuildImageDisplayPricing(price1K, price2K, price4K float64) ModelDisplayPricing {
	return ModelDisplayPricing{
		PricingMode:     "image",
		PriceStatus:     "priced",
		ImagePriceSizes: []string{"1K", "2K", "4K"},
		ImagePrice1K:    price1K,
		ImagePrice2K:    price2K,
		ImagePrice4K:    price4K,
	}
}

// UnknownDisplayPricing returns the display marker for an unresolved model
// price.
func UnknownDisplayPricing() ModelDisplayPricing {
	return ModelDisplayPricing{
		PricingMode: "unknown",
		PriceStatus: "unpriced",
	}
}

// CalculateWebSearchCost charges a supplied USD-per-call amount for positive
// callCount. Missing prices or nonpositive counts return an empty breakdown.
// Zero is a known free price, negative rates become zero, and callers validate
// nonnegative finite prices and finite rates.
func CalculateWebSearchCost(callCount int, groupPrice *float64, rateMultiplier float64) *CostBreakdown {
	if callCount <= 0 {
		return &CostBreakdown{}
	}
	if groupPrice == nil {
		return &CostBreakdown{}
	}
	unitPrice := *groupPrice
	if groupPrice != nil && *groupPrice >= 0 {
		unitPrice = *groupPrice
	}
	totalCost := unitPrice * float64(callCount)

	// A negative user factor would reverse a positive search amount; use zero for
	// the charge factor while retaining the base call cost.
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}
	return &CostBreakdown{
		TotalCost:   totalCost,
		ActualCost:  totalCost * rateMultiplier,
		BillingMode: string(BillingModePerRequest),
	}
}

// CalculateSearchCost charges numCalls using a supplied USD-per-thousand-call
// amount. Absent, negative, or zero prices and nonpositive counts return an
// empty breakdown. Positive amounts divide by one thousand; negative rates
// become zero, and callers validate finiteness.
func CalculateSearchCost(numCalls int, groupPricePer1k *float64, rateMultiplier float64) *CostBreakdown {
	if numCalls <= 0 {
		return &CostBreakdown{}
	}
	if groupPricePer1k == nil {
		return &CostBreakdown{}
	}
	pricePer1k := *groupPricePer1k
	if groupPricePer1k != nil {
		if *groupPricePer1k < 0 {
			return &CostBreakdown{}
		}
		pricePer1k = *groupPricePer1k
	}
	if pricePer1k == 0 {
		return &CostBreakdown{}
	}
	// Normalize a negative user factor before scaling positive search amounts,
	// retaining the reported base cost with a zero user charge.
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}
	// Convert a thousand-call quote into one-call charging units.
	unit := pricePer1k / 1000.0
	total := unit * float64(numCalls)
	return &CostBreakdown{
		TotalCost:   total,
		ActualCost:  total * rateMultiplier,
		BillingMode: string(BillingModePerRequest),
	}
}

// CalculateScaledOperationCost charges positive units divided by scale against
// unitPrice. Missing, negative, or nonfinite prices, rates, scales, or
// quantities return an empty breakdown; explicit zero returns a zero-cost
// per_request breakdown so declared free operations remain distinguishable from
// missing prices.
func CalculateScaledOperationCost(units, scale float64, unitPrice *float64, rateMultiplier float64) *CostBreakdown {
	if math.IsNaN(units) || math.IsInf(units, 0) || units <= 0 ||
		math.IsNaN(scale) || math.IsInf(scale, 0) || scale <= 0 ||
		math.IsNaN(rateMultiplier) || math.IsInf(rateMultiplier, 0) ||
		unitPrice == nil || math.IsNaN(*unitPrice) || math.IsInf(*unitPrice, 0) || *unitPrice < 0 {
		return &CostBreakdown{}
	}
	if *unitPrice == 0 {
		return &CostBreakdown{BillingMode: string(BillingModePerRequest)}
	}
	// Normalize a negative user factor before scaling positive operation costs,
	// retaining the base operation cost with a zero user charge.
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}
	// Divide measured units by the quoted scale (such as 1,000 pages or 10,000 chars).
	total := (units / scale) * (*unitPrice)
	actual := total * rateMultiplier
	if math.IsNaN(total) || math.IsInf(total, 0) || math.IsNaN(actual) || math.IsInf(actual, 0) {
		return &CostBreakdown{}
	}
	return &CostBreakdown{
		TotalCost:   total,
		ActualCost:  actual,
		BillingMode: string(BillingModePerRequest),
	}
}

// CalculateAudioCost charges positive durationOrUnits using the selected audio
// rate. Realtime units are minutes, TTS units are millions of characters, and
// STT units are hours. Mode is case-insensitive but untrimmed; unknown modes or
// nonpositive selected prices return an empty breakdown.
//
// Callers resolve and validate finite rates and usage units before calling.
// Missing optional prices therefore produce zero results here, with
// missing-price rejection owned by the billing facade. Negative user rates
// become zero, and successful positive-priced results use per_request mode.
func CalculateAudioCost(mode string, durationOrUnits float64, groupConfig *AudioPriceConfig, rateMultiplier float64) *CostBreakdown {
	if durationOrUnits <= 0 {
		return &CostBreakdown{}
	}
	var unitPrice float64
	switch strings.ToLower(mode) {
	case "realtime":
		if groupConfig != nil && groupConfig.RealtimePerMin != nil {
			unitPrice = *groupConfig.RealtimePerMin
		}
	case "tts":
		if groupConfig != nil && groupConfig.TTSPerMChars != nil {
			unitPrice = *groupConfig.TTSPerMChars
		}
	case "stt":
		if groupConfig != nil && groupConfig.STTPerHour != nil {
			unitPrice = *groupConfig.STTPerHour
		}
	default:
		return &CostBreakdown{}
	}
	if unitPrice <= 0 {
		return &CostBreakdown{}
	}
	// Normalize a negative user factor before applying the selected audio units,
	// retaining the base operation cost with a zero charge.
	if rateMultiplier < 0 {
		rateMultiplier = 0
	}
	total := unitPrice * durationOrUnits
	return &CostBreakdown{
		TotalCost:   total,
		ActualCost:  total * rateMultiplier,
		BillingMode: string(BillingModePerRequest),
	}
}

// HasExplicitImageGenerationPricing reports a known flat image amount with
// image_generation mode. Mode comparison ignores case and surrounding
// whitespace. A chat entry's per-image metadata alone does not select
// image-generation classification.
func HasExplicitImageGenerationPricing(pricing *CatalogModelPricing) bool {
	return HasImageUnitPrice(pricing) &&
		strings.EqualFold(strings.TrimSpace(pricing.Mode), "image_generation")
}

// HasAnyDisplayTokenPricing reports whether a price record can supply token
// display amounts. Nil pricing returns false. A nonempty CatalogSource other
// than unpriced establishes availability even when every checked amount is
// zero, retaining free catalog models in display lookup.
//
// When that source condition is absent, at least one checked standard text,
// image, cache, or hourly-cache amount must be positive. Priority amounts and
// absolute context records are not inspected by this check. A positive checked
// amount can qualify even with the unpriced label; callers validate amounts
// and selected-source availability separately before using a display result.
func HasAnyDisplayTokenPricing(pricing *ModelPricing) bool {
	if pricing == nil {
		return false
	}
	return pricing.CatalogSource != "" && pricing.CatalogSource != "unpriced" || pricing.InputPricePerToken > 0 ||
		pricing.ImageInputPricePerToken > 0 ||
		pricing.OutputPricePerToken > 0 ||
		pricing.CacheCreationPricePerToken > 0 ||
		pricing.CacheCreation5mPriceExplicit || pricing.CacheCreation5mPrice > 0 ||
		pricing.SupportsCacheBreakdown || pricing.CacheCreation1hPrice > 0 ||
		pricing.CacheCreation30mPrice != nil || pricing.CacheCreation12hPrice != nil ||
		pricing.CacheReadPricePerToken > 0 ||
		pricing.ImageOutputPricePerToken > 0
}

// CalculateCost dispatches usage according to the resolved billing mode.
// Callers supply non-nil resolution and validated finite inputs. Negative user
// rates become zero; successful results record the selected mode, with empty or
// other dispatch values using token calculation.
func CalculateCost(resolved *ResolvedPricing, input CostInput) (*CostBreakdown, error) {
	// Direct calculation also accepts cached records; normalize a negative user
	// factor before dispatch so every selected billing mode receives the same zero
	// charge factor.
	if input.RateMultiplier < 0 {
		input.RateMultiplier = 0
	}

	var breakdown *CostBreakdown
	var err error
	switch resolved.Mode {
	case BillingModePerRequest, BillingModeImage, BillingModeVideo:
		breakdown, err = CalculatePerRequestCost(resolved, input)
	default: // BillingModeToken
		breakdown, err = CalculateTokenCost(resolved, input)
	}
	if err == nil && breakdown != nil {
		breakdown.BillingMode = string(resolved.Mode)
		if breakdown.BillingMode == "" {
			breakdown.BillingMode = string(BillingModeToken)
		}
	}
	return breakdown, err
}
