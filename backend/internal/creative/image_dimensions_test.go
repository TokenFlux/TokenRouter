package creative

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// image_dimensions_test.go exercises custom pixel dimension validation and
// route size admissibility checks for Creative Studio image models. Boundary
// cases cover step multiples, minimum and maximum edges, total pixel area, and
// aspect-ratio caps alongside legacy tier compatibility.

// TestValidateCustomDimensionsEnforcesStepAreaAndAspectBounds reproduces valid
// and out-of-bounds pixel geometries against GPT Image 2 custom dimension limits.
// It verifies step-16 alignment, minimum and maximum edges, 4K total pixel area,
// 3:1 aspect-ratio rejection, and worker route admissibility.
func TestValidateCustomDimensionsEnforcesStepAreaAndAspectBounds(t *testing.T) {
	spec := &modelcatalog.CustomImageSizeCapabilities{
		AllowAuto:      new(true),
		Step:           16,
		MinWidth:       480,
		MaxWidth:       3840,
		MinHeight:      480,
		MaxHeight:      3840,
		MinPixels:      655360,
		MaxPixels:      8294400,
		MaxAspectRatio: 3,
	}

	require.NoError(t, ValidateCustomDimensions(1024, 1024, spec))
	require.NoError(t, ValidateCustomDimensions(816, 816, spec))
	require.NoError(t, ValidateCustomDimensions(1024, 640, spec))
	require.NoError(t, ValidateCustomDimensions(3840, 2160, spec))
	require.NoError(t, ValidateCustomDimensions(2160, 3840, spec))
	require.NoError(t, ValidateCustomDimensions(1376, 480, spec))

	require.ErrorContains(t, ValidateCustomDimensions(1000, 1024, spec), "multiples of 16")
	require.ErrorContains(t, ValidateCustomDimensions(256, 256, spec), "at least 480")
	require.ErrorContains(t, ValidateCustomDimensions(800, 800, spec), "at least 655360")
	require.ErrorContains(t, ValidateCustomDimensions(3840, 3840, spec), "exceeds limit 8294400")
	require.ErrorContains(t, ValidateCustomDimensions(2048, 512, spec), "exceeds maximum 3.00:1")

	customMode := modelcatalog.ImageSizeModeCustomDimensions
	media := &modelcatalog.MediaCapabilities{
		ImageSizeMode: &customMode,
		ImageSizes:    []string{"auto", "1024x1024"},
		CustomSize:    spec,
	}
	require.True(t, gatewayimage.ExecutionRouteSupportsImageSize(media, "auto"))
	require.True(t, gatewayimage.ExecutionRouteSupportsImageSize(media, "1920x1088"))
	require.True(t, gatewayimage.ExecutionRouteSupportsImageSize(media, "2K"))
	require.False(t, gatewayimage.ExecutionRouteSupportsImageSize(media, "1920x1080"))
}

// TestPartialCustomSizeOverridePreservesInheritedBoundsAndExplicitAutoDisable
// merges a partial custom_size override that disables allow_auto and narrows
// max_width onto GPT Image 2 family defaults. It verifies that inherited bounds
// survive, explicit allow_auto=false serializes to JSON, and out-of-bounds
// presets disappear from catalog capabilities and worker route checks.
func TestPartialCustomSizeOverridePreservesInheritedBoundsAndExplicitAutoDisable(t *testing.T) {
	customMode := modelcatalog.ImageSizeModeCustomDimensions
	base := modelcatalog.Attributes{
		Media: &modelcatalog.MediaCapabilities{
			ImageSizeMode: &customMode,
			ImageSizes:    []string{"auto", "1024x1024", "2048x1152", "3840x2160"},
			CustomSize: &modelcatalog.CustomImageSizeCapabilities{
				AllowAuto:      new(true),
				Step:           16,
				MinWidth:       480,
				MaxWidth:       3840,
				MinHeight:      480,
				MaxHeight:      3840,
				MinPixels:      655360,
				MaxPixels:      8294400,
				MaxAspectRatio: 3,
			},
		},
	}
	patch := modelcatalog.Attributes{
		Media: &modelcatalog.MediaCapabilities{
			CustomSize: &modelcatalog.CustomImageSizeCapabilities{
				AllowAuto: new(false),
				MaxWidth:  2048,
			},
		},
	}

	merged := modelcatalog.Merge(base, patch)
	require.NotNil(t, merged.Media)
	require.NotNil(t, merged.Media.CustomSize)
	require.False(t, merged.Media.CustomSize.AllowsAuto())
	require.Equal(t, 16, merged.Media.CustomSize.Step)
	require.Equal(t, 480, merged.Media.CustomSize.MinWidth)
	require.Equal(t, 2048, merged.Media.CustomSize.MaxWidth)
	require.Equal(t, 3840, merged.Media.CustomSize.MaxHeight)

	encoded, err := json.Marshal(merged.Media.CustomSize)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"allow_auto":false`)

	caps := CreativeCapabilitiesForModel("openai", "gpt-image-2.5", merged)
	require.Equal(t, []string{"1024x1024", "2048x1152"}, caps.PixelSizes)
	require.False(t, gatewayimage.ExecutionRouteSupportsImageSize(merged.Media, "auto"))
	require.False(t, gatewayimage.ExecutionRouteSupportsImageSize(merged.Media, "3840x2160"))
	require.True(t, gatewayimage.ExecutionRouteSupportsImageSize(merged.Media, "2048x1152"))
}
