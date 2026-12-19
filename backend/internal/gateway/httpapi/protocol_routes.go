package httpapi

import (
	"net/http"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// protocol_routes.go maps extended gateway routes to protocol admission and
// display metadata.
// Extended gateway routes share admission metadata with the protocol display
// catalogue. Matching checks methods and complete prefix segments, while core
// text entries and upstream-only entries can carry display information without
// extended routes; those entries are gated by their dedicated handlers.

// protocolEndpoints combines display-only entries with normalized extended
// route metadata; ProtocolEndpoints clones it for catalogue consumers.
var protocolEndpoints = []ProtocolEndpoint{
	{ID: protocol.ProtocolAnthropicMessages, Endpoint: "POST /v1/messages"},
	{ID: protocol.ProtocolOpenAIResponses, Endpoint: "POST /v1/responses"},
	{ID: protocol.ProtocolOpenAIChatCompletions, Endpoint: "POST /v1/chat/completions"},
	{ID: protocol.ProtocolGeminiGenerateContent, Endpoint: "POST /v1beta/models/{model}:generateContent / :streamGenerateContent"},
	httpProtocol(protocol.ProtocolSystemOne, ProtocolRoute{Method: http.MethodPost, Path: "/systemone"}),
	httpProtocol(protocol.ProtocolEmbeddings, ProtocolRoute{Method: http.MethodPost, Path: "/embeddings"}),
	httpProtocol(protocol.ProtocolImagesGenerations, ProtocolRoute{Method: http.MethodPost, Path: "/images/generations"}),
	httpProtocol(protocol.ProtocolImagesEdits, ProtocolRoute{Method: http.MethodPost, Path: "/images/edits"}),
	httpProtocol(protocol.ProtocolVideosGenerations, ProtocolRoute{Method: http.MethodPost, Path: "/videos/generations"}, ProtocolRoute{Method: http.MethodPost, Path: "/videos"}),
	httpProtocol(protocol.ProtocolVideosEdits, ProtocolRoute{Method: http.MethodPost, Path: "/videos/edits"}),
	httpProtocol(protocol.ProtocolVideosExtensions, ProtocolRoute{Method: http.MethodPost, Path: "/videos/extensions"}),
	httpProtocol(protocol.ProtocolTTS, ProtocolRoute{Method: http.MethodPost, Path: "/tts"}),
	httpProtocol(protocol.ProtocolSTT, ProtocolRoute{Method: http.MethodPost, Path: "/stt"}),
	httpProtocol(protocol.ProtocolCustomVoices, ProtocolRoute{Path: "/custom-voices", Prefix: true}),
	httpProtocol(protocol.ProtocolVoiceRealtime, ProtocolRoute{Method: http.MethodGet, Path: "/realtime", WebSocket: true}),
	httpProtocol(protocol.ProtocolResponsesWebSocket, ProtocolRoute{Method: http.MethodGet, Path: "/responses", WebSocket: true}),
	httpProtocol(protocol.ProtocolResponsesCompact, ProtocolRoute{Method: http.MethodPost, Path: "/responses/compact"}),
	httpProtocol(protocol.ProtocolAlphaSearch, ProtocolRoute{Method: http.MethodPost, Path: "/alpha/search"}),
	httpProtocol(protocol.ProtocolDeepSeekSearch, ProtocolRoute{Method: http.MethodPost, Path: "/tools/search"}),
	httpProtocol(protocol.ProtocolDeepSeekFetch, ProtocolRoute{Method: http.MethodPost, Path: "/tools/fetch"}),
	httpProtocol(protocol.ProtocolDeepSeekOCR, ProtocolRoute{Method: http.MethodPost, Path: "/tools/ocr"}),
	httpProtocol(protocol.ProtocolDeepSeekTTS, ProtocolRoute{Method: http.MethodPost, Path: "/tools/tts"}),
	httpProtocol(protocol.ProtocolDeepSeekASR, ProtocolRoute{Method: http.MethodPost, Path: "/tools/asr"}),
	httpProtocol(protocol.ProtocolWebSearch, ProtocolRoute{Method: http.MethodPost, Path: "/web_search"}),
	httpProtocol(protocol.ProtocolXSearch, ProtocolRoute{Method: http.MethodPost, Path: "/x_search"}),
	{ID: protocol.ProtocolQoderChat, Endpoint: "agent_chat_generation (SSE)"},
}

// ProtocolRoute describes a normalized endpoint subject to group admission; routing removes alias prefixes.
type ProtocolRoute struct {
	// Method constrains route matching when nonempty; an empty method admits
	// every HTTP method for this route before resource ownership checks.
	Method string
	Path   string // normalized endpoint path
	Prefix bool   // slash-segment child matching enabled
	// WebSocket adds the display annotation in httpProtocol. ProtocolForRoute
	// matches method and path, leaving upgrade validation to the endpoint handler.
	WebSocket bool
}

// ProtocolEndpoint holds the shared HTTP display and admission metadata.
type ProtocolEndpoint struct {
	ID       protocol.ProtocolID // shared protocol identifier
	Endpoint string              // displayed method and endpoint
	// Routes supplies normalized extended admission paths. Nil routes keep this
	// entry available for display while dedicated text or upstream handling
	// supplies its separate behavior.
	Routes []ProtocolRoute
}

// httpProtocol builds display text and route metadata from one primary route
// plus aliases. The display uses the /v1 prefix and optional method and
// WebSocket annotation; matching retains normalized route paths for admission.
func httpProtocol(id protocol.ProtocolID, primary ProtocolRoute, aliases ...ProtocolRoute) ProtocolEndpoint {
	endpoint := "/v1" + primary.Path
	if primary.Method != "" {
		endpoint = primary.Method + " " + endpoint
	}
	if primary.WebSocket {
		endpoint += " (WebSocket)"
	}
	return ProtocolEndpoint{ID: id, Endpoint: endpoint, Routes: append([]ProtocolRoute{primary}, aliases...)}
}

// ProtocolForRoute matches supplied method and normalized path against extended
// route metadata. Empty route methods accept every method, and prefixes require
// a slash-separated child path. Entries with no Routes do not match; callers
// normalize aliases and apply separate text protocol gates.
func ProtocolForRoute(method, path string) (protocol.ProtocolID, bool) {
	for _, protocol := range protocolEndpoints {
		for _, route := range protocol.Routes {
			if route.Method != "" && route.Method != method {
				continue
			}
			if path == route.Path || (route.Prefix && strings.HasPrefix(path, route.Path+"/")) {
				return protocol.ID, true
			}
		}
	}
	return "", false
}

// ProtocolEndpoints returns a copied catalogue with independently cloned route
// slices. Callers may edit the returned entries and routes; source admission
// metadata remains unchanged, while immutable strings and scalar route fields
// copy by value.
func ProtocolEndpoints() []ProtocolEndpoint {
	out := slices.Clone(protocolEndpoints)
	for i := range out {
		out[i].Routes = slices.Clone(out[i].Routes)
	}
	return out
}
