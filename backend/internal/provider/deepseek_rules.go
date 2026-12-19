package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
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
	if r == nil || r.Platform != capability.PlatformDeepseek || r.Type != capability.ProviderTypeAPIKey {
		return false
	}
	if value, present := r.Extra[DeepSeekUserIDEnabledExtraKey]; present {
		enabled, valid := value.(bool)
		return valid && enabled
	}
	return true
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
					usageAdapter:  usageview.UpstreamUsageAdapterDeepseekBalance,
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
