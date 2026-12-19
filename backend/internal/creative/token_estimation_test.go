package creative

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// token_estimation_test.go compares server estimates against recorded usage
// and browser contract fixtures. The samples use only sizes, qualities, token
// counts and amounts. The model rules are the same JSON documents loaded by
// the browser tests, so a wire or coefficient change must reach both suites.

// TestTokenEstimationReceipts prices eight anonymized calls at their effective
// group rate. Automatic options have separate expected and observed counts
// because the upstream provider can choose its own rendering settings.
func TestTokenEstimationReceipts(t *testing.T) {
	data, err := os.ReadFile("testdata/token_estimates.json")
	require.NoError(t, err)
	var samples []struct {
		Model    string  // requested model name
		Size     string  // submitted image geometry
		Quality  string  // submitted quality setting
		Tokens   int     // expected output estimate
		Hold     float64 // expected group reservation
		Observed int     // upstream image token count
		Actual   float64 // corresponding wallet charge
	}
	require.NoError(t, json.Unmarshal(data, &samples))
	require.Len(t, samples, 8)
	rates := &CreativeTokenPricingRates{InputPerToken: 5e-6, ImageOutputPerToken: 30e-6}
	// The sampled group billed eighty credits per base dollar.
	const rate = 80
	for _, sample := range samples {
		t.Run(sample.Model+"/"+sample.Size+"/"+sample.Quality, func(t *testing.T) {
			rule := tokenEstimationFor(sample.Model, "draw")
			usage := rule.Estimate(CreativeTokenEstimateInput{Prompt: "A red mug", ImageSize: sample.Size, Quality: sample.Quality})
			require.Equal(t, sample.Tokens, usage.ImageOutputTokens)
			require.Equal(t, 32, usage.InputTokens)
			if sample.Quality != "auto" && sample.Size != "auto" {
				require.Equal(t, sample.Observed, usage.ImageOutputTokens)
			}
			// Compare rounded decimal receipts while ignoring binary floating point noise.
			require.InDelta(t, sample.Hold, EstimateCreativeTokenBaseCostUSD(rates, usage)*rate, 1e-10)
			actual := image.TokenUsage{InputTokens: 19, OutputTokens: sample.Observed, ImageOutputTokens: sample.Observed}
			require.InDelta(t, sample.Actual, EstimateCreativeTokenBaseCostUSD(rates, actual)*rate, 1e-10)
		})
	}
}

// TestTokenEstimationWire checks the exact parameters consumed by the browser.
// Serialized values must remain compatible even when a provider maps a public
// alias to a model with different quality coefficients.
func TestTokenEstimationWire(t *testing.T) {
	data, err := os.ReadFile("testdata/token_rules.json")
	require.NoError(t, err)
	var fixtures map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fixtures))
	require.NotEmpty(t, fixtures)
	for model, want := range fixtures {
		got, err := json.Marshal(tokenEstimationFor(model, "custom"))
		require.NoError(t, err)
		require.JSONEq(t, string(want), string(got), model)
	}
}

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
		rule := tokenEstimationFor(sample.model, "draw")
		usage := rule.Estimate(CreativeTokenEstimateInput{ImageSize: sample.size, Quality: sample.quality})
		require.Equal(t, sample.want, usage.ImageOutputTokens, sample.model)
	}
	rule := tokenEstimationFor("opaque", "gpt-image-2.6-sunburst")
	usage := rule.Estimate(CreativeTokenEstimateInput{ImageSize: "auto", FrameCount: 3, SourceCount: 1, HasMask: true})
	require.Equal(t, 2200, usage.ImageInputTokens)
	require.Equal(t, 2232, usage.InputTokens)
	require.Equal(t, 1449*3, usage.OutputTokens)
	require.Nil(t, tokenEstimationFor("xai/grok-imagine-image-2.0", "draw"))
	require.Nil(t, tokenEstimationFor("deployment", "grok-imagine-image-2.0"))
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
		rule := tokenEstimationFor(model, "alias")
		for i, tier := range []string{"512", "1K", "2K", "4K", "8K"} {
			require.Equal(t, counts[i], rule.Tiers[tier], model+"/"+tier)
			if counts[i] == 0 {
				continue
			}
			usage := rule.Estimate(CreativeTokenEstimateInput{ImageSize: tier, ThinkingLevel: "high", SourceCount: 1})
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

// TestDeliveredTokenFallback keeps requested geometry when an output has no
// readable header. Multiple outputs share the text and reference charges,
// while the requested animation length scales only their image contribution.
func TestDeliveredTokenFallback(t *testing.T) {
	rule := tokenEstimationFor("gpt-image-2.6", "draw")
	payload := &image.TaskPayload{ImageSize: "1536x1024", Quality: "auto", SourceCount: 1, FrameCount: 3}
	outputs := []ProviderOutput{{Success: true, Mime: "image/png"}, {Success: true, Mime: "image/png"}}
	usage := rule.estimateDelivered(payload, outputs)
	require.Equal(t, 1132, usage.InputTokens)
	require.Equal(t, 2*3*1132, usage.ImageOutputTokens)
	payload.ImageSize = "auto"
	require.Equal(t, 2*3*1449, rule.estimateDelivered(payload, outputs).ImageOutputTokens)

	// Decoded positive GIF frame counts override the requested frame count.
	gifBytes := encodeTestGIF(t, 1024, 1024, 5)
	gifPayload := &image.TaskPayload{ImageSize: "1024x1024", Quality: "auto", FrameCount: 9}
	gifUsage := rule.estimateDelivered(gifPayload, []ProviderOutput{{Success: true, Mime: "image/gif", Bytes: gifBytes}})
	require.Equal(t, 5*1449, gifUsage.ImageOutputTokens)
}

// TestTokenEstimationForPrefersResolvedReferenceModel checks that custom public
// and upstream image aliases inherit the exact estimation family of their
// configured reference_model instead of falling back to the generic preset.
func TestTokenEstimationForPrefersResolvedReferenceModel(t *testing.T) {
	geminiRef := tokenEstimationFor("google/gemini-3.1-flash-image", "relay-upstream-v1", "studio-pro-draw")
	require.NotNil(t, geminiRef)
	require.Equal(t, "tier", geminiRef.Algorithm)
	require.Equal(t, 2520, geminiRef.Tiers["4K"])

	gpt26Ref := tokenEstimationFor("gpt-image-2.6", "relay-upstream-v1", "studio-pro-draw")
	require.NotNil(t, gpt26Ref)
	require.Equal(t, "grid", gpt26Ref.Algorithm)
	require.Equal(t, 4.2, gpt26Ref.Multipliers["low"])

	require.Nil(t, tokenEstimationFor("xai/grok-imagine-image-2.0", "relay-upstream-v1", "studio-pro-draw"))
}
