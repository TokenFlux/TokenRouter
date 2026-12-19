package capability

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// protocol_test.go verifies platform fallback target sets and deterministic
// automatic conversion ordering across client entry protocols.

// TestProtocolFallbackTargetsExcludesUnimplementedAnthropicGemini checks text
// fallback choices for Anthropic and Gemini platforms. Anthropic never lists
// Gemini GenerateContent as an upstream fallback target, while mixed-group
// automatic fallback ordering covers all four text conversion targets.
func TestProtocolFallbackTargetsExcludesUnimplementedAnthropicGemini(t *testing.T) {
	require.Empty(t, ProtocolFallbackTargets(PlatformAnthropic, protocol.ProtocolAnthropicMessages))
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}, ProtocolFallbackTargets(PlatformAnthropic, protocol.ProtocolOpenAIResponses))
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}, ProtocolFallbackTargets(PlatformAnthropic, protocol.ProtocolOpenAIChatCompletions))
	require.Equal(t, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}, ProtocolFallbackTargets(PlatformAnthropic, protocol.ProtocolGeminiGenerateContent))
	require.False(t, SupportsProtocolConversion(PlatformAnthropic, ProviderTypeAPIKey, "", protocol.ProtocolOpenAIResponses, protocol.ProtocolGeminiGenerateContent))
	require.True(t, SupportsProtocolConversion(PlatformAnthropic, ProviderTypeAPIKey, "", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolAnthropicMessages))

	require.Equal(t, []protocol.ProtocolID{
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolGeminiGenerateContent,
		protocol.ProtocolQoderChat,
	}, AutomaticProtocolFallbackTargets(protocol.ProtocolAnthropicMessages))
	require.Equal(t, []protocol.ProtocolID{
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolGeminiGenerateContent,
		protocol.ProtocolQoderChat,
	}, AutomaticProtocolFallbackTargets(protocol.ProtocolOpenAIResponses))
	require.Equal(t, []protocol.ProtocolID{
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolImagesGenerations,
		protocol.ProtocolImagesEdits,
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolQoderChat,
	}, AutomaticProtocolFallbackTargets(protocol.ProtocolGeminiGenerateContent))
}

// TestGeminiGenerateContentFallbackTargetsAcrossPlatforms checks single-step
// conversion targets for a Gemini GenerateContent client across every provider
// platform. Native Gemini platforms exclude self-conversion, non-text Jev
// returns an empty slice, and text platforms expose their supported upstream
// protocols.
func TestGeminiGenerateContentFallbackTargetsAcrossPlatforms(t *testing.T) {
	cases := []struct {
		platform string                // provider platform under test
		expected []protocol.ProtocolID // expected single-step conversion targets
	}{
		{PlatformAnthropic, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}},
		{PlatformOpenAI, []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits}},
		{PlatformGemini, []protocol.ProtocolID{}},
		{PlatformAntigravity, []protocol.ProtocolID{}},
		{PlatformGrok, []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits}},
		{PlatformQoder, []protocol.ProtocolID{protocol.ProtocolQoderChat}},
		{PlatformKimi, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}},
		{PlatformZhipu, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions}},
		{PlatformDeepseek, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}},
		{PlatformMinimax, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}},
		{PlatformOpenCode, []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}},
		{PlatformJev, []protocol.ProtocolID{}},
	}
	for _, tc := range cases {
		t.Run(tc.platform, func(t *testing.T) {
			require.Equal(t, tc.expected, ProtocolFallbackTargets(tc.platform, protocol.ProtocolGeminiGenerateContent))
		})
	}
	require.True(t, SupportsProtocolConversion(PlatformOpenAI, ProviderTypeOAuth, "", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolOpenAIResponses))
	require.False(t, SupportsProtocolConversion(PlatformOpenAI, ProviderTypeOAuth, "", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolOpenAIChatCompletions))
	require.True(t, SupportsProtocolConversion(PlatformQoder, ProviderTypeCosy, "", protocol.ProtocolGeminiGenerateContent, protocol.ProtocolQoderChat))
}
