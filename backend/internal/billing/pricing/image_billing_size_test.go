package pricing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestClassifyImageBillingTier supplies named tiers, pixel dimensions, and
// unresolved size text. Recognized values must return the expected longest-edge
// tier; empty, auto, and malformed values stay unresolved.
func TestClassifyImageBillingTier(t *testing.T) {
	tests := []struct {
		name     string // subtest display case label
		size     string // supplied image-size spelling
		wantTier string // expected normalized billing tier
		wantOK   bool   // expected size recognition flag
	}{
		{name: "explicit 2k square", size: "2048x2048", wantTier: "2K", wantOK: true},
		{name: "explicit 2k landscape", size: "2048x1152", wantTier: "2K", wantOK: true},
		{name: "explicit 4k landscape", size: "3840x2160", wantTier: "4K", wantOK: true},
		{name: "explicit 4k portrait", size: "2160x3840", wantTier: "4K", wantOK: true},
		{name: "long edge 1k", size: "1024X768", wantTier: "1K", wantOK: true},
		{name: "long edge 2k", size: "1280x768", wantTier: "2K", wantOK: true},
		{name: "long edge 4k", size: "2560x1600", wantTier: "4K", wantOK: true},
		{name: "panoramic 4k 16:9 stays 4k", size: "5440x3060", wantTier: "4K", wantOK: true},
		{name: "panoramic 4k 4:1 stays 4k", size: "8192x2048", wantTier: "4K", wantOK: true},
		{name: "panoramic 4k 8:1 stays 4k", size: "11264x1408", wantTier: "4K", wantOK: true},
		{name: "8k square", size: "8192x8192", wantTier: "8K", wantOK: true},
		{name: "8k uhd landscape", size: "7680x4320", wantTier: "8K", wantOK: true},
		{name: "8k 16:9", size: "10880x6120", wantTier: "8K", wantOK: true},
		{name: "8k panoramic 8:1", size: "22528x2816", wantTier: "8K", wantOK: true},
		{name: "tier string 512", size: "512", wantTier: "512", wantOK: true},
		{name: "tier string 1k", size: "1k", wantTier: "1K", wantOK: true},
		{name: "tier string 8k", size: "8k", wantTier: "8K", wantOK: true},
		{name: "empty", size: "", wantOK: false},
		{name: "auto", size: "auto", wantOK: false},
		{name: "invalid", size: "not-a-size", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotTier, gotOK := ClassifyImageBillingTier(tt.size)
			require.Equal(t, tt.wantOK, gotOK)
			require.Equal(t, tt.wantTier, gotTier)
		})
	}
}

// TestResolveImageBillingSize combines supplied sizes with output dimensions of
// differing tiers. It checks output precedence, recognized counts, retained
// display text, input selection, and the 2K default.
func TestResolveImageBillingSize(t *testing.T) {
	tests := []struct {
		name          string         // subtest display case label
		inputSize     string         // supplied input-size evidence
		outputSizes   []string       // reported output-size evidence
		wantBilling   string         // expected selected billing tier
		wantOutput    string         // expected first output display
		wantSource    string         // expected selection evidence label
		wantBreakdown map[string]int // expected recognized output-tier counts
	}{
		{
			name:          "output wins over input",
			inputSize:     "1024x1024",
			outputSizes:   []string{"3840x2160"},
			wantBilling:   "4K",
			wantOutput:    "3840x2160",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"4K": 1},
		},
		{
			name:        "input fallback",
			inputSize:   "1024x1024",
			wantBilling: "1K",
			wantSource:  ImageSizeSourceInput,
		},
		{
			name:        "auto defaults",
			inputSize:   "auto",
			wantBilling: "2K",
			wantSource:  ImageSizeSourceDefault,
		},
		{
			name:        "empty defaults",
			inputSize:   "",
			wantBilling: "2K",
			wantSource:  ImageSizeSourceDefault,
		},
		{
			name:        "invalid defaults",
			inputSize:   "largest",
			wantBilling: "2K",
			wantSource:  ImageSizeSourceDefault,
		},
		{
			name:          "mixed output chooses highest tier",
			inputSize:     "1024x1024",
			outputSizes:   []string{"1024x1024", "3840x2160", "1280x720"},
			wantBilling:   "4K",
			wantOutput:    "1024x1024",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"1K": 1, "2K": 1, "4K": 1},
		},
		{
			name:        "unparseable output falls back to parseable input",
			inputSize:   "2048x1152",
			outputSizes: []string{"auto"},
			wantBilling: "2K",
			wantOutput:  "auto",
			wantSource:  ImageSizeSourceInput,
		},
		{
			name:          "explicit 512 input preserves true 512 output tier",
			inputSize:     "512",
			outputSizes:   []string{"512x512"},
			wantBilling:   "512",
			wantOutput:    "512x512",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"512": 1},
		},
		{
			name:          "explicit 512 input promotes larger 1024 output to 1K",
			inputSize:     "512",
			outputSizes:   []string{"1024x1024"},
			wantBilling:   "1K",
			wantOutput:    "1024x1024",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"1K": 1},
		},
		{
			name:          "8K output outranks 4K and populates 8K breakdown",
			inputSize:     "8K",
			outputSizes:   []string{"8192x2048", "10880x6120"},
			wantBilling:   "8K",
			wantOutput:    "8192x2048",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"4K": 1, "8K": 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveImageBillingSize(tt.inputSize, tt.outputSizes)
			require.Equal(t, tt.wantBilling, got.BillingSize)
			require.Equal(t, tt.inputSize, got.InputSize)
			require.Equal(t, tt.wantOutput, got.OutputSize)
			require.Equal(t, tt.wantSource, got.Source)
			require.Equal(t, tt.wantBreakdown, got.Breakdown)
		})
	}
}

// TestDefaultImagePrice_512TierAnd1KFallback evaluates explicit 512 catalog
// and configured image-card entries alongside entries that list only 1K and 2K.
// Explicit 512 amounts must win first, and omitted 512 amounts must fall back to
// 1K rather than borrowing the 2K default.
func TestDefaultImagePrice_512TierAnd1KFallback(t *testing.T) {
	price, ok := DefaultImagePrice(&CatalogModelPricing{
		ImagePrices: MediaPrices{"512": 0.045, "1K": 0.067, "2K": 0.101},
	}, "512")
	require.True(t, ok)
	require.InDelta(t, 0.045, price, 1e-12)

	fallback, ok := DefaultImagePrice(&CatalogModelPricing{
		ImagePrices: MediaPrices{"1K": 0.067, "2K": 0.101},
	}, "512")
	require.True(t, ok)
	require.InDelta(t, 0.067, fallback, 1e-12)

	oneK := 0.04
	twoK := 0.08
	cardResolved := &ResolvedPricing{
		Mode: BillingModeImage,
		RequestTiers: []PricingInterval{
			{TierLabel: "1K", PerRequestPrice: &oneK},
			{TierLabel: "2K", PerRequestPrice: &twoK},
		},
	}
	cardPrice, ok := ConfiguredImageUnitPrice(cardResolved, "512")
	require.True(t, ok)
	require.InDelta(t, 0.04, cardPrice, 1e-12)
}

// TestResolveImageCharge separates the provider's independently priced tier
// from the original hint and observed output, including non-square images.
func TestResolveImageCharge(t *testing.T) {
	for _, tt := range []struct {
		fixed, want, source string
	}{
		{"", "4K", ImageSizeSourceOutput},
		{"auto", "4K", ImageSizeSourceOutput},
		{"1024x1024", "4K", ImageSizeSourceOutput},
		{"unexpected", "4K", ImageSizeSourceOutput},
		{" 1.5k ", "1.5K", ImageSizeSourceInput},
	} {
		got := ResolveImageCharge("2K", []string{"3072x2048"}, tt.fixed, 1)
		require.Equal(t, tt.want, got.BillingSize, tt.fixed)
		require.Equal(t, tt.source, got.Source)
		require.Equal(t, "2K", got.InputSize)
		require.Equal(t, "3072x2048", got.OutputSize)
		require.Equal(t, map[string]int{tt.want: 1}, got.Breakdown)
	}
	require.Equal(t, "2K", ResolveImageCharge("", []string{"1536x1024"}, "", 1).BillingSize)
	require.Equal(t, "1.5K", ResolveImageCharge("", nil, "1.5K", 1).BillingSize)
}
