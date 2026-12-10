package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// deepseek_rules.go declares DeepSeek protocol roots, wallet queries, per-user
// isolation settings, and provider policies. The native Chat endpoint receives
// system instructions through its own body policy, and DeepSeek API Key
// providers inject a provider-scoped end-user digest unless explicitly disabled
// in Extra. New writes accept pay-as-you-go mode, while historical coding
// records retain endpoint lookup for existing credentials and lack a usage
// adapter.

// DeepSeek endpoint and Extra-key constants supply default protocol roots and
// the per-provider user-ID isolation switch stored inside Record.Extra.
const (
	DefaultDeepseekBaseURL          = "https://api.deepseek.com"
	DefaultDeepseekAnthropicBaseURL = "https://api.deepseek.com/anthropic"
	DeepSeekUserIDEnabledExtraKey   = "deepseek_user_id_enabled"
)

// IsDeepSeekUserIDEnabled reports whether outbound DeepSeek text requests
// should inject a provider-scoped user identifier. Nil records, non-DeepSeek
// platforms, and non-API-key types return false; an omitted setting defaults to
// true so existing and newly created DeepSeek API Key providers isolate users
// without a storage backfill.
func (r *Record) IsDeepSeekUserIDEnabled() bool {
	if r == nil || r.Platform != PlatformDeepseek || r.Type != ProviderTypeAPIKey {
		return false
	}
	if value, present := r.Extra[DeepSeekUserIDEnabledExtraKey]; present {
		enabled, valid := value.(bool)
		return valid && enabled
	}
	return true
}

// validateDeepSeekSettings checks DeepSeek-specific Extra capabilities before
// provider persistence. Present values require a boolean on a DeepSeek API Key
// record; absent keys retain the default-enabled policy.
func validateDeepSeekSettings(r *Record) error {
	if r == nil {
		return nil
	}
	if value, exists := r.Extra[DeepSeekUserIDEnabledExtraKey]; exists {
		if _, valid := value.(bool); !valid || r.Platform != PlatformDeepseek || r.Type != ProviderTypeAPIKey {
			return apperror.BadRequest("DEEPSEEK_USER_ID_SETTING_INVALID", "deepseek_user_id_enabled must be a boolean on a DeepSeek API key provider")
		}
	}
	return nil
}

// validateDeepSeekExtraPatch validates DeepSeekUserIDEnabledExtraKey value
// representation inside an administrative Extra patch before target lookup.
// Omitted keys succeed without mutation, while non-boolean values fail fast.
func validateDeepSeekExtraPatch(extra map[string]any) error {
	if value, present := extra[DeepSeekUserIDEnabledExtraKey]; present {
		if _, valid := value.(bool); !valid {
			return apperror.BadRequest("DEEPSEEK_USER_ID_SETTING_INVALID", "deepseek_user_id_enabled must be a boolean on a DeepSeek API key provider")
		}
	}
	return nil
}

// deepseekRules declares DeepSeek's wallet format and independently selected provider policies.
func deepseekRules() platformRules {
	return platformRules{
		text: &textEndpointRules{
			defaultMode:          ProviderModePayG,
			statelessResponses:   true,
			responsesPath:        "/responses",
			responsesClientTools: true,
			modes: map[string]textModeRules{
				ProviderModePayG: {
					chatBase:      DefaultDeepseekBaseURL,
					messagesBase:  DefaultDeepseekAnthropicBaseURL,
					responsesBase: DefaultDeepseekBaseURL,
					usageAdapter:  UpstreamUsageAdapterDeepseekBalance,
				},
				ProviderModeCoding: {
					chatBase:         DefaultDeepseekBaseURL,
					messagesBase:     DefaultDeepseekAnthropicBaseURL,
					responsesBase:    DefaultDeepseekBaseURL,
					rejectionCode:    "CN_PROVIDER_MODE_INVALID",
					rejectionMessage: "DeepSeek does not support coding plan mode",
				},
			},
		},
		usage: usageMonitoringRules{
			enabled:       true,
			fixedAdapter:  true,
			officialHosts: []string{"api.deepseek.com"},
		},
		countForbidden:           true,
		temporaryBalanceCooldown: true,
		explicitClaudePricing:    true,
		messagesAuthOverride:     true,
		apiKeyTLSFingerprint:     true,
		repairToolSchema:         true,
		apiKeyHeaderOverrides:    true,
		prepareChatBody:          openai.NormalizeChatDeveloperMessages,
	}
}
