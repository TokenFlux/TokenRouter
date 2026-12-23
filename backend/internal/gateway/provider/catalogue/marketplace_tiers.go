package catalogue

import (
	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// marketplace_tiers.go determines which non-standard token rates a public
// listing can quote for a resolved provider route. A provider may serve
// several protocols with different completion data. Embeddings and standalone
// searches can use the same provider as Chat while supplying no service tier
// to the token calculator. Both the client entry and the upstream route matter.
//
// OpenAI-compatible text execution selects an outbound tier after group
// policy. Direct Anthropic Messages instead uses the Fast beta header and
// speed, subject to group Anthropic policy and provider header overrides.
// Marketplace quotes describe the shared group configuration, before any
// individual payer or API key selects its own overrides.

// MarketplaceTierPolicy returns the route tier evaluator for marketplace
// listings. The caller supplies the actual upstream model, resolved protocols,
// and the group's OpenAI and Anthropic request policies.
//
// A Messages client can express Fast through speed. Chat and Responses clients
// can request Fast (priority) or Ultrafast. Media and auxiliary entries
// contribute no accelerated token pricing even when their transport uses
// Responses.
func MarketplaceTierPolicy() routing.MarketplaceTierPolicy {
	return func(target modelrules.Target, supported *[]string, openAISettings routing.GroupOpenAIFastSettings, anthropicSettings routing.GroupAnthropicPolicySettings) pricing.ServiceTierSupport {
		source := protocol.ProtocolID(target.ClientProtocol)
		wire := protocol.ProtocolID(target.UpstreamProtocol)
		if source == "" {
			// A caller describing only a wire protocol supplies a native route.
			// Production catalogue targets retain both ends of each protocol conversion.
			source = wire
		}
		switch source {
		case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions,
			protocol.ProtocolGeminiGenerateContent, protocol.ProtocolResponsesCompact, protocol.ProtocolResponsesWebSocket:
		default:
			return pricing.ServiceTierSupport{}
		}
		switch target.Platform {
		case capability.PlatformAnthropic:
			return pricing.ServiceTierSupport{Fast: wire == protocol.ProtocolAnthropicMessages && marketplaceMessagesFast(target, anthropicSettings, source)}
		case capability.PlatformOpenCode:
			if wire == protocol.ProtocolAnthropicMessages && source != protocol.ProtocolGeminiGenerateContent {
				// OpenCode's native Messages builder sanitizes speed against its final
				// header and does not run the direct Anthropic provider's beta policy.
				return pricing.ServiceTierSupport{Fast: !target.FastBetaHeaderSet || target.FastBetaHeaderEnabled}
			}
		case capability.PlatformOpenAI, capability.PlatformGrok:
		default:
			return pricing.ServiceTierSupport{}
		}
		switch wire {
		case protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolResponsesWebSocket, protocol.ProtocolResponsesCompact:
			return marketplaceOpenAITiers(target, supported, openAISettings, source)
		default:
			return pricing.ServiceTierSupport{}
		}
	}
}

// marketplaceMessagesFast checks whether the group's Anthropic policy and
// provider header override permit Fast Mode on a direct Messages route.
//
// Bedrock and Vertex use separate transports. On direct Anthropic routes,
// group block or filter disables Fast Mode; follow_request and force_fast
// permit Fast Mode for client protocols that carry speed, whereas Gemini
// GenerateContent exposes no speed field and quotes Fast only under force_fast.
func marketplaceMessagesFast(target modelrules.Target, anthropicSettings routing.GroupAnthropicPolicySettings, source protocol.ProtocolID) bool {
	switch target.ProviderType {
	case capability.ProviderTypeAPIKey, capability.ProviderTypeOAuth, capability.ProviderTypeSetupToken:
	default:
		return false
	}
	if source == protocol.ProtocolGeminiGenerateContent {
		if anthropicSettings.FastPolicy != routing.GroupAnthropicFastPolicyForceFast {
			return false
		}
	} else {
		switch anthropicSettings.FastPolicy {
		case routing.GroupAnthropicFastPolicyFollowRequest, routing.GroupAnthropicFastPolicyForceFast:
		default:
			return false
		}
	}
	if target.FastBetaHeaderSet {
		return target.FastBetaHeaderEnabled
	}
	return true
}

// marketplaceOpenAITiers evaluates the tiers a client can request through the
// public group, using the same decision as the HTTP and WebSocket entrypoints.
// Non-OpenAI compatible targets do not apply group OpenAI acceleration rules.
//
// Keep each accepted output because group forcing or downgrade rules can
// rewrite one requested tier into another. A blocked or removed field
// contributes no non-standard rate.
func marketplaceOpenAITiers(target modelrules.Target, supported *[]string, groupSettings routing.GroupOpenAIFastSettings, source protocol.ProtocolID) pricing.ServiceTierSupport {
	openAI := target.Platform == capability.PlatformOpenAI
	if !openAI {
		// Group OpenAI acceleration settings apply only to OpenAI providers.
		groupSettings = routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest}
	}
	input := tierpolicy.DecisionInput{
		ServiceTiers: supported,
		Model:        target.Model,
		Group:        groupSettings,
		OpenAI:       openAI,
		KeyPolicy:    func() string { return apikey.APIKeyFastModePolicyFollowRequest },
	}
	tiers := []string{""}
	if source != protocol.ProtocolGeminiGenerateContent {
		tiers = append(tiers, openai.ServiceTierPriority)
		if source != protocol.ProtocolAnthropicMessages {
			tiers = append(tiers, "default", openai.ServiceTierUltrafast)
		}
	}
	var allowed pricing.ServiceTierSupport
	for _, tier := range tiers {
		decision := tierpolicy.Resolve(input, tier, tier != "")
		switch decision.Tier {
		case openai.ServiceTierPriority:
			allowed.Fast = true
		case openai.ServiceTierUltrafast:
			allowed.Ultrafast = true
		}
	}
	return allowed
}
