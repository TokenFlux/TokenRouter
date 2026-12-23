package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	wireprotocol "github.com/TokenFlux/TokenRouter/internal/protocol"
)

// routes.go registers gateway endpoints, aliases, protocol guards and
// middleware for incoming HTTP requests.
// Gateway aliases need the same authentication and selected-group protocol
// rules as their versioned entry points. Route registration fixes the inbound
// protocol before endpoint execution, while compatible text dispatch chooses
// platform execution from the selected provider. General and text body limits
// are installed at their endpoint scopes.
//
// Responses wildcard paths are validated before forwarding and before Compact
// admission, preventing malformed suffixes from altering an upstream target.
// Google's model:action form requires wildcard capture in Gin. Dedicated
// Antigravity routes install their platform restriction before credential
// admission.

// RouteEndpoints binds only dispatch functions. Application assembly owns
// concrete handlers and their dependencies, including the request lifetime.
type RouteEndpoints struct {
	Rules       *errorpolicy.ErrorPassthroughService
	ResponsesWS gin.HandlerFunc
	PublicUsage gin.HandlerFunc

	Messages           gin.HandlerFunc
	ChatCompletions    gin.HandlerFunc
	Responses          gin.HandlerFunc
	GeminiV1BetaModels gin.HandlerFunc

	CountTokens gin.HandlerFunc

	ResponsesInputTokens gin.HandlerFunc

	Models                 gin.HandlerFunc
	GeminiV1BetaGetModel   gin.HandlerFunc
	GeminiV1BetaListModels gin.HandlerFunc
	AntigravityModels      gin.HandlerFunc

	OperationRoutes
}

// OperationRoutes holds the application bindings for standalone requests,
// generation, media resources and real-time sessions.
type OperationRoutes struct {
	Images              gin.HandlerFunc
	GrokVideoGeneration gin.HandlerFunc
	GrokVideoStatus     gin.HandlerFunc
	GrokVideoContent    gin.HandlerFunc
	GrokVideoEdit       gin.HandlerFunc
	GrokVideoExtension  gin.HandlerFunc

	SystemOne      gin.HandlerFunc
	Embeddings     gin.HandlerFunc
	AlphaSearch    gin.HandlerFunc
	DeepSeekSearch gin.HandlerFunc
	DeepSeekFetch  gin.HandlerFunc
	DeepSeekOCR    gin.HandlerFunc
	DeepSeekASR    gin.HandlerFunc
	DeepSeekTTS    gin.HandlerFunc
	GrokVoice      func(*gin.Context, string)
	GrokRealtime   gin.HandlerFunc

	WebSearch gin.HandlerFunc
	XSearch   gin.HandlerFunc
}

// RegisterGatewayRoutes installs gateway endpoint families with ordered
// middleware and aliases. Assembly provides required handlers, authentication,
// and request limits before serving requests. The root group fixes English
// protocol error language, and optional model attributes precede route
// admission.
//
// Shared aliases retain the same client protocol controls and provider
// execution entry. Responses wildcard suffixes validate before their terminal
// protocol gate, so malformed paths cannot contribute to an upstream target.
// Google model actions use wildcard capture because their colon syntax shares a
// path segment. Antigravity families install a forced platform before
// authentication and retain it through their selected-group execution.
// @project-doc docs/architecture/gateway_request_lifecycle.md#gateway_pipeline
func RegisterGatewayRoutes(engine *gin.Engine, endpoints RouteEndpoints, options RouteMiddleware) {
	// Install protocol language before admission middleware writes errors, so
	// credential and handler failures use the gateway's fixed English response language.
	r := engine.Group("", func(c *gin.Context) {
		ctx := locale.WithLanguage(c.Request.Context(), "en")
		ctx = timing.WithModeReader(ctx, options.TTFTMode)
		c.Request = c.Request.WithContext(ctx)
		c.Header("Content-Language", "en")
		BindErrorPassthroughService(c, endpoints.Rules)
		c.Next()
	})
	if options.ModelAttributes != nil {
		r.Use(options.ModelAttributes)
	}
	downstreamKeepalive := options.DownstreamKeepalive
	if downstreamKeepalive == nil {
		downstreamKeepalive = func(c *gin.Context) { c.Next() }
	}
	guards := NewRouteGuards(options)

	requireGroupClientProtocol := guards.RequireGroupClientProtocol
	withGroupClientProtocol := guards.WithGroupClientProtocol
	requireExtendedProtocol := guards.RequireExtendedProtocol
	requireGeminiGenerateContentProtocol := guards.RequireGeminiGenerateContentProtocol
	bodyLimit := options.BodyLimit
	textBodyLimit := options.TextBodyLimit
	clientRequestID := options.ClientRequestID
	opsErrorLogger := options.OpsErrorLogger
	endpointNorm := options.EndpointNormalization
	messagesProtocolGate := requireGroupClientProtocol(wireprotocol.ProtocolAnthropicMessages, GroupClientProtocolErrorAnthropic)
	responsesProtocolGate := requireGroupClientProtocol(wireprotocol.ProtocolOpenAIResponses, GroupClientProtocolErrorOpenAI)
	chatCompletionsProtocolGate := requireGroupClientProtocol(wireprotocol.ProtocolOpenAIChatCompletions, GroupClientProtocolErrorOpenAI)

	// Group requirements report errors in the client's protocol format.
	requireGroupAnthropic := options.RequireGroupAnthropic
	requireGroupGoogle := options.RequireGroupGoogle

	voiceHandler := func(endpoint string) gin.HandlerFunc {
		return func(c *gin.Context) {
			endpoints.GrokVoice(c, endpoint)
		}
	}
	customVoicePathHandler := func(c *gin.Context) {
		endpoints.GrokVoice(c, grokCustomVoiceEndpoint(c))
	}
	responsesHandler := func(c *gin.Context) {
		if IsOpenAIResponsesInputTokensRequestPath(c) {
			endpoints.ResponsesInputTokens(c)
			return
		}
		endpoints.Responses(c)
	}

	// Responses subpaths are appended to the upstream endpoint, so reject malformed paths
	// before scheduling or forwarding. The validation is shared with
	// IsForwardableOpenAIResponsesRequestPath in responses_path.go.
	guardResponsesSubpath := func(next gin.HandlerFunc) gin.HandlerFunc {
		return func(c *gin.Context) {
			if !IsForwardableOpenAIResponsesRequestPath(c) {
				options.ObserveBusinessLimit(c, RouteLimitLocalPolicyDenied)
				c.AbortWithStatusJSON(http.StatusNotFound, gin.H{
					"error": gin.H{
						"type":    "not_found_error",
						"message": "Unsupported responses subpath",
					},
				})
				return
			}
			next(c)
		}
	}

	// The /v1 group serves the standard client protocol endpoints.
	gateway := r.Group("/v1")
	gateway.Use(bodyLimit)
	gateway.Use(clientRequestID, TextRequestTiming(), downstreamKeepalive)
	gateway.Use(opsErrorLogger)
	gateway.Use(endpointNorm)
	gateway.Use(options.APIKeyAuth)
	gateway.Use(requireGroupAnthropic, requireExtendedProtocol)
	{
		// Text routes fix the client protocol; provider selection determines platform execution.
		gateway.POST("/messages", messagesProtocolGate, endpoints.Messages)
		// The count_tokens handler bridges OpenAI upstream, estimates Grok locally,
		// and handles other Anthropic-compatible platforms.
		gateway.POST("/messages/count_tokens", messagesProtocolGate, endpoints.CountTokens)
		gateway.GET("/models", endpoints.Models)
		gateway.GET("/usage", endpoints.PublicUsage)
		// Responses execution uses the selected provider's capabilities.
		gateway.POST("/responses", responsesProtocolGate, responsesHandler)
		gateway.POST("/responses/*subpath", guardResponsesSubpath(withGroupClientProtocol(wireprotocol.ProtocolOpenAIResponses, GroupClientProtocolErrorOpenAI, responsesHandler)))
		gateway.POST("/alpha/search", textBodyLimit, endpoints.AlphaSearch)
		gateway.POST("/tools/search", textBodyLimit, endpoints.DeepSeekSearch)
		gateway.POST("/tools/fetch", textBodyLimit, endpoints.DeepSeekFetch)
		gateway.POST("/tools/ocr", endpoints.DeepSeekOCR)
		gateway.POST("/tools/tts", textBodyLimit, endpoints.DeepSeekTTS)
		gateway.POST("/tools/asr", endpoints.DeepSeekASR)
		gateway.GET("/responses", endpoints.ResponsesWS)
		// Chat Completions execution uses the selected provider's capabilities.
		gateway.POST("/chat/completions", chatCompletionsProtocolGate, endpoints.ChatCompletions)
		gateway.POST("/systemone", textBodyLimit, endpoints.SystemOne)
		gateway.POST("/embeddings", textBodyLimit, endpoints.Embeddings)
		gateway.POST("/images/generations", endpoints.Images)
		gateway.POST("/images/edits", endpoints.Images)

		// OpenAI-compatible clients can create video tasks through /videos; the Grok forwarder
		// maps this alias to xAI's /videos/generations endpoint.
		gateway.POST("/videos", endpoints.GrokVideoGeneration)
		gateway.POST("/videos/generations", endpoints.GrokVideoGeneration)
		gateway.POST("/videos/edits", endpoints.GrokVideoEdit)
		gateway.POST("/videos/extensions", endpoints.GrokVideoExtension)
		gateway.GET("/videos/generations/:request_id/content", endpoints.GrokVideoContent)
		gateway.GET("/videos/edits/:request_id/content", endpoints.GrokVideoContent)
		gateway.GET("/videos/extensions/:request_id/content", endpoints.GrokVideoContent)
		gateway.GET("/videos/generations/:request_id", endpoints.GrokVideoStatus)
		gateway.GET("/videos/edits/:request_id", endpoints.GrokVideoStatus)
		gateway.GET("/videos/extensions/:request_id", endpoints.GrokVideoStatus)
		gateway.GET("/videos/:request_id", endpoints.GrokVideoStatus)
		gateway.GET("/videos/:request_id/content", endpoints.GrokVideoContent)

		// xAI Voice requests use the Grok platform for HTTP TTS/STT and realtime WebSocket.
		gateway.POST("/tts", voiceHandler("tts"))
		gateway.POST("/stt", voiceHandler("stt"))
		gateway.POST("/custom-voices", voiceHandler("custom-voices"))
		gateway.GET("/custom-voices", voiceHandler("custom-voices"))
		gateway.GET("/custom-voices/:voice_id/audio", customVoicePathHandler)
		gateway.GET("/custom-voices/:voice_id", customVoicePathHandler)
		gateway.PATCH("/custom-voices/:voice_id", customVoicePathHandler)
		gateway.DELETE("/custom-voices/:voice_id", customVoicePathHandler)
		gateway.GET("/realtime", endpoints.GrokRealtime)
		gateway.POST("/web_search", endpoints.WebSearch)
		gateway.POST("/x_search", endpoints.XSearch)
	}

	// The Gemini SDK and CLI use the native /v1beta endpoints.
	gemini := r.Group("/v1beta")
	gemini.Use(bodyLimit)
	gemini.Use(clientRequestID, TextRequestTiming(), downstreamKeepalive)
	gemini.Use(opsErrorLogger)
	gemini.Use(endpointNorm)
	gemini.Use(options.GoogleAPIKeyAuth)
	gemini.Use(requireGroupGoogle)
	{
		gemini.GET("/models", endpoints.GeminiV1BetaListModels)
		gemini.GET("/models/*model", endpoints.GeminiV1BetaGetModel)
		// Capture the whole model/action suffix because Gemini places a colon
		// inside its segment and Gin otherwise interprets it as a route parameter marker.
		gemini.POST("/models/*modelAction", requireGeminiGenerateContentProtocol, endpoints.GeminiV1BetaModels)
	}

	// Responses aliases without /v1 use the same provider selection and execution.
	r.POST("/responses", bodyLimit, clientRequestID, TextRequestTiming(), downstreamKeepalive, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, responsesProtocolGate, responsesHandler)
	r.POST("/responses/*subpath", bodyLimit, clientRequestID, TextRequestTiming(), downstreamKeepalive, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, guardResponsesSubpath(withGroupClientProtocol(wireprotocol.ProtocolOpenAIResponses, GroupClientProtocolErrorOpenAI, responsesHandler)))
	r.POST("/alpha/search", textBodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.AlphaSearch)
	r.POST("/tools/search", textBodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.DeepSeekSearch)
	r.POST("/tools/fetch", textBodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.DeepSeekFetch)
	r.POST("/tools/ocr", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.DeepSeekOCR)
	r.POST("/tools/tts", textBodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.DeepSeekTTS)
	r.POST("/tools/asr", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.DeepSeekASR)
	r.GET("/responses", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.ResponsesWS)
	// Codex clients use /models for the same local catalogue served by /v1/models.
	r.GET("/models", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.Models)
	r.POST("/messages/count_tokens", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, messagesProtocolGate, endpoints.CountTokens)
	codexDirect := r.Group("/backend-api/codex")
	codexDirect.Use(bodyLimit, clientRequestID, TextRequestTiming(), downstreamKeepalive, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol)
	{
		codexDirect.POST("/responses", responsesProtocolGate, responsesHandler)
		codexDirect.POST("/responses/*subpath", guardResponsesSubpath(withGroupClientProtocol(wireprotocol.ProtocolOpenAIResponses, GroupClientProtocolErrorOpenAI, responsesHandler)))
		codexDirect.POST("/alpha/search", textBodyLimit, endpoints.AlphaSearch)
		codexDirect.GET("/responses", endpoints.ResponsesWS)
	}
	// Chat Completions aliases without /v1 use the same provider selection and execution.
	r.POST("/chat/completions", bodyLimit, clientRequestID, TextRequestTiming(), downstreamKeepalive, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, chatCompletionsProtocolGate, endpoints.ChatCompletions)
	r.POST("/embeddings", textBodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.Embeddings)
	r.POST("/images/generations", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.Images)
	r.POST("/images/edits", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.Images)
	// Bare video creation aliases share the generation control and handler with
	// /v1/videos, while status and content routes retain task ownership checks.
	r.POST("/videos", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoGeneration)
	r.POST("/videos/generations", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoGeneration)
	r.POST("/videos/edits", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoEdit)
	r.POST("/videos/extensions", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoExtension)
	r.GET("/videos/generations/:request_id/content", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoContent)
	r.GET("/videos/edits/:request_id/content", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoContent)
	r.GET("/videos/extensions/:request_id/content", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoContent)
	r.GET("/videos/generations/:request_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoStatus)
	r.GET("/videos/edits/:request_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoStatus)
	r.GET("/videos/extensions/:request_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoStatus)
	r.GET("/videos/:request_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoStatus)
	r.GET("/videos/:request_id/content", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokVideoContent)

	r.POST("/tts", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, voiceHandler("tts"))
	r.POST("/stt", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, voiceHandler("stt"))
	r.POST("/custom-voices", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, voiceHandler("custom-voices"))
	r.GET("/custom-voices", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, voiceHandler("custom-voices"))
	r.GET("/custom-voices/:voice_id/audio", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, customVoicePathHandler)
	r.GET("/custom-voices/:voice_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, customVoicePathHandler)
	r.PATCH("/custom-voices/:voice_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, customVoicePathHandler)
	r.DELETE("/custom-voices/:voice_id", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, customVoicePathHandler)
	r.GET("/realtime", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.GrokRealtime)
	r.POST("/web_search", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.WebSearch)
	r.POST("/x_search", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.XSearch)

	r.GET("/antigravity/models", bodyLimit, clientRequestID, opsErrorLogger, endpointNorm, options.ForceAntigravity, options.APIKeyAuth, requireGroupAnthropic, requireExtendedProtocol, endpoints.AntigravityModels)

	// Antigravity-specific routes restrict selection to Antigravity providers.
	antigravityV1 := r.Group("/antigravity/v1")
	antigravityV1.Use(bodyLimit)
	antigravityV1.Use(clientRequestID, TextRequestTiming(), downstreamKeepalive)
	antigravityV1.Use(opsErrorLogger)
	antigravityV1.Use(endpointNorm)
	antigravityV1.Use(options.ForceAntigravity)
	antigravityV1.Use(options.APIKeyAuth)
	antigravityV1.Use(requireGroupAnthropic, requireExtendedProtocol)
	{
		antigravityV1.POST("/messages", messagesProtocolGate, endpoints.Messages)
		antigravityV1.POST("/messages/count_tokens", messagesProtocolGate, endpoints.CountTokens)
		antigravityV1.GET("/models", endpoints.AntigravityModels)
		antigravityV1.GET("/usage", endpoints.PublicUsage)
	}

	antigravityV1Beta := r.Group("/antigravity/v1beta")
	antigravityV1Beta.Use(bodyLimit)
	antigravityV1Beta.Use(clientRequestID, TextRequestTiming(), downstreamKeepalive)
	antigravityV1Beta.Use(opsErrorLogger)
	antigravityV1Beta.Use(endpointNorm)
	antigravityV1Beta.Use(options.ForceAntigravity)
	antigravityV1Beta.Use(options.GoogleAPIKeyAuth)
	antigravityV1Beta.Use(requireGroupGoogle)
	{
		antigravityV1Beta.GET("/models", endpoints.GeminiV1BetaListModels)
		antigravityV1Beta.GET("/models/*model", endpoints.GeminiV1BetaGetModel)
		antigravityV1Beta.POST("/models/*modelAction", requireGeminiGenerateContentProtocol, endpoints.GeminiV1BetaModels)
	}
}

// grokCustomVoiceEndpoint constructs the upstream custom-voice resource path
// from the route parameter. A matched audio route appends /audio; callers
// establish the valid resource route and voice ID before forwarding this
// endpoint.
func grokCustomVoiceEndpoint(c *gin.Context) string {
	endpoint := "custom-voices/" + c.Param("voice_id")
	if strings.HasSuffix(c.FullPath(), "/:voice_id/audio") {
		endpoint += "/audio"
	}
	return endpoint
}
