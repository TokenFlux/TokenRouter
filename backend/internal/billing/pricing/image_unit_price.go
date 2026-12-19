package pricing

import (
	"fmt"
	"math"
	"strings"
)

// image_unit_price.go resolves and validates fixed image reservation prices.
// A fixed image reservation needs a price whose value does not depend on
// unknown token context. Configured image and per-request cards retain explicit
// zero prices, while catalog lookup supplies missing image dimensions only
// where the selected billing mode permits it.
//
// ConfiguredImageUnitPrice asks request-tier resolution for a known label or a
// safe default with no context count. ResolveImageUnitPrice then decides
// whether a missing configured price can use the same model's catalog media
// data. Per-request mode keeps missing prices unavailable, and a found invalid
// price produces an error instead of restarting source selection.

// AllowsCatalogCompositeImageFallback reports whether settlement and display
// may fall back to the catalog's composite quality-matrix and per-input-image
// rate table. Configured image cards (including partial per-size cards) return
// false so quoted and settled rates stay aligned via flat per-size fallback.
func AllowsCatalogCompositeImageFallback(resolved *ResolvedPricing) bool {
	return resolved == nil || resolved.ConfigPricing == nil
}

// ConfiguredImageUnitPrice returns a fixed card price and its presence for
// size. Image and per-request modes are eligible; nil or other modes return
// false. Empty image-mode size hints normalize to the shared 2K tier before
// request-tier lookup, and dimension-only per-request cards accept normalized
// pixel dimensions when exact labels miss.
func ConfiguredImageUnitPrice(resolved *ResolvedPricing, size string) (float64, bool) {
	if resolved == nil || resolved.Mode != BillingModeImage && resolved.Mode != BillingModePerRequest {
		return 0, false
	}
	lookupSize := strings.TrimSpace(size)
	if resolved.Mode == BillingModeImage && lookupSize == "" {
		// Treat omitted image size hints identically to auto so tiered image cards
		// resolve their 2K tier before falling back to any card-wide default.
		lookupSize = ImageBillingSize2K
	}
	if value, found := ResolveRequestUnitPrice(resolved, lookupSize, nil); found {
		return value, true
	}
	if resolved.Mode == BillingModePerRequest && isImageDimensionRequestCard(resolved.RequestTiers) {
		tier := NormalizeImageBillingTierOrDefault(lookupSize)
		if value, found := GetRequestTierPriceValue(resolved, tier); found {
			return value, true
		}
		if tier == ImageBillingSize512 {
			return GetRequestTierPriceValue(resolved, ImageBillingSize1K)
		}
	}
	return 0, false
}

// ValidateImageUnitPrice returns price when it is finite and nonnegative.
// Negative values, NaN, and either infinity return an error wrapping
// ErrModelPricingUnavailable, so callers can classify invalid fixed prices with
// other missing-price failures.
func ValidateImageUnitPrice(price float64) (float64, error) {
	if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 {
		return 0, fmt.Errorf("invalid image unit price: %w", ErrModelPricingUnavailable)
	}
	return price, nil
}

// ResolveImageUnitPrice selects and validates one fixed per-image price for
// size. A configured label or safe default wins, including an explicit zero.
// Missing image-card prices can use the supplied catalog entry; per-request
// cards require their own fixed price.
//
// Catalog selection stays within that entry's available dimensions or flat
// image price. A selected invalid value returns a pricing error and is not
// replaced by a different source, allowing reservation callers to reject that
// amount.
func ResolveImageUnitPrice(resolved *ResolvedPricing, catalog *CatalogModelPricing, size string) (float64, error) {
	price, found := ConfiguredImageUnitPrice(resolved, size)
	// A missing image dimension can use catalog media data; a per-request card
	// keeps its own fixed-price requirement.
	if !found && (resolved == nil || resolved.Mode != BillingModePerRequest) {
		price, found = DefaultImagePrice(catalog, size)
	}
	if !found {
		return 0, ErrModelPricingUnavailable
	}
	return ValidateImageUnitPrice(price)
}
