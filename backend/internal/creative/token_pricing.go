package creative

import (
	"math"
	"strings"
)

// token_pricing.go defines Creative Studio pricing modes, multimodal token
// benchmark estimation, and display/reservation quote structures.
// Creative Studio supports fixed per-image pricing, fixed per-request pricing,
// and multimodal token pricing aligned with the API gateway. Because funds
// must be reserved before asynchronous queue admission while actual upstream
// token counts arrive only after provider execution, token-priced tasks use a
// deterministic model-family benchmark to reserve an upper-bound base USD hold
// and later capture the observed token cost with unused hold refunded.
//
// The same benchmark estimator also powers fallback settlement when an
// upstream relay strips usage metadata from a successful token-priced image
// response, ensuring consistent six-bucket token partitioning where
// ImageInputTokens, ImageCacheReadTokens, and ImageOutputTokens remain subsets
// of InputTokens, CacheReadTokens, and OutputTokens.

const (
	// Creative pricing modes identify the unit used to reserve and settle a run
	// and match the billing_mode values persisted in usage_logs.
	CreativePricingModeImage      = "image"       // per-image or per-GIF-frame unit pricing
	CreativePricingModePerRequest = "per_request" // fixed single-unit charge per completed run
	CreativePricingModeToken      = "token"       // six-bucket multimodal token usage pricing

	// Token estimation bounds keep short prompts nonzero and match vendor image
	// tile budgets across OpenAI and Gemini image generation families.
	minEstimatedPromptTextTokens = 32   // minimum estimated uncached prompt text tokens
	openAIReferenceImageTokens   = 1100 // estimated input tokens per OpenAI reference or mask
	geminiReferenceImageTokens   = 1120 // estimated input tokens per standard Gemini reference
	gemini512ReferenceTokens     = 560  // estimated input tokens per 512-tier Gemini reference
	minScaledGPTImage2Tokens     = 64   // floor for small custom-dimension output token scaling
	tokensPerMillion             = 1e6  // conversion factor from per-token to per-1M display rates
)

// CreativeModelPricingPublic exposes normalized user-effective pricing metadata
// for one admitted group/model entry in GET /api/v1/creative/models.
type CreativeModelPricingPublic struct {
	PricingMode string `json:"pricing_mode"` // image, per_request, or token
	// UnitPrice carries the default user-effective USD price per image or per
	// request when PricingMode is image or per_request.
	UnitPrice *float64 `json:"unit_price,omitempty"` // USD per unit
	// ImagePrices maps declared size labels (such as 512, 1K, 2K, 4K, 8K) to
	// user-effective USD per-image amounts in image mode.
	ImagePrices map[string]float64 `json:"image_prices,omitempty"` // USD per image by tier
	// InputPricePer1M, OutputPricePer1M, ImageInputPricePer1M, and
	// ImageOutputPricePer1M expose user-effective USD rates per one million
	// tokens when PricingMode is token.
	InputPricePer1M       *float64 `json:"input_price_per_1m,omitempty"`        // USD per 1M text input tokens
	OutputPricePer1M      *float64 `json:"output_price_per_1m,omitempty"`       // USD per 1M text/thinking output tokens
	ImageInputPricePer1M  *float64 `json:"image_input_price_per_1m,omitempty"`  // USD per 1M image input tokens
	ImageOutputPricePer1M *float64 `json:"image_output_price_per_1m,omitempty"` // USD per 1M image output tokens
}

// CreativeTokenPricingRates holds unmultiplied base USD per-token rates and
// the group's active peak-hour multiplier for token-mode estimation.
type CreativeTokenPricingRates struct {
	InputPerToken     float64 // base USD per text input token
	OutputPerToken    float64 // base USD per text or thinking output token
	CacheReadPerToken float64 // base USD per cached text input token
	// ImageInputPerToken and ImageInputExplicit preserve the selected card's
	// free image rate through the public quote and reservation estimate.
	// An absent rate follows InputPerToken.
	ImageInputPerToken     float64 // base USD per image input token
	ImageInputExplicit     bool    // image input rate supplied
	ImageOutputPerToken    float64 // base USD per image output token
	ImageOutputExplicit    bool    // true when zero image output rate stays free
	ImageCacheReadPerToken float64 // base USD per cached image input token
	ImageCacheReadExplicit bool    // true when cached image rate was explicitly configured
	PeakMultiplier         float64 // group peak-window multiplier (>= 1 when active, else 1)
}

// CreativeModelPricingQuote carries the resolved unmultiplied pricing mode and
// base rates for one group and billing model identity.
type CreativeModelPricingQuote struct {
	Mode         string                     // image, per_request, or token
	BillingModel string                     // resolved billing model identity
	UnitPrice    float64                    // base USD unit price for image or per_request
	ImagePrices  map[string]float64         // base USD per-image prices keyed by size label
	TokenRates   *CreativeTokenPricingRates // base per-token rates when Mode is token
}

// CreativeTokenEstimateInput supplies normalized request dimensions and
// controls to the deterministic multimodal token benchmark estimator.
type CreativeTokenEstimateInput struct {
	Model         string // public or resolved upstream image model identifier
	Prompt        string // trimmed prompt text
	ImageSize     string // selected tier, preset, WxH string, or auto
	Width         int    // explicit pixel width when already parsed
	Height        int    // explicit pixel height when already parsed
	Quality       string // requested quality tier or auto
	ThinkingLevel string // requested Gemini reasoning effort level
	SourceCount   int    // number of reference images excluding mask
	HasMask       bool   // true when an inpaint mask image is attached
	OutputCount   int    // requested generated image count
	FrameCount    int    // requested GIF frame count (0 or 1 for static images)
}

// CreativeRunTokenUsagePublic summarizes observed or fallback multimodal token
// counts on public run responses for token-priced tasks.
type CreativeRunTokenUsagePublic struct {
	InputTokens          int `json:"input_tokens"`                      // uncached aggregate prompt tokens
	OutputTokens         int `json:"output_tokens"`                     // aggregate output tokens
	CacheReadTokens      int `json:"cache_read_tokens,omitempty"`       // aggregate cache-read tokens
	ImageInputTokens     int `json:"image_input_tokens,omitempty"`      // image-modality input subset
	ImageOutputTokens    int `json:"image_output_tokens,omitempty"`     // image-modality output subset
	ImageCacheReadTokens int `json:"image_cache_read_tokens,omitempty"` // image-modality cached subset
}

// NormalizeCreativePricingMode canonicalizes trimmed pricing mode tokens into
// token, per_request, or image. Empty or unrecognized mode strings default to
// image so historical rows constructed before token billing remain valid.
func NormalizeCreativePricingMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case CreativePricingModeToken:
		return CreativePricingModeToken
	case CreativePricingModePerRequest:
		return CreativePricingModePerRequest
	default:
		return CreativePricingModeImage
	}
}

// HasPositiveTokens reports whether any of the six multimodal token buckets
// carries a positive token count.
func (u CreativeTokenUsage) HasPositiveTokens() bool {
	return u.InputTokens > 0 ||
		u.OutputTokens > 0 ||
		u.CacheReadTokens > 0 ||
		u.ImageInputTokens > 0 ||
		u.ImageOutputTokens > 0 ||
		u.ImageCacheReadTokens > 0
}

// ToPublic scales unmultiplied base rates by groupRateMultiplier (and token
// PeakMultiplier when active) into the browser-facing pricing summary. Negative
// multipliers clamp to zero, and absent image-modality token rates inherit
// their corresponding aggregate text input or output rate. An explicit zero
// stays present in the public quote so the browser can estimate the same
// image charges as the reservation calculation.
func (q CreativeModelPricingQuote) ToPublic(groupRateMultiplier float64) *CreativeModelPricingPublic {
	rate := math.Max(groupRateMultiplier, 0)
	mode := NormalizeCreativePricingMode(q.Mode)
	out := &CreativeModelPricingPublic{PricingMode: mode}
	switch mode {
	case CreativePricingModeToken:
		if q.TokenRates == nil {
			return out
		}
		peak := q.TokenRates.PeakMultiplier
		if peak <= 0 {
			peak = 1
		}
		effectiveRate := rate * peak
		// The browser quotes effective prices per million tokens.
		inPer1M := q.TokenRates.InputPerToken * tokensPerMillion * effectiveRate
		outPer1M := q.TokenRates.OutputPerToken * tokensPerMillion * effectiveRate
		imgInBase := q.TokenRates.imageInputRate()
		imgOutBase := q.TokenRates.ImageOutputPerToken
		if imgOutBase <= 0 && !q.TokenRates.ImageOutputExplicit {
			imgOutBase = q.TokenRates.OutputPerToken
		}
		imgInPer1M := imgInBase * tokensPerMillion * effectiveRate
		imgOutPer1M := imgOutBase * tokensPerMillion * effectiveRate
		out.InputPricePer1M = &inPer1M
		out.OutputPricePer1M = &outPer1M
		out.ImageInputPricePer1M = &imgInPer1M
		out.ImageOutputPricePer1M = &imgOutPer1M
	case CreativePricingModePerRequest:
		unit := q.UnitPrice * rate
		out.UnitPrice = &unit
	default:
		unit := q.UnitPrice * rate
		out.UnitPrice = &unit
		if len(q.ImagePrices) > 0 {
			out.ImagePrices = make(map[string]float64, len(q.ImagePrices))
			for label, base := range q.ImagePrices {
				out.ImagePrices[label] = base * rate
			}
		}
	}
	return out
}

// EstimateCreativeTokens computes benchmark six-bucket multimodal token counts
// for one creative request. When reserveUpperBound is true, auto or omitted
// quality uses the high quality tier so reservation holds cover worst-case
// auto generation; false selects medium quality for UI display and missing-usage
// relay fallback settlement.
func EstimateCreativeTokens(input CreativeTokenEstimateInput, reserveUpperBound bool) CreativeTokenUsage {
	textPromptTokens := estimatePromptTextTokens(input.Prompt)
	model := normalizeModelTokenFamily(input.Model)

	refImages := max(0, input.SourceCount)
	if input.HasMask {
		refImages++
	}
	perRefTokens := openAIReferenceImageTokens
	if isGeminiTokenModel(model) {
		if strings.EqualFold(strings.TrimSpace(input.ImageSize), "512") {
			perRefTokens = gemini512ReferenceTokens
		} else {
			perRefTokens = geminiReferenceImageTokens
		}
	}
	imageInputTokens := refImages * perRefTokens

	imageOutPerUnit := estimateSingleImageOutputTokens(model, input, reserveUpperBound)
	outUnits := max(1, input.OutputCount)
	totalImageOutput := imageOutPerUnit * outUnits
	thinkingOutput := estimateThinkingOutputTokens(input.ThinkingLevel)

	return CreativeTokenUsage{
		InputTokens:       textPromptTokens + imageInputTokens,
		OutputTokens:      totalImageOutput + thinkingOutput,
		ImageInputTokens:  imageInputTokens,
		ImageOutputTokens: totalImageOutput,
		HasUsage:          true,
	}
}

// imageInputRate returns the USD rate for each uncached image token.
// An omitted rate inherits the text input amount for both the public quote
// and the estimated hold. A configured zero keeps this subset free.
func (rates *CreativeTokenPricingRates) imageInputRate() float64 {
	if rates.ImageInputPerToken == 0 && !rates.ImageInputExplicit {
		return rates.InputPerToken
	}
	return rates.ImageInputPerToken
}

// EstimateCreativeTokenBaseCostUSD calculates the unmultiplied base USD cost
// of six-bucket multimodal token usage using the same subset subtraction rules
// as billing/pricing.ComputeTokenBreakdown. Nil rate pointers return zero, and
// negative or over-reported modality subset counts clamp safely within totals.
//
// Subtract cached images before splitting ordinary input so a cache hit
// cannot also consume a paid text or image token. The image rate applies
// only to the remaining uncached subset, even when that rate is zero.
func EstimateCreativeTokenBaseCostUSD(rates *CreativeTokenPricingRates, usage CreativeTokenUsage) float64 {
	if rates == nil {
		return 0
	}
	cachedTotal := max(0, usage.CacheReadTokens)
	cachedImage := min(max(0, usage.ImageCacheReadTokens), cachedTotal)
	cachedText := max(0, cachedTotal-cachedImage)

	uncachedTotal := max(0, usage.InputTokens)
	uncachedImageRaw := max(0, usage.ImageInputTokens-cachedImage)
	uncachedImage := min(uncachedImageRaw, uncachedTotal)
	uncachedText := max(0, uncachedTotal-uncachedImage)

	imageOut := max(0, usage.ImageOutputTokens)
	textOut := max(0, usage.OutputTokens-imageOut)

	imageInRate := rates.imageInputRate()
	imageOutRate := rates.ImageOutputPerToken
	if imageOutRate <= 0 && !rates.ImageOutputExplicit {
		imageOutRate = rates.OutputPerToken
	}
	imageCacheRate := rates.CacheReadPerToken
	if rates.ImageCacheReadExplicit {
		imageCacheRate = rates.ImageCacheReadPerToken
	}

	total := float64(uncachedText)*math.Max(rates.InputPerToken, 0) +
		float64(uncachedImage)*math.Max(imageInRate, 0) +
		float64(cachedText)*math.Max(rates.CacheReadPerToken, 0) +
		float64(cachedImage)*math.Max(imageCacheRate, 0) +
		float64(textOut)*math.Max(rates.OutputPerToken, 0) +
		float64(imageOut)*math.Max(imageOutRate, 0)
	if math.IsNaN(total) || math.IsInf(total, 0) || total < 0 {
		return 0
	}
	return total
}

// estimatePromptTextTokens approximates BPE prompt tokens from ASCII and
// non-ASCII rune counts while enforcing a 32-token floor.
func estimatePromptTextTokens(prompt string) int {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return minEstimatedPromptTextTokens
	}
	asciiCount := 0
	nonASCIICount := 0
	for _, r := range trimmed {
		if r <= 0x7f {
			asciiCount++
		} else {
			nonASCIICount++
		}
	}
	// Approximate 4 ASCII characters per token and ~1.5 non-ASCII characters per token.
	approx := (asciiCount+3)/4 + (nonASCIICount*2+2)/3
	return max(minEstimatedPromptTextTokens, approx)
}

// normalizeModelTokenFamily strips optional vendor prefixes and lowercases the
// model identifier for family benchmark matching.
func normalizeModelTokenFamily(model string) string {
	trimmed := strings.ToLower(strings.TrimSpace(model))
	trimmed = strings.TrimPrefix(trimmed, "models/")
	if idx := strings.LastIndex(trimmed, "/"); idx >= 0 && idx+1 < len(trimmed) {
		trimmed = trimmed[idx+1:]
	}
	return trimmed
}

// isGeminiTokenModel reports whether normalized model belongs to a Gemini or
// Nano Banana image generation family.
func isGeminiTokenModel(model string) bool {
	return strings.HasPrefix(model, "gemini-") || strings.Contains(model, "nano-banana")
}

// estimateSingleImageOutputTokens selects benchmark image output tokens for one
// generated output according to model family, pixel area/tier, quality, and GIF frames.
func estimateSingleImageOutputTokens(model string, input CreativeTokenEstimateInput, reserveUpperBound bool) int {
	quality := strings.ToLower(strings.TrimSpace(input.Quality))
	if quality == "" || quality == "auto" {
		if reserveUpperBound {
			quality = "high"
		} else {
			quality = "medium"
		}
	}
	size := strings.TrimSpace(input.ImageSize)

	switch {
	case strings.HasPrefix(model, "gpt-image-2"):
		base := 1756
		switch quality {
		case "low":
			base = 196
		case "high", "xhigh", "max":
			base = 7024
		}
		area := 1536 * 1024
		if input.Width > 0 && input.Height > 0 {
			area = input.Width * input.Height
		} else if w, h, ok := ParsePixelDimensions(size); ok {
			area = w * h
		}
		// Scale 1024x1024 benchmark output tokens linearly by pixel area.
		scaled := int(math.Ceil(float64(base) * float64(area) / float64(1024*1024)))
		tokens := max(minScaledGPTImage2Tokens, scaled)
		if input.FrameCount > 1 {
			tokens *= input.FrameCount
		}
		return tokens

	case strings.HasPrefix(model, "gpt-image-1"), strings.HasPrefix(model, "chatgpt-image"):
		rectangular := strings.EqualFold(size, "1536x1024") ||
			strings.EqualFold(size, "1024x1536") ||
			(reserveUpperBound && (size == "" || strings.EqualFold(size, "auto")))
		if !rectangular {
			if w, h, ok := ParsePixelDimensions(size); ok && w != h {
				rectangular = true
			}
		}
		switch quality {
		case "low":
			if rectangular {
				return 408
			}
			return 272
		case "high", "xhigh", "max":
			if rectangular {
				return 6240
			}
			return 4160
		default:
			if rectangular {
				return 1584
			}
			return 1056
		}

	case strings.HasPrefix(model, "gemini-2.5-flash-image"):
		return 1290

	case strings.HasPrefix(model, "gemini-3-pro-image"),
		strings.Contains(model, "nano-banana-pro"):
		if strings.EqualFold(size, "4K") {
			return 2000
		}
		return 1120

	case strings.Contains(model, "nano-banana-3"):
		switch strings.ToUpper(size) {
		case "2K":
			return 1680
		case "4K":
			return 3780
		case "8K":
			return 11340
		default:
			return 1120
		}

	case strings.Contains(model, "nano-banana-2.1"):
		switch strings.ToUpper(size) {
		case "2K":
			return 1680
		case "4K":
			return 3780
		default:
			return 1120
		}

	case isGeminiTokenModel(model):
		switch strings.ToUpper(size) {
		case "512":
			return 747
		case "2K":
			return 1680
		case "4K":
			return 2520
		case "8K":
			return 11340
		default:
			return 1120
		}

	default:
		switch quality {
		case "low":
			return 408
		case "high", "xhigh", "max":
			return 4160
		default:
			return 1584
		}
	}
}

// estimateThinkingOutputTokens adds a bounded reasoning-token allowance when a
// model enables thinking levels during image generation.
func estimateThinkingOutputTokens(thinkingLevel string) int {
	switch strings.ToLower(strings.TrimSpace(thinkingLevel)) {
	case "", "none":
		return 0
	case "minimal", "low":
		return 256
	case "medium":
		return 1024
	case "high", "xhigh", "max":
		return 2048
	default:
		return 512
	}
}
