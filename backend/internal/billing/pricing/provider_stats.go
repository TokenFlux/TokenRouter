package pricing

import (
	"math"
	"slices"
	"strings"
	"time"
)

// provider_stats.go selects provider statistics rules and calculates their
// independent or time-scaled costs through the shared pricing engine.
// Provider statistics prices define a cost base for provider reporting
// independent of customer charges. Rule selectors match either provider or
// group, and the supplied rule order determines the first calculable cost for
// each complete model name, including an explicit zero override.
//
// Direct statistics cards delegate resolution and arithmetic to
// ResolvePriceCards and CalculateCost with service-tier, Max-effort, and
// built-in long-context multipliers disabled. Token intervals therefore follow
// the shared input-plus-cache context definition, inherit omitted flat card
// buckets (including cache-write TTL rates), and avoid double-counting
// ImageOutputTokens inside OutputTokens.
//
// A token card's time schedule scales its cost by the daily multiplier at the
// supplied observation instant, while token cards with only time pricing and no
// explicit prices scale the caller's catalog base cost. Request, image, and
// video modes use the shared unit-tier resolution with UsageUnits, SizeTier,
// and RequestCount without time multipliers; nil costs let callers continue to
// another rule or catalog pricing.

// statsCostOptions carries optional usage dimensions and timezone settings for
// direct provider-statistics card calculation.
type statsCostOptions struct {
	usageUnits              float64
	sizeTier                string
	defaultCacheWriteFamily CacheWriteFamily
	pricingAt               time.Time
	loadLocation            func(string) (*time.Location, error)
}

// ProviderStatsInput contains loaded rules, ordered model candidates, and
// custom-cost usage. ProviderID and GroupID are matched independently against
// each rule's alternative selectors; the first calculable cost remains handled
// even when its amount is zero.
type ProviderStatsInput struct {
	// Rules are tried in their supplied order for each model. The caller loads or
	// sorts them and keeps their nested cards stable during resolution.
	Rules       []ProviderStatsPricingRule // ordered provider-cost pricing rules
	ProviderID, // provider identifier for rule selection
	GroupID int64 // group identifier for rule selection
	// Models are tried in their supplied order, and the first calculable custom
	// cost ends selection. Callers prepare trimmed complete identities before
	// passing this list.
	Models []string    // ordered complete model candidates
	Tokens UsageTokens // reported provider-cost token buckets
	// RequestCount supplies unit-count billing when UsageUnits is nonpositive.
	// Nonpositive values become one in unit-priced modes; token statistics uses
	// its token buckets instead.
	RequestCount int // custom request or image count
	// UsageUnits replaces RequestCount when positive in per-request, image, or
	// video mode (for example video seconds or GIF frames).
	UsageUnits float64 // continuous billable unit quantity
	// SizeTier selects labeled request, image, or video tiers when configured on
	// the matched provider-statistics card.
	SizeTier string // requested tier label
	// DefaultCacheWriteFamily selects the protocol fallback cache-write TTL pair
	// when neither reported usage nor configured TTL rates identify one.
	DefaultCacheWriteFamily CacheWriteFamily // protocol fallback cache-write family
	// PricingAt and LoadLocation evaluate token-card time pricing schedules. A
	// zero instant, nil loader, or invalid zone degrades the schedule multiplier
	// to one so corrupt or omitted time settings never fabricate surcharges.
	PricingAt    time.Time                            // observation instant for card time schedules
	LoadLocation func(string) (*time.Location, error) // IANA timezone loader for card schedules
	// CatalogBaseCost resolves an unscaled catalog token cost with catalog
	// built-in time pricing suppressed when a matched token card supplies only
	// TimePricing without explicit prices. Nil disables catalog inheritance for
	// time-pricing-only cards.
	CatalogBaseCost func() *float64 // lazy catalog base cost without catalog time pricing
}

// UniqueNonEmptyProviderStatsModels returns trimmed nonempty model names in
// first-occurrence order. Deduplication ignores case while retaining the first
// name's spelling. The returned slice is newly allocated and full versions and
// provider qualifications remain intact.
func UniqueNonEmptyProviderStatsModels(models []string) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		key := strings.ToLower(model)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, model)
	}
	return out
}

// TryCustomRules returns the first applicable, calculable cost in supplied rule
// order without time-schedule evaluation. Callers keep rule data stable and
// supply trimmed model text and validated usage. Matching a selector alone is
// insufficient: an effective model card and a non-nil calculated amount are
// required.
//
// A zero calculated amount is usable and ends selection, while missing model
// cards or nil costs leave later rules eligible. Custom card prices establish
// their own cost base, so this path does not inherit catalog service tiers,
// user effort factors, or group charging rates; callers needing time-based
// multipliers supply PricingAt and LoadLocation via ResolveProviderStatsOverride.
func TryCustomRules(
	rules []ProviderStatsPricingRule, providerID, groupID int64,
	model string, tokens UsageTokens, requestCount int,
) *float64 {
	cost, _ := tryCustomRulesWithMode(model, ProviderStatsInput{
		Rules:        rules,
		ProviderID:   providerID,
		GroupID:      groupID,
		Tokens:       tokens,
		RequestCount: requestCount,
	})
	return cost
}

// tryCustomRulesWithMode resolves a provider card together with its billing unit.
// A present zero amount remains a priced result; no matching calculable card
// returns nil and an empty mode so callers can apply their ordinary fallback.
//
// The card selection uses the same ordered provider and group rules as normal
// cost reporting. Keeping the selected mode beside its amount lets system
// callers reject operation prices when only incomplete token evidence survived,
// without guessing the mode from the model name or a numeric amount. Token
// cards with only TimePricing invoke catalogBase when available and scale that
// base by the card's time schedule; unavailable catalog costs leave later rules
// eligible.
func tryCustomRulesWithMode(model string, input ProviderStatsInput) (*float64, BillingMode) {
	modelLower := strings.ToLower(model)
	opts := statsCostOptions{
		usageUnits:              input.UsageUnits,
		sizeTier:                input.SizeTier,
		defaultCacheWriteFamily: input.DefaultCacheWriteFamily,
		pricingAt:               input.PricingAt,
		loadLocation:            input.LoadLocation,
	}
	for _, rule := range input.Rules {
		if !MatchProviderStatsRule(&rule, input.ProviderID, input.GroupID) {
			continue
		}
		card := FindEffectivePricingForModel(rule.Pricing, modelLower)
		// The selector matches but this complete model has no effective card; later
		// ordered rules may supply its provider cost.
		if card == nil {
			continue
		}
		// Direct statistics cards price from their own amounts and optional time
		// and price multipliers without inheriting catalog or user-facing tiers.
		if cost := calculateStatsCost(model, card, input.Tokens, input.RequestCount, opts); cost != nil {
			return cost, card.BillingMode
		}
		// A token card with only TimePricing inherits catalog base cost from the
		// caller while replacing catalog built-in time pricing with one schedule.
		if isTimePricingOnlyTokenCard(card) && input.CatalogBaseCost != nil {
			if base := input.CatalogBaseCost(); base != nil {
				scaled := *base * statsTimeMultiplier(card.TimePricing, input.PricingAt, input.LoadLocation)
				return &scaled, BillingModeToken
			}
		}
	}
	return nil, ""
}

// isTimePricingOnlyTokenCard reports whether pricing is a token-mode card that
// configures populated TimePricing without any explicit flat or interval token
// price. Non-token modes, nil cards, and cards with explicit token amounts
// return false so they follow direct custom calculation instead of catalog
// inheritance.
func isTimePricingOnlyTokenCard(pricing *ModelPricingEntry) bool {
	if pricing == nil {
		return false
	}
	mode := pricing.BillingMode
	if mode != "" && mode != BillingModeToken {
		return false
	}
	return !HasExplicitPricingPrice(*pricing) &&
		pricing.TimePricing != nil &&
		len(pricing.TimePricing.Periods) > 0
}

// statsTimeMultiplier evaluates a provider-stats token card's daily schedule at
// the supplied instant. Nil or empty schedules, zero instants, nil loaders, and
// invalid or unloadable timezones return one so misconfigured schedules degrade
// without applying an unintended surcharge.
func statsTimeMultiplier(tp *TimePricingConfig, at time.Time, loadLocation func(string) (*time.Location, error)) float64 {
	if tp == nil || len(tp.Periods) == 0 || at.IsZero() || loadLocation == nil {
		return 1.0
	}
	// Reject invalid or Local zone spellings before calling the loader so bare
	// time.LoadLocation cannot turn a disallowed timezone into host local time.
	if err := ValidateTimezoneName(tp.Timezone); err != nil {
		return 1.0
	}
	loc, _ := loadLocation(tp.Timezone)
	return tp.MultiplierAt(at, loc)
}

// MatchProviderStatsRule reports whether either selector list contains its
// supplied identifier. The rule must be non-nil. ProviderIDs or GroupIDs can
// establish a match independently; both lists empty means no match.
func MatchProviderStatsRule(rule *ProviderStatsPricingRule, providerID, groupID int64) bool {
	if len(rule.ProviderIDs) == 0 && len(rule.GroupIDs) == 0 {
		return false
	}
	if slices.Contains(rule.ProviderIDs, providerID) {
		return true
	}
	return slices.Contains(rule.GroupIDs, groupID)
}

// FindEffectivePricingForModel returns an effective exact or trailing-star card
// for provider statistics. It skips placeholder rows and accepts explicit zero
// amounts. Returned cards reference pricingList, and modelLower supplies
// normalized lowercase text for wildcard matching.
func FindEffectivePricingForModel(pricingList []ModelPricingEntry, modelLower string) *ModelPricingEntry {
	return FindPricingForModelByPredicate(pricingList, modelLower, func(p *ModelPricingEntry) bool {
		return p != nil && p.HasEffectivePricing()
	})
}

// FindPricingForModelByPredicate returns an included exact card before
// considering wildcard cards. Nil include accepts every row. Exact comparison
// ignores case, while wildcard matching lowercases patterns and requires a
// lowercase candidate; neither path trims supplied text.
//
// A trailing star denotes prefix matching, with the first included matching row
// winning among wildcards. The predicate receives pointers into pricingList and
// returned pointers share those entries. Callers keep the supplied slice and
// nested card data stable throughout selection and use.
func FindPricingForModelByPredicate(pricingList []ModelPricingEntry, modelLower string, include func(*ModelPricingEntry) bool) *ModelPricingEntry {
	if include == nil {
		include = func(*ModelPricingEntry) bool { return true }
	}
	// An exact entry is specific to this full model, so search every included card
	// before using a prefix wildcard.
	for i := range pricingList {
		p := &pricingList[i]
		if !include(p) {
			continue
		}
		for _, m := range p.Models {
			if strings.EqualFold(m, modelLower) {
				return p
			}
		}
	}
	// Overlapping wildcard patterns use the supplied card order; this pass runs
	// only after every included exact match misses.
	for i := range pricingList {
		p := &pricingList[i]
		if !include(p) {
			continue
		}
		for _, m := range p.Models {
			ml := strings.ToLower(m)
			if !strings.HasSuffix(ml, "*") {
				continue
			}
			prefix := strings.TrimSuffix(ml, "*")
			if strings.HasPrefix(modelLower, prefix) {
				return p
			}
		}
	}
	return nil
}

// CalculateStatsCost returns a usable custom-card cost with its optional amount
// multiplier and time pricing inactive. Callers evaluating daily schedules pass
// an observation instant and timezone loader to CalculateStatsCostAt instead.
func CalculateStatsCost(pricing *ModelPricingEntry, tokens UsageTokens, requestCount int) *float64 {
	return CalculateStatsCostAt(pricing, tokens, requestCount, time.Time{}, nil)
}

// CalculateStatsCostAt returns a usable custom-card cost using the shared
// ResolvePriceCards and CalculateCost engine with service-tier, Max-effort,
// and built-in long-context multipliers disabled. Nil or modifier-only cards
// return nil. Request, image, and video modes use shared unit-tier pricing
// without time multipliers; empty or token mode requires positive recognized
// token usage and applies TimePricing at the supplied instant.
func CalculateStatsCostAt(
	pricing *ModelPricingEntry,
	tokens UsageTokens,
	requestCount int,
	at time.Time,
	loadLocation func(string) (*time.Location, error),
) *float64 {
	return calculateStatsCost("", pricing, tokens, requestCount, statsCostOptions{
		pricingAt:    at,
		loadLocation: loadLocation,
	})
}

// calculateStatsCost delegates direct provider-statistics card pricing to
// ResolvePriceCards and CalculateCost without a catalog base, suppressing
// service-tier, Max-effort, and built-in long-context multipliers.
func calculateStatsCost(
	model string,
	card *ModelPricingEntry,
	tokens UsageTokens,
	requestCount int,
	opts statsCostOptions,
) *float64 {
	if card == nil || !PriceCardOverrides(card) {
		return nil
	}
	resolved := ResolvePriceCards(card, nil, PricingSourceUnpriced, false)
	if resolved == nil || resolved.IsUnpriced() {
		return nil
	}
	if resolved.Mode == BillingModeToken && !HasAnyStatsTokenUsage(tokens) {
		return nil
	}
	var timeLoc *time.Location
	if resolved.Mode == BillingModeToken &&
		card.TimePricing != nil && len(card.TimePricing.Periods) > 0 &&
		!opts.pricingAt.IsZero() && opts.loadLocation != nil &&
		ValidateTimezoneName(card.TimePricing.Timezone) == nil {
		timeLoc, _ = opts.loadLocation(card.TimePricing.Timezone)
	}
	// Leave ServiceTier and ReasoningEffort empty and longContextEnabled false so
	// custom provider-statistics cards price strictly from their own base,
	// intervals, PriceMultiplier, and token TimePricing.
	breakdown, err := CalculateCost(resolved, CostInput{
		Model:                   model,
		Tokens:                  tokens,
		RequestCount:            requestCount,
		UsageUnits:              opts.usageUnits,
		SizeTier:                opts.sizeTier,
		RateMultiplier:          1,
		PricingAt:               opts.pricingAt,
		TimePricingLocation:     timeLoc,
		DefaultCacheWriteFamily: opts.defaultCacheWriteFamily,
	})
	if err != nil || breakdown == nil || math.IsNaN(breakdown.TotalCost) || math.IsInf(breakdown.TotalCost, 0) || breakdown.TotalCost < 0 {
		return nil
	}
	cost := breakdown.TotalCost
	return &cost
}

// HasAnyTokenStatsPrice reports a supplied statistics token amount pointer,
// including a zero image rate. Nil cards and cards containing only
// modifiers or intervals leave the flat statistics amount unspecified.
func HasAnyTokenStatsPrice(pricing *ModelPricingEntry) bool {
	return pricing != nil && (pricing.InputPrice != nil ||
		pricing.OutputPrice != nil ||
		pricing.CacheWritePrice != nil ||
		pricing.CacheWrite5mPrice != nil || pricing.CacheWrite1hPrice != nil || pricing.CacheWrite30mPrice != nil || pricing.CacheWrite12hPrice != nil ||
		pricing.CacheReadPrice != nil ||
		pricing.ImageInputPrice != nil ||
		pricing.ImageOutputPrice != nil)
}

// HasAnyStatsTokenUsage reports positive recognized text, cache, or
// image-output usage. Image-input is a subset of InputTokens, while
// EffectiveCacheWriteTotal promotes detail-only cache writes when the outer
// aggregate is zero.
func HasAnyStatsTokenUsage(tokens UsageTokens) bool {
	return tokens.InputTokens > 0 ||
		tokens.OutputTokens > 0 ||
		EffectiveCacheWriteTotal(tokens) > 0 ||
		tokens.CacheReadTokens > 0 ||
		tokens.ImageOutputTokens > 0
}

// ResolveProviderStatsOverride returns the first calculable custom cost and
// handled flag for the supplied model candidates. Models are tried in input
// order, and each candidate's rules are tried until a cost is found or its rule
// list ends before the next model is considered. Callers supply trimmed full
// identities, validated usage, and stable rule and card data.
//
// A selector match or effective card alone can still yield no usable cost.
// Those misses leave later models eligible, while a present zero cost ends
// selection as a handled free override. If every candidate misses, the caller
// can continue to catalog pricing.
func ResolveProviderStatsOverride(input ProviderStatsInput) (*float64, bool) {
	cost, _ := ResolveProviderStatsOverrideWithMode(input)
	return cost, cost != nil
}

// ResolveProviderStatsOverrideWithMode preserves the selected cost card's unit.
// Candidate model order still precedes configured rule order, and a zero cost
// remains a successful selection. Missing costs return nil and an empty mode.
//
// Internal usage may survive an interrupted operation with only partial token
// evidence. Returning the unit with its calculated amount allows that caller
// to reject per-request or image prices while retaining valid token costs.
// Customer settlement continues using the same amount through the existing API.
func ResolveProviderStatsOverrideWithMode(input ProviderStatsInput) (*float64, BillingMode) {
	for _, model := range input.Models {
		if cost, mode := tryCustomRulesWithMode(model, input); cost != nil {
			if mode == "" {
				mode = BillingModeToken
			}
			return cost, mode
		}
	}
	return nil, ""
}
