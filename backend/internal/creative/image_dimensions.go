package creative

import (
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// image_dimensions.go delegates size-mode inference and pixel-dimension
// validation to the shared gateway/image contract package.

// EffectiveMediaSizeMode returns the explicit or inferred geometry mode for
// media capabilities.
func EffectiveMediaSizeMode(media *modelcatalog.MediaCapabilities) string {
	return gatewayimage.EffectiveMediaSizeMode(media)
}

// ParsePixelDimensions parses a positive "WIDTHxHEIGHT" string into width and height.
func ParsePixelDimensions(raw string) (width int, height int, ok bool) {
	return gatewayimage.ParsePixelDimensions(raw)
}

// FormatPixelDimensions formats positive width and height integers as "WIDTHxHEIGHT".
func FormatPixelDimensions(width, height int) string {
	return gatewayimage.FormatPixelDimensions(width, height)
}

// ValidateCustomDimensions checks width and height against spec's bounds.
func ValidateCustomDimensions(width, height int, spec *modelcatalog.CustomImageSizeCapabilities) error {
	return gatewayimage.ValidateCustomDimensions(width, height, spec)
}

// ExecutionRouteSupportsImageSize reports whether media accepts imageSize.
func ExecutionRouteSupportsImageSize(media *modelcatalog.MediaCapabilities, imageSize string) bool {
	return gatewayimage.ExecutionRouteSupportsImageSize(media, imageSize)
}
