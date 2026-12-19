package provider

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestCompletionKeySnapshotPreservesSourceGroup captures a Key twice while
// changing its group multiplier between captures. The source keeps its group
// pointer, and each snapshot retains its own observed multiplier plus billing
// mode and rate-limit presence.
func TestCompletionKeySnapshotPreservesSourceGroup(t *testing.T) {
	group := &routing.Group{ID: 100, RateMultiplier: 2}
	key := &apikey.APIKey{Group: group, BillingMode: billing.APIKeyBillingModeBalance, RateLimit5h: 1}
	first := ProjectCompletionKey(key)
	require.Same(t, group, key.Group)
	require.Equal(t, billing.APIKeyBillingModeBalance, first.BillingMode)
	require.True(t, first.HasRateLimits)
	group.RateMultiplier = 3
	second := ProjectCompletionKey(key)
	require.Equal(t, 2.0, first.Group.RateMultiplier)
	require.Equal(t, 3.0, second.Group.RateMultiplier)
}

// TestCompletionProviderCapturesIndependentPolicies projects providers with
// different pricing and forbidden-counter requirements into completion data.
// OpenAI keeps counter resets without inheriting explicit Claude-alias pricing,
// and OpenCode inherits neither policy from its compatible wire protocols.
func TestCompletionProviderCapturesIndependentPolicies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		platform       string // source provider platform identity
		explicitPrice  bool   // alias needs configured pricing
		resetForbidden bool   // successful usage resets counter
	}{
		{capability.PlatformOpenAI, false, true},
		{capability.PlatformKimi, true, true},
		{capability.PlatformZhipu, true, true},
		{capability.PlatformDeepseek, true, true},
		{capability.PlatformOpenCode, false, false},
		{capability.PlatformAnthropic, false, false},
	}
	for _, test := range cases {
		t.Run(test.platform, func(t *testing.T) {
			snapshot := ProjectCompletionProvider(&providercore.Record{Platform: test.platform, Type: capability.ProviderTypeAPIKey})
			require.Equal(t, test.explicitPrice, snapshot.RequiresExplicitClaudePricing)
			require.Equal(t, test.resetForbidden, snapshot.ResetForbiddenCounterOnSuccess)
		})
	}
}

// TestProjectCompletionResultPreservesMultimodalImageInputTokens projects both
// Messages and NativeUsage-bearing OpenAI completion results containing
// multimodal image input and cache-read token subsets. It verifies that
// ImageInputTokens, ImageCacheReadTokens, and ImageOutputTokens survive
// snapshot projection for downstream multimodal billing.
func TestProjectCompletionResultPreservesMultimodalImageInputTokens(t *testing.T) {
	t.Parallel()

	native := protocol.TokenUsage{
		InputTokens:          500,
		OutputTokens:         1200,
		CacheReadInputTokens: 200,
		ImageInputTokens:     320,
		ImageCacheReadTokens: 128,
		ImageOutputTokens:    1000,
	}
	openAIProjected := ProjectOpenAICompletionResult(&gatewayexecution.Observation{
		ModelIdentity: gatewayexecution.ModelIdentity{Model: "gemini-3.1-flash-image"},
		Accounting:    protocol.InputDisjoint, UsageState: protocol.UsageValid, NativeUsage: &native,
	}, &providercore.Record{Platform: capability.PlatformGemini})
	require.NotNil(t, openAIProjected)
	require.Equal(t, 320, openAIProjected.Usage.ImageInputTokens)
	require.Equal(t, 128, openAIProjected.Usage.ImageCacheReadTokens)
	require.Equal(t, 1000, openAIProjected.Usage.ImageOutputTokens)

	messagesProjected := ProjectMessagesCompletionResult(&gatewayexecution.NativeResult{
		Model: "gemini-3.1-flash-image",
		Usage: native,
	}, &providercore.Record{Platform: capability.PlatformGemini})
	require.NotNil(t, messagesProjected)
	require.Equal(t, 320, messagesProjected.Usage.ImageInputTokens)
	require.Equal(t, 128, messagesProjected.Usage.ImageCacheReadTokens)
	require.Equal(t, 1000, messagesProjected.Usage.ImageOutputTokens)
}
