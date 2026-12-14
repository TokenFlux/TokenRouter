package provider_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	billingcore "github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestOpenAIAPIKeyFastModeForceOnAndOff applies Key force-on and force-off to
// a priced OpenAI API Key model. The first adds priority and the second
// removes the requested Fast tier.
func TestOpenAIAPIKeyFastModeForceOnAndOff(t *testing.T) {
	svc := newFastPolicyContract(t)
	svc.Prices = fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}

	forceOnCtx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "gpt-5.5")
	updated, err := tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), svc.Input(forceOnCtx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Equal(t, tierpolicy.OpenAIFastTierPriority, gjson.GetBytes(updated, "service_tier").String())

	forceOffCtx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "gpt-5.5")
	updated, err = tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5","service_tier":"priority"}`), svc.Input(forceOffCtx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())
}

// TestOpenAIGroupFastForcesHTTPAndWS binds an admitted hydrated group forcing
// Fast when client tier is omitted. Both HTTP body and WS frame receive
// priority without a blocking result.
func TestOpenAIGroupFastForcesHTTPAndWS(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	group := &routing.Group{ID: 12, Status: billingcore.StatusActive, Hydrated: true, ForceOpenAIFast: true}
	ctx := requeststate.WithGroup(context.Background(), group)

	body, err := tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), svc.Input(ctx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Equal(t, tierpolicy.OpenAIFastTierPriority, gjson.GetBytes(body, "service_tier").String())

	frame, blocked, err := gatewayws.ApplyServiceTierFrame([]byte(`{"type":"response.create","model":"gpt-5.5"}`), "gpt-5.5", svc.Input(ctx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Nil(t, blocked)
	require.Equal(t, tierpolicy.OpenAIFastTierPriority, gjson.GetBytes(frame, "service_tier").String())
}

// TestOpenAIGroupFastStillHonorsKeyPolicy combines group forced Fast with Key
// force-off. Key force-off removes tier injection despite the group's Fast
// setting.
func TestOpenAIGroupFastStillHonorsKeyPolicy(t *testing.T) {
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	group := &routing.Group{ID: 13, Status: billingcore.StatusActive, Hydrated: true, ForceOpenAIFast: true}
	base := requeststate.WithGroup(context.Background(), group)

	forceOff := apikey.WithFastModePolicy(base, apikey.APIKeyFastModePolicyForceOff)
	passed := newFastPolicyContract(t)
	body, err := tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), passed.Input(forceOff, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(body, "service_tier").Exists())
}

// TestOpenAIGroupFastRequiresTrustedContextAndCapableProvider varies group
// hydration and provider platform with group force enabled. Injection occurs
// only for the hydrated OpenAI case in this matrix.
func TestOpenAIGroupFastRequiresTrustedContextAndCapableProvider(t *testing.T) {
	svc := newFastPolicyContract(t)
	for _, tc := range []struct {
		hydrated bool   // group authorization hydration flag
		platform string // selected provider platform name
		want     bool   // expected Fast field injection
	}{
		{false, capability.PlatformOpenAI, false},
		{true, capability.PlatformOpenAI, true},
		{true, capability.PlatformGrok, false},
	} {
		group := &routing.Group{ID: 14, Status: billingcore.StatusActive, Hydrated: tc.hydrated, ForceOpenAIFast: true}
		ctx := requeststate.WithGroup(context.Background(), group)
		body, err := tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), svc.Input(ctx, &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: tc.platform, Type: capability.ProviderTypeAPIKey}}, "gpt-5.5"))
		require.NoError(t, err)
		require.Equal(t, tc.want, gjson.GetBytes(body, "service_tier").Exists())
	}
}

// TestOpenAIAPIKeyFastModeIgnoresUnsupportedModel forces Fast on for an OpenAI
// API Key model absent from the price fixture. Body policy succeeds while the
// resulting service_tier field stays absent.
func TestOpenAIAPIKeyFastModeIgnoresUnsupportedModel(t *testing.T) {
	svc := newFastPolicyContract(t)
	svc.Prices = fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	ctx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "unknown-provider-model")

	updated, err := tierpolicy.ApplyBody([]byte(`{"model":"unknown-provider-model"}`), svc.Input(ctx, provider, "unknown-provider-model"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())
}

// TestOpenAIAPIKeyFastModeForceOffIgnoresMissingCapabilityMetadata forces Fast
// off for a model lacking price metadata. HTTP and WS remove priority without
// needing capability evidence or producing a block.
func TestOpenAIAPIKeyFastModeForceOffIgnoresMissingCapabilityMetadata(t *testing.T) {
	svc := newFastPolicyContract(t)
	svc.Prices = fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	ctx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "unknown-provider-model")

	updated, err := tierpolicy.ApplyBody([]byte(`{"model":"unknown-provider-model","service_tier":"priority"}`), svc.Input(ctx, provider, "unknown-provider-model"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())

	updated, blocked, err := gatewayws.ApplyServiceTierFrame([]byte(`{"type":"response.create","model":"unknown-provider-model","service_tier":"priority"}`), "unknown-provider-model", svc.Input(ctx, provider, "unknown-provider-model"))
	require.NoError(t, err)
	require.Nil(t, blocked)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())
}

// TestOpenAIAPIKeyFastModeForceOffPreservesNonFastTiers supplies auto,
// default, and scale on an unknown-model request under Key force-off. HTTP
// bodies and WS frames retain each listed non-Fast tier.
func TestOpenAIAPIKeyFastModeForceOffPreservesNonFastTiers(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	ctx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "unknown-provider-model")

	for _, tier := range []string{"auto", "default", "scale"} {
		t.Run(tier, func(t *testing.T) {
			body := []byte(`{"model":"unknown-provider-model","service_tier":"` + tier + `"}`)
			updated, err := tierpolicy.ApplyBody(body, svc.Input(ctx, provider, "unknown-provider-model"))
			require.NoError(t, err)
			require.Equal(t, tier, gjson.GetBytes(updated, "service_tier").String())

			wsBody := []byte(`{"type":"response.create","model":"unknown-provider-model","service_tier":"` + tier + `"}`)
			updated, blocked, err := gatewayws.ApplyServiceTierFrame(wsBody, "unknown-provider-model", svc.Input(ctx, provider, "unknown-provider-model"))
			require.NoError(t, err)
			require.Nil(t, blocked)
			require.Equal(t, tier, gjson.GetBytes(updated, "service_tier").String())
		})
	}
}

// TestOpenAIAPIKeyFastModeForceOffRemovesFastAlias supplies the fast alias
// under force-off for an unknown model. Body policy removes the normalized
// Fast field without a price lookup requirement.
func TestOpenAIAPIKeyFastModeForceOffRemovesFastAlias(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	ctx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "unknown-provider-model")

	updated, err := tierpolicy.ApplyBody([]byte(`{"model":"unknown-provider-model","service_tier":"fast"}`), svc.Input(ctx, provider, "unknown-provider-model"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())
}

// TestOpenAIAPIKeyFastModeCannotBypassGroupPolicy combines Key forcing with
// group force-off and group block restrictions. Group policy still strips or
// rejects disallowed tiers.
func TestOpenAIAPIKeyFastModeCannotBypassGroupPolicy(t *testing.T) {
	svc := newFastPolicyContract(t)
	svc.Prices = fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}

	groupForceOff := &routing.Group{ID: 15, Status: billingcore.StatusActive, Hydrated: true, OpenAIFastPolicy: routing.GroupOpenAIFastPolicyForceOff}
	ctx := requeststate.WithGroup(apikey.WithFastModePolicy(context.Background(), apikey.APIKeyFastModePolicyForceOn), groupForceOff)
	updated, err := tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), svc.Input(ctx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())

	groupBlock := &routing.Group{
		ID:                         16,
		Status:                     billingcore.StatusActive,
		Hydrated:                   true,
		OpenAIFastPolicy:           routing.GroupOpenAIFastPolicyFollowRequest,
		OpenAIFastAllowedTiers:     []string{},
		OpenAIFastDisallowedAction: routing.GroupOpenAIFastDisallowedActionBlock,
	}
	blockCtx := requeststate.WithGroup(apikey.WithFastModePolicy(context.Background(), apikey.APIKeyFastModePolicyForceOn), groupBlock)
	_, err = tierpolicy.ApplyBody([]byte(`{"model":"gpt-5.5"}`), svc.Input(blockCtx, provider, "gpt-5.5"))
	var blocked *tierpolicy.BlockedError
	require.ErrorAs(t, err, &blocked)
}

// TestOpenAIAPIKeyFastModeAppliesToRealtimeFrames applies Key force-on/off
// through response.create frame policy for a priced model. Frames receive or
// lose priority with no blocking observation.
func TestOpenAIAPIKeyFastModeAppliesToRealtimeFrames(t *testing.T) {
	svc := newFastPolicyContract(t)
	svc.Prices = fastModeTestResolver()
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}

	forceOnCtx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOn, "gpt-5.5")
	updated, blocked, err := gatewayws.ApplyServiceTierFrame([]byte(`{"type":"response.create","model":"gpt-5.5"}`), "gpt-5.5", svc.Input(forceOnCtx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Nil(t, blocked)
	require.Equal(t, tierpolicy.OpenAIFastTierPriority, gjson.GetBytes(updated, "service_tier").String())

	forceOffCtx := fastModeTestContext(apikey.APIKeyFastModePolicyForceOff, "gpt-5.5")
	updated, blocked, err = gatewayws.ApplyServiceTierFrame([]byte(`{"type":"response.create","model":"gpt-5.5","service_tier":"priority"}`), "gpt-5.5", svc.Input(forceOffCtx, provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Nil(t, blocked)
	require.False(t, gjson.GetBytes(updated, "service_tier").Exists())
}

// TestGroupOpenAIFastPolicyHTTPAndWS compares group policies, incoming tiers,
// and Key overrides. HTTP and WS produce matching tier presence and values.
func TestGroupOpenAIFastPolicyHTTPAndWS(t *testing.T) {
	for _, tt := range []struct {
		// group: configured group policy. tier: requested tier value.
		// key: Key override policy. want: expected outgoing tier.
		group, tier, key, want string
		model                  string // model with test pricing metadata
	}{
		{group: "follow_request", tier: "ultrafast", want: "ultrafast"},
		{group: "force_priority", tier: "ultrafast", want: "priority"},
		{group: "force_ultrafast", want: "ultrafast"},
		{group: "force_ultrafast", key: "force_on", want: "ultrafast"},
		{group: "force_ultrafast", key: "force_off"},
		{group: "force_off", tier: "ultrafast"},
		{group: "force_off", tier: "fast"},
		{group: "force_off", key: "force_on"},
		{group: "force_off", tier: "default", want: "default"},
		{model: "gpt-5.6-sol", key: "force_ultrafast", want: "ultrafast"},
		{model: "gpt-5.6-sol", tier: "priority", key: "force_ultrafast", want: "ultrafast"},
		{model: "gpt-5.6-sol", group: "force_priority", key: "force_ultrafast", want: "ultrafast"},
		{model: "gpt-5.6-sol", group: "force_off", key: "force_ultrafast"},
		{model: "gpt-5.5", tier: "default", key: "force_ultrafast", want: "default"},
	} {
		t.Run(tt.model+"/"+tt.group+"/"+tt.tier+"/"+tt.key, func(t *testing.T) {
			model := cmp.Or(tt.model, "gpt-5.5")
			svc := newFastPolicyContract(t)
			svc.Prices = fastModeTestResolver()
			ctx := requeststate.WithGroup(fastModeTestContext(tt.key, model), &routing.Group{
				ID:                     1,
				Status:                 billingcore.StatusActive,
				Hydrated:               true,
				OpenAIFastPolicy:       tt.group,
				OpenAIFastAllowedTiers: []string{routing.GroupOpenAIFastTierPriority, routing.GroupOpenAIFastTierUltrafast},
			})
			payload := map[string]any{"model": model, "type": "response.create"}
			if tt.tier != "" {
				payload["service_tier"] = tt.tier
			}
			// This fixture map contains string fields, so encoding cannot introduce
			// unsupported values or cycles; body policy then receives the same serialized frame input.
			body, _ := json.Marshal(payload)
			provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
			httpBody, httpErr := tierpolicy.ApplyBody(body, svc.Input(ctx, provider, model))
			wsBody, blocked, err := gatewayws.ApplyServiceTierFrame(body, model, svc.Input(ctx, provider, model))
			require.NoError(t, err)
			require.NoError(t, httpErr)
			require.Nil(t, blocked)
			for _, out := range [][]byte{httpBody, wsBody} {
				require.Equal(t, tt.want, gjson.GetBytes(out, "service_tier").String())
				require.Equal(t, tt.want != "", gjson.GetBytes(out, "service_tier").Exists())
			}
		})
	}
}

// TestGroupOpenAIFastAllowedTiersHTTPAndWS verifies that group allowed
// accelerated tiers and disallowed actions produce identical HTTP and
// Responses WS outcomes while leaving standard and non-OpenAI providers
// untouched.
func TestGroupOpenAIFastAllowedTiersHTTPAndWS(t *testing.T) {
	for _, tt := range []struct {
		name             string
		platform         string
		groupPolicy      string
		allowedTiers     []string
		disallowedAction string
		tier             string
		keyPolicy        string
		want             string
		blocked          bool
	}{
		{name: "default_priority_only_downgrades_ultrafast", tier: "ultrafast", want: "priority"},
		{name: "priority_only_allows_fast", allowedTiers: []string{"priority"}, disallowedAction: "block", tier: "fast", want: "priority"},
		{name: "priority_only_blocks_ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "block", tier: "ultrafast", blocked: true},
		{name: "priority_only_downgrades_ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "downgrade", tier: "ultrafast", want: "priority"},
		{name: "priority_only_filters_ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "filter", tier: "ultrafast"},
		{name: "priority_only_keeps_default", allowedTiers: []string{"priority"}, disallowedAction: "block", tier: "default", want: "default"},
		{name: "force_priority_blocks_key_ultrafast", groupPolicy: "force_priority", allowedTiers: []string{"priority"}, disallowedAction: "block", keyPolicy: "force_ultrafast", blocked: true},
		{name: "force_priority_downgrades_key_ultrafast", groupPolicy: "force_priority", allowedTiers: []string{"priority"}, disallowedAction: "downgrade", keyPolicy: "force_ultrafast", want: "priority"},
		{name: "non_openai_ignores_group_restriction", platform: capability.PlatformGrok, allowedTiers: []string{}, disallowedAction: "block", tier: "ultrafast", want: "ultrafast"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			svc := newFastPolicyContract(t)
			svc.Prices = fastModeTestResolver()
			group := &routing.Group{
				ID:                         1,
				Status:                     billingcore.StatusActive,
				Hydrated:                   true,
				OpenAIFastPolicy:           cmp.Or(tt.groupPolicy, routing.GroupOpenAIFastPolicyFollowRequest),
				OpenAIFastAllowedTiers:     tt.allowedTiers,
				OpenAIFastDisallowedAction: tt.disallowedAction,
			}
			model := "gpt-5.6-sol"
			ctx := requeststate.WithGroup(fastModeTestContext(tt.keyPolicy, model), group)
			payload := map[string]any{"model": model, "type": "response.create"}
			if tt.tier != "" {
				payload["service_tier"] = tt.tier
			}
			body, err := json.Marshal(payload)
			require.NoError(t, err)
			provider := &gatewayprovider.ExecutionProvider{
				Record: providercore.Record{
					LoadLocation: time.LoadLocation,
					Platform:     cmp.Or(tt.platform, capability.PlatformOpenAI),
					Type:         capability.ProviderTypeAPIKey,
				},
			}
			httpBody, httpErr := tierpolicy.ApplyBody(body, svc.Input(ctx, provider, model))
			wsBody, blocked, wsErr := gatewayws.ApplyServiceTierFrame(body, model, svc.Input(ctx, provider, model))
			require.NoError(t, wsErr)
			if tt.blocked {
				require.Error(t, httpErr)
				require.NotNil(t, blocked)
				require.Contains(t, blocked.Message, "is not allowed for this group")
				return
			}
			require.NoError(t, httpErr)
			require.Nil(t, blocked)
			for _, out := range [][]byte{httpBody, wsBody} {
				require.Equal(t, tt.want, gjson.GetBytes(out, "service_tier").String())
				require.Equal(t, tt.want != "", gjson.GetBytes(out, "service_tier").Exists())
			}
		})
	}
}

// TestApplyOpenAIFastPolicyToBody_DefaultPassesPriorityAndFast uses default
// group rules for priority, fast alias, an ordinary model, and omitted tier.
// Known priority remains, fast canonicalizes to priority, and omitted tier
// leaves bytes unchanged.
func TestApplyOpenAIFastPolicyToBody_DefaultPassesPriorityAndFast(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}

	body := []byte(`{"model":"gpt-5.5","service_tier":"priority","messages":[]}`)
	updated, err := tierpolicy.ApplyBody(body, svc.Input(context.Background(), provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Equal(t, string(body), string(updated))

	body = []byte(`{"model":"gpt-5.5","service_tier":"fast"}`)
	updated, err = tierpolicy.ApplyBody(body, svc.Input(context.Background(), provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Equal(t, "priority", gjson.GetBytes(updated, "service_tier").String())

	body = []byte(`{"model":"gpt-4","service_tier":"priority"}`)
	updated, err = tierpolicy.ApplyBody(body, svc.Input(context.Background(), provider, "gpt-4"))
	require.NoError(t, err)
	require.Equal(t, string(body), string(updated))

	// Missing service_tier leaves the body unchanged.
	body = []byte(`{"model":"gpt-5.5"}`)
	updated, err = tierpolicy.ApplyBody(body, svc.Input(context.Background(), provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Equal(t, string(body), string(updated))
}

// TestApplyOpenAIFastPolicyToBody_OfficialTiersPassThrough checks auto,
// default, and scale through body policy with default group settings. Body
// values survive without mutation or error.
func TestApplyOpenAIFastPolicyToBody_OfficialTiersPassThrough(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}

	for _, tier := range []string{"auto", "default", "scale"} {
		body := []byte(`{"model":"gpt-5.5","service_tier":"` + tier + `"}`)
		updated, err := tierpolicy.ApplyBody(body, svc.Input(context.Background(), provider, "gpt-5.5"))
		require.NoError(t, err, "tier %q should pass without error", tier)
		require.Contains(t, string(updated), `"service_tier":"`+tier+`"`,
			"tier %q should be preserved in body under default policy", tier)
	}
}

// TestApplyOpenAIFastPolicyToBody_UnknownTierStripped distinguishes
// service-tier normalization from policy body application for xxx and removed
// flex. Normalization returns nil, while default body policy leaves unknown
// fields unchanged for request validation to reject.
func TestApplyOpenAIFastPolicyToBody_UnknownTierStripped(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}

	// Normalization rejects unknown values including removed flex.
	require.Nil(t, protocolopenai.NormalizeServiceTier("xxx"))
	require.Nil(t, protocolopenai.NormalizeServiceTier("flex"))

	// Policy application alone accepts the body unchanged.
	// Request preparation is responsible for rejecting unknown fields.
	body := []byte(`{"model":"gpt-5.5","service_tier":"xxx"}`)
	updated, err := tierpolicy.ApplyBody(body, svc.Input(context.Background(), provider, "gpt-5.5"))
	require.NoError(t, err)
	require.Equal(t, string(body), string(updated))
}

// TestApplyOpenAIFastPolicyToBody_GroupBlockReturnsTypedError blocks priority
// through group allowed-tier restrictions. Body application returns a typed
// BlockedError and retains the original body bytes.
func TestApplyOpenAIFastPolicyToBody_GroupBlockReturnsTypedError(t *testing.T) {
	svc := newFastPolicyContract(t)
	provider := &gatewayprovider.ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
	group := &routing.Group{
		ID:                         17,
		Status:                     billingcore.StatusActive,
		Hydrated:                   true,
		OpenAIFastPolicy:           routing.GroupOpenAIFastPolicyFollowRequest,
		OpenAIFastAllowedTiers:     []string{},
		OpenAIFastDisallowedAction: routing.GroupOpenAIFastDisallowedActionBlock,
	}
	ctx := requeststate.WithGroup(context.Background(), group)

	body := []byte(`{"model":"gpt-5.5","service_tier":"priority"}`)
	updated, err := tierpolicy.ApplyBody(body, svc.Input(ctx, provider, "gpt-5.5"))
	require.Error(t, err)
	var blocked *tierpolicy.BlockedError
	require.True(t, errors.As(err, &blocked))
	require.Contains(t, blocked.Message, "openai service_tier=priority is not allowed for this group")
	require.Equal(t, string(body), string(updated)) // body not mutated on block
}

// TestDeclaredTiersHTTPAndWS checks all origins of unsupported acceleration.
func TestDeclaredTiersHTTPAndWS(t *testing.T) {
	const model = "gpt-6.3-astra"
	for _, origin := range []string{"client", "group", "key"} {
		for _, action := range []string{"block", "filter", "downgrade"} {
			t.Run(origin+"/"+action, func(t *testing.T) {
				svc := newFastPolicyContract(t)
				svc.Prices = fastModeTestResolver()
				group := &routing.Group{ID: 1, Status: billingcore.StatusActive, Hydrated: true, OpenAIFastPolicy: "follow_request", OpenAIFastAllowedTiers: []string{"priority", "ultrafast"}, OpenAIFastDisallowedAction: action}
				key := "follow_request"
				payload := map[string]string{"type": "response.create", "model": model}
				switch origin {
				case "client":
					payload["service_tier"] = "ultrafast"
				case "group":
					group.OpenAIFastPolicy = "force_ultrafast"
				case "key":
					key = "force_ultrafast"
				}
				body, err := json.Marshal(payload)
				require.NoError(t, err)
				ctx := routing.WithModelAttributes(requeststate.WithGroup(fastModeTestContext(key, model), group), &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
				target := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey}}
				httpBody, httpErr := tierpolicy.ApplyBody(body, svc.Input(ctx, target, model))
				wsBody, blocked, err := gatewayws.ApplyServiceTierFrame(body, model, svc.Input(ctx, target, model))
				require.NoError(t, err)
				if action == "block" {
					require.Error(t, httpErr)
					require.NotNil(t, blocked)
					return
				}
				require.NoError(t, httpErr)
				require.Nil(t, blocked)
				for _, out := range [][]byte{httpBody, wsBody} {
					tier := gjson.GetBytes(out, "service_tier")
					if action == "filter" {
						require.False(t, tier.Exists())
					} else {
						require.Equal(t, "priority", tier.String())
					}
				}
			})
		}
	}
}
