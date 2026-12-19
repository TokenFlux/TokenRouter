package provider

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// protocol_routes_scenario_test.go checks group Responses image policy
// normalization alongside relay base URL normalization and independent
// WebSocket or Compact transport capabilities across execution providers.

// TestProtocolImagePolicyNormalization normalizes a group's image policy with
// empty allowed protocols. Independent Responses image policy remains effective
// for Codex tool filtering while standalone image generation permission stays
// disabled.
func TestProtocolImagePolicyNormalization(t *testing.T) {
	group := &routing.Group{AllowedProtocols: []protocolcore.ProtocolID{}, ResponsesImagePolicy: "enabled"}
	require.NoError(t, routing.NormalizeGroupProtocolPolicy(group, nil))
	*group = *routing.CloneGroup(group)
	require.False(t, gatewayimage.GroupImagePermission(group != nil, group.AllowImageGeneration))
	require.True(t, routing.GroupAllowsResponsesImages(group))
	require.Equal(t, providercore.CodexImagePolicyAllow, GroupResponsesExplicitToolPolicy(group, providercore.CodexImagePolicyStrip))
	group.ResponsesImagePolicy = "block"
	require.Equal(t, providercore.CodexImagePolicyStrip, GroupResponsesExplicitToolPolicy(group, providercore.CodexImagePolicyAllow))
}

// TestProtocolAuxiliaryModelURLAndIndependentTransports normalizes a relay
// base URL and checks records advertising WS or Compact alone. Those routes
// satisfy Responses capability independently of HTTP text support, while image
// edits retain creative operations despite a Responses image block.
func TestProtocolAuxiliaryModelURLAndIndependentTransports(t *testing.T) {
	provider := &ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformKimi, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"api_protocol": "anthropic", "base_url": "https://relay.example/custom/anthropic", "api_key": "test"}}}
	require.NoError(t, providercore.NormalizeProviderProtocols(&provider.Record))
	require.Equal(t, "https://relay.example/custom", ExecutionProtocolTarget(provider).GetOpenAIFormatBaseURL())
	for _, protocol := range []protocolcore.ProtocolID{protocolcore.ProtocolResponsesWebSocket, protocolcore.ProtocolResponsesCompact} {
		a := &ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{providercore.UpstreamProtocolsKey: []protocolcore.ProtocolID{protocol}}}}
		ctx := requeststate.WithClientProtocol(context.Background(), protocol)
		require.True(t, SupportsRequestCapability(ctx, a, providercore.OpenAIEndpointCapabilityResponses))
		require.False(t, provideradapter.SupportsOpenAIEndpoint(ExecutionProtocolRecord(a), providercore.OpenAIEndpointCapabilityTextGeneration))
	}
	group := &routing.Group{AllowedProtocols: []protocolcore.ProtocolID{protocolcore.ProtocolImagesEdits}, ResponsesImagePolicy: "block"}
	require.Equal(t, []string{creative.CreativeOperationEdit, creative.CreativeOperationInpaint}, creative.OperationsForGroup(group.ResponsesImagePolicy != "" || group.ProtocolFallbacks != nil, group.AllowsClientProtocol)[creative.PlatformOpenAI])
	require.Nil(t, ResponsesPolicyGroup(requeststate.WithClientProtocol(context.Background(), protocolcore.ProtocolImagesEdits), group))
}
