package pricing

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// image_cost_test.go checks quality rerating, input units and animation frames.

// TestComputeImageBaseAmountUSD covers frozen quality tables with multi-frame
// GIFs, input-image-only models with auto-size re-rating, and reservation parity.
func TestComputeImageBaseAmountUSD(t *testing.T) {
	qualityUsage := &ImageUsage{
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
	inputOnly := &ImageUsage{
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
