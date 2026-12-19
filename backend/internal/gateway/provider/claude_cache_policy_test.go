package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	billingcore "github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// claude_cache_policy_test.go verifies request-context helpers, Claude model
// eligibility, group-versus-Key TTL precedence, and end-to-end
// ApplyAnthropicCachePolicy behavior across breakpoint policies, explicit and
// top-level modes, OAuth mimic preservation, and non-Claude passback exclusion.

// TestAPIKeyForceClaude1hCacheContextHelpers reads and derives the per-Key
// Claude one-hour cache flag across nil, empty, enabled, and disabled contexts.
// It checks nil inputs default safely to false and derived contexts isolate
// their boolean values.
func TestAPIKeyForceClaude1hCacheContextHelpers(t *testing.T) {
	var nilCtx context.Context
	require.False(t, APIKeyForceClaude1hCache(nilCtx))
	require.False(t, APIKeyForceClaude1hCache(context.Background()))

	enabledFromNil := apikey.WithForceClaude1hCache(context.Background(), true)
	require.True(t, APIKeyForceClaude1hCache(enabledFromNil))

	disabled := apikey.WithForceClaude1hCache(enabledFromNil, false)
	require.True(t, APIKeyForceClaude1hCache(enabledFromNil))
	require.False(t, APIKeyForceClaude1hCache(disabled))
}

// TestIsClaudeCachePolicyEligible evaluates platform, credential type, and
// mapped model precedence. Claude targets must qualify across Anthropic,
// OpenCode, and OpenAI relays while passback families and non-Claude platforms
// stay excluded.
func TestIsClaudeCachePolicyEligible(t *testing.T) {
	newTarget := func(platform, providerType string) *ExecutionProvider {
		return &ExecutionProvider{
			Record: providercore.Record{
				LoadLocation: time.LoadLocation,
				Platform:     platform,
				Type:         providerType,
			},
		}
	}

	require.False(t, IsClaudeCachePolicyEligibleWithResolution(context.Background(), nil, nil, "claude-sonnet-4-6"))

	tests := []struct {
		name         string   // cache eligibility scenario label
		platform     string   // selected provider platform
		providerType string   // selected provider credential kind
		models       []string // ordered mapped-then-client model candidates
		want         bool     // expected eligibility decision
	}{
		{name: "anthropic oauth with claude model", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeOAuth, models: []string{"claude-sonnet-4-6"}, want: true},
		{name: "anthropic oauth without model candidate", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeOAuth, want: true},
		{name: "anthropic setup token", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeSetupToken, models: []string{"claude-haiku-4-5"}, want: true},
		{name: "anthropic apikey with claude model", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"claude-opus-4-6"}, want: true},
		{name: "anthropic bedrock with region model id", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeBedrock, models: []string{"us.anthropic.claude-opus-4-6-v1"}, want: true},
		{name: "anthropic vertex service account", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeServiceAccount, models: []string{"claude-sonnet-4-6@20260218"}, want: true},
		{name: "anthropic apikey mapped from claude alias to glm", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"glm-5", "claude-sonnet-4-6"}, want: false},
		{name: "anthropic apikey with kimi passback model", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"kimi-k2.5"}, want: false},
		{name: "anthropic apikey with deepseek reasoner", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"deepseek-reasoner"}, want: false},
		{name: "anthropic apikey with minimax passback model", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"minimax-m2.5"}, want: false},
		{name: "anthropic apikey with qwen thinking model", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"qwen3-max-thinking"}, want: false},
		{name: "anthropic apikey with non-claude unknown model", platform: capability.PlatformAnthropic, providerType: capability.ProviderTypeAPIKey, models: []string{"gpt-oss:20b"}, want: false},
		{name: "opencode with claude model", platform: capability.PlatformOpenCode, providerType: capability.ProviderTypeAPIKey, models: []string{"claude-sonnet-4-6"}, want: true},
		{name: "opencode with glm model", platform: capability.PlatformOpenCode, providerType: capability.ProviderTypeAPIKey, models: []string{"glm-5"}, want: false},
		{name: "openai compatible relay with prefixed claude model", platform: capability.PlatformOpenAI, providerType: capability.ProviderTypeAPIKey, models: []string{"anthropic/claude-sonnet-4.6"}, want: true},
		{name: "openai with gpt model", platform: capability.PlatformOpenAI, providerType: capability.ProviderTypeAPIKey, models: []string{"gpt-5.4"}, want: false},
		{name: "kimi platform excluded even with claude alias", platform: capability.PlatformKimi, providerType: capability.ProviderTypeAPIKey, models: []string{"claude-sonnet-4-6"}, want: false},
		{name: "zhipu platform excluded", platform: capability.PlatformZhipu, providerType: capability.ProviderTypeAPIKey, models: []string{"claude-sonnet-4-6"}, want: false},
		{name: "deepseek platform excluded", platform: capability.PlatformDeepseek, providerType: capability.ProviderTypeAPIKey, models: []string{"claude-sonnet-4-6"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IsClaudeCachePolicyEligibleWithResolution(context.Background(), newTarget(tt.platform, tt.providerType), nil, tt.models...)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestResolveAnthropicCacheTTLAction_GroupPrecedence verifies every combination
// of group cache TTL policy (follow_request, 5m, 1h) and API Key
// force_claude_1h_cache. Group 5m must override API Key 1h while
// follow_request preserves API Key 1h selection.
func TestResolveAnthropicCacheTTLAction_GroupPrecedence(t *testing.T) {
	target := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	makeCtx := func(groupTTL string, key1h bool) context.Context {
		ctx := requeststate.WithGroup(context.Background(), &routing.Group{
			ID:                      1,
			Status:                  billingcore.StatusActive,
			Hydrated:                true,
			AnthropicCacheTTLPolicy: groupTTL,
		})
		return apikey.WithForceClaude1hCache(ctx, key1h)
	}

	require.Equal(t, "", ResolveAnthropicCacheTTLAction(makeCtx(routing.GroupAnthropicCacheTTLPolicyFollowRequest, false), target, "claude-sonnet-4-6"))
	require.Equal(t, routing.GroupAnthropicCacheTTLPolicy1h, ResolveAnthropicCacheTTLAction(makeCtx(routing.GroupAnthropicCacheTTLPolicyFollowRequest, true), target, "claude-sonnet-4-6"))
	require.Equal(t, routing.GroupAnthropicCacheTTLPolicy5m, ResolveAnthropicCacheTTLAction(makeCtx(routing.GroupAnthropicCacheTTLPolicy5m, false), target, "claude-sonnet-4-6"))
	require.Equal(t, routing.GroupAnthropicCacheTTLPolicy5m, ResolveAnthropicCacheTTLAction(makeCtx(routing.GroupAnthropicCacheTTLPolicy5m, true), target, "claude-sonnet-4-6"))
	require.Equal(t, routing.GroupAnthropicCacheTTLPolicy1h, ResolveAnthropicCacheTTLAction(makeCtx(routing.GroupAnthropicCacheTTLPolicy1h, false), target, "claude-sonnet-4-6"))
	require.Equal(t, routing.GroupAnthropicCacheTTLPolicy1h, ResolveAnthropicCacheTTLAction(makeCtx(routing.GroupAnthropicCacheTTLPolicy1h, true), target, "claude-sonnet-4-6"))
}

// TestApplyAnthropicCachePolicy_Matrix runs representative Claude and
// passback-model payloads across converted_only, inject_if_missing, rewrite,
// explicit, and top_level group settings. It protects pre-Mimic client cache
// detection, OAuth mimic block preservation, 5m/1h TTL precedence, and
// exclusion of non-Claude models.
func TestApplyAnthropicCachePolicy_Matrix(t *testing.T) {
	apiKeyTarget := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			Platform:     capability.PlatformAnthropic,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	baseBody := []byte(`{"model":"claude-sonnet-4-6","system":[{"type":"text","text":"sys"}],"tools":[{"name":"lookup","input_schema":{}}],"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)

	withPolicy := func(bpPolicy, bpMode, ttlPolicy string, key1h bool) context.Context {
		ctx := requeststate.WithGroup(context.Background(), &routing.Group{
			ID:                             7,
			Status:                         billingcore.StatusActive,
			Hydrated:                       true,
			AnthropicCacheBreakpointPolicy: bpPolicy,
			AnthropicCacheBreakpointMode:   bpMode,
			AnthropicCacheTTLPolicy:        ttlPolicy,
		})
		return apikey.WithForceClaude1hCache(ctx, key1h)
	}

	t.Run("converted_only explicit skips native and injects converted", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyConvertedOnly, routing.GroupAnthropicCacheBreakpointModeExplicit, routing.GroupAnthropicCacheTTLPolicyFollowRequest, false)

		nativeOut := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, baseBody, AnthropicCachePolicyOptions{
			Origin: AnthropicCacheOriginNative,
			Models: []string{"claude-sonnet-4-6"},
		})
		require.NotContains(t, string(nativeOut), "cache_control")

		convertedOut := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, baseBody, AnthropicCachePolicyOptions{
			Origin:       AnthropicCacheOriginConverted,
			Models:       []string{"claude-sonnet-4-6"},
			EnforceLimit: true,
		})
		require.Equal(t, "ephemeral", gjson.GetBytes(convertedOut, "tools.0.cache_control.type").String())
		require.Equal(t, "ephemeral", gjson.GetBytes(convertedOut, "system.0.cache_control.type").String())
		require.Equal(t, "ephemeral", gjson.GetBytes(convertedOut, "messages.0.content.0.cache_control.type").String())
		require.False(t, gjson.GetBytes(convertedOut, "messages.0.content.0.cache_control.ttl").Exists())
	})

	t.Run("converted_only top_level with group 1h TTL", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyConvertedOnly, routing.GroupAnthropicCacheBreakpointModeTopLevel, routing.GroupAnthropicCacheTTLPolicy1h, false)
		out := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, baseBody, AnthropicCachePolicyOptions{
			Origin:       AnthropicCacheOriginConverted,
			Models:       []string{"claude-sonnet-4-6"},
			EnforceLimit: true,
		})
		require.Equal(t, "ephemeral", gjson.GetBytes(out, "cache_control.type").String())
		require.Equal(t, "1h", gjson.GetBytes(out, "cache_control.ttl").String())
		require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control").Exists())
	})

	t.Run("inject_if_missing respects client markers and pre-Mimic absence", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyInjectIfMissing, routing.GroupAnthropicCacheBreakpointModeExplicit, routing.GroupAnthropicCacheTTLPolicyFollowRequest, false)
		withClientMarker := []byte(`{"model":"claude-sonnet-4-6","system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)

		preserved := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, withClientMarker, AnthropicCachePolicyOptions{
			Origin: AnthropicCacheOriginNative,
			Models: []string{"claude-sonnet-4-6"},
		})
		require.Equal(t, 1, strings.Count(string(preserved), `"cache_control"`))

		clientHadNone := false
		injectedAfterMimic := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, withClientMarker, AnthropicCachePolicyOptions{
			Origin:                AnthropicCacheOriginNative,
			Models:                []string{"claude-sonnet-4-6"},
			ClientHadCacheControl: &clientHadNone,
			PreserveMimicBlocks:   true,
			EnforceLimit:          true,
		})
		require.True(t, gjson.GetBytes(injectedAfterMimic, "messages.0.content.0.cache_control").Exists())
	})

	t.Run("rewrite top_level strips blocks on non-mimic and keeps mimic system on oauth", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyRewrite, routing.GroupAnthropicCacheBreakpointModeTopLevel, routing.GroupAnthropicCacheTTLPolicy5m, true)
		marked := []byte(`{"model":"claude-sonnet-4-6","system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)

		nonMimicOut := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, marked, AnthropicCachePolicyOptions{
			Origin: AnthropicCacheOriginNative,
			Models: []string{"claude-sonnet-4-6"},
		})
		require.Equal(t, "ephemeral", gjson.GetBytes(nonMimicOut, "cache_control.type").String())
		require.False(t, gjson.GetBytes(nonMimicOut, "cache_control.ttl").Exists())
		require.False(t, gjson.GetBytes(nonMimicOut, "system.0.cache_control").Exists())
		require.False(t, gjson.GetBytes(nonMimicOut, "messages.0.content.0.cache_control").Exists())

		mimicOut := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, marked, AnthropicCachePolicyOptions{
			Origin:              AnthropicCacheOriginNative,
			Models:              []string{"claude-sonnet-4-6"},
			PreserveMimicBlocks: true,
			EnforceLimit:        true,
		})
		require.Equal(t, "ephemeral", gjson.GetBytes(mimicOut, "cache_control.type").String())
		require.True(t, gjson.GetBytes(mimicOut, "system.0.cache_control").Exists())
		require.False(t, gjson.GetBytes(mimicOut, "system.0.cache_control.ttl").Exists())
		require.False(t, gjson.GetBytes(mimicOut, "messages.0.content.0.cache_control").Exists())
	})

	t.Run("group 5m lock strips 1h even when API Key forces 1h", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyPassthrough, routing.GroupAnthropicCacheBreakpointModeExplicit, routing.GroupAnthropicCacheTTLPolicy5m, true)
		marked := []byte(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)
		out := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, marked, AnthropicCachePolicyOptions{
			Origin: AnthropicCacheOriginNative,
			Models: []string{"claude-sonnet-4-6"},
		})
		require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
		require.False(t, gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").Exists())
	})

	t.Run("rewrite top_level follow_request on mimic resets root 1h to avoid 5m-before-1h conflict", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyRewrite, routing.GroupAnthropicCacheBreakpointModeTopLevel, routing.GroupAnthropicCacheTTLPolicyFollowRequest, false)
		mimicWithTop1h := []byte(`{"model":"claude-sonnet-4-6","cache_control":{"type":"ephemeral","ttl":"1h"},"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral","ttl":"5m"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]}`)

		mimicOut := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, mimicWithTop1h, AnthropicCachePolicyOptions{
			Origin:              AnthropicCacheOriginNative,
			Models:              []string{"claude-sonnet-4-6"},
			PreserveMimicBlocks: true,
			EnforceLimit:        true,
		})
		require.Equal(t, "ephemeral", gjson.GetBytes(mimicOut, "cache_control.type").String())
		require.False(t, gjson.GetBytes(mimicOut, "cache_control.ttl").Exists())
		require.Equal(t, "5m", gjson.GetBytes(mimicOut, "system.0.cache_control.ttl").String())
		require.False(t, gjson.GetBytes(mimicOut, "messages.0.content.0.cache_control").Exists())

		nonMimicOut := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, mimicWithTop1h, AnthropicCachePolicyOptions{
			Origin: AnthropicCacheOriginNative,
			Models: []string{"claude-sonnet-4-6"},
		})
		require.Equal(t, "1h", gjson.GetBytes(nonMimicOut, "cache_control.ttl").String())
		require.False(t, gjson.GetBytes(nonMimicOut, "system.0.cache_control").Exists())
	})

	t.Run("rewrite explicit strips incoming top_level 1h under follow_request", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyRewrite, routing.GroupAnthropicCacheBreakpointModeExplicit, routing.GroupAnthropicCacheTTLPolicyFollowRequest, false)
		withTop1h := []byte(`{"model":"claude-sonnet-4-6","cache_control":{"type":"ephemeral","ttl":"1h"},"system":[{"type":"text","text":"sys"}],"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
		out := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, withTop1h, AnthropicCachePolicyOptions{
			Origin:       AnthropicCacheOriginNative,
			Models:       []string{"claude-sonnet-4-6"},
			EnforceLimit: true,
		})
		require.False(t, gjson.GetBytes(out, "cache_control").Exists())
		require.Equal(t, "ephemeral", gjson.GetBytes(out, "system.0.cache_control.type").String())
		require.Equal(t, "ephemeral", gjson.GetBytes(out, "messages.0.content.0.cache_control.type").String())
	})

	t.Run("non-claude passback model stays untouched", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyRewrite, routing.GroupAnthropicCacheBreakpointModeExplicit, routing.GroupAnthropicCacheTTLPolicy1h, true)
		glmBody := []byte(`{"model":"glm-5","messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
		out := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, glmBody, AnthropicCachePolicyOptions{
			Origin:       AnthropicCacheOriginConverted,
			Models:       []string{"glm-5", "claude-sonnet-4-6"},
			EnforceLimit: true,
		})
		require.NotContains(t, string(out), "cache_control")
	})

	t.Run("custom relay alias with claude reference_model qualifies while passback reference stays excluded", func(t *testing.T) {
		ctx := withPolicy(routing.GroupAnthropicCacheBreakpointPolicyInjectIfMissing, routing.GroupAnthropicCacheBreakpointModeExplicit, routing.GroupAnthropicCacheTTLPolicy1h, false)
		claudeResolution := &modelrules.Resolution{
			Target:          modelrules.Target{Platform: "anthropic", ProviderType: "apikey", Model: "relay-opus-alias"},
			ReferenceModel:  "claude-opus-4-7",
			CanonicalAuthor: "anthropic",
			Rules:           modelrules.ExecutionRules{SignatureMode: "anthropic"},
		}
		relayBody := []byte(`{"model":"relay-opus-alias","messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
		out := ApplyAnthropicCachePolicy(ctx, apiKeyTarget, relayBody, AnthropicCachePolicyOptions{
			Origin:     AnthropicCacheOriginNative,
			Models:     []string{"relay-opus-alias"},
			Resolution: claudeResolution,
		})
		require.Equal(t, "1h", gjson.GetBytes(out, "messages.0.content.0.cache_control.ttl").String())

		glmResolution := &modelrules.Resolution{
			Target:          modelrules.Target{Platform: "anthropic", ProviderType: "apikey", Model: "relay-glm-alias"},
			ReferenceModel:  "glm-5.3",
			CanonicalAuthor: "zhipuai",
			Rules:           modelrules.ExecutionRules{SignatureMode: "passback"},
		}
		require.False(t, IsClaudeCachePolicyEligibleWithResolution(ctx, apiKeyTarget, glmResolution, "relay-glm-alias"))
	})
}
