package httpapi

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/counting"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// count_tokens.go prepares Messages token-count requests and starts the
// bounded provider count loop.
// Messages counting performs request parsing and funding preflight before
// provider selection, while auxiliary execution owns its own count result and
// failure handling. Parsed client identity and group fallback are established
// before the route is built, so model mapping and observations use the selected
// request group even though this handler acquires no generation slot.

// CountTokensHandler prepares Messages token-count requests for the bounded count loop.
type CountTokensHandler struct {
	// RequestLifetime optionally holds application activity across preparation and
	// the count loop; a bound shutdown barrier can reject before those phases begin.
	gatewayhttp.RequestLifetime

	maxBodyBytes int64                      // normalized request bytes
	maxSwitches  int                        // provider-switch budget input
	backend      CountHTTPPorts             // admission and count operations
	prompt       gatewayhttp.MessagesPrompt // user prompt replacement
}

// NewCountTokensHandler binds the body limit, switch budget, and count preparation dependencies.
// It passes limits unchanged to body reading and RunCountTokens. Assembly provides
// usable backend and prompt operations and can bind an activity barrier before serving requests.
func NewCountTokensHandler(limit int64, switches int, backend CountHTTPPorts, prompt gatewayhttp.MessagesPrompt) *CountTokensHandler {
	return &CountTokensHandler{maxBodyBytes: limit, maxSwitches: switches, backend: backend, prompt: prompt}
}

// errorResponse writes the local failure in the Messages count endpoint's error shape.
func (h *CountTokensHandler) errorResponse(c *gin.Context, status int, kind, message string) {
	gatewayhttp.WriteAnthropicError(c, status, kind, "", message)
}

// CountTokens handles POST /v1/messages/count_tokens with funding preflight and bounded attempts.
// Callers arrive with authenticated key and subject data. The handler replaces
// prompts, parses input, records client and thinking state, and checks the
// selected group's funding before starting auxiliary execution.
//
// Client-group fallback runs after client detection but before route planning.
// Session hashing uses the prepared body with request-source metadata, and the
// backend publishes the route when creating attempt operations. RunCountTokens
// rebuilds mapped input per attempt and owns failure-session release; this HTTP
// entry itself obtains no generation slot or usage submission.
func (h *CountTokensHandler) CountTokens(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "anthropic")
	if !accepted {
		return
	}
	defer done()

	apiKey, ok := h.backend.Access(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	_, ok = authctx.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := gatewayhttp.RequestLogger(
		c,
		"handler.gateway.count_tokens",
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)

	gatewayhttp.EnsureRequestValidationMemo(c)
	body, err := gatewayhttp.ReadLenientJSONRequestBodyWithPrealloc(c.Request, h.maxBodyBytes)
	if err != nil {
		if maxErr, ok := gatewayhttp.RequestBodyLimitError(err); ok {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", gatewayhttp.BodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.RequestBodyReadErrorMessage(err))
		return
	}

	if len(body) == 0 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	gatewayhttp.SetOpsRequestContext(c, "", false)
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		gatewayhttp.LogRequestBodyParseFailure(reqLog, body, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.RequestBodyParseErrorMessage(err))
		return
	}

	// Apply prompt replacement before parsing so count forwarding and session
	// hashing receive the same prepared bytes, rather than mixing client and replaced input.
	body = h.prompt.ApplyUserPromptReplacementToBody(c.Request.Context(), body, "anthropic_messages")

	bodyRef := requeststate.NewRequestBodyRefWithContext(c.Request.Context(), body)
	parsedReq, err := requeststate.ParseGatewayRequest(bodyRef, capability.PlatformAnthropic)
	if err != nil {
		gatewayhttp.LogRequestBodyParseFailure(reqLog, body, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	body = parsedReq.Body.Bytes()
	// Counting can omit ordinary generation fields. Reuse the parsed body for
	// the validator's count-path rules before deciding whether client-group fallback is needed.
	detection := gatewayhttp.DetectClaudeCodeRequest(c, body, parsedReq, false)
	c.Request = c.Request.WithContext(gatewayhttp.ApplyClaudeCodeDetection(c.Request.Context(), detection))
	apiKey, err = gatewayhttp.ResolveClientGroupForRequest(c, h.backend.ClientGroupFallback, apiKey, protocol.ProtocolAnthropicMessages)
	if err != nil {
		gatewayhttp.WriteClientGroupFallbackError(c, err, h.errorResponse)
		return
	}

	reqLog = reqLog.With(zap.String("model", parsedReq.Model), zap.Bool("stream", parsedReq.Stream))
	// Save thinking state for Antigravity model resolution and model-level rate limits.
	c.Request = c.Request.WithContext(requeststate.WithThinkingEnabled(c.Request.Context(), parsedReq.ThinkingEnabled))

	if parsedReq.Model == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}

	gatewayhttp.SetOpsRequestContext(c, parsedReq.Model, parsedReq.Stream)
	gatewayhttp.SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(parsedReq.Stream, false)))

	subscription, _ := gatewayhttp.SubscriptionFromContext(c)

	if err := h.backend.Funding.CheckKey(c.Request.Context(), apikey.CopyAPIKey(apiKey), subscription, "", false); err != nil {
		status, code, message, retryAfter := gatewayhttp.BillingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}

	parsedReq.SessionContext = &requeststate.SessionContext{
		ClientIP:  clientip.GetClientIP(c),
		UserAgent: c.GetHeader("User-Agent"),
		APIKeyID:  apiKey.ID,
	}
	sessionHash := session.GenerateSessionHash(parsedReq, slog.Info)

	attempt, err := h.backend.Execution(c, apiKey, parsedReq, sessionHash, reqLog)
	if err != nil {
		h.errorResponse(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}
	counting.RunCountTokens(attempt, h.maxSwitches, telemetry.Failover)
}
