package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// protocol_switches.go keeps provider-specific boolean Extra settings consistent
// across creation, full replacements and per-key patches. Patch validation
// checks JSON types before resolving the selected records. Target validation
// must run for every selected record before the first bulk write.

const (
	// GeminiMixedToolsEnabledExtraKey lets a relay opt out of combining Google Search and functions.
	GeminiMixedToolsEnabledExtraKey = "gemini_mixed_tools_enabled"
)

// protocolSwitches lists independently editable protocol settings whose
// omission during an unrelated Extra replacement preserves the locked value.
var (
	protocolSwitches = []protocolSwitch{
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

// protocolSwitch restricts a setting to one platform and optionally one credential type.
type protocolSwitch struct {
	key          string // Extra key
	platform     string // owning platform
	providerType string // empty for every supported credential type
	code         string // stable management error reason
	message      string // client-facing validation failure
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

func (s protocolSwitch) applies(r *Record) bool {
	return r != nil && r.Platform == s.platform && (s.providerType == "" || r.Type == s.providerType)
}

func hasProtocolSwitch(extra map[string]any) bool {
	for _, s := range protocolSwitches {
		if _, ok := extra[s.key]; ok {
			return true
		}
	}
	return false
}

func validateProtocolSwitchValues(extra map[string]any) error {
	for _, s := range protocolSwitches {
		if value, ok := extra[s.key]; ok {
			if _, valid := value.(bool); !valid {
				return apperror.BadRequest(s.code, s.message)
			}
		}
	}
	return nil
}

func validateProtocolSwitchTarget(r *Record, extra map[string]any) error {
	for _, s := range protocolSwitches {
		if _, ok := extra[s.key]; ok && !s.applies(r) {
			return apperror.BadRequest(s.code, s.message)
		}
	}
	return nil
}
