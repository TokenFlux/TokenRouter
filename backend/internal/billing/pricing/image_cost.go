package pricing

import "math"

// image_cost.go computes fixed image charges from request or delivery
// evidence. Reference fees apply once while GIF output units count frames.

// ImageBaseCostInput supplies all pricing dimensions needed to calculate the
// unmultiplied base USD charge for an image-priced run.
type ImageBaseCostInput struct {
	ImageUsage          *ImageUsage // optional frozen quality table and per-input fee
	BaseUnitPrice       float64     // creation-time USD per image or animation frame
	OutputCount         int         // requested (hold) or succeeded (settlement) image count
	RequestedFrameCount int         // requested animation frame count; zero for static runs
	ActualFrameCount    int         // verified delivered animation frame count
	UseRequestedFrames  bool        // true during estimate/hold before actual frames exist
	ServedImageQuality  string      // optional upstream quality matching OutputRates
	ResolvedAutoUnit    *float64    // optional re-rated unit USD for auto size without OutputRates
}

// ImageBaseCostResult reports the computed unmultiplied base USD charge and
// the updated cloned ImageUsage snapshot when supplied.
type ImageBaseCostResult struct {
	BaseAmountUSD float64     // total unmultiplied USD including input fees
	UnitPrice     float64     // effective USD per billed output or frame unit
	Units         int         // billed output or animation frame count
	ImageUsage    *ImageUsage // shallow copy of ImageUsage with observed quality applied
	RateChanged   bool        // true when quality or auto-size changed the unit price
}

// ComputeImageBaseAmountUSD calculates the unmultiplied base USD charge for an
// image-priced run using one shared formula across reservation, settlement,
// fallback capture, and usage logging.
//
// When ImageUsage provides frozen OutputRates, a matching ServedImageQuality
// selects that entry and marks Quality and Source as response; ResolvedAutoUnit
// is ignored because OutputRates is already pinned to the reserved resolution.
// When OutputRates is empty (including runs carrying only InputPricePerImage),
// ResolvedAutoUnit overrides BaseUnitPrice. Input-image fees apply once when
// Units is positive or UseRequestedFrames is true.
func ComputeImageBaseAmountUSD(in ImageBaseCostInput) ImageBaseCostResult {
	baseUnit := math.Max(in.BaseUnitPrice, 0)
	unit := baseUnit
	var image *ImageUsage
	hasQualityRates := false
	if in.ImageUsage != nil {
		copied := *in.ImageUsage
		image = &copied
		hasQualityRates = len(image.OutputRates) > 0
		if hasQualityRates {
			if actual, known := image.OutputRates[in.ServedImageQuality]; known {
				image.Quality = in.ServedImageQuality
				image.Source = "response"
				unit = math.Max(actual, 0)
			}
		}
	}
	if !hasQualityRates && in.ResolvedAutoUnit != nil {
		unit = math.Max(*in.ResolvedAutoUnit, 0)
	}
	var units int
	if in.UseRequestedFrames {
		units = max(in.OutputCount, 0) * max(1, in.RequestedFrameCount)
	} else {
		units = imageBillableUnits(in.OutputCount, in.RequestedFrameCount, in.ActualFrameCount)
	}
	total := unit * float64(units)
	if image != nil && (units > 0 || in.UseRequestedFrames) && image.Inputs > 0 && image.InputUnit > 0 {
		total += float64(image.Inputs) * image.InputUnit
	}
	return ImageBaseCostResult{
		BaseAmountUSD: total,
		UnitPrice:     unit,
		Units:         units,
		ImageUsage:    image,
		RateChanged:   math.Abs(unit-baseUnit)*float64(units) > 1e-12,
	}
}

// imageBillableUnits returns the billed output quantity for a completed
// image-priced run. Animated requests and animated deliveries bill verified
// actualFrames; static runs bill outputCount.
func imageBillableUnits(outputCount, requestedFrames, actualFrames int) int {
	if outputCount <= 0 {
		return 0
	}
	if requestedFrames > 0 || actualFrames > 0 {
		return max(actualFrames, 0)
	}
	return outputCount
}
