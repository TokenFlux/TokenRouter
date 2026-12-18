package protocol

import (
	"strconv"

	"github.com/tidwall/gjson"
)

// usage_evidence.go inspects token fields without interpreting cache totals.
// Callers validate their protocol envelope and select the usage object first.

// InspectUsage reports the presence and validity of recognized counters.
// Some compatible endpoints encode integer totals as decimal strings.
// A nested breakdown contributes evidence without adding it to the total.
func InspectUsage(value gjson.Result) UsageState {
	if !value.Exists() {
		return UsageMissing
	}
	if !value.IsObject() {
		return UsageInvalid
	}
	state := UsageMissing
	value.ForEach(func(key, v gjson.Result) bool {
		switch key.String() {
		case "promptTokenCount", "candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount",
			"input_tokens", "output_tokens", "total_tokens", "prompt_tokens", "completion_tokens",
			"cache_creation_input_tokens", "cache_read_input_tokens", "cached_tokens",
			"prompt_cache_hit_tokens", "prompt_cache_miss_tokens":
			state = counterState(v)
		case "cache_creation", "input_tokens_details", "output_tokens_details", "prompt_tokens_details", "completion_tokens_details":
			if v.Type == gjson.Null {
				return true
			}
			if !v.IsObject() {
				state = UsageInvalid
				return false
			}
			v.ForEach(func(detail, count gjson.Result) bool {
				switch detail.String() {
				case "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", "cached_tokens", "image_tokens", "reasoning_tokens", "cache_creation_input_tokens":
					state = counterState(count)
				}
				return state != UsageInvalid
			})
		}
		return state != UsageInvalid
	})
	return state
}

// counterState checks the original literal so fractional or overflowing values
// cannot become valid zero counts through integer coercion.
func counterState(v gjson.Result) UsageState {
	raw := v.Raw
	if v.Type == gjson.String {
		raw = v.Str
	}
	if v.Type != gjson.Number && v.Type != gjson.String {
		return UsageInvalid
	}
	if _, err := strconv.ParseUint(raw, 10, strconv.IntSize-1); err != nil {
		return UsageInvalid
	}
	return UsageValid
}
