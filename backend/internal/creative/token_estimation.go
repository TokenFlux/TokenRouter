package creative

import (
	"math"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// token_estimation.go selects the image token rules for a resolved model and
// applies them to a creative request. Display names may hide a provider alias,
// so the model directory publishes the same parameters the server uses for its
// hold. Only the server selects a rule. An automatic control affects the quote
// without changing what the worker asks the provider to generate.
//
// Version one counts the prompt, inputs and reasoning once per request. Each
// output contributes image tokens according to its geometry, with requested
// animation frames repeating the per-frame estimate. Missing usage can reuse
// those rules with measured dimensions while keeping the original input counts.

// CreativeTokenEstimation describes a versioned image token calculation without
// exposing the upstream model name, provider identity or any billing rates.
type CreativeTokenEstimation struct {
	Version         int    `json:"version"`          // browser calculation contract
	Algorithm       string `json:"algorithm"`        // grid, tier or preset
	DefaultSize     string `json:"default_size"`     // automatic geometry estimate
	DefaultQuality  string `json:"default_quality"`  // automatic rendering quality
	ReferenceTokens int    `json:"reference_tokens"` // tokens per input image
	// ReferenceTokens512 replaces ReferenceTokens only for requests at the 512 tier
	// on models with a distinct input allowance at that size.
	ReferenceTokens512 int            `json:"reference_tokens_512,omitempty"`
	MinPromptTokens    int            `json:"min_prompt_tokens"` // minimum text input
	ThinkingTokens     map[string]int `json:"thinking_tokens"`   // reasoning allowance by level
	// Grid and Multipliers apply to the grid algorithm. Missing multipliers
	// leave the rounded base token count unchanged for that quality.
	Grid        map[string]int     `json:"grid,omitempty"`        // quality's long grid edge
	Multipliers map[string]float64 `json:"multipliers,omitempty"` // post-rounding quality factors
	// Tiers gives per-image output tokens for the tier algorithm, indexed by
	// the provider's resolution label independently of the selected aspect ratio.
	Tiers map[string]int `json:"tiers,omitempty"`
	// Presets and RectangularPresets are indexed by quality. Models with a
	// separate rectangular table select that table only for non-square outputs.
	Presets            map[string]int `json:"presets,omitempty"`             // default preset token counts
	RectangularPresets map[string]int `json:"rectangular_presets,omitempty"` // non-square preset token counts
}

// CreativeTokenEstimateInput describes one normalized request before pricing.
// Width and Height override ImageSize for outputs whose headers report dimensions.
type CreativeTokenEstimateInput struct {
	Prompt        string // trimmed user prompt
	ImageSize     string // requested dimensions or tier
	Width         int    // explicit pixel width
	Height        int    // explicit pixel height
	Quality       string // requested rendering quality
	ThinkingLevel string // requested reasoning level
	SourceCount   int    // references excluding mask
	HasMask       bool   // separate mask present
	OutputCount   int    // number of generated images
	FrameCount    int    // requested frames per image
}

// tokenEstimationFor chooses the parameters shared by discovery, admission and
// missing-usage settlement. Candidates are inspected in preference order (such
// as resolved reference_model, upstream model, and requested public alias) so
// the first recognized image family supplies the quote before opaque custom
// models fall back to the generic preset.
//
// Grok Imagine has no supported token benchmark. A nil result lets the caller
// reject that price card without affecting fixed image or request prices.
func tokenEstimationFor(candidates ...string) *CreativeTokenEstimation {
	model := ""
	for _, candidate := range candidates {
		normalized := normalizedImageFamily(candidate)
		if normalized == "" {
			continue
		}
		if model == "" {
			model = normalized
		}
		if isRecognizedImageEstimationFamily(normalized) {
			model = normalized
			break
		}
	}
	if strings.HasPrefix(model, "grok-imagine") {
		return nil
	}
	rule := &CreativeTokenEstimation{
		Version:         1,
		DefaultSize:     "1024x1024",
		DefaultQuality:  "medium",
		ReferenceTokens: 1100,
		MinPromptTokens: 32,
		ThinkingTokens: map[string]int{
			"minimal": 256, "low": 256, "medium": 1024,
			"high": 2048, "xhigh": 2048, "max": 2048, "default": 512,
		},
	}
	switch {
	case strings.HasPrefix(model, "gpt-image-2"):
		rule.Algorithm = "grid"
		rule.Grid = map[string]int{"low": 16, "medium": 48, "high": 96}
		if strings.HasPrefix(model, "gpt-image-2.5") || strings.HasPrefix(model, "gpt-image-2.6") {
			rule.Grid = map[string]int{"low": 16, "medium": 24, "high": 48, "xhigh": 64, "max": 96}
		}
		if strings.HasPrefix(model, "gpt-image-2.6") {
			rule.Multipliers = map[string]float64{"low": 4.2, "medium": 3.3}
		}
	case strings.HasPrefix(model, "gpt-image-1"), strings.HasPrefix(model, "chatgpt-image"):
		rule.Algorithm = "preset"
		rule.Presets = map[string]int{"low": 272, "medium": 1056, "high": 4160}
		rule.RectangularPresets = map[string]int{"low": 408, "medium": 1584, "high": 6240}
	case strings.HasPrefix(model, "gemini-"), strings.Contains(model, "nano-banana"):
		rule.Algorithm = "tier"
		rule.DefaultSize = "1K"
		rule.ReferenceTokens = 1120
		rule.ReferenceTokens512 = 560
		switch {
		case strings.HasPrefix(model, "gemini-2.5-flash-image"), model == "nano-banana", model == "gemini-nano-banana":
			rule.Tiers = map[string]int{"1K": 1290}
		case strings.HasPrefix(model, "gemini-3-pro-image"), strings.Contains(model, "nano-banana-pro"):
			rule.ReferenceTokens = 560
			rule.Tiers = map[string]int{"1K": 1120, "2K": 1120, "4K": 2000}
		case strings.Contains(model, "nano-banana-3"):
			rule.Tiers = map[string]int{"1K": 1120, "2K": 1680, "4K": 3780, "8K": 11340}
		case strings.Contains(model, "nano-banana-2.1"):
			rule.Tiers = map[string]int{"1K": 1120, "2K": 1680, "4K": 3780}
		case strings.HasPrefix(model, "gemini-3.1-flash-lite-image"), strings.Contains(model, "nano-banana-2-lite"):
			rule.Tiers = map[string]int{"1K": 1120}
		default:
			rule.Tiers = map[string]int{"512": 747, "1K": 1120, "2K": 1680, "4K": 2520}
		}
	default:
		// Custom image models without a registered family retain the existing
		// quality presets until their provider supplies a more specific rule.
		rule.Algorithm = "preset"
		rule.Presets = map[string]int{"low": 408, "medium": 1584, "high": 4160, "xhigh": 4160, "max": 4160}
	}
	return rule
}

// normalizedImageFamily accepts vendor paths and the dashed deployment names
// used by image relays. The bare GPT Image 2 date snapshots keep their year
// suffix and must remain distinct from the 2.5 and 2.6 families.
func normalizedImageFamily(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = name[strings.LastIndex(name, "/")+1:]
	// Relays sometimes spell the minor version with a dash. Normalize only
	// those two prefixes, leaving dated snapshots and vendor suffixes intact.
	for _, minor := range []string{"5", "6"} {
		prefix := "gpt-image-2-" + minor
		if name == prefix || strings.HasPrefix(name, prefix+"-") {
			return "gpt-image-2." + minor + strings.TrimPrefix(name, prefix)
		}
	}
	return name
}

// isRecognizedImageEstimationFamily reports whether a normalized bare model ID
// matches a built-in OpenAI, Gemini, Nano Banana, or Grok Imagine estimation family.
func isRecognizedImageEstimationFamily(model string) bool {
	return strings.HasPrefix(model, "gpt-image-") ||
		strings.HasPrefix(model, "chatgpt-image") ||
		strings.HasPrefix(model, "gemini-") ||
		strings.Contains(model, "nano-banana") ||
		strings.HasPrefix(model, "grok-imagine")
}

// Estimate returns the uncached multimodal buckets for a single request.
// Sources and the optional mask each consume one input allowance. Image input
// is a subset of total input, just as image output is a subset of total output.
// A caller estimating several outputs pays for the prompt and thinking once,
// regardless of the number of frames or images. No cache hits are presumed
// in advance of receiving a provider report.
func (rule *CreativeTokenEstimation) Estimate(input CreativeTokenEstimateInput) image.TokenUsage {
	imageOut := rule.imageTokens(input) * max(1, input.OutputCount) * max(1, input.FrameCount)
	return rule.withRequestTokens(input, imageOut)
}

// withRequestTokens combines the image total with costs incurred once per
// invocation. Reference images use the submitted resolution even when a
// provider delivers a different output size. Inpainting adds a mask to the
// input count. Reasoning increases aggregate output only, so callers can
// subtract the image subset before applying the text output price without
// double charging either kind of token.
func (rule *CreativeTokenEstimation) withRequestTokens(input CreativeTokenEstimateInput, imageOut int) image.TokenUsage {
	perRef := rule.ReferenceTokens
	if strings.TrimSpace(input.ImageSize) == "512" && rule.ReferenceTokens512 > 0 {
		perRef = rule.ReferenceTokens512
	}
	refs := max(input.SourceCount, 0)
	if input.HasMask {
		refs++
	}
	imageIn := refs * perRef
	level := strings.ToLower(strings.TrimSpace(input.ThinkingLevel))
	thinking, known := rule.ThinkingTokens[level]
	if !known && level != "" && level != "none" {
		// Model attributes may introduce an additional level before the
		// estimator knows its name. Keep the published generic reasoning allowance.
		thinking = rule.ThinkingTokens["default"]
	}
	return image.TokenUsage{
		InputTokens:       max(rule.MinPromptTokens, estimatePromptTextTokens(input.Prompt)) + imageIn,
		ImageInputTokens:  imageIn,
		OutputTokens:      imageOut + thinking,
		ImageOutputTokens: imageOut,
		HasUsage:          true,
	}
}

// imageTokens estimates one output frame. Explicit dimensions override the
// requested geometry so that a missing usage report can still reflect the
// delivered size. Tier-based models use their own resolution labels instead
// of a grid. Presets distinguish square and rectangular output only when a
// model publishes both tables. Unspecified or automatic options use the same
// defaults in the quote and the hold without modifying provider parameters.
func (rule *CreativeTokenEstimation) imageTokens(input CreativeTokenEstimateInput) int {
	if rule.Algorithm == "tier" {
		if tokens := rule.Tiers[strings.ToUpper(strings.TrimSpace(input.ImageSize))]; tokens > 0 {
			return tokens
		}
		// Custom or missing resolution labels use the model's published default
		// so a recognized model never accidentally gets a free output.
		return rule.Tiers[rule.DefaultSize]
	}
	w, h := input.Width, input.Height
	if w <= 0 || h <= 0 {
		w, h, _ = image.ParsePixelDimensions(input.ImageSize)
	}
	if w <= 0 || h <= 0 {
		// Automatic sizes remain automatic on the wire. The browser and server
		// use this same representative geometry only when computing estimates.
		w, h, _ = image.ParsePixelDimensions(rule.DefaultSize)
	}
	quality := strings.ToLower(strings.TrimSpace(input.Quality))
	if rule.Algorithm == "grid" {
		q := rule.Grid[quality]
		if q == 0 {
			// Auto and omitted quality both use the published default rather
			// than presuming that the provider always selects the highest tier.
			quality = rule.DefaultQuality
			q = rule.Grid[quality]
		}
		// The OpenAI calculator rounds the short axis to even at exact
		// half-grid ties. Preserve the division order for floating-point ties.
		ratio := float64(max(w, h)) / float64(min(w, h))
		short := math.RoundToEven(float64(q) / ratio)
		// Round the base before scaling it. Fusing these two ceilings loses
		// tokens on low and medium outputs from GPT Image 2.6.
		base := math.Ceil(float64(q) * short * (2_000_000 + float64(w)*float64(h)) / 4_000_000)
		return int(math.Ceil(base * max(1, rule.Multipliers[quality])))
	}
	presets := rule.Presets
	if w != h && rule.RectangularPresets != nil {
		presets = rule.RectangularPresets
	}
	if count := presets[quality]; count > 0 {
		return count
	}
	// A preset collection has no separate automatic tier. Use the same
	// default as the displayed quote even when quality was omitted.
	return presets[rule.DefaultQuality]
}

// estimatePromptTextTokens approximates the text contribution before the
// rule applies its minimum. Count Unicode code points so browser and server
// charge the same estimate for characters outside the BMP.
func estimatePromptTextTokens(prompt string) int {
	ascii, other := 0, 0
	for _, r := range strings.TrimSpace(prompt) {
		if r <= 0x7f {
			ascii++
		} else {
			other++
		}
	}
	// Round each character class up independently to whole tokens.
	return (ascii+3)/4 + (other*2+2)/3
}

// estimateDelivered reconstructs a missing token report from successful
// outputs. Input allowances use the original request, even if the actual size
// differs. The provider can choose another geometry for each image, so sum
// their individual contributions without repeating prompt or reasoning tokens.
//
// A tier model can only use measured sizes represented by its own table.
// A grid model accepts measured pixels directly. Animation estimates use
// decoded positive frame counts when available, falling back to the requested
// frame count.
func (rule *CreativeTokenEstimation) estimateDelivered(payload *image.TaskPayload, outputs []ProviderOutput) image.TokenUsage {
	input := CreativeTokenEstimateInput{
		Prompt:        payload.Prompt,
		ImageSize:     payload.ImageSize,
		Quality:       payload.Quality,
		ThinkingLevel: payload.ThinkingLevel,
		SourceCount:   payload.SourceCount,
		HasMask:       payload.HasMask,
		FrameCount:    payload.FrameCount,
	}
	imageOut := 0
	for _, output := range outputs {
		if !output.Success {
			continue
		}
		frame := input
		frames := max(1, input.FrameCount)
		// Header failures leave the request estimate in effect. Delivery
		// independently validates GIFs before any outcome can be committed.
		if w, h, actualFrames, err := output.geometry(); err == nil {
			if w > 0 && h > 0 {
				frame.Width, frame.Height = w, h
				if rule.Algorithm == "tier" {
					tier := geminiOutputTier(w, h)
					if rule.Tiers[tier] > 0 {
						frame.ImageSize = tier
					}
				}
			}
			if actualFrames > 0 {
				frames = actualFrames
			}
		}
		imageOut += rule.imageTokens(frame) * frames
	}
	return rule.withRequestTokens(input, imageOut)
}

// geminiOutputTier estimates a nominal resolution from a delivered Gemini image.
// Google varies both edges with aspect ratio. For instance, 2048 by 512 and
// 1024 by 1024 each consume a 1K image allowance. Classifying by the longest
// edge would bill extra tokens for wide or tall outputs.
//
// Each doubling in nominal resolution quadruples pixel area. The geometric
// midpoint between adjacent areas tolerates the provider's alignment rounding
// without requiring a separate dimension table for every aspect ratio.
func geminiOutputTier(width, height int) string {
	// Products of consecutive nominal edges give the area thresholds.
	pixels := int64(width) * int64(height)
	switch {
	case pixels < 512*1024:
		return "512"
	case pixels < 1024*2048:
		return "1K"
	case pixels < 2048*4096:
		return "2K"
	case pixels < 4096*8192:
		return "4K"
	default:
		return "8K"
	}
}
