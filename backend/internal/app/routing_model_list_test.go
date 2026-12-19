package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// A public alias can resolve to different upstream models on Anthropic and
// OpenAI providers. The scenario distinguishes broadly requestable converted
// protocols from native protocols, which survive only when every provider
// serving that alias supports them directly.

// TestRequestableNativeProtocolsRequireEveryProvider resolves an Anthropic-only
// alias and an alias shared with OpenAI. It checks all configured text
// protocols remain requestable, while native protocols reflect the single
// provider or the empty intersection across both.
func TestRequestableNativeProtocolsRequireEveryProvider(t *testing.T) {
	groupID := int64(7)
	textProtocols := []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}
	policies := routing.NewPricingConfigService(modelCatalogueEmptyPrices{}, nil, routing.PricingConfigOptions{ReadGroup: func(_ context.Context, id int64) (*routing.Group, error) {
		return &routing.Group{ID: id, AllowedProtocols: textProtocols}, nil
	}})
	records := []provider.Record{
		{
			ID:       1,
			Platform: capability.PlatformAnthropic,
			Type:     capability.ProviderTypeAPIKey,
			Credentials: map[string]any{"model_whitelist": []string{"claude-sonnet-4-6"}, "model_mapping": map[string]any{
				"claude-only": "claude-sonnet-4-6",
				"shared":      "claude-sonnet-4-6",
			}},
		},
		{
			ID:       2,
			Platform: capability.PlatformOpenAI,
			Type:     capability.ProviderTypeAPIKey,
			Credentials: map[string]any{"model_whitelist": []string{"gpt-5.5"}, "model_mapping": map[string]any{
				"shared": "gpt-5.5",
			}},
		},
	}
	resolver := routing.RequestableResolver{GroupPolicies: policies}

	result := resolver.ResolveWithProviders(context.Background(), &groupID, "", []string{"claude-only", "shared"}, gatewayprovider.CatalogueProviders(records))

	models := map[string]routing.RequestableModel{}
	for _, model := range result.Models {
		models[model.ID] = model
	}
	require.Contains(t, models, "claude-only")
	require.Contains(t, models, "shared")
	require.ElementsMatch(t, textProtocols, models["claude-only"].Protocols)
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}, models["claude-only"].NativeProtocols)
	require.ElementsMatch(t, textProtocols, models["shared"].Protocols)
	require.Empty(t, models["shared"].NativeProtocols)
}
