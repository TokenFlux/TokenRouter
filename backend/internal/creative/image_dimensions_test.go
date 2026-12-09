package creative

import (
	"testing"

	"github.com/stretchr/testify/require"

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
		AllowAuto:      true,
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
	require.True(t, ExecutionRouteSupportsImageSize(media, "auto"))
	require.True(t, ExecutionRouteSupportsImageSize(media, "1920x1088"))
	require.True(t, ExecutionRouteSupportsImageSize(media, "2K"))
	require.False(t, ExecutionRouteSupportsImageSize(media, "1920x1080"))
}
