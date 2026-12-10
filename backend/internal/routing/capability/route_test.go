package capability

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Persisted protocol declarations can outlive the provider type that originally
// supplied them. These cases check authentication-based route rejection and
// demonstrate how one Chat entry chooses distinct native or converted targets
// for providers in a mixed group.

// TestAntigravityRetiredSnapshot supplies stale protocol declarations for
// retired Antigravity authentication types. Each route must fail, while OAuth
// routes for the same supplied sources resolve to GenerateContent.
func TestAntigravityRetiredSnapshot(t *testing.T) {
	protocols := []ProtocolID{ProtocolAnthropicMessages, ProtocolGeminiGenerateContent, ProtocolOpenAIChatCompletions, ProtocolOpenAIResponses}
	for _, kind := range []string{ProviderTypeAPIKey, ProviderTypeUpstream, ProviderTypeSetupToken} {
		for _, source := range protocols {
			_, ok := ResolveRoute(ProviderProtocols{Platform: PlatformAntigravity, Type: kind, Enabled: protocols}, source, nil)
			require.False(t, ok, "%s %s", kind, source)
		}
		require.Empty(t, NativeProtocolOptions(PlatformAntigravity, kind, ""))
	}
	for _, source := range protocols {
		target, ok := ResolveRoute(ProviderProtocols{Platform: PlatformAntigravity, Type: ProviderTypeOAuth, Enabled: []ProtocolID{ProtocolGeminiGenerateContent}}, source, nil)
		require.True(t, ok)
		require.Equal(t, ProtocolGeminiGenerateContent, target)
	}
}

// TestMixedGroupAutomaticAndExplicitRoutes sends Chat to Anthropic, OpenAI, and
// Gemini candidates. Automatic routing must select each candidate's usable
// target, and explicit empty fallbacks retain only OpenAI's native route.
func TestMixedGroupAutomaticAndExplicitRoutes(t *testing.T) {
	for _, tc := range []struct {
		platform string     // candidate provider platform name
		target   ProtocolID // expected usable upstream protocol
	}{
		{PlatformAnthropic, ProtocolAnthropicMessages},
		{PlatformOpenAI, ProtocolOpenAIChatCompletions},
		{PlatformGemini, ProtocolGeminiGenerateContent},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			candidate := ProviderProtocols{Platform: tc.platform, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{tc.target}}
			target, ok := ResolveRoute(candidate, ProtocolOpenAIChatCompletions, nil)
			require.True(t, ok)
			require.Equal(t, tc.target, target)
			_, ok = ResolveRoute(candidate, ProtocolOpenAIChatCompletions, map[ProtocolID][]ProtocolID{ProtocolOpenAIChatCompletions: {}})
			require.Equal(t, tc.platform == PlatformOpenAI, ok)
		})
	}
}

// TestGeminiGenerateContentMixedGroupRoutes sends GenerateContent requests to
// native Gemini, Anthropic, OpenAI, and Qoder candidates. Automatic routing
// resolves each candidate's preferred target, custom target ordering overrides
// OpenAI's default Responses choice, and empty fallbacks retain only native
// Gemini execution.
func TestGeminiGenerateContentMixedGroupRoutes(t *testing.T) {
	candidates := []struct {
		name     string            // subtest label
		provider ProviderProtocols // candidate provider capability snapshot
		auto     ProtocolID        // expected automatic fallback target
		native   bool              // whether empty fallback policy still routes
	}{
		{
			name:     "gemini_native",
			provider: ProviderProtocols{Platform: PlatformGemini, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{ProtocolGeminiGenerateContent}},
			auto:     ProtocolGeminiGenerateContent,
			native:   true,
		},
		{
			name:     "anthropic_messages",
			provider: ProviderProtocols{Platform: PlatformAnthropic, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{ProtocolAnthropicMessages}},
			auto:     ProtocolAnthropicMessages,
			native:   false,
		},
		{
			name:     "openai_api_key_prefers_responses",
			provider: ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}},
			auto:     ProtocolOpenAIResponses,
			native:   false,
		},
		{
			name:     "openai_oauth_responses",
			provider: ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Enabled: []ProtocolID{ProtocolOpenAIResponses}},
			auto:     ProtocolOpenAIResponses,
			native:   false,
		},
		{
			name:     "qoder_cosy",
			provider: ProviderProtocols{Platform: PlatformQoder, Type: ProviderTypeCosy, Enabled: []ProtocolID{ProtocolQoderChat}},
			auto:     ProtocolQoderChat,
			native:   false,
		},
	}
	for _, tc := range candidates {
		t.Run(tc.name, func(t *testing.T) {
			target, ok := ResolveRoute(tc.provider, ProtocolGeminiGenerateContent, nil)
			require.True(t, ok)
			require.Equal(t, tc.auto, target)

			_, ok = ResolveRoute(tc.provider, ProtocolGeminiGenerateContent, map[ProtocolID][]ProtocolID{ProtocolGeminiGenerateContent: {}})
			require.Equal(t, tc.native, ok)
		})
	}

	openaiCandidate := ProviderProtocols{
		Platform: PlatformOpenAI,
		Type:     ProviderTypeAPIKey,
		Enabled:  []ProtocolID{ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions},
	}
	customOrder := map[ProtocolID][]ProtocolID{
		ProtocolGeminiGenerateContent: {ProtocolOpenAIChatCompletions, ProtocolOpenAIResponses},
	}
	target, ok := ResolveRoute(openaiCandidate, ProtocolGeminiGenerateContent, customOrder)
	require.True(t, ok)
	require.Equal(t, ProtocolOpenAIChatCompletions, target)
}
