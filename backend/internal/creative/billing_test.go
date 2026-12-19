package creative

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// billing_test.go verifies unified image base-cost calculation across quality
// tables, per-input fees, multi-frame GIF deliveries, and auto-size re-rating.

func encodeTestGIF(t *testing.T, width, height, frames int) []byte {
	t.Helper()
	palette := color.Palette{color.Black, color.White}
	anim := &gif.GIF{
		Image: make([]*image.Paletted, frames),
		Delay: make([]int, frames),
	}
	for i := range frames {
		anim.Image[i] = image.NewPaletted(image.Rect(0, 0, width, height), palette)
		anim.Delay[i] = 20
	}
	var buf bytes.Buffer
	require.NoError(t, gif.EncodeAll(&buf, anim))
	return buf.Bytes()
}

func encodeTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))))
	return buf.Bytes()
}

// TestComputeImageBaseAmountUSD covers frozen quality tables with multi-frame
// GIFs, input-image-only models with auto-size re-rating, and reservation parity.
func TestComputeImageBaseAmountUSD(t *testing.T) {
	qualityUsage := &pricing.ImageUsage{
		OutputRates: map[string]float64{"low": 0.05, "medium": 0.07, "high": 0.10},
		InputUnit:   0.01,
		Inputs:      2,
		Quality:     "medium",
		Resolution:  "1.5K",
	}

	// Reservation uses requested frames and adds input fees once.
	hold := ComputeImageBaseAmountUSD(ImageBaseCostInput{
		ImageUsage:          qualityUsage,
		BaseUnitPrice:       0.07,
		OutputCount:         1,
		RequestedFrameCount: 9,
		UseRequestedFrames:  true,
	})
	require.InDelta(t, 0.07*9+0.02, hold.BaseAmountUSD, 1e-12)
	require.Equal(t, 9, hold.Units)

	// Settlement multiplies quality-table unit by actual frames and ignores auto override.
	autoIgnored := 0.99
	gifSettled := ComputeImageBaseAmountUSD(ImageBaseCostInput{
		ImageUsage:          qualityUsage,
		BaseUnitPrice:       0.07,
		OutputCount:         1,
		RequestedFrameCount: 9,
		ActualFrameCount:    5,
		ServedImageQuality:  "high",
		ResolvedAutoUnit:    &autoIgnored,
	})
	require.InDelta(t, 0.10*5+0.02, gifSettled.BaseAmountUSD, 1e-12)
	require.Equal(t, 5, gifSettled.Units)
	require.Equal(t, "high", gifSettled.ImageUsage.Quality)
	require.Equal(t, "response", gifSettled.ImageUsage.Source)
	require.Equal(t, "medium", qualityUsage.Quality) // input snapshot stays unmodified

	// Static request receiving a GIF bills verified frame count.
	unexpectedGIF := ComputeImageBaseAmountUSD(ImageBaseCostInput{
		ImageUsage:       qualityUsage,
		BaseUnitPrice:    0.07,
		OutputCount:      1,
		ActualFrameCount: 4,
	})
	require.InDelta(t, 0.07*4+0.02, unexpectedGIF.BaseAmountUSD, 1e-12)

	// Input-only ImageUsage (no OutputRates) accepts auto-size re-rating for static and GIF.
	inputOnly := &pricing.ImageUsage{
		InputUnit: 0.015,
		Inputs:    3,
	}
	fourK := 0.16
	autoStatic := ComputeImageBaseAmountUSD(ImageBaseCostInput{
		ImageUsage:       inputOnly,
		BaseUnitPrice:    0.08,
		OutputCount:      1,
		ResolvedAutoUnit: &fourK,
	})
	require.InDelta(t, 0.16+3*0.015, autoStatic.BaseAmountUSD, 1e-12)
	require.True(t, autoStatic.RateChanged)

	autoGIF := ComputeImageBaseAmountUSD(ImageBaseCostInput{
		ImageUsage:          inputOnly,
		BaseUnitPrice:       0.08,
		OutputCount:         1,
		RequestedFrameCount: 3,
		ActualFrameCount:    6,
		ResolvedAutoUnit:    &fourK,
	})
	require.InDelta(t, 0.16*6+3*0.015, autoGIF.BaseAmountUSD, 1e-12)
	require.Equal(t, 6, autoGIF.Units)
}

// TestApplyCreativeImageOutcomePricing verifies worker outcome pricing
// multiplies GIF frames and does not short-circuit auto-size re-rating when
// ImageUsage only carries InputPricePerImage.
func TestApplyCreativeImageOutcomePricing(t *testing.T) {
	ctx := context.Background()
	resultsSvc := &Results{
		ResolveActualImageUnitPrice: func(_ context.Context, _ *CreativeRun, billingSize string) (float64, bool) {
			if billingSize == "4K" {
				return 0.16, true
			}
			return 0.08, true
		},
	}

	// Quality table + 5-frame GIF (requested 9) + 2 inputs.
	gifRun := &CreativeRun{
		PricingMode:   string(pricing.BillingModeImage),
		ImageSize:     "1.5K",
		FrameCount:    9,
		BaseUnitPrice: 0.07,
		ImageUsage: &pricing.ImageUsage{
			OutputRates: map[string]float64{"medium": 0.07, "high": 0.10},
			InputUnit:   0.01,
			Inputs:      2,
			Quality:     "medium",
			Resolution:  "1.5K",
		},
	}
	var gifMeta CreativeOutcomeMetadata
	applyCreativeImageOutcomePricing(ctx, resultsSvc, gifRun, []ProviderOutput{{
		Index:   0,
		Success: true,
		Bytes:   encodeTestGIF(t, 64, 64, 5),
		Mime:    "image/gif",
	}}, "high", &gifMeta)
	require.NotNil(t, gifMeta.ActualBaseAmountUSD)
	require.InDelta(t, 0.10*5+0.02, *gifMeta.ActualBaseAmountUSD, 1e-12)
	require.Equal(t, "high", gifMeta.ImageUsage.Quality)
	require.Equal(t, "response", gifMeta.ImageUsage.Source)

	// Input-only ImageUsage + auto size resolving to 4K + 2 inputs.
	autoRun := &CreativeRun{
		PricingMode:   string(pricing.BillingModeImage),
		ImageSize:     "auto",
		BaseUnitPrice: 0.08,
		ImageUsage: &pricing.ImageUsage{
			InputUnit: 0.01,
			Inputs:    2,
		},
	}
	var autoMeta CreativeOutcomeMetadata
	applyCreativeImageOutcomePricing(ctx, resultsSvc, autoRun, []ProviderOutput{{
		Index:   0,
		Success: true,
		Bytes:   encodeTestPNG(t, 2064, 480),
		Mime:    "image/png",
	}}, "", &autoMeta)
	require.NotNil(t, autoMeta.ActualBaseAmountUSD)
	require.InDelta(t, 0.16+0.02, *autoMeta.ActualBaseAmountUSD, 1e-12)

	// Standard image run (no ImageUsage) + auto size with unchanged unit stays nil.
	unchangedRun := &CreativeRun{
		PricingMode:   string(pricing.BillingModeImage),
		ImageSize:     "auto",
		BaseUnitPrice: 0.08,
	}
	var unchangedMeta CreativeOutcomeMetadata
	applyCreativeImageOutcomePricing(ctx, resultsSvc, unchangedRun, []ProviderOutput{{
		Index:   0,
		Success: true,
		Bytes:   encodeTestPNG(t, 1200, 1200),
		Mime:    "image/png",
	}}, "", &unchangedMeta)
	require.Nil(t, unchangedMeta.ActualBaseAmountUSD)
}
