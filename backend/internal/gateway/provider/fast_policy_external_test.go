package provider_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	billingcore "github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// TestClaudeAPIKeyFastModeWireEncoding forces Fast on for a priced Anthropic
// API Key model under a follow_request group, then forces it off. Speed and
// Fast beta token are added together, removed together, and an unrelated beta
// token survives removal.
func TestClaudeAPIKeyFastModeWireEncoding(t *testing.T) {
	resolver := fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeAPIKey}}
	followGroup := &routing.Group{ID: 11, Status: billingcore.StatusActive, Hydrated: true, AnthropicFastPolicy: routing.GroupAnthropicFastPolicyFollowRequest}

	forceOnCtx := requeststate.WithGroup(fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "claude-opus-4-8"), followGroup)
	body, headers, err := gatewayprovider.
		ApplyAnthropicFastMode(forceOnCtx, resolver, provider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{})
	require.NoError(t, err)
	require.Equal(t, "fast", gjson.GetBytes(body, "speed").String())
	require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(headers, "anthropic-beta"), claude.BetaFastMode))

	forceOffCtx := requeststate.WithGroup(fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "claude-opus-4-8"), followGroup)
	claude.SetHeaderRaw(headers, "anthropic-beta", claude.BetaFastMode+",context-management-2025-06-27")
	body, headers, err = gatewayprovider.
		ApplyAnthropicFastMode(forceOffCtx, resolver, provider, "claude-opus-4-8", body, headers)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())
	require.False(t, claude.ContainsBetaToken(claude.GetHeaderRaw(headers, "anthropic-beta"), claude.BetaFastMode))
	require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(headers, "anthropic-beta"), "context-management-2025-06-27"))
}

// TestClaudeGroupAnthropicFastPolicies exercises default filter, explicit
// block, and force_fast group policies on Anthropic API Key requests. Default
// filter strips Fast signals, block returns a BetaBlockedError, and force_fast
// injects speed="fast" and the Fast beta token.
func TestClaudeGroupAnthropicFastPolicies(t *testing.T) {
	resolver := fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeAPIKey}}

	// Default empty policy normalizes to filter and strips Fast signals.
	headers := http.Header{}
	claude.SetHeaderRaw(headers, "anthropic-beta", claude.BetaFastMode+",context-management-2025-06-27")
	defaultCtx := requeststate.WithGroup(context.Background(), &routing.Group{ID: 12, Status: billingcore.StatusActive, Hydrated: true})
	body, outHeaders, err := gatewayprovider.ApplyAnthropicFastMode(defaultCtx, resolver, provider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8","speed":"fast"}`), headers)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())
	require.False(t, claude.ContainsBetaToken(claude.GetHeaderRaw(outHeaders, "anthropic-beta"), claude.BetaFastMode))
	require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(outHeaders, "anthropic-beta"), "context-management-2025-06-27"))

	// Block rejects client speed="fast" with BetaBlockedError.
	blockCtx := requeststate.WithGroup(context.Background(), &routing.Group{ID: 13, Status: billingcore.StatusActive, Hydrated: true, AnthropicFastPolicy: routing.GroupAnthropicFastPolicyBlock})
	_, _, err = gatewayprovider.ApplyAnthropicFastMode(blockCtx, resolver, provider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8","speed":"fast"}`), http.Header{})
	require.Error(t, err)
	var blocked *claude.BetaBlockedError
	require.ErrorAs(t, err, &blocked)

	// force_fast enables Fast on a supported Anthropic API Key model.
	forceFastCtx := requeststate.WithGroup(context.Background(), &routing.Group{ID: 14, Status: billingcore.StatusActive, Hydrated: true, AnthropicFastPolicy: routing.GroupAnthropicFastPolicyForceFast})
	body, outHeaders, err = gatewayprovider.ApplyAnthropicFastMode(forceFastCtx, resolver, provider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{})
	require.NoError(t, err)
	require.Equal(t, "fast", gjson.GetBytes(body, "speed").String())
	require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(outHeaders, "anthropic-beta"), claude.BetaFastMode))
}

// TestClaudeGroupBlockWithAPIKeyForceOnRespectsTargetCapability combines a
// group block policy with an API Key force-on policy on a non-fast request.
// Supported direct Anthropic API Key targets reject with BetaBlockedError,
// while OAuth, setup-token, and non-fast models pass through unaffected.
func TestClaudeGroupBlockWithAPIKeyForceOnRespectsTargetCapability(t *testing.T) {
	resolver := fastModeTestResolver()
	baseCtx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "claude-opus-4-8")
	blockCtx := requeststate.WithGroup(baseCtx, &routing.Group{
		ID:                  15,
		Status:              billingcore.StatusActive,
		Hydrated:            true,
		AnthropicFastPolicy: routing.GroupAnthropicFastPolicyBlock,
	})

	apiKeyProvider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeAPIKey}}
	_, _, err := gatewayprovider.ApplyAnthropicFastMode(blockCtx, resolver, apiKeyProvider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{})
	require.Error(t, err)
	var blocked *claude.BetaBlockedError
	require.ErrorAs(t, err, &blocked)

	oauthProvider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeOAuth}}
	body, _, err := gatewayprovider.ApplyAnthropicFastMode(blockCtx, resolver, oauthProvider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())

	nonFastCtx := requeststate.WithGroup(fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "claude-haiku-4-5"), &routing.Group{
		ID:                  16,
		Status:              billingcore.StatusActive,
		Hydrated:            true,
		AnthropicFastPolicy: routing.GroupAnthropicFastPolicyBlock,
	})
	body, _, err = gatewayprovider.ApplyAnthropicFastMode(nonFastCtx, resolver, apiKeyProvider, "claude-haiku-4-5", []byte(`{"model":"claude-haiku-4-5"}`), http.Header{})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())
}

// TestClaudeAPIKeyFastModeForceOffIgnoresCapabilityAndCredentialType uses
// force-off with no price resolver on Anthropic API Key, OAuth, and
// setup-token targets. Every tested type loses Fast signaling while an
// unrelated beta remains.
func TestClaudeAPIKeyFastModeForceOffIgnoresCapabilityAndCredentialType(t *testing.T) {
	ctx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "claude-opus-4-8")

	for _, providerType := range []string{capability.ProviderTypeAPIKey, capability.ProviderTypeOAuth, capability.ProviderTypeSetupToken} {
		t.Run(providerType, func(t *testing.T) {
			headers := http.Header{}
			claude.SetHeaderRaw(headers, "anthropic-beta", claude.BetaFastMode+",context-management-2025-06-27")
			body, updatedHeaders, err := gatewayprovider.
				ApplyAnthropicFastMode(
					ctx, nil,

					&gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: providerType}},
					"claude-opus-4-8",
					[]byte(`{"model":"claude-opus-4-8","speed":"fast"}`),
					headers,
				)
			require.NoError(t, err)
			require.False(t, gjson.GetBytes(body, "speed").Exists())
			require.False(t, claude.ContainsBetaToken(claude.GetHeaderRaw(updatedHeaders, "anthropic-beta"), claude.BetaFastMode))
			require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(updatedHeaders, "anthropic-beta"), "context-management-2025-06-27"))
		})
	}
}

// TestAPIKeyFastModeIgnoresUnsupportedProviderAdapters uses Key force-on for a
// Grok target in OpenAI tier policy and a Bedrock target in Anthropic policy.
// Neither gains the unsupported forced wire fields.
func TestAPIKeyFastModeIgnoresUnsupportedProviderAdapters(t *testing.T) {
	openAISvc := newFastPolicyContract(t)
	openAISvc.Prices = fastModeTestResolver()
	ctx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "gpt-5.5")
	body, err := tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), openAISvc.Input(ctx, &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformGrok, Type: capability.ProviderTypeAPIKey}}, "gpt-5.5"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "service_tier").Exists())

	claudePrices := fastModeTestResolver()
	followCtx := requeststate.WithGroup(ctx, &routing.Group{ID: 11, Status: billingcore.StatusActive, Hydrated: true, AnthropicFastPolicy: routing.GroupAnthropicFastPolicyFollowRequest})
	body, headers, err := gatewayprovider.
		ApplyAnthropicFastMode(followCtx, claudePrices, &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeBedrock}}, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())
	require.Empty(t, claude.GetHeaderRaw(headers, "anthropic-beta"))
}
