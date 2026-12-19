package httpapi

import (
	"cmp"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	providererrors "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// endpoint.go normalizes inbound endpoint labels and resolves the upstream
// endpoint reported for each request.
// Endpoint observations distinguish a client route from the protocol path
// eventually used by a selected provider. Canonical inbound labels collapse
// aliases and resource details, but retain Compact and input-token identities
// that would be lost if every Responses path were labeled as its root.
//
// Upstream inference combines that inbound label with provider platform and the
// raw Responses suffix. Explicit runtime endpoint records take precedence when
// execution chose another protocol, including failures that return no result.
// Middleware uses the actual request URL before Gin's wildcard template and
// publishes the normalized label for authentication and later Ops consumers.

// Canonical endpoint values label inbound protocol families and inferred upstream
// paths, allowing request observations to use the same spelling across aliases.
const (
	// Protocol labels below distinguish generation, auxiliary counts, media operations,
	// and model families while normalization applies each path family's matching rules.

	EndpointMessages             = "/v1/messages"               // Messages inference endpoint
	EndpointChatCompletions      = "/v1/chat/completions"       // Chat inference endpoint
	EndpointSystemOne            = "/v1/systemone"              // SystemOne decision endpoint
	EndpointEmbeddings           = "/v1/embeddings"             // vector embedding endpoint
	EndpointAlphaSearch          = "/v1/alpha/search"           // Alpha search endpoint
	EndpointDeepSeekSearch       = "/v1/tools/search"           // DeepSeek standalone search endpoint
	EndpointDeepSeekFetch        = "/v1/tools/fetch"            // DeepSeek standalone fetch endpoint
	EndpointDeepSeekOCR          = "/v1/tools/ocr"              // DeepSeek standalone OCR endpoint
	EndpointDeepSeekTTS          = "/v1/tools/tts"              // DeepSeek standalone TTS endpoint
	EndpointDeepSeekASR          = "/v1/tools/asr"              // DeepSeek standalone ASR endpoint
	EndpointResponses            = "/v1/responses"              // Responses inference endpoint
	EndpointResponsesInputTokens = "/v1/responses/input_tokens" // Responses token preflight
	EndpointResponsesCompact     = "/v1/responses/compact"      // legacy compaction endpoint
	EndpointImagesGenerations    = "/v1/images/generations"     // image generation endpoint
	EndpointImagesEdits          = "/v1/images/edits"           // image editing endpoint
	EndpointVideosGenerations    = "/v1/videos/generations"     // video generation endpoint
	EndpointVideosEdits          = "/v1/videos/edits"           // video editing endpoint
	EndpointVideosExtensions     = "/v1/videos/extensions"      // video extension endpoint
	EndpointVideos               = "/v1/videos"                 // video resource operations
	EndpointTTS                  = "/v1/tts"                    // speech synthesis endpoint
	EndpointSTT                  = "/v1/stt"                    // speech transcription endpoint
	EndpointCustomVoices         = "/v1/custom-voices"          // custom voice resource endpoint
	EndpointRealtime             = "/v1/realtime"               // realtime voice WebSocket endpoint
	EndpointWebSearch            = "/v1/web_search"             // Web search endpoint
	EndpointXSearch              = "/v1/x_search"               // X search endpoint
	EndpointGeminiModels         = "/v1beta/models"             // Gemini model family

	// EndpointAntigravityGenerateContent is Antigravity's native streaming generation endpoint.
	EndpointAntigravityGenerateContent = "/v1internal:streamGenerateContent"

	// Endpoint context keys retain the canonical inbound observation and a chosen
	// upstream attempt path; a nonempty actual path overrides platform-based inference.
	ctxKeyInboundEndpoint        = "_gateway_inbound_endpoint"         // normalized client endpoint
	ctxKeyActualUpstreamEndpoint = "_gateway_actual_upstream_endpoint" // actual attempt endpoint
)

// inboundEndpointRules orders core and protocol_routes.go entries by descending
// root length so specific subpaths (such as /responses/compact and
// /videos/generations) match before their parent roots.
var inboundEndpointRules = buildInboundEndpointRules()

// inboundEndpointRule maps a prefix-stripped route root to its canonical label.
type inboundEndpointRule struct {
	root      string
	canonical string
}

// buildInboundEndpointRules merges core gateway roots with extended routes from
// protocolEndpoints, deduplicating by root and sorting longest-first.
func buildInboundEndpointRules() []inboundEndpointRule {
	rules := []inboundEndpointRule{
		{root: "/messages", canonical: EndpointMessages},
		{root: "/chat/completions", canonical: EndpointChatCompletions},
		{root: "/responses/input_tokens", canonical: EndpointResponsesInputTokens},
		{root: "/responses/compact", canonical: EndpointResponsesCompact},
		{root: "/responses", canonical: EndpointResponses},
		{root: "/v1beta/models", canonical: EndpointGeminiModels},
		{root: "/videos", canonical: EndpointVideos},
	}
	seen := make(map[string]struct{}, len(rules)+len(protocolEndpoints))
	for _, rule := range rules {
		seen[rule.root] = struct{}{}
	}
	for _, entry := range protocolEndpoints {
		for _, route := range entry.Routes {
			if _, exists := seen[route.Path]; exists {
				continue
			}
			seen[route.Path] = struct{}{}
			rules = append(rules, inboundEndpointRule{
				root:      route.Path,
				canonical: "/v1" + route.Path,
			})
		}
	}
	slices.SortFunc(rules, func(a, b inboundEndpointRule) int {
		if d := cmp.Compare(len(b.root), len(a.root)); d != 0 {
			return d
		}
		return cmp.Compare(a.root, b.root)
	})
	return rules
}

// stripGatewayRoutePrefix removes leading /antigravity (when enabled),
// /backend-api/codex, and /v1 segments when followed by a slash.
func stripGatewayRoutePrefix(path string, stripAntigravity bool) string {
	if stripAntigravity && strings.HasPrefix(path, "/antigravity/") {
		path = strings.TrimPrefix(path, "/antigravity")
	}
	for _, prefix := range []string{"/backend-api/codex", "/v1"} {
		if strings.HasPrefix(path, prefix+"/") {
			path = strings.TrimPrefix(path, prefix)
		}
	}
	return path
}

// IsRealtimeEndpoint reports whether path matches the Grok Realtime endpoint
// (/v1/realtime or /realtime) after trimming whitespace and trailing slashes.
func IsRealtimeEndpoint(path string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(path), "/")
	return trimmed == EndpointRealtime || trimmed == "/realtime"
}

// NormalizeInboundEndpoint maps a raw request path (which may carry
// /antigravity, /backend-api/codex, or /v1 prefixes, or omit the /v1 prefix)
// to its canonical form using core endpoints and protocolEndpoints.
//
//	"/antigravity/v1/messages"                     → "/v1/messages"
//	"/chat/completions"                            → "/v1/chat/completions"
//	"/embeddings"                                  → "/v1/embeddings"
//	"/videos"                                      → "/v1/videos"
//	"/v1/responses/compact/detail"                 → "/v1/responses/compact"
//	"/backend-api/codex/responses/input_tokens"    → "/v1/responses/input_tokens"
//	"/v1beta/models/gemini:generateContent"        → "/v1beta/models"
//
// Matching is root-anchored after prefix stripping and longest-first, so
// specific subpaths retain their own label while unknown prefixes (such as
// /foo/responses) return the whitespace-trimmed input unchanged.
func NormalizeInboundEndpoint(path string) string {
	path = strings.TrimSpace(path)
	trimmed := strings.TrimRight(path, "/")
	if trimmed == "" {
		return path
	}
	stripped := stripGatewayRoutePrefix(trimmed, true)
	for _, rule := range inboundEndpointRules {
		if isBareOrSubpathOf(stripped, rule.root) {
			return rule.canonical
		}
	}
	return path
}

// isBareOrSubpathOf reports whether path equals root or lies below root.
// Root-anchored matching excludes identical names nested under unrelated prefixes.
// Inputs are compared as supplied; callers pass normalized paths and nonempty
// roots when they need the alias matching used by endpoint observation.
func isBareOrSubpathOf(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+"/")
}

// DeriveUpstreamEndpoint derives an upstream endpoint from the provider platform and canonical inbound endpoint.
//
// OpenAI and Grok default to Responses and retain subpaths such as /compact.
// Grok Chat execution can override this estimate with its actual endpoint. Media,
// embeddings, and search keep their endpoints. Anthropic uses Messages; Gemini
// uses /v1beta/models. Antigravity chooses between them from the inbound endpoint.
//
// For Responses families, a raw suffix preserves resource detail that canonical
// inbound labeling intentionally collapsed. When no raw suffix exists, a Compact
// inbound label still retains compaction identity. Unknown platforms return the
// trimmed inbound label. This is an observation estimate; execution can publish
// its actual protocol through the runtime override read by GetUpstreamEndpoint.
func DeriveUpstreamEndpoint(inbound, rawRequestPath, platform string) string {
	inbound = strings.TrimSpace(inbound)

	switch platform {
	case capability.PlatformOpenAI, capability.PlatformGrok:
		switch inbound {
		case EndpointSystemOne, EndpointEmbeddings, EndpointAlphaSearch,
			EndpointDeepSeekSearch, EndpointDeepSeekFetch, EndpointDeepSeekOCR,
			EndpointDeepSeekTTS, EndpointDeepSeekASR, EndpointResponsesInputTokens,
			EndpointImagesGenerations, EndpointImagesEdits,
			EndpointVideosGenerations, EndpointVideosEdits, EndpointVideosExtensions, EndpointVideos,
			EndpointTTS, EndpointSTT, EndpointCustomVoices, EndpointRealtime,
			EndpointWebSearch, EndpointXSearch:
			return inbound
		}
		// Other OpenAI and Grok requests default to the Responses observation.
		// Retain subresource suffixes such as /compact or /compact/detail so the
		// inferred observation keeps the selected resource after inbound labeling collapsed its detail.
		if suffix := responsesSubpathSuffix(rawRequestPath); suffix != "" {
			return EndpointResponses + suffix
		}
		// When the raw path has no suffix, retain a canonical Compact inbound endpoint
		// so upstream observations retain compaction identity even when no matching raw
		// Responses suffix is available from the caller's request path.
		if inbound == EndpointResponsesCompact {
			return EndpointResponsesCompact
		}
		return EndpointResponses

	case capability.PlatformAnthropic:
		return EndpointMessages

	case capability.PlatformGemini:
		return EndpointGeminiModels

	case capability.PlatformAntigravity:
		// The Gemini inbound family selects Antigravity's model-path estimate.
		// Other families use Messages until execution publishes the actual upstream
		// endpoint, allowing inference before a provider result is available.
		if inbound == EndpointGeminiModels {
			return EndpointGeminiModels
		}
		return EndpointMessages
	}

	// An unknown platform supplies no protocol-specific inference. Keep its inbound
	// label as the observation available until execution records a more specific endpoint.
	return inbound
}

// responsesSubpathSuffix extracts the part after "/responses" in a raw
// request path, e.g. "/v1/responses/compact" → "/compact".
// Returns "" when there is no meaningful suffix. Extraction trims surrounding
// whitespace and trailing slashes and uses the last Responses fragment; callers
// validate forwarding paths elsewhere before using any suffix for an actual request.
func responsesSubpathSuffix(rawPath string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawPath), "/")
	_, after, ok := strings.CutLast(trimmed, "/responses")
	if !ok {
		return ""
	}
	suffix := after
	if suffix == "" || suffix == "/" {
		return ""
	}
	if !strings.HasPrefix(suffix, "/") {
		return ""
	}
	return suffix
}

// InboundEndpointMiddleware normalizes the request path and stores the
// canonical inbound endpoint in gin.Context so that every handler in
// the chain can read it via GetInboundEndpoint.
//
// Apply this middleware before authentication on gateway route groups. The
// request URL takes precedence over FullPath so wildcard templates do not erase
// Compact identity; missing URL path uses the matched route template instead.
func InboundEndpointMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := ""
		if c.Request != nil && c.Request.URL != nil {
			path = c.Request.URL.Path
		}
		if path == "" {
			path = c.FullPath()
		}
		normalized := NormalizeInboundEndpoint(path)
		c.Set(ctxKeyInboundEndpoint, normalized)
		if c.Request != nil {
			// Authentication can resolve a configured group fallback before protocol handling.
			// Publish the same normalized label in typed request context for that earlier decision.
			ctx := apikey.WithInboundEndpoint(c.Request.Context(), normalized)
			c.Request = c.Request.WithContext(ctx)
		}
		c.Next()
	}
}

// GetInboundEndpoint returns the canonical endpoint saved by middleware.
// If absent, it normalizes the request URL before trying FullPath, preserving compact identity on wildcard routes.
// Callers supply a nonnil context because stored-value lookup occurs before
// fallback path checks. Empty or mistyped stored values select on-demand normalization.
func GetInboundEndpoint(c *gin.Context) string {
	if v, ok := c.Get(ctxKeyInboundEndpoint); ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}

	path := ""
	if c != nil {
		if c.Request != nil && c.Request.URL != nil {
			path = c.Request.URL.Path
		}
		if path == "" {
			path = c.FullPath()
		}
	}
	return NormalizeInboundEndpoint(path)
}

// GetUpstreamEndpoint returns the actual endpoint when recorded, otherwise deriving it
// from the inbound request and selected provider platform.
// Callers provide a nonnil HTTP context for the fallback lookup. OpenAI-compatible
// platforms first consult the OpenAI runtime override, then the generic attempt
// override; other platforms consult the generic override directly.
func GetUpstreamEndpoint(c *gin.Context, platform string) string {
	// Runtime endpoint state takes precedence over inbound-path inference.
	// A force_chat_completions failure may have no ForwardResult, so this state is
	// needed to avoid reporting the inbound Responses path as the upstream endpoint.
	if providererrors.IsOpenAICompatible(platform) {
		if endpoint := GetActualOpenAIUpstreamEndpoint(c); endpoint != "" {
			return endpoint
		}
	}
	if c != nil {
		if value, ok := c.Get(ctxKeyActualUpstreamEndpoint); ok {
			if endpoint, ok := value.(string); ok && endpoint != "" {
				return endpoint
			}
		}
	}
	inbound := GetInboundEndpoint(c)
	rawPath := ""
	if c != nil && c.Request != nil && c.Request.URL != nil {
		rawPath = c.Request.URL.Path
	}
	return DeriveUpstreamEndpoint(inbound, rawPath, platform)
}

// SetActualUpstreamEndpoint records the upstream endpoint used by this attempt.
// A nil context is ignored. Values are trimmed, and an empty value leaves
// future readers using inference rather than a usable explicit override.
func SetActualUpstreamEndpoint(c *gin.Context, endpoint string) {
	if c != nil {
		c.Set(ctxKeyActualUpstreamEndpoint, strings.TrimSpace(endpoint))
	}
}
