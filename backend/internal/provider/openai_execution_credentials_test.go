package provider

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// openai_execution_credentials_test.go checks OAuth and setup token sources, the
// selected token and authentication kind, missing-token errors and rejection
// of setup-token records from the two tested foreign platforms.

// TestOpenAIGatewayServiceGetAccessTokenSetupToken supplies stored OpenAI
// setup credentials and a source that fails if called. Resolve returns oauth
// authentication directly, rejects a missing access token and rejects
// Anthropic or Grok setup-token records.
func TestOpenAIGatewayServiceGetAccessTokenSetupToken(t *testing.T) {
	svc := &OpenAIExecutionCredentials{OpenAI: func(context.Context, *Record) (string, error) {
		t.Fatal("setup-token 不应进入刷新源")
		return "", nil
	}}
	provider := &Record{
		Platform:    capability.PlatformOpenAI,
		Type:        capability.ProviderTypeSetupToken,
		Credentials: map[string]any{"access_token": "setup-token-value"},
	}

	token, tokenType, err := svc.Resolve(context.Background(), provider)
	require.NoError(t, err)
	require.Equal(t, "setup-token-value", token)
	require.Equal(t, "oauth", tokenType)

	delete(provider.Credentials, "access_token")
	_, _, err = svc.Resolve(context.Background(), provider)
	require.EqualError(t, err, "access_token not found in credentials")

	for _, platform := range []string{capability.PlatformAnthropic, capability.PlatformGrok} {
		foreign := &Record{
			Platform:    platform,
			Type:        capability.ProviderTypeSetupToken,
			Credentials: map[string]any{"access_token": "foreign-token"},
		}
		_, _, err = svc.Resolve(context.Background(), foreign)
		require.EqualError(t, err, "unsupported provider type: setup-token")
	}
}

// TestOpenAIOAuthExecutionUsesSelectedProvider checks the stored and refreshed
// token paths for an OAuth provider configured for Spark.
func TestOpenAIOAuthExecutionUsesSelectedProvider(t *testing.T) {
	value := &Record{ID: 55, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, Credentials: map[string]any{
		"access_token": "stored", "model_whitelist": []string{"gpt-5.3-codex-spark"},
	}}
	source := &OpenAIExecutionCredentials{}
	token, kind, err := source.Resolve(t.Context(), value)
	require.NoError(t, err)
	require.Equal(t, "stored", token)
	require.Equal(t, "oauth", kind)
	source.OpenAI = func(_ context.Context, selected *Record) (string, error) {
		require.Same(t, value, selected)
		return "refreshed", nil
	}
	token, kind, err = source.Resolve(t.Context(), value)
	require.NoError(t, err)
	require.Equal(t, "refreshed", token)
	require.Equal(t, "oauth", kind)
}
