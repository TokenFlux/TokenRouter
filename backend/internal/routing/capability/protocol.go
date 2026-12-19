package capability

import (
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// protocol.go defines the protocol catalogue and computes native options and
// conversion targets.
// Client entry protocols and provider upstream protocols share stable
// identifiers, but their permitted uses differ. Catalogue entries mark
// dedicated upstream operations separately so group admission can expose public
// entries while native provider selections include Qoder execution.
//
// Platform adapter ranges determine the conversions available for each client
// source. Provider type and OpenAI authentication mode then narrow native
// options and special conversion cases; an enabled declaration alone cannot
// override those restrictions. Automatic fallback order combines the
// implemented platform targets deterministically, while callers can supply
// their own permitted ordering. Catalogue reads copy platform slices so
// administrative consumers can edit returned descriptions independently.

// protocolCatalog retains the ordered protocol descriptors used by group
// validation, native option ordering, and administrative capability queries.
var protocolCatalog = buildProtocolCatalog()

// Protocol describes one stable protocol identifier and its client adapter
// range.
// @project-doc docs/interfaces/protocol_capabilities.md#protocol_catalog
type Protocol struct {
	ID   protocol.ProtocolID `json:"id"`   // stable persisted protocol identifier
	Name string              `json:"name"` // administrative protocol display name
	// UpstreamOnly excludes dedicated execution protocols from
	// canonicalGroupClientProtocols. Provider-native option selection can still
	// include them for platform-specific upstream exchanges.
	UpstreamOnly bool     `json:"upstream_only"`
	Platforms    []string `json:"platforms"` // platforms with corresponding adapters
}

// buildProtocolCatalog returns ordered protocol descriptors with their platform
// adapter ranges. Dedicated upstream entries are marked upstream-only so they
// remain outside group client admission choices.
func buildProtocolCatalog() []Protocol {
	all := []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok, PlatformQoder, PlatformKimi, PlatformZhipu, PlatformDeepseek, PlatformMinimax, PlatformOpenCode}
	openai := []string{PlatformOpenAI}
	grok := []string{PlatformGrok}
	both := []string{PlatformOpenAI, PlatformGrok}
	images := []string{PlatformOpenAI, PlatformGrok, PlatformGemini}
	return []Protocol{
		{ID: protocol.ProtocolAnthropicMessages, Name: "Anthropic Messages", Platforms: all},
		{ID: protocol.ProtocolOpenAIResponses, Name: "OpenAI Responses", Platforms: all},
		{ID: protocol.ProtocolOpenAIChatCompletions, Name: "Chat Completions", Platforms: all},
		{ID: protocol.ProtocolGeminiGenerateContent, Name: "Gemini GenerateContent", Platforms: all},
		{ID: protocol.ProtocolSystemOne, Name: "SystemOne", Platforms: []string{PlatformJev, PlatformOpenCode}},
		{ID: protocol.ProtocolEmbeddings, Name: "Embeddings", Platforms: openai},
		{ID: protocol.ProtocolImagesGenerations, Name: "Images Generations", Platforms: images},
		{ID: protocol.ProtocolImagesEdits, Name: "Images Edits", Platforms: images},
		{ID: protocol.ProtocolVideosGenerations, Name: "Video Generations", Platforms: grok},
		{ID: protocol.ProtocolVideosEdits, Name: "Video Edits", Platforms: grok},
		{ID: protocol.ProtocolVideosExtensions, Name: "Video Extensions", Platforms: grok},
		{ID: protocol.ProtocolTTS, Name: "TTS", Platforms: grok},
		{ID: protocol.ProtocolSTT, Name: "STT", Platforms: grok},
		{ID: protocol.ProtocolCustomVoices, Name: "Custom Voices", Platforms: grok},
		{ID: protocol.ProtocolVoiceRealtime, Name: "Voice Realtime", Platforms: grok},
		{ID: protocol.ProtocolResponsesWebSocket, Name: "Responses WebSocket", Platforms: both},
		{ID: protocol.ProtocolResponsesCompact, Name: "Responses Compact", Platforms: both},
		{ID: protocol.ProtocolAlphaSearch, Name: "Alpha Search", Platforms: []string{PlatformOpenAI, PlatformDeepseek}},
		{ID: protocol.ProtocolDeepSeekSearch, Name: "DeepSeek Search", Platforms: []string{PlatformDeepseek}},
		{ID: protocol.ProtocolDeepSeekFetch, Name: "DeepSeek Fetch", Platforms: []string{PlatformDeepseek}},
		{ID: protocol.ProtocolDeepSeekOCR, Name: "DeepSeek OCR", Platforms: []string{PlatformDeepseek}},
		{ID: protocol.ProtocolDeepSeekTTS, Name: "DeepSeek TTS", Platforms: []string{PlatformDeepseek}},
		{ID: protocol.ProtocolDeepSeekASR, Name: "DeepSeek ASR", Platforms: []string{PlatformDeepseek}},
		{ID: protocol.ProtocolWebSearch, Name: "Web Search", Platforms: grok},
		{ID: protocol.ProtocolXSearch, Name: "X Search", Platforms: grok},
		{ID: protocol.ProtocolQoderChat, Name: "Qoder Chat", Platforms: []string{PlatformQoder}, UpstreamOnly: true},
	}
}

// NativeProtocolOptions returns a new catalogue-ordered list supported by a
// platform, provider type, and OpenAI authentication mode. Unsupported
// combinations produce an allocated empty list; enabled provider selections are
// applied separately.
func NativeProtocolOptions(platform, providerType, authMode string) []protocol.ProtocolID {
	var selected []protocol.ProtocolID
	switch platform {
	case PlatformOpenCode:
		if providerType == ProviderTypeAPIKey {
			selected = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent, protocol.ProtocolSystemOne}
		}
	case PlatformJev:
		if providerType == ProviderTypeAPIKey {
			selected = []protocol.ProtocolID{protocol.ProtocolSystemOne}
		}
	case PlatformAnthropic:
		if slices.Contains([]string{ProviderTypeOAuth, ProviderTypeSetupToken, ProviderTypeAPIKey, ProviderTypeBedrock, ProviderTypeServiceAccount}, providerType) {
			selected = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}
		}
	case PlatformOpenAI:
		switch providerType {
		case ProviderTypeAPIKey:
			selected = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolEmbeddings, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits, protocol.ProtocolResponsesWebSocket, protocol.ProtocolResponsesCompact, protocol.ProtocolAlphaSearch}
		case ProviderTypeOAuth:
			selected = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket, protocol.ProtocolResponsesCompact}
			if authMode != "personalAccessToken" {
				selected = append(selected, protocol.ProtocolAlphaSearch)
			}
		}
	case PlatformKimi, PlatformMinimax:
		if providerType == ProviderTypeAPIKey {
			selected = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolOpenAIResponses}
		}
	case PlatformDeepseek:
		if providerType == ProviderTypeAPIKey {
			selected = []protocol.ProtocolID{
				protocol.ProtocolAnthropicMessages,
				protocol.ProtocolOpenAIChatCompletions,
				protocol.ProtocolOpenAIResponses,
				protocol.ProtocolAlphaSearch,
				protocol.ProtocolDeepSeekSearch,
				protocol.ProtocolDeepSeekFetch,
				protocol.ProtocolDeepSeekOCR,
				protocol.ProtocolDeepSeekTTS,
				protocol.ProtocolDeepSeekASR,
			}
		}
	case PlatformZhipu:
		if providerType == ProviderTypeAPIKey {
			selected = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions}
		}
	case PlatformGemini:
		if slices.Contains([]string{ProviderTypeOAuth, ProviderTypeAPIKey, ProviderTypeServiceAccount}, providerType) {
			selected = []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}
		}
	case PlatformAntigravity:
		if providerType == ProviderTypeOAuth {
			selected = []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}
		}
	case PlatformQoder:
		if providerType == ProviderTypeCosy {
			selected = []protocol.ProtocolID{protocol.ProtocolQoderChat}
		}
	case PlatformGrok:
		if providerType == ProviderTypeAPIKey || providerType == ProviderTypeOAuth {
			selected = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits, protocol.ProtocolVideosGenerations, protocol.ProtocolVideosEdits, protocol.ProtocolVideosExtensions, protocol.ProtocolTTS, protocol.ProtocolSTT, protocol.ProtocolCustomVoices, protocol.ProtocolVoiceRealtime}
		}
	}
	out := []protocol.ProtocolID{}
	for _, protocol := range protocolCatalog {
		if slices.Contains(selected, protocol.ID) {
			out = append(out, protocol.ID)
		}
	}
	return out
}

// ProtocolFallbackTargets returns implemented single-step target choices for a
// platform and client source. It excludes the source itself and returns an
// allocated empty list when the platform has no corresponding client adapter.
func ProtocolFallbackTargets(platform string, source protocol.ProtocolID) []protocol.ProtocolID {
	if !platformSupportsClientProtocol(platform, source) {
		return []protocol.ProtocolID{}
	}
	var targets []protocol.ProtocolID
	switch source {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent:
		switch platform {
		case PlatformAnthropic:
			targets = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}
		case PlatformOpenAI, PlatformGrok:
			targets = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}
			if source == protocol.ProtocolGeminiGenerateContent {
				targets = append(targets, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits)
			}
		case PlatformOpenCode:
			targets = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent}
		case PlatformKimi, PlatformDeepseek, PlatformMinimax:
			targets = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions}
		case PlatformZhipu:
			targets = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIChatCompletions}
		case PlatformGemini, PlatformAntigravity:
			targets = []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}
		case PlatformQoder:
			targets = []protocol.ProtocolID{protocol.ProtocolQoderChat}
		}
	case protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits:
		switch platform {
		case PlatformOpenAI:
			targets = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}
		case PlatformGemini:
			targets = []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}
		}
	case protocol.ProtocolResponsesWebSocket, protocol.ProtocolWebSearch, protocol.ProtocolXSearch:
		targets = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}
	case protocol.ProtocolAlphaSearch:
		if platform == PlatformOpenAI {
			targets = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}
		}
	case protocol.ProtocolResponsesCompact:
		if platform == PlatformGrok {
			targets = []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}
		}
	}
	out := []protocol.ProtocolID{}
	for _, target := range targets {
		if target != source {
			out = append(out, target)
		}
	}
	return out
}

// SupportsProtocolConversion reports whether the supplied platform,
// authentication, source, and target have an implemented conversion. OAuth
// images and PAT Alpha Search have dedicated authentication checks; other
// targets require native-option support.
func SupportsProtocolConversion(platform, providerType, authMode string, source, target protocol.ProtocolID) bool {
	if !slices.Contains(ProtocolFallbackTargets(platform, source), target) {
		return false
	}
	// OAuth image requests execute through Responses; API-key image selections use
	// their native image endpoints, so this conversion is reserved for OAuth.
	if (source == protocol.ProtocolImagesGenerations || source == protocol.ProtocolImagesEdits) && target == protocol.ProtocolOpenAIResponses {
		return platform == PlatformOpenAI && providerType == ProviderTypeOAuth
	}
	// PAT lacks the native Alpha Search option and uses its hosted-search
	// Responses path. Other authentication modes do not acquire that conversion
	// here.
	if source == protocol.ProtocolAlphaSearch {
		return platform == PlatformOpenAI && providerType == ProviderTypeOAuth && authMode == "personalAccessToken"
	}
	return slices.Contains(NativeProtocolOptions(platform, providerType, authMode), target)
}

// ProtocolCatalog copies the descriptor slice and every Platforms slice for
// caller mutation. Strings and identifiers retain their values, and changes to
// the returned platform lists leave the retained catalogue unchanged.
func ProtocolCatalog() []Protocol {
	out := slices.Clone(protocolCatalog)
	for i := range out {
		out[i].Platforms = slices.Clone(out[i].Platforms)
	}
	return out
}

// platformSupportsClientProtocol reports whether a catalogue entry lists the
// supplied platform as an adapter. UpstreamOnly is not considered here; callers
// select the appropriate client source before checking.
func platformSupportsClientProtocol(platform string, source protocol.ProtocolID) bool {
	for _, entry := range protocolCatalog {
		if entry.ID == source {
			return slices.Contains(entry.Platforms, platform)
		}
	}
	return false
}

// AutomaticProtocolFallbackTargets returns unique conversion targets in a
// deterministic traversal derived from ProviderPlatforms with OpenAI ordered
// first. First appearance determines target order, giving automatic mixed-group
// resolution a stable sequence across repeated catalogue queries.
func AutomaticProtocolFallbackTargets(source protocol.ProtocolID) []protocol.ProtocolID {
	platforms := make([]string, 0, len(ProviderPlatforms()))
	platforms = append(platforms, PlatformOpenAI)
	for _, platform := range ProviderPlatforms() {
		if platform != PlatformOpenAI {
			platforms = append(platforms, platform)
		}
	}
	targets := []protocol.ProtocolID{}
	for _, platform := range platforms {
		for _, target := range ProtocolFallbackTargets(platform, source) {
			if !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
		}
	}
	return targets
}
