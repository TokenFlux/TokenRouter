package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// protocol_settings.go keeps provider-specific Extra settings consistent
// across creation, full replacements and per-key patches. Patch validation
// checks JSON types before resolving the selected records. Target validation
// must run for every selected record before the first bulk write.

const (
	// GeminiMixedToolsEnabledExtraKey lets a relay opt out of combining Google Search and functions.
	GeminiMixedToolsEnabledExtraKey = "gemini_mixed_tools_enabled"
)

// protocolSettings lists independently editable protocol settings whose
// omission during an unrelated Extra replacement preserves the locked value.
var (
	protocolSettings = []protocolSetting{
		{
			key: ResponsesZstdEnabledKey, platform: capability.PlatformOpenAI, providerType: capability.ProviderTypeAPIKey,
			code:    "OPENAI_RESPONSES_ZSTD_ENABLED_INVALID",
			message: "openai_responses_zstd_enabled must be a boolean on an OpenAI API key provider",
		},
		{
			key: ResponsesZstdMinBytesKey, platform: capability.PlatformOpenAI, providerType: capability.ProviderTypeAPIKey,
			code:    "OPENAI_RESPONSES_ZSTD_MIN_BYTES_INVALID",
			message: "openai_responses_zstd_min_bytes must be a positive integer on an OpenAI API key provider",
			valid:   func(v any) bool { return compressionInteger(v) > 0 },
		},
		{
			key: ResponsesZstdLevelKey, platform: capability.PlatformOpenAI, providerType: capability.ProviderTypeAPIKey,
			code:    "OPENAI_RESPONSES_ZSTD_LEVEL_INVALID",
			message: "openai_responses_zstd_level must be 1, 3, 6 or 10 on an OpenAI API key provider",
			valid:   func(v any) bool { return compressionLevel(v) > 0 },
		},
		{
			key: GeminiMixedToolsEnabledExtraKey, platform: capability.PlatformGemini,
			code:    "GEMINI_MIXED_TOOLS_SETTING_INVALID",
			message: "gemini_mixed_tools_enabled must be a boolean on a Gemini provider",
		},
		{
			key: DeepSeekUserIDEnabledExtraKey, platform: capability.PlatformDeepseek, providerType: capability.ProviderTypeAPIKey,
			code:    "DEEPSEEK_USER_ID_SETTING_INVALID",
			message: "deepseek_user_id_enabled must be a boolean on a DeepSeek API key provider",
		},
	}
)

// protocolSetting restricts a setting to one platform and optionally one credential type.
type protocolSetting struct {
	key          string         // Extra key
	platform     string         // owning platform
	providerType string         // empty for every supported credential type
	code         string         // stable management error reason
	message      string         // client-facing validation failure
	valid        func(any) bool // nil selects boolean validation
}

// IsGeminiMixedToolsEnabled defaults to enabled on existing Gemini accounts.
// @project-doc docs/interfaces/gemini_upstream.md#gemini_mixed_tools
func (r *Record) IsGeminiMixedToolsEnabled() bool {
	if r == nil || r.Platform != capability.PlatformGemini {
		return false
	}
	value, present := r.Extra[GeminiMixedToolsEnabledExtraKey]
	return !present || value == true
}

func (s protocolSetting) applies(r *Record) bool {
	return r != nil && r.Platform == s.platform && (s.providerType == "" || r.Type == s.providerType)
}

func hasProtocolSetting(extra map[string]any) bool {
	for _, s := range protocolSettings {
		if _, ok := extra[s.key]; ok {
			return true
		}
	}
	return false
}

func validateProtocolSettingValues(extra map[string]any) error {
	for _, s := range protocolSettings {
		if value, ok := extra[s.key]; ok {
			_, valid := value.(bool)
			if s.valid != nil {
				valid = s.valid(value)
			}
			if !valid {
				return apperror.BadRequest(s.code, s.message)
			}
		}
	}
	return nil
}

func validateProtocolSettingTarget(r *Record, extra map[string]any) error {
	for _, s := range protocolSettings {
		if _, ok := extra[s.key]; ok && !s.applies(r) {
			return apperror.BadRequest(s.code, s.message)
		}
	}
	return nil
}
