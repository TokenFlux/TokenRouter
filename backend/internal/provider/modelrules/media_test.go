package modelrules

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Registered media models expose different image sizes and reference limits.
// Platform fixtures cover those differences together with input fidelity,
// video operations, and unknown Gemini and Grok suffixes that must remain
// outside their parameter registrations.

// TestMediaForModelRegisteredParameters checks image and video registrations
// across supported platforms. The returned size modes, size presets, reference
// counts, and special flags must match each model, while unregistered suffixes
// return nil.
func TestMediaForModelRegisteredParameters(t *testing.T) {
	gptImage1Presets := []string{"auto", "1024x1024", "1536x1024", "1024x1536"}
	gptImage2Presets := []string{
		"auto", "1024x1024", "1536x1024", "1024x1536",
		"2048x2048", "2048x1152", "1152x2048", "3840x2160", "2160x3840",
	}
	for _, tc := range []struct {
		// platform: lookup service identity; model: complete registered media model ID.
		platform, model string
		mode            string   // expected image geometry selection mode
		sizes           []string // expected supported image sizes or pixel presets
		references      int      // expected reference image limit
	}{
		{"openai", "gpt-image-1", "pixel_presets", gptImage1Presets, 16},
		{"openai", "gpt-image-1-mini", "pixel_presets", gptImage1Presets, 16},
		{"openai", "gpt-image-1.5", "pixel_presets", gptImage1Presets, 16},
		{"openai", "chatgpt-image-latest", "pixel_presets", gptImage1Presets, 16},
		{"openai", "dall-e-2", "pixel_presets", []string{"256x256", "512x512", "1024x1024"}, 1},
		{"openai", "dall-e-3", "pixel_presets", []string{"1024x1024", "1792x1024", "1024x1792"}, 0},
		{"openai", "gpt-image-2", "custom_dimensions", gptImage2Presets, 16},
		{"openai", "gpt-image-2.6", "custom_dimensions", gptImage2Presets, 16},
		{"grok", "grok-imagine-image", "resolution_and_aspect", []string{"1K", "2K"}, 3},
		{"grok", "grok-imagine-image-quality", "resolution_and_aspect", []string{"1K", "2K"}, 3},
		{"grok", "grok-imagine-image-2.0", "resolution_and_aspect", []string{"1K", "2K"}, 3},
		{"gemini", "gemini-2.5-flash-image", "resolution_and_aspect", []string{"1K"}, 3},
		{"gemini", "gemini-3.1-flash-lite-image", "resolution_and_aspect", []string{"1K"}, 14},
		{"gemini", "gemini-3.1-flash-image", "resolution_and_aspect", []string{"512", "1K", "2K", "4K"}, 14},
		{"gemini", "gemini-nano-banana-2.1", "resolution_and_aspect", []string{"1K", "2K", "4K"}, 14},
		{"gemini", "gemini-nano-banana-3", "resolution_and_aspect", []string{"1K", "2K", "4K", "8K"}, 14},
		{"gemini", "gemini-3-pro-image", "resolution_and_aspect", []string{"1K", "2K", "4K"}, 14},
		{"gemini", "gemini-3-pro-image-preview", "resolution_and_aspect", []string{"1K", "2K", "4K"}, 14},
		{"gemini", "gemini-2.0-flash-exp-image-generation", "resolution_and_aspect", []string{"1K"}, 1},
		{"openai", "gemini-3.1-flash-image", "resolution_and_aspect", []string{"512", "1K", "2K", "4K"}, 14},
	} {
		t.Run(tc.platform+"_"+tc.model, func(t *testing.T) {
			media := MediaForModel(tc.platform, tc.model)
			require.NotNil(t, media)
			require.NotNil(t, media.ImageSizeMode)
			require.Equal(t, tc.mode, *media.ImageSizeMode)
			require.Equal(t, tc.sizes, media.ImageSizes)
			require.Equal(t, tc.references, *media.MaxReferenceImages)
		})
	}
	require.Equal(t, []string{"low", "medium"}, MediaForModel("grok", "grok-imagine-image-2.0").Qualities)
	require.Equal(t, []string{"auto", "low", "medium", "high", "xhigh", "max"}, MediaForModel("openai", "gpt-image-2.6").Qualities)
	require.Equal(t, []string{"low", "medium", "high"}, MediaForModel("openai", "gpt-image-2.6").Complexities)
	require.Equal(t, []string{"low", "medium", "high"}, MediaForModel("openai", "gpt-image-2.6-sunburst").Complexities)
	require.Equal(t, []string{"low", "medium", "high"}, MediaForModel("openai", "gpt-image-2.6-flare").Complexities)
	require.Equal(t, []string{}, MediaForModel("openai", "gpt-image-2.5").Complexities)
	require.Equal(t, []string{}, MediaForModel("openai", "gpt-image-1.5").Complexities)
	require.Equal(t, []string{"png", "jpeg", "webp", "gif"}, MediaForModel("openai", "gpt-image-2.6").OutputFormats)
	require.Equal(t, new(false), MediaForModel("openai", "gpt-image-2").InputFidelity)
	require.NotNil(t, MediaForModel("openai", "gpt-image-2").CustomSize)
	require.Equal(t, 16, MediaForModel("openai", "gpt-image-2").CustomSize.Step)
	require.Equal(t, []string{"vivid", "natural"}, MediaForModel("openai", "dall-e-3").Styles)
	require.Equal(t, []string{"auto", "opaque", "transparent"}, MediaForModel("gemini", "gemini-nano-banana-3").BackgroundOptions)
	require.Equal(t, []string{"generate", "edit", "extend"}, MediaForModel("grok", "grok-imagine-video-1.5").VideoOperations)
	require.Nil(t, MediaForModel("gemini", "gemini-3-pro-image-future"))
	require.Nil(t, MediaForModel("grok", "grok-imagine-image-future"))
}
