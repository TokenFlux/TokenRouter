package usage

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	purepricing "github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// system_usage.go prices internal model observations and submits immutable
// records to provider-only settlement. System requests retain measured usage
// even when execution fails, but missing usage must not become a zero-token
// free request. Successful operation-priced responses can establish their
// units without token counters, while token pricing requires observed usage.
//
// Pricing runs once before persistence retries, so a changing catalog cannot
// change the fingerprint of a previously submitted attempt. Persistence uses
// a bounded context independent of client cancellation and retries the same
// row. It never repeats model execution. The injected writer owns atomic
// ledger, provider quota, and analytical-row persistence.

// SystemRecorder resolves system costs through shared billing services and
// writes provider-only settlement with no customer funding identity.
type SystemRecorder struct {
	// RequiresExplicitPricing identifies provider aliases that cannot borrow a
	// different vendor's catalog price. Nil preserves unrestricted catalog lookup.
	RequiresExplicitPricing func(platform, model string) bool

	Calculator *billing.Calculator    // shared cost arithmetic service
	Resolver   *billing.PriceResolver // shared pricing rule resolver
	// Save must atomically claim the attempt, update provider spending, and
	// persist the row. Repeated calls receive the same immutable financial data.
	Save func(context.Context, *UsageLog, string) error
}

// Record prices and persists a complete, exclusively owned system observation.
// The caller supplies source, provider, usage state, and immutable attribution;
// no prompt or response body is accepted. Returned errors describe recording,
// not upstream execution, and callers report them without repeating inference.
//
// Already observed work survives caller cancellation through a five-second
// persistence budget. Three attempts share one frozen calculation. Unknown
// costs remain explicitly unknown, while partial measured costs can increment
// provider spending without implying the entire request cost is known.
// @project-doc docs/domains/routing_and_billing.md#system_model_cost
func (r *SystemRecorder) Record(ctx context.Context, row *UsageLog, providerType string) error {
	if row == nil || row.SystemUsage == nil || !ValidRequestSource(row.RequestSource) || row.RequestSource == "" || row.RequestSource == "system" || row.RequestSource == "all" || row.RequestSource == SourceUser {
		return errors.New("invalid system usage observation")
	}
	if r == nil || r.Save == nil {
		return errors.New("system usage recorder unavailable")
	}
	// Caller cancellation must not erase completed upstream work. The independent
	// deadline bounds pricing and retries while keeping all attribution values.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	row.UserID, row.BillingUserID, row.APIKeyID = 0, 0, 0
	row.TeamID, row.SubscriptionID = nil, nil
	row.ActualCost, row.SubscriptionAmountUSD, row.BalanceAmountUSD = 0, 0, 0
	row.BillingAllocations = nil
	row.RateMultiplier = 1
	row.SystemUsage.CostState = "unknown"
	if row.ImageCount > 0 && row.VideoCount == 0 {
		// Probe transports may supply raw geometry or no dimensions. Apply
		// the same billing and persistence rules as user-facing exchanges.
		var fixed string
		if row.ImageUsage != nil {
			fixed = row.ImageUsage.Resolution
		}
		sizes := purepricing.ResolveImageCharge(systemString(row.ImageSize), []string{systemString(row.ImageOutputSize)}, fixed, row.ImageCount)
		row.ImageSize = &sizes.BillingSize
		row.ImageSizeSource = &sizes.Source
		row.ImageSizeBreakdown = sizes.Breakdown
		if row.ImageUsage != nil {
			row.ImageUsage.Resolution = sizes.BillingSize
		}
	}
	r.price(writeCtx, row)
	var err error
	for attempt := range 3 {
		if err = r.Save(writeCtx, row, providerType); err == nil {
			return nil
		}
		if attempt == 2 {
			break
		}
		// Retrying only persistence reuses the stable request identity and frozen
		// price; an unknown commit outcome therefore cannot charge the provider twice.
		timer := time.NewTimer(time.Duration(attempt+1) * 100 * time.Millisecond)
		select {
		case <-writeCtx.Done():
			timer.Stop()
			return errors.Join(err, writeCtx.Err())
		case <-timer.C:
		}
	}
	return fmt.Errorf("record system usage %s: %w", row.RequestID, err)
}

// price resolves a base price and an optional independent provider cost.
// Missing measurements or unavailable prices retain unknown cost; explicit
// zero prices remain calculated and no user charge is assigned.
//
// Provider cards use the same model ordering and multiplier as gateway
// reporting. Base pricing remains available when no separate provider card
// resolves, including catalog-only requests with no selected group. Standalone
// DeepSeek tool probes delegate to priceDeepSeekTool, while partial counters
// permit only token costs since failed operation counts do not establish
// completed image or per-request units.
func (r *SystemRecorder) price(ctx context.Context, row *UsageLog) {
	if r.Calculator == nil {
		return
	}
	if strings.TrimSpace(row.SystemUsage.DeepSeekTool) != "" {
		r.priceDeepSeekTool(ctx, row)
		return
	}
	tokens := purepricing.UsageTokens{
		InputTokens: row.InputTokens, OutputTokens: row.OutputTokens,
		CacheCreationTokens: row.CacheCreationTokens, CacheReadTokens: row.CacheReadTokens,
		CacheCreation5mTokens: row.CacheCreation5mTokens, CacheCreation1hTokens: row.CacheCreation1hTokens,
		CacheCreation30mTokens: row.CacheCreation30mTokens, CacheCreation12hTokens: row.CacheCreation12hTokens,
		ImageInputTokens:     row.ImageInputTokens,
		ImageCacheReadTokens: row.ImageCacheReadTokens, ImageOutputTokens: row.ImageOutputTokens,
	}
	defaultFamily := defaultCacheWriteFamilyForRow(row.Platform, row.Model)
	model := row.Model
	if row.UpstreamModel != nil && *row.UpstreamModel != "" {
		model = *row.UpstreamModel
	}
	if row.SystemUsage.PricingModel != "" {
		model = row.SystemUsage.PricingModel
	}
	count := max(1, row.ImageCount)
	input := billing.CostInput{
		Ctx: ctx, Model: model, GroupID: row.GroupID,
		ImageUsage: row.ImageUsage, Tokens: tokens, RequestCount: count, SizeTier: systemString(row.ImageSize),
		RateMultiplier: 1, PricingAt: row.CreatedAt,
		ServiceTier:             systemString(row.ServiceTier),
		ReasoningEffort:         systemString(row.ReasoningEffort),
		DefaultCacheWriteFamily: defaultFamily,
		Resolver:                r.Resolver,
	}
	cost, err := r.calculate(ctx, row, input)
	// Configured prices can name the requested or group-mapped alias rather
	// than the final provider model. Only unavailable earlier candidates fall
	// through, preserving explicit zero prices and each candidate's alias policy.
	for _, candidate := range []string{row.RequestedModel, row.SystemUsage.MappedModel} {
		if err == nil {
			break
		}
		if candidate == "" || candidate == model || candidate == input.Model {
			continue
		}
		input.Model = candidate
		cost, err = r.calculate(ctx, row, input)
	}
	if cost != nil && cost.BillingMode == "" {
		cost.BillingMode = "token"
	}
	costMode := "token"
	if cost != nil {
		costMode = cost.BillingMode
	}
	measured := row.SystemUsage.UsageState != "missing"
	if measured {
		settled := purepricing.SettleCacheWrite(purepricing.CacheWriteRates{}, tokens, defaultFamily, 0)
		if err == nil && cost != nil && cost.CacheWrite != nil {
			settled = *cost.CacheWrite
		}
		applySystemCacheWriteSettlement(row, settled)
	}
	if err == nil && cost != nil && ((cost.BillingMode == "token" && measured) || (cost.BillingMode != "token" && row.SystemUsage.Outcome == "success" && (cost.BillingMode != "image" || row.ImageCount > 0))) {
		row.TotalCost = cost.TotalCost
		row.InputCost, row.OutputCost = cost.InputCost, cost.OutputCost
		row.CacheCreationCost, row.CacheReadCost = cost.CacheCreationCost, cost.CacheReadCost
		row.ImageInputCost, row.ImageOutputCost = cost.ImageInputCost, cost.ImageOutputCost
		row.BillingMode = &cost.BillingMode
		row.ProviderStatsCost = &cost.TotalCost
		row.SystemUsage.PricingSource = "base"
		row.SystemUsage.CostState = "calculated"
	}
	if (measured || row.SystemUsage.Outcome == "success") && r.Resolver != nil {
		providerTokens := tokens
		if !measured {
			providerTokens = purepricing.UsageTokens{}
		}
		groupID := int64(0)
		if row.GroupID != nil {
			groupID = *row.GroupID
		}
		providerCost, providerMode := r.Resolver.ResolveProviderStatsWithMode(ctx, billing.ProviderStatsCostInput{
			ImageUsage: row.ImageUsage, PricingAt: row.CreatedAt,
			ProviderID: row.ProviderID, GroupID: groupID,
			DisableCatalogFallback: r.RequiresExplicitPricing != nil && r.RequiresExplicitPricing(row.Platform, model),
			UpstreamModel:          model, RequestedModel: row.RequestedModel, MappedModel: row.SystemUsage.MappedModel,
			PreferRequestedModel: row.Platform == "qoder",
			Tokens:               providerTokens, RequestCount: count,
			SizeTier:                systemString(row.ImageSize),
			DefaultCacheWriteFamily: defaultFamily,
			ServiceTier:             systemString(row.ServiceTier),
			ReasoningEffort:         systemString(row.ReasoningEffort),
		})
		if providerCost != nil && providerMode != "token" && (row.SystemUsage.Outcome != "success" || (providerMode == "image" && row.ImageCount == 0)) {
			// Partial tokens do not prove that an operation-priced model completed.
			// Retain its usage evidence, but do not substitute customer base prices
			// for a provider rule whose billing unit cannot yet be established.
			row.ProviderStatsCost = nil
			row.TotalCost, row.InputCost, row.OutputCost = 0, 0, 0
			row.CacheCreationCost, row.CacheReadCost = 0, 0
			row.ImageInputCost, row.ImageOutputCost = 0, 0
			row.SystemUsage.CostState = "unknown"
			return
		}
		if providerCost != nil {
			costMode = string(providerMode)
			row.ProviderStatsCost = providerCost
			row.SystemUsage.PricingSource = "provider"
			row.SystemUsage.CostState = "calculated"
		}
	}
	if row.SystemUsage.CostState == "calculated" && row.SystemUsage.UsageState == "partial" && costMode == "token" {
		row.SystemUsage.CostState = "partial"
	}
}

// priceDeepSeekTool prices a standalone DeepSeek Search, Fetch, OCR, TTS, or
// ASR probe using group billing settings or catalog operation defaults. Failed,
// nonfinite, or unpriced attempts remain unknown; zero-unit successes record
// zero provider expense without consulting per-request rules, while positive
// successes default ProviderStatsCost to catalog operation base cost unless a
// custom provider rule matches.
func (r *SystemRecorder) priceDeepSeekTool(ctx context.Context, row *UsageLog) {
	units := row.SystemUsage.DeepSeekUnits
	if row.SystemUsage.Outcome != "success" || math.IsNaN(units) || math.IsInf(units, 0) || units < 0 {
		return
	}
	settings := purepricing.DefaultBillingSettings()
	if r.Resolver != nil {
		settings = r.Resolver.BillingSettings(ctx, row.GroupID)
	}
	tool := strings.ToLower(strings.TrimSpace(row.SystemUsage.DeepSeekTool))
	quote := r.Calculator.DeepSeekToolDisplayPricing(tool, settings, 1)
	var breakdown *purepricing.CostBreakdown
	var toolUsage billing.DeepSeekToolUsage
	switch tool {
	case "search":
		if units > float64(math.MaxInt32) {
			return
		}
		calls := int(units)
		toolUsage.SearchCalls = calls
		breakdown = r.Calculator.CalculateDeepSeekSearchCost(calls, settings.DeepSeekSearchPricePer1k, 1)
	case "fetch":
		if units > float64(math.MaxInt32) {
			return
		}
		calls := int(units)
		toolUsage.FetchCalls = calls
		breakdown = r.Calculator.CalculateDeepSeekFetchCost(calls, settings.DeepSeekFetchPricePer1k, 1)
	case "ocr":
		if units > float64(math.MaxInt32) {
			return
		}
		pages := int(units)
		toolUsage.OCRPages = pages
		breakdown = r.Calculator.CalculateDeepSeekOCRCost(pages, settings.DeepSeekOCRPricePer1kPages, 1)
	case "tts":
		if units > float64(math.MaxInt32) {
			return
		}
		chars := int(units)
		toolUsage.TTSChars = chars
		breakdown = r.Calculator.CalculateDeepSeekTTSCost(chars, settings.DeepSeekTTSPricePer10kChars, 1)
	case "asr":
		// Bound ASR probe duration at 100 hours to match deepseek.MaxToolASRDurationMS.
		if units > 100.0 {
			return
		}
		toolUsage.ASRHours = units
		breakdown = r.Calculator.CalculateDeepSeekASRCost(units, settings.DeepSeekASRPricePerHour, 1)
	default:
		return
	}
	if quote.PriceStatus == "priced" {
		mode := string(purepricing.BillingModePerRequest)
		total := 0.0
		if breakdown != nil && breakdown.BillingMode != "" {
			mode = breakdown.BillingMode
			total = breakdown.TotalCost
		}
		row.TotalCost = total
		row.BillingMode = &mode
		if units == 0 {
			zero := 0.0
			row.ProviderStatsCost = &zero
			row.SystemUsage.PricingSource = "base"
			row.SystemUsage.CostState = "calculated"
			return
		}
		baseCost := r.Calculator.DefaultDeepSeekToolBaseCost(toolUsage)
		if baseCost == nil {
			baseCost = &total
		}
		row.ProviderStatsCost = baseCost
		row.SystemUsage.PricingSource = "base"
		row.SystemUsage.CostState = "calculated"
	}
	// Consult custom provider rules only when positive billable units occurred so
	// a per-request provider rule cannot bill zero-unit empty search or fetch probes.
	if units > 0 && r.Resolver != nil {
		groupID := int64(0)
		if row.GroupID != nil {
			groupID = *row.GroupID
		}
		model := row.Model
		if row.UpstreamModel != nil && *row.UpstreamModel != "" {
			model = *row.UpstreamModel
		}
		providerCost, _ := r.Resolver.ResolveProviderStatsWithMode(ctx, billing.ProviderStatsCostInput{
			PricingAt:      row.CreatedAt,
			ProviderID:     row.ProviderID,
			GroupID:        groupID,
			UpstreamModel:  model,
			RequestedModel: row.RequestedModel,
			MappedModel:    row.SystemUsage.MappedModel,
			RequestCount:   1,
			UsageUnits:     units,
		})
		if providerCost != nil {
			if row.BillingMode == nil {
				mode := string(purepricing.BillingModePerRequest)
				row.BillingMode = &mode
			}
			row.ProviderStatsCost = providerCost
			row.SystemUsage.PricingSource = "provider"
			row.SystemUsage.CostState = "calculated"
		}
	}
}

// systemString reads optional recorded text for shared pricing inputs. Nil
// returns empty text, while supplied values remain unchanged, leaving
// normalization and default interpretation to the pricing resolver.
func systemString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// defaultCacheWriteFamilyForRow selects the fallback cache-write TTL family
// from recorded platform or model prefixes when usage and price cards are flat.
func defaultCacheWriteFamilyForRow(platform, model string) purepricing.CacheWriteFamily {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "openai", "grok":
		return purepricing.CacheWriteFamilyOpenAI
	}
	normalized := strings.ToLower(strings.TrimSpace(model))
	for _, prefix := range []string{"gpt-", "chatgpt-", "o1", "o3", "o4", "codex"} {
		if strings.HasPrefix(normalized, prefix) {
			return purepricing.CacheWriteFamilyOpenAI
		}
	}
	return purepricing.CacheWriteFamilyClaude
}

// applySystemCacheWriteSettlement stores settled cache-write buckets and
// optional anomaly diagnostics onto a system usage row.
func applySystemCacheWriteSettlement(row *UsageLog, settled purepricing.CacheWriteSettlement) {
	row.CacheCreationTokens = settled.BilledTotal
	row.CacheCreation5mTokens = settled.Billed5m
	row.CacheCreation1hTokens = settled.Billed1h
	row.CacheCreation30mTokens = nil
	row.CacheCreation12hTokens = nil
	if settled.Billed30m != nil {
		row.CacheCreation30mTokens = new(*settled.Billed30m)
	}
	if settled.Billed12h != nil {
		row.CacheCreation12hTokens = new(*settled.Billed12h)
	}
	row.CacheWriteAnomaly = CloneCacheWriteAnomaly(settled.Anomaly)
}

// CloneCacheWriteAnomaly returns an independent copy of a cache-write anomaly
// record, including its optional 30m and 12h pointer fields.
func CloneCacheWriteAnomaly(src *purepricing.CacheWriteAnomaly) *purepricing.CacheWriteAnomaly {
	if src == nil {
		return nil
	}
	out := *src
	if src.Reported30m != nil {
		out.Reported30m = new(*src.Reported30m)
	}
	if src.Reported12h != nil {
		out.Reported12h = new(*src.Reported12h)
	}
	return &out
}

// calculate rejects unconfigured cross-vendor aliases before shared arithmetic.
// A real override or priced profile reference permits the alias; missing group
// context and catalog-only matches remain unavailable rather than borrowing a
// Claude price for a compatible provider's unrelated model. Resolved references
// retain their target identity in input.Resolved, so the subsequent calculator
// uses the same profile snapshot instead of rereading a changing mapping.
func (r *SystemRecorder) calculate(ctx context.Context, row *UsageLog, input billing.CostInput) (*purepricing.CostBreakdown, error) {
	if r.RequiresExplicitPricing != nil && r.RequiresExplicitPricing(row.Platform, input.Model) {
		if r.Resolver == nil || row.GroupID == nil {
			return nil, errors.New("system model requires explicit pricing")
		}
		resolved := r.Resolver.Resolve(ctx, billing.PricingInput{Model: input.Model, GroupID: row.GroupID})
		referencePriced := resolved.ConfiguredReference && r.Calculator.DisplayPricingWithResolvedMultipliers(input.Model, 1, resolved).PriceStatus == "priced"
		if !resolved.HasEffectiveOverridePricing() && !referencePriced {
			return nil, errors.New("system model requires explicit pricing")
		}
		input.Resolved = resolved
	}
	return r.Calculator.CalculateCostUnified(input)
}

// RecordImageSelection captures only the per-image pricing dimensions available
// before a system probe is sent. A served quality can supersede the estimate.
func (row *UsageLog) RecordImageSelection(operation, size, quality string, count int) {
	image := purepricing.ImageSelection(operation, size, quality, "", count)
	row.ImageUsage = &image
}
