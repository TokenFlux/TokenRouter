package provider

import (
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// minimax_rules.go declares MiniMax access modes, protocol roots, M Plan quota
// queries, and provider policies. Both pay-as-you-go and M Plan modes share the
// regional forwarding roots while differing in credential billing pools and
// fixed usage-query availability: M Plan binds minimax_coding percentage
// windows, whereas pay-as-you-go has no non-admin wallet balance endpoint.
// Native Responses runs statelessly with client-tool lowering enabled.

// MiniMax endpoint constants supply the domestic default Chat, Responses, and
// Messages roots shared with administrator endpoint presets.
const (
	DefaultMinimaxBaseURL          = "https://api.minimaxi.com/v1"
	DefaultMinimaxAnthropicBaseURL = "https://api.minimaxi.com/anthropic"
)

// minimaxRules declares MiniMax's endpoint modes, quota monitoring hosts, and
// independently selected provider policies.
func minimaxRules() platformRules {
	return platformRules{
		text: &textEndpointRules{
			defaultMode:          ProviderModePayG,
			statelessResponses:   true,
			responsesClientTools: true,
			modes: map[string]textModeRules{
				ProviderModePayG: {
					chatBase:      DefaultMinimaxBaseURL,
					messagesBase:  DefaultMinimaxAnthropicBaseURL,
					responsesBase: DefaultMinimaxBaseURL,
				},
				ProviderModeCoding: {
					chatBase:      DefaultMinimaxBaseURL,
					messagesBase:  DefaultMinimaxAnthropicBaseURL,
					responsesBase: DefaultMinimaxBaseURL,
					usageAdapter:  usageview.UpstreamUsageAdapterMinimaxCoding,
				},
			},
		},
		usage: usageMonitoringRules{
			enabled:       true,
			fixedAdapter:  true,
			officialHosts: []string{"api.minimaxi.com", "api.minimax.io"},
		},
		countForbidden:           true,
		temporaryBalanceCooldown: true,
		explicitClaudePricing:    true,
		messagesAuthOverride:     true,
		apiKeyTLSFingerprint:     true,
		repairToolSchema:         true,
		apiKeyHeaderOverrides:    true,
	}
}
