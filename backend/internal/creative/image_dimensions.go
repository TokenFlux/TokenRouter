package creative

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// image_dimensions.go resolves model size modes and validates preset or custom
// pixel dimensions against catalog media capabilities.
// Creative Studio supports three geometry modes across vendors: resolution tiers
// paired with aspect ratios (Gemini and Grok), discrete pixel presets
// (GPT Image 1.x and DALL-E), and arbitrary step-aligned pixel dimensions
// (GPT Image 2.x). Centralizing mode inference and pixel bound checks keeps
// public request validation, catalog serialization, and worker route checks
// aligned on the same rules while accepting legacy tier labels on already
// queued tasks.

// EffectiveMediaSizeMode returns the explicit or inferred geometry mode for
// media capabilities. Models with custom-size bounds use custom_dimensions,
// models whose image_sizes are auto/WxH pixel tokens without aspect ratios use
// pixel_presets, and remaining models use resolution_and_aspect.
func EffectiveMediaSizeMode(media *modelcatalog.MediaCapabilities) string {
	if media == nil {
		return modelcatalog.ImageSizeModeResolutionAndAspect
	}
	if media.ImageSizeMode != nil {
		switch strings.TrimSpace(*media.ImageSizeMode) {
		case modelcatalog.ImageSizeModeCustomDimensions,
			modelcatalog.ImageSizeModePixelPresets,
			modelcatalog.ImageSizeModeResolutionAndAspect:
			return strings.TrimSpace(*media.ImageSizeMode)
		}
	}
	if media.CustomSize != nil {
		return modelcatalog.ImageSizeModeCustomDimensions
	}
	if len(media.ImageSizes) > 0 && len(media.AspectRatios) == 0 && allOpenAIPixelOrAutoSizes(media.ImageSizes) {
		return modelcatalog.ImageSizeModePixelPresets
	}
	return modelcatalog.ImageSizeModeResolutionAndAspect
}

// allOpenAIPixelOrAutoSizes reports whether every nonblank size entry is "auto"
// or a positive WIDTHxHEIGHT token.
func allOpenAIPixelOrAutoSizes(sizes []string) bool {
	count := 0
	for _, raw := range sizes {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		count++
		if strings.EqualFold(trimmed, "auto") {
			continue
		}
		if _, _, ok := ParsePixelDimensions(trimmed); !ok {
			return false
		}
	}
	return count > 0
}

// ParsePixelDimensions parses a positive "WIDTHxHEIGHT" string (ASCII x or X)
// into integer width and height values.
func ParsePixelDimensions(raw string) (width int, height int, ok bool) {
	trimmed := strings.TrimSpace(raw)
	sep := strings.IndexAny(trimmed, "xX")
	if sep <= 0 || sep >= len(trimmed)-1 {
		return 0, 0, false
	}
	w, errW := strconv.Atoi(trimmed[:sep])
	h, errH := strconv.Atoi(trimmed[sep+1:])
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// FormatPixelDimensions formats positive width and height integers into the
// canonical lowercase "WIDTHxHEIGHT" wire token.
func FormatPixelDimensions(width, height int) string {
	return fmt.Sprintf("%dx%d", width, height)
}

// ValidateCustomDimensions checks width and height against spec's step, edge,
// pixel-area, and aspect-ratio bounds, returning a descriptive validation
// failure message when out of range.
func ValidateCustomDimensions(width, height int, spec *modelcatalog.CustomImageSizeCapabilities) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("width and height must be positive integers")
	}
	if spec == nil {
		return nil
	}
	if spec.Step > 1 && (width%spec.Step != 0 || height%spec.Step != 0) {
		return fmt.Errorf("width and height must be multiples of %d", spec.Step)
	}
	if spec.MinWidth > 0 && width < spec.MinWidth {
		return fmt.Errorf("width must be at least %d", spec.MinWidth)
	}
	if spec.MaxWidth > 0 && width > spec.MaxWidth {
		return fmt.Errorf("width must be at most %d", spec.MaxWidth)
	}
	if spec.MinHeight > 0 && height < spec.MinHeight {
		return fmt.Errorf("height must be at least %d", spec.MinHeight)
	}
	if spec.MaxHeight > 0 && height > spec.MaxHeight {
		return fmt.Errorf("height must be at most %d", spec.MaxHeight)
	}
	pixels := int64(width) * int64(height)
	if spec.MinPixels > 0 && int64(spec.MinPixels) > pixels {
		return fmt.Errorf("total pixel area (%dx%d = %d) must be at least %d", width, height, pixels, spec.MinPixels)
	}
	if spec.MaxPixels > 0 && pixels > int64(spec.MaxPixels) {
		return fmt.Errorf("total pixel area (%dx%d = %d) exceeds limit %d", width, height, pixels, spec.MaxPixels)
	}
	if spec.MaxAspectRatio > 0 {
		ratio := float64(width) / float64(height)
		if height > width {
			ratio = float64(height) / float64(width)
		}
		// Add a tiny floating-point epsilon so exact ratios such as 3:1 (3.0)
		// never fail binary float division.
		if ratio > spec.MaxAspectRatio+1e-9 {
			return fmt.Errorf("aspect ratio %.2f:1 exceeds maximum %.2f:1", ratio, spec.MaxAspectRatio)
		}
	}
	return nil
}

// ExecutionRouteSupportsImageSize reports whether an execution route with media
// capabilities accepts imageSize. Legacy tier labels ("512", "1K", "2K", "4K",
// "8K") remain accepted for pixel_presets and custom_dimensions so tasks queued
// before upgrading still execute through fallback dimension mapping.
func ExecutionRouteSupportsImageSize(media *modelcatalog.MediaCapabilities, imageSize string) bool {
	trimmed := strings.TrimSpace(imageSize)
	if media == nil || trimmed == "" {
		return true
	}
	mode := EffectiveMediaSizeMode(media)
	switch mode {
	case modelcatalog.ImageSizeModeCustomDimensions:
		if strings.EqualFold(trimmed, "auto") {
			if media.CustomSize != nil && media.CustomSize.AllowAuto != nil {
				return *media.CustomSize.AllowAuto
			}
			return slices.Contains(media.ImageSizes, "auto")
		}
		if isLegacyImageTierLabel(trimmed) {
			return true
		}
		w, h, ok := ParsePixelDimensions(trimmed)
		if !ok {
			return false
		}
		return ValidateCustomDimensions(w, h, media.CustomSize) == nil
	case modelcatalog.ImageSizeModePixelPresets:
		if len(media.ImageSizes) == 0 {
			return true
		}
		return slices.Contains(media.ImageSizes, trimmed) || isLegacyImageTierLabel(trimmed)
	default:
		if media.ImageSizes == nil {
			return true
		}
		return slices.Contains(media.ImageSizes, trimmed)
	}
}

// isLegacyImageTierLabel reports whether value is an uppercase/lowercase tier
// token persisted by pre-upgrade creative runs.
func isLegacyImageTierLabel(value string) bool {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "512", "1K", "1.5K", "2K", "4K", "8K":
		return true
	default:
		return false
	}
}
