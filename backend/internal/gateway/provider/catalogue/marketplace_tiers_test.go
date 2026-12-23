package catalogue

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestMarketplaceTierPolicyUsesGroupRules quotes multiple routes against
// group OpenAI and Anthropic policy settings. Allowed tiers, force modes, and
// platform exclusions must agree with the execution decision.
func TestMarketplaceTierPolicyUsesGroupRules(t *testing.T) {
	policy := MarketplaceTierPolicy()
	target := modelrules.Target{
		Platform: capability.PlatformOpenAI, ProviderType: capability.ProviderTypeOAuth,
		Model: "upstream-text", UpstreamProtocol: string(protocol.ProtocolOpenAIResponses),
	}
	forceOff := routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyForceOff}
	followRequest := routing.GroupOpenAIFastSettings{
		Policy:       routing.GroupOpenAIFastPolicyFollowRequest,
		AllowedTiers: []string{routing.GroupOpenAIFastTierPriority, routing.GroupOpenAIFastTierUltrafast},
	}
	anthropicDefault := routing.GroupAnthropicPolicySettings{}
	require.Equal(t, pricing.ServiceTierSupport{}, policy(target, nil, forceOff, anthropicDefault))
	target.ProviderType = capability.ProviderTypeAPIKey
	require.Equal(t, pricing.ServiceTierSupport{Fast: true, Ultrafast: true}, policy(target, nil, followRequest, anthropicDefault))
	for _, action := range []string{
		routing.GroupOpenAIFastDisallowedActionBlock,
		routing.GroupOpenAIFastDisallowedActionDowngrade,
		routing.GroupOpenAIFastDisallowedActionFilter,
	} {
		priorityOnly := routing.GroupOpenAIFastSettings{
			Policy:           routing.GroupOpenAIFastPolicyFollowRequest,
			AllowedTiers:     []string{routing.GroupOpenAIFastTierPriority},
			DisallowedAction: action,
		}
		require.Equal(t, pricing.ServiceTierSupport{Fast: true}, policy(target, nil, priorityOnly, anthropicDefault), action)
	}
	require.Equal(t, pricing.ServiceTierSupport{Fast: true}, policy(target, &[]string{"priority"}, followRequest, anthropicDefault))
	require.Empty(t, policy(target, &[]string{}, followRequest, anthropicDefault))
	target.Platform = capability.PlatformGrok
	require.Equal(t, pricing.ServiceTierSupport{Fast: true, Ultrafast: true}, policy(target, nil, forceOff, anthropicDefault))
	require.Equal(t, pricing.ServiceTierSupport{Fast: true, Ultrafast: true}, policy(target, nil, routing.GroupOpenAIFastSettings{
		Policy:           routing.GroupOpenAIFastPolicyFollowRequest,
		AllowedTiers:     []string{},
		DisallowedAction: routing.GroupOpenAIFastDisallowedActionBlock,
	}, anthropicDefault))
	target.ClientProtocol = string(protocol.ProtocolAlphaSearch)
	require.Equal(t, pricing.ServiceTierSupport{}, policy(target, nil, followRequest, anthropicDefault))
}

// TestMarketplaceAnthropicFastUsesGroupPolicyAndProviderHeader projects real
// provider overrides into a catalogue target and evaluates group Anthropic
// fast policies. Default filter and explicit block hide Fast, while
// follow_request and force_fast expose Fast unless a provider override strips
// the Fast beta header.
func TestMarketplaceAnthropicFastUsesGroupPolicyAndProviderHeader(t *testing.T) {
	makeTarget := func(header string) modelrules.Target {
		record := &provider.Record{
			Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeAPIKey,
			Credentials: map[string]any{"header_override_enabled": true, "header_overrides": map[string]any{"anthropic-beta": header}},
		}
		rules, ok := Rules(gatewayprovider.ModelPolicy{Record: record}).(catalogueRules)
		require.True(t, ok)
		return rules.AttributeTarget("claude", "claude", protocol.ProtocolAnthropicMessages, protocol.ProtocolAnthropicMessages)
	}
	policy := MarketplaceTierPolicy()
	emptyOpenAI := routing.GroupOpenAIFastSettings{}
	routeWithFast := makeTarget(protocolanthropic.BetaFastMode)
	routeWithoutFast := makeTarget("another-beta")

	// Default group Anthropic Fast policy is filter, hiding Fast.
	require.False(t, policy(routeWithFast, nil, emptyOpenAI, routing.GroupAnthropicPolicySettings{}).Fast)
	require.False(t, policy(routeWithFast, nil, emptyOpenAI, routing.GroupAnthropicPolicySettings{FastPolicy: routing.GroupAnthropicFastPolicyFilter}).Fast)
	require.False(t, policy(routeWithFast, nil, emptyOpenAI, routing.GroupAnthropicPolicySettings{FastPolicy: routing.GroupAnthropicFastPolicyBlock}).Fast)

	// follow_request and force_fast expose Fast unless provider overrides exclude it.
	follow := routing.GroupAnthropicPolicySettings{FastPolicy: routing.GroupAnthropicFastPolicyFollowRequest}
	forceFast := routing.GroupAnthropicPolicySettings{FastPolicy: routing.GroupAnthropicFastPolicyForceFast}
	require.True(t, policy(routeWithFast, nil, emptyOpenAI, follow).Fast)
	require.True(t, policy(routeWithFast, nil, emptyOpenAI, forceFast).Fast)
	require.False(t, policy(routeWithoutFast, nil, emptyOpenAI, follow).Fast)

	oauthRoute := makeTarget("")
	oauthRoute.ProviderType = capability.ProviderTypeOAuth
	oauthRoute.FastBetaHeaderSet = false
	require.False(t, policy(oauthRoute, nil, emptyOpenAI, routing.GroupAnthropicPolicySettings{}).Fast)
	require.True(t, policy(oauthRoute, nil, emptyOpenAI, follow).Fast)

	// Gemini GenerateContent converted routes expose Fast/Ultrafast only when the group forces them.
	gemOpenAI := modelrules.Target{
		Platform:         capability.PlatformOpenAI,
		ProviderType:     capability.ProviderTypeAPIKey,
		Model:            "gpt-5.4",
		ClientProtocol:   string(protocol.ProtocolGeminiGenerateContent),
		UpstreamProtocol: string(protocol.ProtocolOpenAIResponses),
	}
	require.Equal(t, pricing.ServiceTierSupport{}, policy(gemOpenAI, nil, routing.GroupOpenAIFastSettings{
		Policy:       routing.GroupOpenAIFastPolicyFollowRequest,
		AllowedTiers: []string{routing.GroupOpenAIFastTierPriority, routing.GroupOpenAIFastTierUltrafast},
	}, routing.GroupAnthropicPolicySettings{}))
	require.Equal(t, pricing.ServiceTierSupport{Fast: true}, policy(gemOpenAI, nil, routing.GroupOpenAIFastSettings{
		Policy: routing.GroupOpenAIFastPolicyForcePriority,
	}, routing.GroupAnthropicPolicySettings{}))
	require.Equal(t, pricing.ServiceTierSupport{Ultrafast: true}, policy(gemOpenAI, nil, routing.GroupOpenAIFastSettings{
		Policy: routing.GroupOpenAIFastPolicyForceUltrafast,
	}, routing.GroupAnthropicPolicySettings{}))

	gemAnthropic := routeWithFast
	gemAnthropic.ClientProtocol = string(protocol.ProtocolGeminiGenerateContent)
	require.False(t, policy(gemAnthropic, nil, emptyOpenAI, follow).Fast)
	require.True(t, policy(gemAnthropic, nil, emptyOpenAI, forceFast).Fast)
}
