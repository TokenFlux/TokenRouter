package capability

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// protocol_test.go verifies platform fallback target sets and deterministic
// automatic conversion ordering across client entry protocols.

// TestProtocolFallbackTargetsExcludesUnimplementedAnthropicGemini checks text
// fallback choices for Anthropic and Gemini platforms. Anthropic never lists
// Gemini GenerateContent as an upstream fallback target, while mixed-group
// automatic fallback ordering covers all four text conversion targets.
func TestProtocolFallbackTargetsExcludesUnimplementedAnthropicGemini(t *testing.T) {
	require.Empty(t, ProtocolFallbackTargets(PlatformAnthropic, ProtocolAnthropicMessages))
	require.Equal(t, []ProtocolID{ProtocolAnthropicMessages}, ProtocolFallbackTargets(PlatformAnthropic, ProtocolOpenAIResponses))
	require.Equal(t, []ProtocolID{ProtocolAnthropicMessages}, ProtocolFallbackTargets(PlatformAnthropic, ProtocolOpenAIChatCompletions))
	require.Equal(t, []ProtocolID{ProtocolAnthropicMessages}, ProtocolFallbackTargets(PlatformAnthropic, ProtocolGeminiGenerateContent))
	require.False(t, SupportsProtocolConversion(PlatformAnthropic, ProviderTypeAPIKey, "", ProtocolOpenAIResponses, ProtocolGeminiGenerateContent))
	require.True(t, SupportsProtocolConversion(PlatformAnthropic, ProviderTypeAPIKey, "", ProtocolGeminiGenerateContent, ProtocolAnthropicMessages))

	require.Equal(t, []ProtocolID{
		ProtocolOpenAIResponses,
		ProtocolOpenAIChatCompletions,
		ProtocolGeminiGenerateContent,
		ProtocolQoderChat,
	}, AutomaticProtocolFallbackTargets(ProtocolAnthropicMessages))
	require.Equal(t, []ProtocolID{
		ProtocolOpenAIChatCompletions,
		ProtocolAnthropicMessages,
		ProtocolGeminiGenerateContent,
		ProtocolQoderChat,
	}, AutomaticProtocolFallbackTargets(ProtocolOpenAIResponses))
	require.Equal(t, []ProtocolID{
		ProtocolOpenAIResponses,
		ProtocolOpenAIChatCompletions,
		ProtocolImagesGenerations,
		ProtocolImagesEdits,
		ProtocolAnthropicMessages,
		ProtocolQoderChat,
	}, AutomaticProtocolFallbackTargets(ProtocolGeminiGenerateContent))
}

// TestGeminiGenerateContentFallbackTargetsAcrossPlatforms checks single-step
// conversion targets for a Gemini GenerateContent client across every provider
// platform. Native Gemini platforms exclude self-conversion, non-text Jev
// returns an empty slice, and text platforms expose their supported upstream
// protocols.
func TestGeminiGenerateContentFallbackTargetsAcrossPlatforms(t *testing.T) {
	cases := []struct {
		platform string       // provider platform under test
		expected []ProtocolID // expected single-step conversion targets
	}{
		{PlatformAnthropic, []ProtocolID{ProtocolAnthropicMessages}},
		{PlatformOpenAI, []ProtocolID{ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions, ProtocolImagesGenerations, ProtocolImagesEdits}},
		{PlatformGemini, []ProtocolID{}},
		{PlatformAntigravity, []ProtocolID{}},
		{PlatformGrok, []ProtocolID{ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions, ProtocolImagesGenerations, ProtocolImagesEdits}},
		{PlatformQoder, []ProtocolID{ProtocolQoderChat}},
		{PlatformKimi, []ProtocolID{ProtocolAnthropicMessages, ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}},
		{PlatformZhipu, []ProtocolID{ProtocolAnthropicMessages, ProtocolOpenAIChatCompletions}},
		{PlatformDeepseek, []ProtocolID{ProtocolAnthropicMessages, ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}},
		{PlatformMinimax, []ProtocolID{ProtocolAnthropicMessages, ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}},
		{PlatformOpenCode, []ProtocolID{ProtocolAnthropicMessages, ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}},
		{PlatformJev, []ProtocolID{}},
	}
	for _, tc := range cases {
		t.Run(tc.platform, func(t *testing.T) {
			require.Equal(t, tc.expected, ProtocolFallbackTargets(tc.platform, ProtocolGeminiGenerateContent))
		})
	}
	require.True(t, SupportsProtocolConversion(PlatformOpenAI, ProviderTypeOAuth, "", ProtocolGeminiGenerateContent, ProtocolOpenAIResponses))
	require.False(t, SupportsProtocolConversion(PlatformOpenAI, ProviderTypeOAuth, "", ProtocolGeminiGenerateContent, ProtocolOpenAIChatCompletions))
	require.True(t, SupportsProtocolConversion(PlatformQoder, ProviderTypeCosy, "", ProtocolGeminiGenerateContent, ProtocolQoderChat))
}
