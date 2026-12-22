package pricing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTokenEstimationGeometry covers date snapshots, deployment aliases, aspect
// ratio ties and staged ceilings. A mask and source count as two inputs
// regardless of the number of frames or images returned.
func TestTokenEstimationGeometry(t *testing.T) {
	for _, sample := range []struct {
		model   string // upstream model spelling
		size    string // requested pixel geometry
		quality string // selected rendering quality
		want    int    // tokens per frame
	}{
		{"openai/gpt-image-2-2026-04-21", "2048x2048", "medium", 3568},
		{"gpt-image-2-5-flare-official", "auto", "auto", 439},
		{"gpt-image-2.5-sunburst-2026-09-08", "1024x1024", "high", 1756},
		{"gpt-image-2.6", "1024x800", "low", 572},
		{"gpt-image-2.6", "2048x896", "medium", 763},
		{"gpt-image-2-6-flare", "896x2048", "medium", 763},
		{"gpt-image-2.6", "1024x1024", "xhigh", 3122},
		{"gpt-image-2.6", "1024x1024", "max", 7024},
		{"gpt-image-1.5", "1536x1024", "high", 6240},
		{"chatgpt-image-latest", "auto", "auto", 1056},
	} {
		rule := ImageTokenRules(sample.model, "draw")
		usage := rule.Estimate(ImageTokenEstimateInput{ImageSize: sample.size, Quality: sample.quality})
		require.Equal(t, sample.want, usage.ImageOutputTokens, sample.model)
	}
	rule := ImageTokenRules("opaque", "gpt-image-2.6-sunburst")
	usage := rule.Estimate(ImageTokenEstimateInput{ImageSize: "auto", FrameCount: 3, SourceCount: 1, HasMask: true})
	require.Equal(t, 2200, usage.ImageInputTokens)
	require.Equal(t, 2232, usage.InputTokens)
	require.Equal(t, 1449*3, usage.OutputTokens)
	require.Nil(t, ImageTokenRules("xai/grok-imagine-image-2.0", "draw"))
	require.Nil(t, ImageTokenRules("deployment", "grok-imagine-image-2.0"))
}

// TestTokenEstimationGemini separates input, thinking and image token counts.
// Resolution affects each family's output independently of the different rates
// for a Pro reference and a reference at the smallest Flash tier.
func TestTokenEstimationGemini(t *testing.T) {
	for model, counts := range map[string][]int{
		"gemini-2.5-flash-image":            {0, 1290, 0, 0, 0},
		"google/gemini-3-pro-image-preview": {0, 1120, 1120, 2000, 0},
		"nano-banana-pro":                   {0, 1120, 1120, 2000, 0},
		"gemini-3.1-flash-image":            {747, 1120, 1680, 2520, 0},
		"nano-banana-2":                     {747, 1120, 1680, 2520, 0},
		"gemini-3.1-flash-lite-image":       {0, 1120, 0, 0, 0},
		"gemini-nano-banana-2.1":            {0, 1120, 1680, 3780, 0},
		"nano-banana-3":                     {0, 1120, 1680, 3780, 11340},
	} {
		rule := ImageTokenRules(model, "alias")
		for i, tier := range []string{"512", "1K", "2K", "4K", "8K"} {
			require.Equal(t, counts[i], rule.Tiers[tier], model+"/"+tier)
			if counts[i] == 0 {
				continue
			}
			usage := rule.Estimate(ImageTokenEstimateInput{ImageSize: tier, ThinkingLevel: "high", SourceCount: 1})
			require.Equal(t, counts[i]+2048, usage.OutputTokens)
			wantRef := 1120
			if tier == "512" || model == "nano-banana-pro" || model == "google/gemini-3-pro-image-preview" {
				wantRef = 560
			}
			require.Equal(t, wantRef, usage.ImageInputTokens)
		}
	}
}

// TestGeminiOutputTier verifies resolution inference on non-square images.
// Both orientations must retain the original nominal area tier when an
// upstream relay supplies image bytes but omits the usage report.
func TestGeminiOutputTier(t *testing.T) {
	for _, sample := range []struct {
		width  int    // width in pixels
		height int    // height in pixels
		tier   string // nominal generation resolution
	}{
		{512, 512, "512"},
		{2048, 512, "1K"},
		{832, 1248, "1K"},
		{1664, 2496, "2K"},
		{3328, 4992, "4K"},
		{9984, 6656, "8K"},
	} {
		require.Equal(t, sample.tier, geminiOutputTier(sample.width, sample.height))
		require.Equal(t, sample.tier, geminiOutputTier(sample.height, sample.width))
	}
}

// TestTokenEstimationForPrefersResolvedReferenceModel checks that custom public
// and upstream image aliases inherit the exact estimation family of their
// configured reference_model instead of falling back to the generic preset.
func TestTokenEstimationForPrefersResolvedReferenceModel(t *testing.T) {
	geminiRef := ImageTokenRules("google/gemini-3.1-flash-image", "relay-upstream-v1", "studio-pro-draw")
	require.NotNil(t, geminiRef)
	require.Equal(t, "tier", geminiRef.Algorithm)
	require.Equal(t, 2520, geminiRef.Tiers["4K"])

	gpt26Ref := ImageTokenRules("gpt-image-2.6", "relay-upstream-v1", "studio-pro-draw")
	require.NotNil(t, gpt26Ref)
	require.Equal(t, "grid", gpt26Ref.Algorithm)
	require.Equal(t, 4.2, gpt26Ref.Multipliers["low"])

	require.Nil(t, ImageTokenRules("xai/grok-imagine-image-2.0", "relay-upstream-v1", "studio-pro-draw"))
}
