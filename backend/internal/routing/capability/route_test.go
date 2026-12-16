package capability

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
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

// TestImageIntentRouteMatrix checks generation and edit routes from both
// entries, including OAuth's single-step Responses image tool path.
func TestImageIntentRouteMatrix(t *testing.T) {
	for _, provider := range []ProviderProtocols{
		{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey},
		{Platform: PlatformOpenAI, Type: ProviderTypeOAuth},
		{Platform: PlatformGemini, Type: ProviderTypeAPIKey},
		{Platform: PlatformGemini, Type: ProviderTypeOAuth},
		{Platform: PlatformGemini, Type: ProviderTypeServiceAccount},
		{Platform: PlatformGrok, Type: ProviderTypeAPIKey},
		{Platform: PlatformGrok, Type: ProviderTypeOAuth},
	} {
		provider.Enabled = NativeProtocolOptions(provider.Platform, provider.Type, provider.AuthMode)
		for _, images := range []ProtocolID{ProtocolImagesGenerations, ProtocolImagesEdits} {
			intent := protocol.ImageIntent{Explicit: true, Edit: images == ProtocolImagesEdits, Count: 1}
			for _, source := range []ProtocolID{images, ProtocolGeminiGenerateContent} {
				t.Run(provider.Platform+"/"+provider.Type+"/"+string(images)+"/"+string(source), func(t *testing.T) {
					want := images
					switch {
					case provider.Platform == PlatformGemini:
						want = ProtocolGeminiGenerateContent
					case provider.Platform == PlatformOpenAI && provider.Type == ProviderTypeOAuth:
						want = ProtocolOpenAIResponses
					}
					got, ok := ResolveRouteForIntent(provider, source, nil, intent)
					require.True(t, ok)
					require.Equal(t, want, got)
					_, ok = ResolveRouteForIntent(provider, source, map[ProtocolID][]ProtocolID{source: {}}, intent)
					require.Equal(t, source == want, ok)
					disabled := provider
					disabled.Enabled = nil
					_, ok = ResolveRouteForIntent(disabled, source, nil, intent)
					require.False(t, ok)
				})
			}
		}
	}
}

// TestImageIntentRestrictions verifies the explicit target ordering never
// overrides hard media constraints or treats plain image inputs as generation.
func TestImageIntentRestrictions(t *testing.T) {
	gemini := ProviderProtocols{Platform: PlatformGemini, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{ProtocolGeminiGenerateContent}}
	openAI := ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{ProtocolImagesGenerations, ProtocolImagesEdits, ProtocolOpenAIResponses}}
	for _, intent := range []protocol.ImageIntent{{Mask: true}, {GIF: true}, {Remote: true}, {Preview: true}, {Count: 2}} {
		intent.Explicit = true
		_, ok := ResolveRouteForIntent(gemini, ProtocolImagesEdits, nil, intent)
		require.False(t, ok)
		_, ok = ResolveRouteForIntent(openAI, ProtocolGeminiGenerateContent, nil, intent)
		require.False(t, ok)
	}
	ordered := map[ProtocolID][]ProtocolID{ProtocolGeminiGenerateContent: {ProtocolImagesEdits, ProtocolOpenAIResponses, ProtocolImagesGenerations}}
	got, ok := ResolveRoute(openAI, ProtocolGeminiGenerateContent, ordered)
	require.True(t, ok)
	require.Equal(t, ProtocolOpenAIResponses, got)
	got, ok = ResolveRouteForIntent(openAI, ProtocolGeminiGenerateContent, ordered, protocol.ImageIntent{Explicit: true})
	require.True(t, ok)
	require.Equal(t, ProtocolImagesGenerations, got)
}

// TestImageEntryIsolation rejects cross-entry fallthrough when an administrator
// allows only the opposite image operation or the candidate only enables text.
func TestImageEntryIsolation(t *testing.T) {
	entry := ProtocolGeminiGenerateContent
	openAI := ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Enabled: NativeProtocolOptions(PlatformOpenAI, ProviderTypeAPIKey, "")}
	generate := protocol.ImageIntent{Explicit: true}
	edit := protocol.ImageIntent{Explicit: true, Edit: true, References: 1}
	fallbacks := map[ProtocolID][]ProtocolID{entry: {ProtocolImagesGenerations, ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}, ProtocolImagesEdits: {ProtocolGeminiGenerateContent}}
	_, ok := ResolveRouteForIntent(openAI, entry, fallbacks, edit)
	require.False(t, ok)
	fallbacks[entry] = []ProtocolID{ProtocolImagesEdits}
	_, ok = ResolveRouteForIntent(openAI, entry, fallbacks, generate)
	require.False(t, ok)
	openAI.Enabled = []ProtocolID{ProtocolOpenAIResponses, ProtocolOpenAIChatCompletions}
	_, ok = ResolveRouteForIntent(openAI, entry, nil, generate)
	require.False(t, ok)
	gemini := ProviderProtocols{Platform: PlatformGemini, Type: ProviderTypeAPIKey, Enabled: []ProtocolID{entry}}
	fallbacks[ProtocolImagesGenerations] = []ProtocolID{}
	_, ok = ResolveRouteForIntent(gemini, ProtocolImagesGenerations, fallbacks, generate)
	require.False(t, ok)
	_, ok = ResolveRouteForIntent(gemini, ProtocolImagesEdits, fallbacks, edit)
	require.True(t, ok)
}
