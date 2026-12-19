package creative

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// TestCreativePublicListChecksConfiguredSettings lists one exact saved model
// through a counting provider. The response contains that model, records its
// support check, and leaves candidate inventory reads at zero.
func TestCreativePublicListChecksConfiguredSettings(t *testing.T) {
	fixture := &targetQueryFixture{}
	result, err := newTargetQueryPublic(fixture).ListModels(context.Background(), 1)
	require.NoError(t, err)
	require.Len(t, result.Data, 1)
	require.Equal(t, "gpt-image-2", result.Data[0].Model)
	require.Equal(t, []string{"gpt-image-2"}, fixture.checked)
	require.Zero(t, fixture.inventoryReads)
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
