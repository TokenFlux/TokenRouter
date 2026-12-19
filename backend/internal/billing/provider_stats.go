package billing

import (
	"context"
	"math"
	"strings"
	"time"

	purepricing "github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// provider_stats.go resolves provider reporting costs from configured rules
// and catalog prices.
// Provider cost statistics can use configured cost cards independently
// of the user's charge. A custom rule can deliberately return a
// zero cost, while nil leaves the usage consumer to use its ordinary
// total-cost base. The provider multiplier is applied after this
// base is selected, so it is not part of these returned costs.
//
// Resolution requires the statistics source to return a configuration,
// then tries configured rules before catalog token calculation. Source
// errors or a missing configuration return nil immediately; catalog
// lookup is reached when loaded rules supply no override. For
// request-name preference, ordered requested, group-mapped, and
// upstream candidates keep a provider's public model identity available
// without discarding its later mapping names.

// ProviderStatsPricingConfig retains loaded model-cost rules for provider statistics.
type ProviderStatsPricingConfig struct {
	Rules []purepricing.ProviderStatsPricingRule // ordered provider-cost rules
}

// ProviderStatsSource reads group-configured provider cost rules for statistics
// resolution.
type ProviderStatsSource interface {
	// ProviderStatsGroup returns the provider statistics configuration
	// for a group or a read error. ResolveProviderStats treats an error
	// or nil configuration as unavailable and skips both overrides
	// and catalog calculation on that path.
	ProviderStatsGroup(context.Context, int64) (*ProviderStatsPricingConfig, error)
}

// ProviderStatsCostInput supplies model identity, usage, and forwarded
// modifiers for provider cost.
type ProviderStatsCostInput struct {
	ImageUsage *purepricing.ImageUsage // Actual billed output variant and source count.
	// PricingAt fixes the observation instant for configured provider-stats time
	// schedules and catalog calendar rates. A zero instant disables configured
	// card time pricing while letting catalog lookup use the calculator clock.
	PricingAt time.Time // instant for card schedules and catalog rates
	// DisableCatalogFallback preserves unknown expense for cross-vendor aliases.
	// Configured provider cards with explicit prices still apply, while catalog
	// fallback and time-pricing-only catalog inheritance are disabled.
	DisableCatalogFallback bool

	// PreferRequestedModel enables public request-name preference for
	// configured rules. completion.Recorder.applyProviderStatsCost supplies true
	// for Qoder platform rows, while catalog calculation continues
	// using UpstreamModel.
	PreferRequestedModel bool
	// ProviderID and GroupID select configured statistics rules.
	// MatchProviderStatsRule accepts a match in either configured identity
	// list, while a rule with both lists empty matches neither source.
	ProviderID, GroupID int64 // ProviderID: execution provider identity; GroupID: final routing group
	// UpstreamModel, RequestedModel, and MappedModel retain execution,
	// client, and group-mapped identities. ProviderStatsRuleModels
	// selects their rule lookup order, while the default catalog path
	// receives the upstream model directly.
	UpstreamModel, RequestedModel, MappedModel string      // UpstreamModel: execution model name; RequestedModel: client model name; MappedModel: group-mapped model name
	Tokens                                     UsageTokens // observed token category counts
	// RequestCount is forwarded to custom statistics cards when UsageUnits is
	// nonpositive. Catalog token fallback computes token buckets directly through
	// modelFileStatsCostAtWithCatalogTime, so operation count does not affect it.
	RequestCount int // observed priced operation count
	// UsageUnits replaces RequestCount when positive in per-request, image, or
	// video provider-statistics cards (for example video seconds or GIF frames).
	UsageUnits float64 // continuous billable unit quantity
	// SizeTier selects labeled tiers on per-request, image, or video
	// provider-statistics cards. When empty, ImageUsage.Resolution is used if
	// present.
	SizeTier string // requested price tier label
	// DefaultCacheWriteFamily supplies the protocol fallback cache-write TTL pair
	// for both custom statistics cards and catalog token fallback.
	DefaultCacheWriteFamily CacheWriteFamily // protocol fallback cache-write TTL family
	// ServiceTier and ReasoningEffort describe the final forwarded
	// modifiers used by catalog cost calculation. Direct custom statistics cards
	// use their own independent prices, while time-pricing-only cards inherit
	// catalog base costs computed with these forwarded modifiers.
	ServiceTier, ReasoningEffort string // ServiceTier: forwarded pricing tier; ReasoningEffort: forwarded effort value
}

// ResolveProviderStats returns a provider cost base from configured
// rules or catalog prices. A returned zero pointer is an explicit
// custom cost; nil lets the usage writer retain its total-cost
// base before applying the provider multiplier.
//
// Missing resolver/source, an empty upstream model, source errors,
// or nil configuration return nil before custom or catalog pricing.
// Loaded rules use the selected identity order and preserve a
// handled override. When no override is handled, an available
// calculator tries catalog token pricing with the final service tier
// and effort; its unavailable or nonpositive result also becomes nil.
func (r *PriceResolver) ResolveProviderStats(ctx context.Context, input ProviderStatsCostInput) *float64 {
	cost, _ := r.ResolveProviderStatsWithMode(ctx, input)
	return cost
}

// ResolveProviderStatsWithMode resolves provider expense and its pricing unit.
// A missing source or unavailable amount returns nil; token catalog fallbacks
// return token mode, and explicit free custom cards preserve their selected mode.
//
// The amount and unit come from the same configured rule snapshot and ordered
// model candidates. Token cards evaluate TimePricing at input.PricingAt using
// the calculator's timezone loader; cards with only TimePricing lazily query
// the catalog base for UpstreamModel with catalog built-in time pricing
// suppressed so only one time schedule applies. System accounting needs both
// amount and mode to distinguish partial token costs from an operation charge
// that requires a completed request.
func (r *PriceResolver) ResolveProviderStatsWithMode(ctx context.Context, input ProviderStatsCostInput) (*float64, purepricing.BillingMode) {
	if r == nil || r.providerStats == nil || input.UpstreamModel == "" {
		return nil, ""
	}
	configPricing, err := r.providerStats.ProviderStatsGroup(ctx, input.GroupID)
	// A failed statistics read supplies no trusted rule configuration.
	// Return nil to the usage consumer instead of continuing into
	// catalog calculation as though the configuration had been loaded.
	if err != nil || configPricing == nil {
		return nil, ""
	}
	loadLocation := purepricing.LoadPricingLocation
	if r.calculator != nil && r.calculator.options.LoadLocation != nil {
		loadLocation = r.calculator.options.LoadLocation
	}
	var catalogBase func() *float64
	if r.calculator != nil && !input.DisableCatalogFallback {
		var cachedCost *float64
		var resolvedCatalog bool
		// Compute the catalog token base lazily and at most once so
		// time-pricing-only rules do not repeat lookups across candidate names.
		catalogBase = func() *float64 {
			if !resolvedCatalog {
				cachedCost = r.calculator.modelFileStatsCostAtWithCatalogTime(
					input.UpstreamModel,
					input.Tokens,
					input.ServiceTier,
					input.ReasoningEffort,
					input.DefaultCacheWriteFamily,
					input.PricingAt,
					false,
				)
				resolvedCatalog = true
			}
			return cachedCost
		}
	}
	sizeTier := strings.TrimSpace(input.SizeTier)
	if sizeTier == "" && input.ImageUsage != nil {
		sizeTier = input.ImageUsage.Resolution
	}
	if cost, mode := purepricing.ResolveProviderStatsOverrideWithMode(purepricing.ProviderStatsInput{
		Rules:                   configPricing.Rules,
		ProviderID:              input.ProviderID,
		GroupID:                 input.GroupID,
		Models:                  ProviderStatsRuleModels(input.PreferRequestedModel, input.UpstreamModel, input.RequestedModel, input.MappedModel),
		Tokens:                  input.Tokens,
		RequestCount:            input.RequestCount,
		UsageUnits:              input.UsageUnits,
		SizeTier:                sizeTier,
		DefaultCacheWriteFamily: input.DefaultCacheWriteFamily,
		PricingAt:               input.PricingAt,
		LoadLocation:            loadLocation,
		CatalogBaseCost:         catalogBase,
	}); cost != nil {
		return cost, mode
	}
	if r.calculator == nil || input.DisableCatalogFallback {
		return nil, ""
	}
	if input.ImageUsage != nil {
		cost, err := purepricing.CatalogImageCost(r.calculator.RawModelPricing(input.UpstreamModel), *input.ImageUsage, input.RequestCount, 1)
		if err == nil {
			return &cost.TotalCost, purepricing.BillingModeImage
		}
	}
	// Loaded configuration supplied no custom cost. Catalog calculation
	// uses the upstream identity and forwarded modifiers as the
	// remaining source for this provider base.
	cost := r.calculator.modelFileStatsCostAtWithCatalogTime(
		input.UpstreamModel,
		input.Tokens,
		input.ServiceTier,
		input.ReasoningEffort,
		input.DefaultCacheWriteFamily,
		input.PricingAt,
		true,
	)
	if cost == nil {
		return nil, ""
	}
	return cost, purepricing.BillingModeToken
}

// ModelFileStatsCost calculates catalog token cost at unit user rate using
// normalized service tier and the supplied final effort. Its calculation uses
// direct catalog token rates regardless of operation counts. Errors, absent
// usage, and unpriced or negative results return nil, while explicitly free
// catalog models with positive token usage return a non-nil pointer to zero.
func (s *Calculator) ModelFileStatsCost(model string, tokens UsageTokens, serviceTier, effort string) *float64 {
	return s.modelFileStatsCostAtWithCatalogTime(model, tokens, serviceTier, effort, "", time.Time{}, true)
}

// modelFileStatsCostAtWithCatalogTime computes catalog token provider cost at
// the supplied instant, optionally applying catalog built-in time pricing. A
// zero instant delegates to the calculator clock for catalog calendar and
// schedule checks. Missing prices, empty token usage, and negative or nonfinite
// totals return nil; an explicitly priced free catalog model with positive
// usage returns a non-nil zero pointer so settlement does not fall back to the
// user-facing charge.
func (s *Calculator) modelFileStatsCostAtWithCatalogTime(
	model string,
	tokens UsageTokens,
	serviceTier, effort string,
	defaultFamily CacheWriteFamily,
	at time.Time,
	applyCatalogTime bool,
) *float64 {
	if s == nil || !purepricing.HasAnyStatsTokenUsage(tokens) {
		return nil
	}
	price, err := s.GetModelPricing(model)
	if err != nil || price == nil {
		return nil
	}
	catalogAt := at
	if catalogAt.IsZero() {
		catalogAt = s.options.Now()
	}
	effectivePrice := price
	if applyCatalogTime {
		effectivePrice = s.applyCatalogTimePricing(price, catalogAt)
	}
	breakdown := purepricing.ComputeTokenBreakdownAtWithFamily(
		effectivePrice,
		tokens,
		1,
		purepricing.NormalizeBillingServiceTier(serviceTier),
		true,
		catalogAt,
		defaultFamily,
	)
	if breakdown == nil {
		return nil
	}
	applyCostBreakdownMultiplier(breakdown, maxReasoningEffortBillingMultiplier(model, effort, price))
	if math.IsNaN(breakdown.TotalCost) || math.IsInf(breakdown.TotalCost, 0) || breakdown.TotalCost < 0 {
		return nil
	}
	if breakdown.TotalCost == 0 && !purepricing.HasAnyDisplayTokenPricing(price) {
		return nil
	}
	total := breakdown.TotalCost
	return &total
}

// ProviderStatsRuleModels returns trimmed identities in the order
// used for custom statistics cards. Without request preference or
// a requested name, it selects only upstream and returns nil
// when that name is empty. Exactly matching requested/upstream text
// with no different mapping also uses that single upstream candidate.
//
// With request preference and a differing identity, requested comes
// first, followed by the first optional mapped name and upstream.
// The shared helper removes empty and case-insensitive duplicate
// names while retaining the first spelling. Additional mapped
// arguments are ignored.
func ProviderStatsRuleModels(preferRequested bool, upstreamModel, requestedModel string, groupMappedModel ...string) []string {
	upstreamModel = strings.TrimSpace(upstreamModel)
	requestedModel = strings.TrimSpace(requestedModel)
	mappedModel := ""
	if len(groupMappedModel) > 0 {
		mappedModel = strings.TrimSpace(groupMappedModel[0])
	}
	if !preferRequested || requestedModel == "" ||
		(requestedModel == upstreamModel && (mappedModel == "" || mappedModel == requestedModel)) {
		if upstreamModel == "" {
			return nil
		}
		return []string{upstreamModel}
	}
	models := []string{requestedModel}
	models = append(models, mappedModel)
	models = append(models, upstreamModel)
	return purepricing.UniqueNonEmptyProviderStatsModels(models)
}
