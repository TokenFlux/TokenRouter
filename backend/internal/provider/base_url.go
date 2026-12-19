package provider

import (
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// base_url.go resolves OpenAI-compatible Chat and management roots from stored
// slots, legacy credentials, and platform endpoint declarations. Endpoint-slot
// platforms may configure protocol roots independently of their legacy base.
// Unified or adaptive lookup reads the Chat slot first, except when a unified
// MiniMax selection disables Chat and supplies a Global or custom root on
// Responses or Messages.
//
// OpenAI retains its dedicated official default and other executors retain
// their own lookup functions. Slot presence, provider type, and mode are
// evaluated separately so imported records keep their established endpoint
// behavior. This resolver reads configuration without changing it and does not
// validate network destinations; each outbound request applies the egress
// policy to the selected address.

// OpenAIBaseURL resolves stored Chat roots before declared platform defaults.
// Unified or adaptive endpoint declarations prefer their Chat slot, while
// unified MiniMax records with Chat disabled derive their OpenAI-format root
// from enabled Responses or Messages slots so Global and relay addresses reach
// usage and model-catalogue queries. Legacy API-key and upstream records then
// use base_url, OpenAI keeps its official default, and unsupported platforms
// return empty for their own resolver.
//
// Slot selection and record type are evaluated separately so imported records
// retain their established read behavior. An empty slot can still inherit the
// legacy Chat root, while an absent saved root selects the mode's declared
// endpoint. This function returns trimmed configuration without validating its
// destination; outbound execution applies that policy before connecting.
func (r *Record) OpenAIBaseURL(adaptive bool) string {
	if !r.IsOpenAI() && !r.HasProtocolEndpointDefaults() {
		return ""
	}
	if _, unified := r.Credentials[UpstreamProtocolsKey]; r.HasProtocolEndpointDefaults() && (unified || adaptive) {
		if r.Platform == capability.PlatformMinimax && unified {
			if baseURL := r.minimaxDisabledChatBaseURL(); baseURL != "" {
				return baseURL
			}
		}
		if baseURL := r.protocolSlotBaseURL(APIProtocolChatCompletions); baseURL != "" {
			return baseURL
		}
	}
	if r.Type == capability.ProviderTypeAPIKey || r.Type == capability.ProviderTypeUpstream {
		if baseURL := strings.TrimSpace(r.GetCredential("base_url")); baseURL != "" {
			return baseURL
		}
	}
	if r.HasProtocolEndpointDefaults() {
		return r.DefaultTextAPIKeyProtocolBaseURL(APIProtocolChatCompletions)
	}
	return "https://api.openai.com"
}

// minimaxDisabledChatBaseURL derives an OpenAI-format root from enabled
// Responses or Messages slots when a unified MiniMax record disables Chat
// Completions. Provider forms prefill all three slots with Mainland China
// defaults, so disabling Chat and editing only an enabled Global or relay slot
// would otherwise leave usage and model-list queries pointed at the disabled
// Chat slot. Records with Chat enabled or an empty protocol set return empty so
// ordinary Chat-slot precedence applies.
func (r *Record) minimaxDisabledChatBaseURL() string {
	enabled := r.UpstreamProtocols()
	if len(enabled) == 0 || slices.Contains(enabled, protocol.ProtocolOpenAIChatCompletions) {
		return ""
	}
	candidates := []struct {
		slot  string
		proto protocol.ProtocolID
	}{
		{APIProtocolResponses, protocol.ProtocolOpenAIResponses},
		{APIProtocolAnthropic, protocol.ProtocolAnthropicMessages},
	}
	hasEnabledSlot := false
	hasExplicitSlotURL := false
	var firstEnabledURL string
	for _, entry := range candidates {
		if !slices.Contains(enabled, entry.proto) {
			continue
		}
		hasEnabledSlot = true
		slotURL := r.protocolSlotBaseURL(entry.slot)
		if slotURL == "" {
			continue
		}
		hasExplicitSlotURL = true
		normalized := slotURL
		if entry.slot == APIProtocolAnthropic {
			if IsDefaultTextAPIKeyMessagesBaseURL(slotURL) {
				normalized = DefaultMinimaxBaseURL
			} else {
				normalized = StripAnthropicPathSuffix(slotURL)
			}
		}
		if firstEnabledURL == "" {
			firstEnabledURL = normalized
		}
		if !isBuiltInMinimaxCNBaseURL(slotURL) {
			return normalized
		}
	}
	if !hasEnabledSlot {
		return ""
	}
	if !hasExplicitSlotURL {
		if baseURL := strings.TrimSpace(r.GetCredential("base_url")); baseURL != "" {
			if IsDefaultTextAPIKeyMessagesBaseURL(baseURL) {
				return DefaultMinimaxBaseURL
			}
			return StripAnthropicPathSuffix(baseURL)
		}
	}
	if firstEnabledURL != "" {
		return firstEnabledURL
	}
	return DefaultMinimaxBaseURL
}

// isBuiltInMinimaxCNBaseURL reports whether raw matches one of MiniMax's
// Mainland China default protocol roots ignoring case and trailing slashes.
func isBuiltInMinimaxCNBaseURL(raw string) bool {
	switch strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "/")) {
	case "https://api.minimaxi.com",
		"https://api.minimaxi.com/v1",
		"https://api.minimaxi.com/anthropic":
		return true
	default:
		return false
	}
}

// protocolSlotBaseURL returns the trimmed address saved in one api_base_urls
// slot. Missing maps, missing slots, non-string values, and blank strings all
// return empty, letting callers fall back to their platform defaults.
func (r *Record) protocolSlotBaseURL(slot string) string {
	slots, _ := r.Credentials["api_base_urls"].(map[string]any)
	value, _ := slots[slot].(string)
	return strings.TrimSpace(value)
}
