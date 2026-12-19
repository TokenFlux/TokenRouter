package routing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// requestable_test.go checks catalog-driven client protocol filtering,
// fail-closed handling of unknown protocols, and route deduplication in
// catalogueRoutes.

func TestModelSupportsClientProtocol_CatalogDrivenAndFailClosed(t *testing.T) {
	t.Parallel()

	textOut := []string{"text"}
	imageOut := []string{"image"}
	videoOut := []string{"video"}
	audioOut := []string{"audio"}

	chatAttrs := modelcatalog.Attributes{Operation: "chat", OutputModalities: &textOut}
	embedAttrs := modelcatalog.Attributes{Operation: "embedding", OutputModalities: &textOut}
	videoAttrs := modelcatalog.Attributes{
		Operation:        "video",
		OutputModalities: &videoOut,
		Media:            &modelcatalog.MediaCapabilities{VideoOperations: []string{"generate", "edit"}},
	}
	ttsAttrs := modelcatalog.Attributes{Operation: "speech", OutputModalities: &audioOut}
	sttAttrs := modelcatalog.Attributes{Operation: "transcription", OutputModalities: &textOut}
	realtimeAttrs := modelcatalog.Attributes{Operation: "realtime", OutputModalities: &audioOut}
	imageAttrs := modelcatalog.Attributes{Operation: "image", OutputModalities: &imageOut}

	cases := []struct {
		name     string
		platform string
		model    string
		proto    capability.ProtocolID
		attrs    modelcatalog.Attributes
		want     bool
	}{
		{"non-openai embedding accepted", capability.PlatformGemini, "gemini-embedding-001", capability.ProtocolEmbeddings, embedAttrs, true},
		{"embedding rejected on chat", capability.PlatformOpenAI, "text-embedding-3-small", capability.ProtocolOpenAIChatCompletions, embedAttrs, false},
		{"chat rejected on embeddings", capability.PlatformOpenAI, "gpt-5.4", capability.ProtocolEmbeddings, chatAttrs, false},
		{"prefix-only unknown rejected on embeddings", capability.PlatformOpenAI, "text-embedding-custom", capability.ProtocolEmbeddings, modelcatalog.Attributes{}, false},
		{"chat rejected on video", capability.PlatformGrok, "grok-4", capability.ProtocolVideosGenerations, chatAttrs, false},
		{"chat rejected on tts", capability.PlatformGrok, "grok-4", capability.ProtocolTTS, chatAttrs, false},
		{"chat rejected on stt", capability.PlatformGrok, "grok-4", capability.ProtocolSTT, chatAttrs, false},
		{"chat rejected on realtime", capability.PlatformGrok, "grok-4", capability.ProtocolVoiceRealtime, chatAttrs, false},
		{"chat rejected on custom voices", capability.PlatformGrok, "grok-4", capability.ProtocolCustomVoices, chatAttrs, false},
		{"chat rejected on web search", capability.PlatformGrok, "grok-4", capability.ProtocolWebSearch, chatAttrs, false},
		{"video generate allowed", capability.PlatformGrok, "grok-imagine-video", capability.ProtocolVideosGenerations, videoAttrs, true},
		{"video edit allowed", capability.PlatformGrok, "grok-imagine-video", capability.ProtocolVideosEdits, videoAttrs, true},
		{"video extend rejected when undeclared", capability.PlatformGrok, "grok-imagine-video", capability.ProtocolVideosExtensions, videoAttrs, false},
		{"video rejected on chat", capability.PlatformGrok, "grok-imagine-video", capability.ProtocolOpenAIChatCompletions, videoAttrs, false},
		{"tts allowed", capability.PlatformGrok, "grok-tts", capability.ProtocolTTS, ttsAttrs, true},
		{"stt allowed", capability.PlatformGrok, "grok-voice-transcribe-2.0", capability.ProtocolSTT, sttAttrs, true},
		{"realtime allowed", capability.PlatformGrok, "grok-voice-3.0", capability.ProtocolVoiceRealtime, realtimeAttrs, true},
		{"image-only rejected on grok responses", capability.PlatformGrok, "grok-imagine-image", capability.ProtocolOpenAIResponses, imageAttrs, false},
		{"image-only allowed on openai responses", capability.PlatformOpenAI, "gpt-image-2", capability.ProtocolOpenAIResponses, imageAttrs, true},
		{"unknown model allowed on chat", capability.PlatformOpenAI, "custom-chat", capability.ProtocolOpenAIChatCompletions, modelcatalog.Attributes{}, true},
		{"unknown protocol fails closed", capability.PlatformOpenAI, "gpt-5.4", capability.ProtocolID("future_unknown_protocol"), chatAttrs, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := modelrules.Target{
				Platform:       tc.platform,
				Model:          tc.model,
				ClientProtocol: string(tc.proto),
			}
			require.Equal(t, tc.want, modelSupportsClientProtocol(target, tc.attrs))
		})
	}
}

func TestCatalogueRoutes_DoesNotDuplicateTargetsAcrossImageIntents(t *testing.T) {
	t.Parallel()

	provider := capability.ProviderProtocols{
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeOAuth,
		Enabled:  []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
	}
	policy := &GroupPolicyView{
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent},
		ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{
			protocol.ProtocolGeminiGenerateContent: {
				protocol.ProtocolImagesGenerations,
				protocol.ProtocolOpenAIResponses,
			},
		},
	}
	routes := catalogueRoutes(provider, policy, capability.ClaudeCodeRestriction{})
	require.Equal(t, []catalogueRoute{
		{source: protocol.ProtocolGeminiGenerateContent, target: protocol.ProtocolOpenAIResponses},
	}, routes)
}
