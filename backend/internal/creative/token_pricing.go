package creative

import (
	"math"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// token_pricing.go defines Creative Studio pricing modes, multimodal token
// cost arithmetic and the public display and reservation quote structures.
// Creative Studio supports fixed per-image pricing, fixed per-request pricing,
// and multimodal token pricing aligned with the API gateway. Because funds
// must be reserved before asynchronous queue admission while actual upstream
// token counts arrive only after provider execution, token-priced tasks use a
// model-specific estimate shared with the browser to reserve a base USD hold
// and later capture the observed token cost with unused hold refunded.
//
// A relay can strip all usage from a successful response. The worker then
// estimates the counts and records their source. Image input includes cached
// images, so pricing first removes image cache hits before partitioning
// uncached input. Image output remains a subset of total output, leaving only
// the difference to be charged as text or thinking tokens.

const (
	// Creative pricing modes identify the unit used to reserve and settle a run
	// and match the billing_mode values persisted in usage_logs.
	CreativePricingModeImage      = "image"       // per-image or per-GIF-frame unit pricing
	CreativePricingModePerRequest = "per_request" // fixed single-unit charge per completed run
	CreativePricingModeToken      = "token"       // six-bucket multimodal token usage pricing

	// These labels identify the origin of token counts recorded with a provider outcome.
	CreativeUsageSourceUpstream  = "upstream"  // provider reported positive counts
	CreativeUsageSourceEstimated = "estimated" // worker reconstructed missing counts

	// Public prices use millions of tokens while the settlement rates apply per token.
	tokensPerMillion = 1e6 // conversion factor from per-token to per-1M display rates
)

// CreativeModelPricingPublic exposes normalized user-effective pricing metadata
// for one admitted group/model entry in GET /api/v1/creative/models.
type CreativeModelPricingPublic struct {
	ImagePricesByQuality map[string]pricing.MediaPrices `json:"image_prices_by_quality,omitempty"` // Per output image.
	InputPricePerImage   *float64                       `json:"input_price_per_image,omitempty"`   // Per submitted source.

	// TokenEstimation accompanies token prices so clients can quote aliases without
	// knowing the private provider mapping or inferring a family from display names.
	TokenEstimation *CreativeTokenEstimation `json:"token_estimation,omitempty"`
	PricingMode     string                   `json:"pricing_mode"` // image, per_request, or token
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
	ImagePricesByQuality map[string]pricing.MediaPrices // Output amount by selected quality and resolution.
	InputPricePerImage   *float64                       // Per submitted source.

	Mode         string                     // image, per_request, or token
	BillingModel string                     // resolved billing model identity
	UnitPrice    float64                    // base USD unit price for image or per_request
	ImagePrices  map[string]float64         // base USD per-image prices keyed by size label
	TokenRates   *CreativeTokenPricingRates // base per-token rates when Mode is token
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
		if len(q.ImagePricesByQuality) > 0 || q.InputPricePerImage != nil {
			prices := &pricing.CatalogModelPricing{CatalogRules: pricing.CatalogRules{ImagePricesByQuality: q.ImagePricesByQuality, InputPricePerImage: q.InputPricePerImage}}
			out.ImagePricesByQuality, out.InputPricePerImage = pricing.ImageRateTable(prices, rate)
		}
		if len(q.ImagePrices) > 0 {
			out.ImagePrices = make(map[string]float64, len(q.ImagePrices))
			for label, base := range q.ImagePrices {
				out.ImagePrices[label] = base * rate
			}
		}
	}
	return out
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
	modelPricing := &pricing.ModelPricing{
		InputPricePerToken:          math.Max(rates.InputPerToken, 0),
		OutputPricePerToken:         math.Max(rates.OutputPerToken, 0),
		CacheReadPricePerToken:      math.Max(rates.CacheReadPerToken, 0),
		ImageInputPricePerToken:     math.Max(rates.ImageInputPerToken, 0),
		ImageInputPriceExplicit:     rates.ImageInputExplicit,
		ImageOutputPricePerToken:    math.Max(rates.ImageOutputPerToken, 0),
		ImageOutputPriceExplicit:    rates.ImageOutputExplicit,
		ImageCacheReadPricePerToken: math.Max(rates.ImageCacheReadPerToken, 0),
		ImageCacheReadPriceExplicit: rates.ImageCacheReadExplicit,
	}
	tokens := pricing.UsageTokens{
		InputTokens:          max(0, usage.InputTokens),
		OutputTokens:         max(0, usage.OutputTokens),
		CacheReadTokens:      max(0, usage.CacheReadTokens),
		ImageInputTokens:     max(0, usage.ImageInputTokens),
		ImageOutputTokens:    max(0, usage.ImageOutputTokens),
		ImageCacheReadTokens: max(0, usage.ImageCacheReadTokens),
	}
	breakdown := pricing.ComputeTokenBreakdownAtWithFamily(
		modelPricing,
		tokens,
		1,
		"",
		false,
		time.Time{},
		pricing.CacheWriteFamilyOpenAI,
	)
	if breakdown == nil || math.IsNaN(breakdown.TotalCost) || math.IsInf(breakdown.TotalCost, 0) || breakdown.TotalCost < 0 {
		return 0
	}
	return breakdown.TotalCost
}
