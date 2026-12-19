package admission

import (
	"bytes"
	"log/slog"
	"math"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// cost_estimate.go estimates chat request token counts and expected user cost
// from raw JSON request bytes and resolved model pricing.
// Audio metadata supplies duration estimates by JSON byte offset. The ordinary
// text path scans strings without decoding base64 or consulting Redis, blends input
// pricing with a static cache-read share when the model has cache-read pricing,
// and caps expected output tokens to prevent large client max_tokens values
// from rejecting ordinary low-balance turns.

const (
	// assumedCacheHitRatio reflects typical multi-turn prompt cache hit rates so
	// warm sessions are not overestimated by an order of magnitude while cold
	// concurrent bursts still trigger hold ceilings quickly.
	assumedCacheHitRatio = 0.70

	// defaultEstimatedOutputTokens bounds the assumed completion length to match
	// typical production output volume instead of inflated client max_tokens caps.
	defaultEstimatedOutputTokens = 1024

	// base64BlobMinBytes sets the minimum JSON string length treated as an
	// inline binary media payload when its sample bytes match base64 encoding.
	base64BlobMinBytes = 2048

	// estimatedTokensPerMediaBlob assigns a flat token budget for each skipped
	// inline image, video, or PDF payload. Audio with an unknown duration
	// uses the same allowance in the protocol estimator.
	estimatedTokensPerMediaBlob = openai.InlineMediaTokens

	// base64SampleBytes bounds the prefix and suffix slices checked when
	// classifying a long string as base64 in constant time.
	base64SampleBytes = 64
)

var (
	// dataURIMediaPrefixes identify inline media payloads whose raw base64 bytes
	// should be replaced with estimatedTokensPerMediaBlob instead of text counting.
	dataURIMediaPrefixes = [][]byte{
		[]byte("data:image/"),
		[]byte("data:audio/"),
		[]byte("data:video/"),
		[]byte("data:application/pdf"),
	}

	// declaredMaxOutputPaths list the request fields that can specify a smaller
	// client output limit across OpenAI, Anthropic, and Gemini JSON payloads.
	declaredMaxOutputPaths = []string{
		"max_tokens",
		"max_output_tokens",
		"max_completion_tokens",
		"generationConfig.maxOutputTokens",
	}
)

// EstimateBodyTokens scans a raw JSON chat payload to approximate
// prompt input tokens and extract an optional client-declared output cap.
// Inline data-URI media strings and long contiguous base64 payloads are skipped
// and receive a flat allowance unless an audio duration is available. ASCII bytes count
// at 1/4 token and non-ASCII UTF-8 bytes count at 1/2 token.
func EstimateBodyTokens(body []byte) (inputTokens int, declaredMaxOutput int) {
	if len(body) == 0 {
		return 0, 0
	}

	audio := audioEstimates(body)
	var asciiBytes, nonASCIIBytes, mediaTokens int
	n := len(body)
	for i := 0; i < n; i++ {
		if body[i] != '"' {
			continue
		}
		start := i + 1
		end := start
		for end < n {
			if body[end] == '\\' {
				end += 2
				continue
			}
			if body[end] == '"' {
				break
			}
			end++
		}
		if end > n {
			end = n
		}
		s := body[start:end]
		// Select exactly one allowance for each blob. A duration estimate
		// replaces the fixed media placeholder even when a short clip costs less.
		if tokens, ok := audio[i]; ok {
			mediaTokens += tokens
		} else if isInlineMediaPayload(s) {
			mediaTokens += estimatedTokensPerMediaBlob
		} else {
			for j := range s {
				if s[j] < 0x80 {
					asciiBytes++
				} else {
					nonASCIIBytes++
				}
			}
		}
		i = end
	}

	// Approximate English/code at four bytes per token and multi-byte UTF-8 text
	// at two bytes per token, guaranteeing at least one token for nonempty input.
	inputTokens = max(asciiBytes/4+nonASCIIBytes/2+mediaTokens, 1)

	for _, path := range declaredMaxOutputPaths {
		if v := gjson.GetBytes(body, path); v.Exists() {
			if n := int(v.Int()); n > 0 {
				declaredMaxOutput = n
				break
			}
		}
	}
	return inputTokens, declaredMaxOutput
}

// EstimateChatRequestCost computes the estimated user charge in site balance
// units using the shared pricing calculator. Models with positive cache-read
// pricing blend 70% cache-read and 30% fresh input; other token models price
// 100% as fresh input. Unpriced, nil, or failed calculations return zero.
func EstimateChatRequestCost(resolved *pricing.ResolvedPricing, model string, body []byte, rateMultiplier float64, serviceTier, reasoningEffort string, now time.Time) float64 {
	if resolved == nil || resolved.IsUnpriced() {
		return 0
	}
	if rateMultiplier < 0 || math.IsNaN(rateMultiplier) || math.IsInf(rateMultiplier, 0) {
		rateMultiplier = 0
	}
	inputTokens, declaredMaxOutput := EstimateBodyTokens(body)
	outputTokens := defaultEstimatedOutputTokens
	if declaredMaxOutput > 0 && declaredMaxOutput < outputTokens {
		outputTokens = declaredMaxOutput
	}

	tokens := pricing.UsageTokens{
		InputTokens:  inputTokens,
		OutputTokens: outputTokens,
	}
	if hasPositiveCacheReadPricing(resolved) {
		cacheRead := int(float64(inputTokens) * assumedCacheHitRatio)
		tokens.CacheReadTokens = cacheRead
		tokens.InputTokens = inputTokens - cacheRead
	}

	if now.IsZero() {
		now = time.Now()
	}
	// Resolve configured and catalog schedule timezones from the pricing card's
	// IANA zone names instead of the host's local timezone, matching
	// billing.Calculator.ProjectCostInput. Missing or invalid zones remain nil
	// so the schedule evaluates at the unit multiplier.
	var location *time.Location
	if resolved.ConfigPricing != nil && resolved.ConfigPricing.TimePricing != nil {
		location, _ = pricing.LoadPricingLocation(resolved.ConfigPricing.TimePricing.Timezone)
	}
	var modelLocation *time.Location
	if resolved.BasePricing != nil && resolved.BasePricing.TimePricing != nil {
		modelLocation, _ = pricing.LoadPricingLocation(resolved.BasePricing.TimePricing.Timezone)
	}
	breakdown, err := pricing.CalculateCost(resolved, pricing.CostInput{
		Model:               model,
		Tokens:              tokens,
		RequestCount:        1,
		RateMultiplier:      rateMultiplier,
		ServiceTier:         serviceTier,
		ReasoningEffort:     reasoningEffort,
		PricingAt:           now,
		ModelPricingAt:      now,
		TimePricingLocation: location,
		ModelTimeLocation:   modelLocation,
	})
	if err != nil || breakdown == nil || math.IsNaN(breakdown.ActualCost) || math.IsInf(breakdown.ActualCost, 0) || breakdown.ActualCost <= 0 {
		return 0
	}
	return breakdown.ActualCost
}

// isInlineMediaPayload reports whether a JSON string slice represents an inline
// data-URI media object or a long contiguous base64 payload.
func isInlineMediaPayload(s []byte) bool {
	if len(s) == 0 {
		return false
	}
	for _, prefix := range dataURIMediaPrefixes {
		if bytes.HasPrefix(s, prefix) {
			return true
		}
	}
	if len(s) < base64BlobMinBytes {
		return false
	}
	// Sample fixed-length head and tail windows so long prompt prose is rejected
	// in O(1) while base64 media payloads with no whitespace are detected cleanly.
	return isBase64Sample(s[:base64SampleBytes]) && isBase64Sample(s[len(s)-base64SampleBytes:])
}

// isBase64Sample reports whether every byte in sample belongs to standard or
// URL-safe base64 alphabets (plus JSON-escaped forward slashes).
func isBase64Sample(sample []byte) bool {
	for _, b := range sample {
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '+' || b == '/' || b == '=' || b == '-' || b == '_' || b == '\\' {
			continue
		}
		return false
	}
	return true
}

// hasPositiveCacheReadPricing reports whether the resolved token price record
// or any configured context interval has a positive cache-read unit price.
func hasPositiveCacheReadPricing(resolved *pricing.ResolvedPricing) bool {
	if resolved == nil || resolved.Mode == pricing.BillingModePerRequest || resolved.Mode == pricing.BillingModeImage || resolved.Mode == pricing.BillingModeVideo {
		return false
	}
	if resolved.BasePricing != nil && resolved.BasePricing.CacheReadPricePerToken > 0 {
		return true
	}
	for _, interval := range resolved.Intervals {
		if interval.CacheReadPrice != nil && *interval.CacheReadPrice > 0 {
			return true
		}
	}
	return false
}

// audioEstimates maps each inline audio string to a billable input estimate.
// Non-audio requests need no map. Unreadable metadata uses the shared fallback
// and logs only the reason, never the URL, audio bytes or user-provided text.
func audioEstimates(body []byte) map[int]int {
	if !openai.HasKeywordOrASCIIEscape(body, "audio") {
		return nil
	}
	root := wirejson.ParseView(body)
	var tokens map[int]int
	visit := func(index int, clip openai.InlineAudio) {
		if tokens == nil {
			tokens = make(map[int]int)
		}
		count, reason := clip.Tokens(openai.BillableAudioRate)
		if reason != "" {
			// Unknown durations still reserve capacity without forcing the client to
			// re-encode a container the upstream model may already understand.
			slog.Debug("audio admission estimate fallback", "reason", reason)
		}
		tokens[index] = count
	}
	input, _ := openai.ResponsesInput(root)
	openai.VisitAudio(input, visit)
	openai.VisitAudio(root.Get("messages"), visit)
	return tokens
}
