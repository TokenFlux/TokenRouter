package pricing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestImageModeKeepsExplicitDefaultPrice combines a flat image default with an
// unlabeled context price. With context unknown, the fixed 2K lookup must
// return the flat default.
func TestImageModeKeepsExplicitDefaultPrice(t *testing.T) {
	base, tier := 0.2, 0.1
	resolved := ResolvePriceCards(&ModelPricingEntry{BillingMode: BillingModeImage, PerRequestPrice: &base, Intervals: []PricingInterval{{MinTokens: 100, PerRequestPrice: &tier}}}, nil, PricingSourceUnpriced, true)
	price, found := ConfiguredImageUnitPrice(resolved, "2K")
	require.True(t, found)
	require.Equal(t, base, price)
}

// TestConfiguredImageUnitPriceNormalizesPixelDimensionsAndAuto evaluates an
// image-mode price card declaring 1K, 2K, and 4K tiers alongside a distinct
// card default. It verifies that WxH pixel dimensions, auto, empty, and 512
// inputs match their canonical tier rates rather than falling back to default.
func TestConfiguredImageUnitPriceNormalizesPixelDimensionsAndAuto(t *testing.T) {
	fallback, oneK, twoK, fourK := 0.01, 0.04, 0.08, 0.16
	resolved := ResolvePriceCards(&ModelPricingEntry{
		BillingMode:     BillingModeImage,
		PerRequestPrice: &fallback,
		Intervals: []PricingInterval{
			{TierLabel: "1K", PerRequestPrice: &oneK},
			{TierLabel: "2K", PerRequestPrice: &twoK},
			{TierLabel: "4K", PerRequestPrice: &fourK},
		},
	}, nil, PricingSourceConfig, true)

	tests := []struct {
		name string  // subtest display case label
		size string  // requested image size or pixel dimensions
		want float64 // expected resolved unit price USD
	}{
		{name: "square 1K pixels", size: "1024x1024", want: oneK},
		{name: "custom 2K portrait pixels", size: "1200x1600", want: twoK},
		{name: "preset 2K landscape pixels", size: "1536x1024", want: twoK},
		{name: "custom 4K landscape pixels", size: "3840x2160", want: fourK},
		{name: "auto maps to 2K", size: "auto", want: twoK},
		{name: "empty maps to 2K", size: "", want: twoK},
		{name: "512 falls back to 1K before card default", size: "512", want: oneK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ConfiguredImageUnitPrice(resolved, tc.size)
			require.True(t, ok)
			require.InDelta(t, tc.want, got, 1e-12)
		})
	}
}
