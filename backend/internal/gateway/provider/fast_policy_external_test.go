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
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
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
	require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(headers, "anthropic-beta"), anthropic.BetaFastMode))

	forceOffCtx := requeststate.WithGroup(fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "claude-opus-4-8"), followGroup)
	claude.SetHeaderRaw(headers, "anthropic-beta", anthropic.BetaFastMode+",context-management-2025-06-27")
	body, headers, err = gatewayprovider.
		ApplyAnthropicFastMode(forceOffCtx, resolver, provider, "claude-opus-4-8", body, headers)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())
	require.False(t, claude.ContainsBetaToken(claude.GetHeaderRaw(headers, "anthropic-beta"), anthropic.BetaFastMode))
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
	claude.SetHeaderRaw(headers, "anthropic-beta", anthropic.BetaFastMode+",context-management-2025-06-27")
	defaultCtx := requeststate.WithGroup(context.Background(), &routing.Group{ID: 12, Status: billingcore.StatusActive, Hydrated: true})
	body, outHeaders, err := gatewayprovider.ApplyAnthropicFastMode(defaultCtx, resolver, provider, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8","speed":"fast"}`), headers)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "speed").Exists())
	require.False(t, claude.ContainsBetaToken(claude.GetHeaderRaw(outHeaders, "anthropic-beta"), anthropic.BetaFastMode))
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
	require.True(t, claude.ContainsBetaToken(claude.GetHeaderRaw(outHeaders, "anthropic-beta"), anthropic.BetaFastMode))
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
			claude.SetHeaderRaw(headers, "anthropic-beta", anthropic.BetaFastMode+",context-management-2025-06-27")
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
			require.False(t, claude.ContainsBetaToken(claude.GetHeaderRaw(updatedHeaders, "anthropic-beta"), anthropic.BetaFastMode))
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

// TestApplyAnthropicOutboundPolicy_CompatiblePlatformsAndCapabilityGating
// checks that block, filter, and Key force-off apply to compatible non-Anthropic
// Messages targets, while forced Fast Mode injection remains limited to eligible
// direct Anthropic API Key targets.
func TestApplyAnthropicOutboundPolicy_CompatiblePlatformsAndCapabilityGating(t *testing.T) {
	resolver := fastModeTestResolver()
	compat := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformOpenCode,
			Type:         capability.ProviderTypeAPIKey,
		},
	}
	official := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	t.Run("compatible filter strips fast and 1m across mixed-case headers", func(t *testing.T) {
		ctx := requeststate.WithGroup(context.Background(), &routing.Group{
			ID:                       21,
			Status:                   billingcore.StatusActive,
			Hydrated:                 true,
			AnthropicFastPolicy:      routing.GroupAnthropicFastPolicyFilter,
			AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyFilter,
		})
		headers := http.Header{
			"Anthropic-Beta": {anthropic.BetaFastMode + ",interleaved-thinking-2025-05-14"},
			"ANTHROPIC-BETA": {anthropic.BetaContext1M},
		}
		res, err := gatewayprovider.ApplyAnthropicOutboundPolicy(ctx, resolver, compat, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8","speed":"fast"}`), headers)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(res.Body, "speed").Exists())
		require.Equal(t, "interleaved-thinking-2025-05-14", claude.GetHeaderRaw(res.Headers, "anthropic-beta"))
		require.Empty(t, map[string][]string(res.Headers)["ANTHROPIC-BETA"])
		require.Contains(t, res.FilterSet, anthropic.BetaFastMode)
		require.Contains(t, res.FilterSet, anthropic.BetaContext1M)
		// Caller-supplied headers must stay intact.
		require.Contains(t, headers["Anthropic-Beta"][0], anthropic.BetaFastMode)
		require.Contains(t, map[string][]string(headers)["ANTHROPIC-BETA"][0], anthropic.BetaContext1M)
	})

	t.Run("compatible block rejects client fast and 1m but skips key force-on conflict", func(t *testing.T) {
		blockCtx := requeststate.WithGroup(fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "claude-opus-4-8"), &routing.Group{
			ID:                       22,
			Status:                   billingcore.StatusActive,
			Hydrated:                 true,
			AnthropicFastPolicy:      routing.GroupAnthropicFastPolicyBlock,
			AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyBlock,
		})
		var blocked *claude.BetaBlockedError
		_, err := gatewayprovider.ApplyAnthropicOutboundPolicy(blockCtx, resolver, compat, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8","speed":"fast"}`), http.Header{})
		require.ErrorAs(t, err, &blocked)

		_, err = gatewayprovider.ApplyAnthropicOutboundPolicy(blockCtx, resolver, compat, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{"anthropic-beta": {anthropic.BetaContext1M}})
		require.ErrorAs(t, err, &blocked)

		// Without explicit fast signaling, Key force-on does not trigger block on an unsupported target.
		res, err := gatewayprovider.ApplyAnthropicOutboundPolicy(blockCtx, resolver, compat, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{})
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(res.Body, "speed").Exists())
	})

	t.Run("compatible force_fast stays gated while follow_request and key force_off apply", func(t *testing.T) {
		forceCtx := requeststate.WithGroup(context.Background(), &routing.Group{
			ID:                       23,
			Status:                   billingcore.StatusActive,
			Hydrated:                 true,
			AnthropicFastPolicy:      routing.GroupAnthropicFastPolicyForceFast,
			AnthropicContext1MPolicy: routing.GroupAnthropicContext1MPolicyFilter,
		})
		compatRes, err := gatewayprovider.ApplyAnthropicOutboundPolicy(forceCtx, resolver, compat, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{"anthropic-beta": {anthropic.BetaContext1M}})
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(compatRes.Body, "speed").Exists())
		require.Empty(t, claude.GetHeaderRaw(compatRes.Headers, "anthropic-beta"))

		officialRes, err := gatewayprovider.ApplyAnthropicOutboundPolicy(forceCtx, resolver, official, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8"}`), http.Header{"anthropic-beta": {anthropic.BetaContext1M}})
		require.NoError(t, err)
		require.Equal(t, "fast", gjson.GetBytes(officialRes.Body, "speed").String())
		require.Equal(t, anthropic.BetaFastMode, claude.GetHeaderRaw(officialRes.Headers, "anthropic-beta"))

		forceOffCtx := requeststate.WithGroup(fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "claude-opus-4-8"), &routing.Group{
			ID:                  24,
			Status:              billingcore.StatusActive,
			Hydrated:            true,
			AnthropicFastPolicy: routing.GroupAnthropicFastPolicyFollowRequest,
		})
		offRes, err := gatewayprovider.ApplyAnthropicOutboundPolicy(forceOffCtx, resolver, compat, "claude-opus-4-8", []byte(`{"model":"claude-opus-4-8","speed":"fast"}`), http.Header{"anthropic-beta": {anthropic.BetaFastMode}})
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(offRes.Body, "speed").Exists())
		require.Empty(t, claude.GetHeaderRaw(offRes.Headers, "anthropic-beta"))
		require.Contains(t, offRes.FilterSet, anthropic.BetaFastMode)
	})
}

// TestFastModePricingModelReadsRoutePlanNotTelemetry verifies that
// FastModePricingModel ignores observability telemetry.Model and resolves the
// billing model from the admitted RoutePlan according to BillingModelSource.
func TestFastModePricingModelReadsRoutePlanNotTelemetry(t *testing.T) {
	baseCtx := context.WithValue(t.Context(), telemetry.Model, "stale-telemetry-model")

	// Without a RoutePlan, ignore telemetry.Model and use the trimmed fallback.
	require.Equal(t, "caller-fallback", gatewayprovider.FastModePricingModel(baseCtx, " caller-fallback "))

	// Group-mapped billing source picks GroupMappedModel.
	groupMappedPlan := routing.Plan(routing.PlanInput{
		RequestedModel: "client-alias",
		GroupMapping: routing.GroupMappingResult{
			Mapped:             true,
			MappedModel:        "group-mapped-model",
			BillingModelSource: routing.BillingModelSourceGroupMapped,
		},
	})
	require.Equal(t, "group-mapped-model", gatewayprovider.FastModePricingModel(requeststate.WithRoutePlan(baseCtx, groupMappedPlan), "upstream-model"))

	// Requested billing source picks RequestedModel.
	requestedPlan := routing.Plan(routing.PlanInput{
		RequestedModel: "client-alias",
		GroupMapping: routing.GroupMappingResult{
			Mapped:             true,
			MappedModel:        "group-mapped-model",
			BillingModelSource: routing.BillingModelSourceRequested,
		},
	})
	require.Equal(t, "client-alias", gatewayprovider.FastModePricingModel(requeststate.WithRoutePlan(baseCtx, requestedPlan), "upstream-model"))

	// Upstream billing source falls back to caller's resolved upstream model when
	// ProviderMappedModel is not yet attached on the plan.
	upstreamPlan := routing.Plan(routing.PlanInput{
		RequestedModel: "client-alias",
		GroupMapping: routing.GroupMappingResult{
			Mapped:             true,
			MappedModel:        "group-mapped-model",
			BillingModelSource: routing.BillingModelSourceUpstream,
		},
	})
	require.Equal(t, "upstream-model", gatewayprovider.FastModePricingModel(requeststate.WithRoutePlan(baseCtx, upstreamPlan), "upstream-model"))
}
