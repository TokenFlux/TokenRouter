package billing

import (
	"context"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// media_pricing.go resolves per-image reservation prices through configured
// and catalog pricing.
// Studio and batch submissions reserve a fixed price for each image
// before final usage is available. Configured image or fixed request
// prices can supply that unit amount, including zero, while catalog
// media pricing supplies the eligible fallback.

// ImageUsage is the normalized media evidence shared by pricing, storage and usage logs.
type ImageUsage = pricing.ImageUsage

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
func (s *Calculator) resolvedImageUnitPrice(model, size string, resolved *ResolvedPricing) (float64, error) {
	if resolved != nil && resolved.LookupModel != nil {
		model = *resolved.LookupModel
	}
	return pricing.ResolveImageUnitPrice(resolved, s.RawModelPricing(model), size)
}

// ImageRateTable returns catalog units for the selected price identity. A
// custom per-image amount covers the full operation, including source images.
func (r *PriceResolver) ImageRateTable(resolved *ResolvedPricing, model string) (map[string]pricing.MediaPrices, *float64) {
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
func (s *Calculator) CalculateImageUsage(model, size string, quantity int, rate float64, image *ImageUsage) (*CostBreakdown, error) {
	if image == nil {
		return s.CalculateImageCost(model, size, quantity, rate)
	}
	return pricing.CatalogImageCost(s.RawModelPricing(model), *image, quantity, rate)
}
