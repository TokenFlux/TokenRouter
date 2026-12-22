package billing

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// media_pricing.go resolves per-image reservation prices through configured
// and catalog pricing.
// Studio and API submissions reserve a fixed price for each image
// before final usage is available. Configured image or fixed request
// prices can supply that unit amount, including zero, while catalog
// media pricing supplies the eligible fallback.

var (
	ErrNoImageBenchmark     = errors.New("no image token benchmark")
	ErrInvalidImageEstimate = errors.New("invalid image estimate")
)

// ImageEstimate describes the billable operation after route selection.
// The charging identity can differ from the family used for geometry.
type ImageEstimate struct {
	PricingInput
	ReferenceModel string
	UpstreamModel  string
	RequestedModel string
	Operation      string
	ServiceTier    string
	Usage          pricing.ImageTokenEstimateInput
}

// ResolveImageUnitPrice returns a validated output rate for the requested size.
func (r *PriceResolver) ResolveImageUnitPrice(ctx context.Context, input PricingInput, size string) (float64, error) {
	if r == nil || r.calculator == nil || strings.TrimSpace(input.Model) == "" {
		return 0, pricing.ErrModelPricingUnavailable
	}
	resolved := r.Resolve(ctx, input)
	return r.calculator.resolvedImageUnitPrice(input.Model, size, resolved)
}

// resolvedImageUnitPrice selects a fixed image price from resolved settings
// and the model catalog. A per-request card lacking a fixed matching
// price cannot use catalog image fallback; missing or invalid unit
// prices return ErrModelPricingUnavailable.
func (s *Calculator) resolvedImageUnitPrice(model, size string, resolved *pricing.ResolvedPricing) (float64, error) {
	if resolved != nil && resolved.LookupModel != nil {
		model = *resolved.LookupModel
	}
	return pricing.ResolveImageUnitPrice(resolved, s.RawModelPricing(model), size)
}

// ImageRateTable returns catalog units for the selected price identity. A
// custom per-image amount covers the full operation, including source images.
func (r *PriceResolver) ImageRateTable(resolved *pricing.ResolvedPricing, model string) (map[string]pricing.MediaPrices, *float64) {
	if r == nil || r.calculator == nil {
		return nil, nil
	}
	if !pricing.AllowsCatalogCompositeImageFallback(resolved) {
		return nil, nil
	}
	if resolved != nil && resolved.LookupModel != nil {
		model = *resolved.LookupModel
	}
	return pricing.ImageRateTable(r.calculator.RawModelPricing(model), 1)
}

// CalculateImageUsage charges per-image catalog evidence for an actual operation.
func (s *Calculator) CalculateImageUsage(model, size string, quantity int, rate float64, image *pricing.ImageUsage) (*pricing.CostBreakdown, error) {
	if image == nil {
		return s.CalculateImageCost(model, size, quantity, rate)
	}
	return pricing.CatalogImageCost(s.RawModelPricing(model), *image, quantity, rate)
}

// EstimateImage computes unscaled USD and the peak factor separately so the
// same factor can price each eligible plan. A missing benchmark is distinct
// from an explicitly free card and never supplies a completion charge.
func (r *PriceResolver) EstimateImage(ctx context.Context, in ImageEstimate, at time.Time) (base, peak float64, err error) {
	if r == nil || r.calculator == nil || in.Model == "" {
		return 0, 1, pricing.ErrModelPricingUnavailable
	}
	settings := r.BillingSettings(ctx, in.GroupID)
	resolved := r.ResolveWithBillingSettings(ctx, in.PricingInput, settings)
	u := in.Usage
	if u.OutputCount < 0 || u.FrameCount < 0 || u.OutputCount > math.MaxInt/max(1, u.FrameCount) {
		return 0, 1, ErrInvalidImageEstimate
	}
	count := max(1, u.OutputCount)
	explicit := resolved != nil && (resolved.ConfigPricing != nil || resolved.ConfiguredReference)
	if !explicit || resolved.Mode != pricing.BillingModeToken {
		unit, unitErr := r.calculator.resolvedImageUnitPrice(in.Model, u.ImageSize, resolved)
		if unitErr == nil {
			if resolved != nil && resolved.Mode == pricing.BillingModePerRequest {
				return unit * float64(count), 1, nil
			}
			table, inputPrice := r.ImageRateTable(resolved, in.Model)
			var info *pricing.ImageUsage
			if len(table) > 0 || inputPrice != nil {
				selection := pricing.ImageSelection(in.Operation, u.ImageSize, u.Quality, "", u.SourceCount)
				if len(table) > 0 {
					price, ok := pricing.QualityPrice(table, selection.Resolution, selection.Quality)
					if !ok {
						return 0, 1, pricing.ErrModelPricingUnavailable
					}
					unit = price
				}
				if inputPrice != nil {
					selection.InputUnit = *inputPrice
				}
				info = &selection
			}
			estimate := pricing.ComputeImageBaseAmountUSD(pricing.ImageBaseCostInput{BaseUnitPrice: unit, ImageUsage: info, OutputCount: count, RequestedFrameCount: u.FrameCount, UseRequestedFrames: true})
			return estimate.BaseAmountUSD, 1, nil
		}
		if explicit {
			return 0, 1, unitErr
		}
	}
	if resolved == nil || resolved.IsUnpriced() || resolved.Mode != pricing.BillingModeToken {
		return 0, 1, pricing.ErrModelPricingUnavailable
	}
	rule := pricing.ImageTokenRules(in.ReferenceModel, in.UpstreamModel, in.RequestedModel)
	if rule == nil {
		return 0, 1, ErrNoImageBenchmark
	}
	tokens := rule.Estimate(u)
	if tokens.OutputTokens < 0 {
		return 0, 1, ErrInvalidImageEstimate
	}
	cost, err := r.calculator.CalculateCostUnified(CostInput{
		Ctx: ctx, Resolver: r, Resolved: resolved, Model: in.Model, GroupID: in.GroupID, Tokens: tokens,
		RequestCount: count, RateMultiplier: 1, PricingAt: at, ReasoningEffort: u.ThinkingLevel,
		ServiceTier: in.ServiceTier, DefaultCacheWriteFamily: pricing.CacheWriteFamilyOpenAI,
	})
	if err != nil {
		return 0, 1, err
	}
	if cost == nil {
		return 0, 1, pricing.ErrModelPricingUnavailable
	}
	return cost.TotalCost, settings.PeakMultiplierAt(at), nil
}
