package provider

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestJevCredentialsAndProtocols builds a Jev API Key record and normalizes its
// protocol choices. It checks SystemOne defaults, explicit disablement,
// rejected protocol and credential combinations, and opt-in upstream usage
// querying.
func TestJevCredentialsAndProtocols(t *testing.T) {
	value := &Record{Platform: capability.PlatformJev, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "test"}}
	require.NoError(t, NormalizeProviderProtocols(value))
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolSystemOne}, value.UpstreamProtocols())
	require.Equal(t, DefaultJevBaseURL, value.GetJevBaseURL())
	require.True(t, value.IsHeaderOverrideEligible())
	config, err := EffectiveUpstreamUsageConfig(value)
	require.NoError(t, err)
	require.False(t, config.Enabled)
	value.Extra = map[string]any{UpstreamUsageQueryExtraKey: map[string]any{"enabled": true, "adapter": "sub2api"}}
	config, err = EffectiveUpstreamUsageConfig(value)
	require.NoError(t, err)
	require.True(t, config.Enabled)
	value.Credentials[UpstreamProtocolsKey] = []string{}
	require.NoError(t, NormalizeProviderProtocols(value))
	require.Empty(t, value.UpstreamProtocols())
	value.Credentials[UpstreamProtocolsKey] = []string{"openai_responses"}
	require.Error(t, NormalizeProviderProtocols(value))
	value.Type = capability.ProviderTypeOAuth
	value.Credentials[UpstreamProtocolsKey] = []string{}
	require.Error(t, NormalizeProviderProtocols(value))
	value.Type = capability.ProviderTypeAPIKey
	value.Credentials["api_key"] = ""
	require.Error(t, NormalizeProviderProtocols(value))
}
