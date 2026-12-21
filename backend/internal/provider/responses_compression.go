package provider

import "encoding/json"

// responses_compression.go resolves the independent HTTP Responses compression
// settings. Missing fields on existing records use the same defaults as creation.

const (
	// ResponsesZstdEnabledKey opts an OpenAI API key into request compression.
	ResponsesZstdEnabledKey = "openai_responses_zstd_enabled"
	// ResponsesZstdMinBytesKey measures the final JSON body before compression.
	ResponsesZstdMinBytesKey = "openai_responses_zstd_min_bytes"
	// ResponsesZstdLevelKey selects a representative zstd level for each encoder preset.
	ResponsesZstdLevelKey = "openai_responses_zstd_level"
)

// ResponsesZstd returns a zero threshold when disabled. Only OpenAI API keys
// can opt in, including when other providers share the Responses builder.
// @project-doc docs/interfaces/openai_upstream.md#responses_request_compression
func (r *Record) ResponsesZstd() (minBytes, level int) {
	if !IsOpenAIAPIKeyProvider(r) || r.Extra[ResponsesZstdEnabledKey] != true {
		return 0, 0
	}
	minBytes = compressionInteger(r.Extra[ResponsesZstdMinBytesKey])
	if minBytes == 0 {
		minBytes = 2_000_000
	}
	level = compressionLevel(r.Extra[ResponsesZstdLevelKey])
	if level == 0 {
		level = 1
	}
	return minBytes, level
}

// compressionInteger accepts exact positive JSON integers and native integer
// values without the truncation and string coercion of legacy Extra getters.
func compressionInteger(v any) int {
	switch x := v.(type) {
	case int, int64, json.Number:
	case float64:
		if x != float64(int(x)) {
			return 0
		}
	default:
		return 0
	}
	return max(0, ParseExtraInt(v))
}

// compressionLevel rejects ambiguous aliases for the same encoder preset.
func compressionLevel(v any) int {
	level := compressionInteger(v)
	switch level {
	case 1, 3, 6, 10:
		return level
	default:
		return 0
	}
}
