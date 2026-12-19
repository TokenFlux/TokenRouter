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
	protocols := []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolGeminiGenerateContent, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIResponses}
	for _, kind := range []string{ProviderTypeAPIKey, ProviderTypeUpstream, ProviderTypeSetupToken} {
		for _, source := range protocols {
			_, ok := ResolveRoute(ProviderProtocols{Platform: PlatformAntigravity, Type: kind, Enabled: protocols}, source, nil)
			require.False(t, ok, "%s %s", kind, source)
		}
		require.Empty(t, NativeProtocolOptions(PlatformAntigravity, kind, ""))
	}
	for _, source := range protocols {
		target, ok := ResolveRoute(ProviderProtocols{Platform: PlatformAntigravity, Type: ProviderTypeOAuth, Enabled: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}, source, nil)
		require.True(t, ok)
		require.Equal(t, protocol.ProtocolGeminiGenerateContent, target)
	}
}

// TestMixedGroupAutomaticAndExplicitRoutes sends Chat to Anthropic, OpenAI, and
// Gemini candidates. Automatic routing must select each candidate's usable
// target, and explicit empty fallbacks retain only OpenAI's native route.
func TestMixedGroupAutomaticAndExplicitRoutes(t *testing.T) {
	for _, tc := range []struct {
		platform string              // candidate provider platform name
		target   protocol.ProtocolID // expected usable upstream protocol
	}{
		{PlatformAnthropic, protocol.ProtocolAnthropicMessages},
		{PlatformOpenAI, protocol.ProtocolOpenAIChatCompletions},
		{PlatformGemini, protocol.ProtocolGeminiGenerateContent},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			candidate := ProviderProtocols{Platform: tc.platform, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{tc.target}}
			target, ok := ResolveRoute(candidate, protocol.ProtocolOpenAIChatCompletions, nil)
			require.True(t, ok)
			require.Equal(t, tc.target, target)
			_, ok = ResolveRoute(candidate, protocol.ProtocolOpenAIChatCompletions, map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions: {}})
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
		name     string              // subtest label
		provider ProviderProtocols   // candidate provider capability snapshot
		auto     protocol.ProtocolID // expected automatic fallback target
		native   bool                // whether empty fallback policy still routes
	}{
		{
			name:     "gemini_native",
			provider: ProviderProtocols{Platform: PlatformGemini, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}},
			auto:     protocol.ProtocolGeminiGenerateContent,
			native:   true,
		},
		{
			name:     "anthropic_messages",
			provider: ProviderProtocols{Platform: PlatformAnthropic, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}},
			auto:     protocol.ProtocolAnthropicMessages,
			native:   false,
		},
		{
			name:     "openai_api_key_prefers_responses",
			provider: ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}},
			auto:     protocol.ProtocolOpenAIResponses,
			native:   false,
		},
		{
			name:     "openai_oauth_responses",
			provider: ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeOAuth, Enabled: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
			auto:     protocol.ProtocolOpenAIResponses,
			native:   false,
		},
		{
			name:     "qoder_cosy",
			provider: ProviderProtocols{Platform: PlatformQoder, Type: ProviderTypeCosy, Enabled: []protocol.ProtocolID{protocol.ProtocolQoderChat}},
			auto:     protocol.ProtocolQoderChat,
			native:   false,
		},
	}
	for _, tc := range candidates {
		t.Run(tc.name, func(t *testing.T) {
			target, ok := ResolveRoute(tc.provider, protocol.ProtocolGeminiGenerateContent, nil)
			require.True(t, ok)
			require.Equal(t, tc.auto, target)

			_, ok = ResolveRoute(tc.provider, protocol.ProtocolGeminiGenerateContent, map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent: {}})
			require.Equal(t, tc.native, ok)
		})
	}

	openaiCandidate := ProviderProtocols{
		Platform: PlatformOpenAI,
		Type:     ProviderTypeAPIKey,
		Enabled:  []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions},
	}
	customOrder := map[protocol.ProtocolID][]protocol.ProtocolID{
		protocol.ProtocolGeminiGenerateContent: {protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIResponses},
	}
	target, ok := ResolveRoute(openaiCandidate, protocol.ProtocolGeminiGenerateContent, customOrder)
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolOpenAIChatCompletions, target)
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
		for _, images := range []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits} {
			intent := protocol.ImageIntent{Explicit: true, Edit: images == protocol.ProtocolImagesEdits, Count: 1}
			for _, source := range []protocol.ProtocolID{images, protocol.ProtocolGeminiGenerateContent} {
				t.Run(provider.Platform+"/"+provider.Type+"/"+string(images)+"/"+string(source), func(t *testing.T) {
					want := images
					switch {
					case provider.Platform == PlatformGemini:
						want = protocol.ProtocolGeminiGenerateContent
					case provider.Platform == PlatformOpenAI && provider.Type == ProviderTypeOAuth:
						want = protocol.ProtocolOpenAIResponses
					}
					got, ok := ResolveRouteForIntent(provider, source, nil, intent)
					require.True(t, ok)
					require.Equal(t, want, got)
					_, ok = ResolveRouteForIntent(provider, source, map[protocol.ProtocolID][]protocol.ProtocolID{source: {}}, intent)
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
	gemini := ProviderProtocols{Platform: PlatformGemini, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}
	openAI := ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits, protocol.ProtocolOpenAIResponses}}
	for _, intent := range []protocol.ImageIntent{{Mask: true}, {GIF: true}, {Remote: true}, {Preview: true}, {Count: 2}} {
		intent.Explicit = true
		_, ok := ResolveRouteForIntent(gemini, protocol.ProtocolImagesEdits, nil, intent)
		require.False(t, ok)
		_, ok = ResolveRouteForIntent(openAI, protocol.ProtocolGeminiGenerateContent, nil, intent)
		require.False(t, ok)
	}
	ordered := map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent: {protocol.ProtocolImagesEdits, protocol.ProtocolOpenAIResponses, protocol.ProtocolImagesGenerations}}
	got, ok := ResolveRoute(openAI, protocol.ProtocolGeminiGenerateContent, ordered)
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolOpenAIResponses, got)
	got, ok = ResolveRouteForIntent(openAI, protocol.ProtocolGeminiGenerateContent, ordered, protocol.ImageIntent{Explicit: true})
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolImagesGenerations, got)
}

// TestImageEntryIsolation rejects cross-entry fallthrough when an administrator
// allows only the opposite image operation or the candidate only enables text.
func TestImageEntryIsolation(t *testing.T) {
	entry := protocol.ProtocolGeminiGenerateContent
	openAI := ProviderProtocols{Platform: PlatformOpenAI, Type: ProviderTypeAPIKey, Enabled: NativeProtocolOptions(PlatformOpenAI, ProviderTypeAPIKey, "")}
	generate := protocol.ImageIntent{Explicit: true}
	edit := protocol.ImageIntent{Explicit: true, Edit: true, References: 1}
	fallbacks := map[protocol.ProtocolID][]protocol.ProtocolID{entry: {protocol.ProtocolImagesGenerations, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}, protocol.ProtocolImagesEdits: {protocol.ProtocolGeminiGenerateContent}}
	_, ok := ResolveRouteForIntent(openAI, entry, fallbacks, edit)
	require.False(t, ok)
	fallbacks[entry] = []protocol.ProtocolID{protocol.ProtocolImagesEdits}
	_, ok = ResolveRouteForIntent(openAI, entry, fallbacks, generate)
	require.False(t, ok)
	openAI.Enabled = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}
	_, ok = ResolveRouteForIntent(openAI, entry, nil, generate)
	require.False(t, ok)
	gemini := ProviderProtocols{Platform: PlatformGemini, Type: ProviderTypeAPIKey, Enabled: []protocol.ProtocolID{entry}}
	fallbacks[protocol.ProtocolImagesGenerations] = []protocol.ProtocolID{}
	_, ok = ResolveRouteForIntent(gemini, protocol.ProtocolImagesGenerations, fallbacks, generate)
	require.False(t, ok)
	_, ok = ResolveRouteForIntent(gemini, protocol.ProtocolImagesEdits, fallbacks, edit)
	require.True(t, ok)
}
