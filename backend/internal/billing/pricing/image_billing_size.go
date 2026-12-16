package pricing

import (
	"strconv"
	"strings"
)

// image_billing_size.go selects image billing tiers while retaining input and
// output size evidence.
// An upstream response may report several image dimensions that differ from the
// requested size. Billing uses the highest recognized output tier for the
// request, while display retains the first nonempty output spelling so recorded
// evidence does not become a synthesized billing label.
//
// ResolveImageBillingSize counts recognized outputs by tier, then selects
// output evidence before a recognized input hint and finally the 2K default.
// Unrecognized output text can remain visible even when input or default
// supplies the billing tier. Explicit named tiers retain 512, 1K, 1.5K, 2K, 4K, and
// 8K labels, pixel dimension classification uses the longest pixel edge across
// 1K, 2K, and 4K ranges while promoting ultra-high-resolution outputs above the
// 4K area ceiling to 8K, and empty or auto input stays unresolved.

const (
	// These normalized image tier labels are shared by dimension classification,
	// catalog size lookup, and recorded billing size evidence.
	ImageBillingSize512      = "512"  // explicit 512-tier media resolution label
	ImageBillingSize1K       = "1K"   // longest edge at most 1024 pixels
	ImageBillingSize1Point5K = "1.5K" // explicit intermediate resolution only
	ImageBillingSize2K       = "2K"   // longest edge above 1024 through 2048 pixels
	ImageBillingSize4K       = "4K"   // longest edge above 2048 within the 4K pixel budget
	ImageBillingSize8K       = "8K"   // explicit 8K label or pixel area above max4KImageBillingPixels

	// max4KImageBillingPixels separates 4K panoramic aspect ratios (such as
	// 5440x3060, 8192x2048, or 11264x1408, all at most ~17.1 MP) from true 8K
	// outputs (such as 7680x4320 UHD at 33.2 MP or 8192x8192 / 22528x2816 at 63..67 MP).
	max4KImageBillingPixels int64 = 5120 * 4096

	// These evidence labels identify output selection, input selection, the
	// synthesized default, and a reserved legacy-source spelling for size records.
	ImageSizeSourceOutput  = "output"  // recognized output dimension evidence
	ImageSizeSourceInput   = "input"   // recognized supplied input evidence
	ImageSizeSourceDefault = "default" // synthesized 2K billing evidence
	ImageSizeSourceLegacy  = "legacy"  // reserved legacy size-evidence label
)

// ImageBillingSizeResolution contains a normalized billing tier and the size
// evidence used to select it.
type ImageBillingSizeResolution struct {
	// BillingSize is the highest recognized output tier, else a recognized input
	// tier, else 2K. Completion records use this one label for request pricing.
	BillingSize string // selected normalized billing tier
	InputSize   string // trimmed supplied input-size evidence
	// OutputSize retains the first nonempty output spelling, including unresolved
	// text. It can describe a different size from the selected highest billing
	// tier.
	OutputSize string // first nonempty output-size evidence
	Source     string // output, input, or default evidence
	// Breakdown contains positive counts of recognized output tiers in a new map.
	// Input or default selection leaves it nil because output supplied no
	// recognized tiers.
	Breakdown map[string]int // recognized output-tier count map
}

// NamedImageTier recognizes only independent price labels. A pixel size may
// imply a tier but cannot pin it ahead of measured output dimensions.
func NamedImageTier(label string) (string, bool) {
	tier := strings.ToUpper(strings.TrimSpace(label))
	switch tier {
	case ImageBillingSize512, ImageBillingSize1K, ImageBillingSize1Point5K, ImageBillingSize2K, ImageBillingSize4K, ImageBillingSize8K:
		return tier, true
	}
	return "", false
}

// ClassifyImageBillingTier returns a recognized billing tier and its presence
// for a named tier or positive pixel dimensions. It trims and folds case;
// empty, auto, malformed, nonpositive, and integer-overflow dimensions return
// false so callers can distinguish unresolved evidence from a selected tier.
//
// Pixel dimensions use the longest edge across 1K, 2K, and 4K ranges, while
// promoting outputs whose longest edge exceeds 4096 and total pixel area
// exceeds max4KImageBillingPixels to 8K so panoramic 4K ratios (such as
// 5440x3060, 8192x2048, or 11264x1408) remain 4K. Callers that need a billing
// key for unresolved text apply a default separately.
func ClassifyImageBillingTier(size string) (string, bool) {
	if tier, ok := NamedImageTier(size); ok {
		return tier, true
	}
	trimmed := strings.TrimSpace(size)
	width, height, ok := ParseImageBillingDimensions(trimmed)
	if !ok {
		return "", false
	}
	// The longest edge selects 1K/2K/4K, while pixel area above the 4K ceiling
	// distinguishes true 8K outputs from wide panoramic 4K outputs.
	maxEdge := max(height, width)
	switch {
	case maxEdge <= 1024:
		return ImageBillingSize1K, true
	case maxEdge <= 2048:
		return ImageBillingSize2K, true
	case maxEdge > 4096 && int64(width)*int64(height) > max4KImageBillingPixels:
		return ImageBillingSize8K, true
	default:
		return ImageBillingSize4K, true
	}
}

// NormalizeImageBillingTierOrDefault returns a recognized tier or the 2K
// billing default. Empty, auto, and unparseable values all use that default, so
// callers retain raw size evidence separately when recording how the tier was
// chosen.
func NormalizeImageBillingTierOrDefault(size string) string {
	// Unresolved size text still needs one billing key; retain the shared 2K
	// default used by image catalog lookup.
	if tier, ok := ClassifyImageBillingTier(size); ok {
		return tier
	}
	return ImageBillingSize2K
}

// classifyOutputBillingTier maps one observed output size to its billing tier.
// When the request explicitly selected the 512 tier, output dimensions whose
// longest edge is at most 512 pixels stay in the 512 tier instead of rounding
// up to 1K, while larger outputs still classify into 1K, 2K, 4K, or 8K.
func classifyOutputBillingTier(inputSize, output string) (string, bool) {
	if strings.EqualFold(strings.TrimSpace(inputSize), ImageBillingSize512) {
		if width, height, ok := ParseImageBillingDimensions(output); ok && max(width, height) <= 512 {
			return ImageBillingSize512, true
		}
	}
	return ClassifyImageBillingTier(output)
}

// ResolveImageBillingSize returns one billing tier with input, output, and
// source evidence. It trims input and compacts output spellings while retaining
// duplicate reports. Recognized outputs contribute per-tier counts, and the
// highest output tier takes precedence over the input hint.
//
// OutputSize retains the first nonempty report, even when that report is
// unrecognized or differs from the selected highest tier. With no recognized
// output, a recognized input supplies the tier; otherwise 2K is used. Breakdown
// is a newly allocated positive-count map only when output supplied recognized
// tiers.
func ResolveImageBillingSize(inputSize string, outputSizes []string) ImageBillingSizeResolution {
	inputSize = strings.TrimSpace(inputSize)
	outputSizes = CompactTrimmedStrings(outputSizes)

	breakdown := map[string]int{}
	outputSize := FirstDisplayImageOutputSize(outputSizes)
	outputTier := ""
	for _, output := range outputSizes {
		tier, ok := classifyOutputBillingTier(inputSize, output)
		if !ok {
			continue
		}
		breakdown[tier]++
		if ImageTierRank(tier) > ImageTierRank(outputTier) {
			outputTier = tier
		}
	}
	if outputTier != "" {
		return ImageBillingSizeResolution{
			BillingSize: outputTier,
			InputSize:   inputSize,
			OutputSize:  outputSize,
			Source:      ImageSizeSourceOutput,
			Breakdown:   NormalizeImageSizeBreakdown(breakdown),
		}
	}

	// No recognized output supplies a tier, so use the caller's recognized size
	// hint while retaining raw output display evidence.
	if tier, ok := ClassifyImageBillingTier(inputSize); ok {
		return ImageBillingSizeResolution{
			BillingSize: tier,
			InputSize:   inputSize,
			OutputSize:  outputSize,
			Source:      ImageSizeSourceInput,
		}
	}

	// Neither output nor input supplies a recognized tier; select 2K and mark that
	// the billing size came from the default.
	return ImageBillingSizeResolution{
		BillingSize: ImageBillingSize2K,
		InputSize:   inputSize,
		OutputSize:  outputSize,
		Source:      ImageSizeSourceDefault,
	}
}

// ResolveImageCharge retains original and measured dimensions even for a
// provider that prices the selected resolution independently of output size.
// @project-doc docs/domains/routing_and_billing.md#image_billing_dimensions
func ResolveImageCharge(input string, outputs []string, fixedTier string, count int) ImageBillingSizeResolution {
	v := ResolveImageBillingSize(input, outputs)
	if tier, ok := NamedImageTier(fixedTier); ok {
		v.BillingSize = tier
		v.Source = ImageSizeSourceInput
		v.Breakdown = map[string]int{tier: count}
	}
	return v
}

// ParseImageBillingDimensions returns positive machine-sized width and height
// from WxH text. Case and surrounding component whitespace are accepted.
// Malformed separators, integer parsing failures including overflow, and
// nonpositive dimensions return false.
func ParseImageBillingDimensions(size string) (int, int, bool) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(size)), "x")
	if len(parts) != 2 {
		return 0, 0, false
	}
	// Reject either integer conversion failure as unresolved size evidence,
	// allowing ResolveImageBillingSize to try the next source while discarding a
	// partial width or height.
	width, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil {
		return 0, 0, false
	}
	height, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil {
		return 0, 0, false
	}
	if width <= 0 || height <= 0 {
		return 0, 0, false
	}
	return width, height, true
}

// CompactTrimmedStrings returns a newly allocated slice of nonempty trimmed
// values. Input order and duplicate values are retained because repeated output
// reports contribute repeated tier counts. Nil or empty input returns nil.
func CompactTrimmedStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// FirstDisplayImageOutputSize returns the first nonempty trimmed output size
// string. It retains that report's spelling and accepts unrecognized text,
// leaving billing classification to a separate operation. No such report
// returns an empty string.
func FirstDisplayImageOutputSize(outputSizes []string) string {
	for _, output := range outputSizes {
		if trimmed := strings.TrimSpace(output); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ImageTierRank returns the ordered 512, 1K, 1.5K, 2K, 4K, or 8K tier rank. Case and
// surrounding whitespace are ignored. Unknown values return zero, allowing
// recognized output tiers to outrank unresolved size evidence.
func ImageTierRank(tier string) int {
	switch strings.ToUpper(strings.TrimSpace(tier)) {
	case ImageBillingSize512:
		return 1
	case ImageBillingSize1K:
		return 2
	case ImageBillingSize1Point5K:
		return 3
	case ImageBillingSize2K:
		return 4
	case ImageBillingSize4K:
		return 5
	case ImageBillingSize8K:
		return 6
	default:
		return 0
	}
}

// NormalizeImageSizeBreakdown copies positive counts under exact 512, 1K, 2K,
// 4K, and 8K keys. Unknown keys and nonpositive counts are omitted. Nil, empty,
// or entirely omitted input returns nil; retained counts occupy a new map.
func NormalizeImageSizeBreakdown(in map[string]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for _, tier := range []string{ImageBillingSize512, ImageBillingSize1K, ImageBillingSize2K, ImageBillingSize4K, ImageBillingSize8K} {
		if count := in[tier]; count > 0 {
			out[tier] = count
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
