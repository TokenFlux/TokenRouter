package httpapi

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// text_admission.go owns the request lifetime around protocol validation,
// user admission, funding and synchronous generation. No provider retry
// reacquires the user slot or repeats the funding RPM increment.

type textIngress struct {
	acquireImage  func() bool // request-owned, nonblocking late image admission
	source        protocol.ProtocolID
	key           *apikey.APIKey
	subject       authctx.AuthSubject
	log           *zap.Logger
	start         time.Time
	started       bool
	model, action string
	body          []byte
}

// serveText reads the authenticated identity and bounded payload once.
// Gemini carries control fields in the URL. Compact starts its keepalive
// inside Responses validation, before the first potentially expensive parse.
func (h *TextHandler) serveText(c *gin.Context, source protocol.ProtocolID) {
	family := "openai"
	switch source {
	case protocol.ProtocolGeminiGenerateContent:
		family = "google"
	case protocol.ProtocolAnthropicMessages:
		family = "anthropic"
	}
	done, accepted := h.BeginRequest(c, family)
	if !accepted {
		return
	}
	defer done()
	in := &textIngress{source: source, start: time.Now()}
	reject := h.errorResponse
	switch source {
	case protocol.ProtocolAnthropicMessages:
		reject = h.anthropicErrorResponse
		defer h.recoverAnthropicMessagesPanic(c, &in.started)
	case protocol.ProtocolGeminiGenerateContent:
		reject = func(c *gin.Context, status int, _ string, message string) {
			gatewayhttp.WriteGoogleError(c, status, message)
		}
	default:
		defer h.recoverResponsesPanic(c, &in.started)
	}
	if source == protocol.ProtocolOpenAIResponses {
		defer gatewayhttp.LogRemoteCompactOutcome(c, in.start, h.options.ForceCodexCLI)
		gatewayhttp.SetOpenAIClientTransport(c, gatewayhttp.OpenAIClientTransportHTTP)
	}
	key, ok := textAccess(c)
	if !ok || key == nil {
		reject(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		reject(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	in.key, in.subject = key, subject
	in.log = gatewayhttp.RequestLogger(c, "handler.gateway."+string(source), zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", key.ID), zap.Any("group_id", key.GroupID))
	if source == protocol.ProtocolAnthropicMessages && !allowsMessages(key) {
		gatewayhttp.MarkOpsClientBusinessLimited(c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		reject(c, http.StatusForbidden, "permission_error", "This group does not allow Anthropic Messages requests")
		return
	}
	var err error
	if source == protocol.ProtocolGeminiGenerateContent {
		if key.Group == nil || !key.Group.AllowsClientProtocol(source) {
			gatewayhttp.WriteGoogleError(c, http.StatusForbidden, "This group does not allow Gemini GenerateContent requests")
			return
		}
		in.model, in.action, err = gatewayhttp.ParseGeminiModelAction(strings.TrimPrefix(c.Param("modelAction"), "/"))
		if err != nil {
			gatewayhttp.WriteGoogleError(c, http.StatusNotFound, err.Error())
			return
		}
		if !h.Gemini.ValidateModel(in.model) {
			gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Invalid model in URL")
			return
		}
	} else if !h.bindings.Dependencies.Ensure(c, in.log) {
		return
	}
	gatewayhttp.EnsureRequestValidationMemo(c)
	if source == protocol.ProtocolGeminiGenerateContent {
		in.body, err = gatewayhttp.ReadRequestBodyWithPrealloc(c.Request)
	} else {
		in.body, err = gatewayhttp.ReadLenientJSONRequestBodyWithPrealloc(c.Request, h.options.MaxBodyBytes)
	}
	if err != nil {
		if limit, ok := gatewayhttp.RequestBodyLimitError(err); ok {
			reject(c, http.StatusRequestEntityTooLarge, "invalid_request_error", gatewayhttp.BodyTooLargeMessage(limit.Limit))
			return
		}
		if family == "openai" {
			gatewayhttp.LogRequestBodyReadFailure(in.log, c.Request, err)
		}
		reject(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.RequestBodyReadErrorMessage(err))
		return
	}
	if len(in.body) == 0 {
		reject(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}
	switch source {
	case protocol.ProtocolOpenAIChatCompletions:
		h.prepareChat(c, in)
	case protocol.ProtocolOpenAIResponses:
		h.prepareResponses(c, in)
	case protocol.ProtocolAnthropicMessages:
		h.prepareMessages(c, in)
	case protocol.ProtocolGeminiGenerateContent:
		h.prepareGemini(c, in)
	}
}

// admitUser acquires the request lease before rechecking funds. The caller
// defers the returned release even on rejection after a successful wait.
func (h *TextHandler) admitUser(c *gin.Context, in *textIngress, key *apikey.APIKey, stream bool, log *zap.Logger, concurrency *gatewayhttp.ConcurrencyHelper) (func(), bool) {
	gatewayhttp.BindErrorPassthroughService(c, h.bindings.Errors)
	if c != nil && c.Request != nil {
		if current, _ := requeststate.ClientProtocolFromContext(c.Request.Context()); current == "" && in.source != "" {
			c.Request = c.Request.WithContext(requeststate.WithClientProtocol(c.Request.Context(), in.source))
		}
	}
	var release func()
	if in.source == protocol.ProtocolGeminiGenerateContent {
		var err error
		release, err = concurrency.AcquireUserSlotWithWait(c, in.subject.UserID, in.subject.Concurrency, stream, &in.started)
		if err != nil {
			gatewayhttp.WriteGoogleError(c, http.StatusTooManyRequests, err.Error())
			return nil, false
		}
		release = scheduler.WrapRelease(c.Request.Context(), scheduler.ReleaseOnCancel, release)
	} else {
		var acquired bool
		release, acquired = h.bindings.Resources.AcquireUser(c, in.subject.UserID, in.subject.Concurrency, stream, &in.started, log)
		if !acquired {
			return nil, false
		}
	}
	if !h.checkUserEligibility(c, in, key, log) {
		return release, false
	}
	return release, true
}

func (h *TextHandler) checkUserEligibility(c *gin.Context, in *textIngress, key *apikey.APIKey, log *zap.Logger) bool {
	sub, _ := gatewayhttp.SubscriptionFromContext(c)
	if err := h.bindings.Funding.CheckKey(c.Request.Context(), apikey.CopyAPIKey(key), sub, "", false); err != nil {
		log.Info("gateway.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := gatewayhttp.BillingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		switch in.source {
		case protocol.ProtocolAnthropicMessages:
			h.anthropicStreamingAwareError(c, status, code, message, in.started)
		case protocol.ProtocolGeminiGenerateContent:
			gatewayhttp.WriteGoogleError(c, status, message)
		default:
			h.handleStreamingAwareError(c, status, code, message, in.started)
		}
		return false
	}
	return true
}

// dispatchText derives routing affinity separately from explicit isolation.
// Metadata can supply an isolation key only when explicit evidence is absent.
func (h *TextHandler) dispatchText(c *gin.Context, in *textIngress, key *apikey.APIKey, log *zap.Logger, call *textSession) {
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(in.start).Milliseconds())
	call.routingStart = time.Now()
	release, ok := h.admitUser(c, in, key, call.reqStream, log, nil)
	if release != nil {
		defer release()
	}
	if !ok {
		return
	}
	body := call.body
	if call.sessionHashBody != nil {
		body = call.sessionHashBody
	}
	start := time.Now()
	call.sessionHash = gatewayhttp.GenerateOpenAISessionHash(c, body)
	if in.source != protocol.ProtocolOpenAIResponses {
		call.promptCacheKey = gatewayhttp.ExplicitOpenAIRequestSessionID(c, body)
	}
	if in.source == protocol.ProtocolAnthropicMessages {
		call.sessionHash, call.promptCacheKey = session.MessagesMetadataSession(gatewayhttp.ClaudeCodeSessionIDFromHeader(c), call.sessionHash, call.promptCacheKey, call.reqModel, body)
	}
	if h.RejectCyber(c, key, body, call.reqModel, in.source) {
		return
	}
	explicit := gatewayhttp.GenerateExplicitOpenAISessionHash(c, body)
	source := session.SessionIsolationSourceOpenAI
	if explicit == "" && in.source == protocol.ProtocolAnthropicMessages {
		explicit = gatewayhttp.MetadataSessionID(gjson.GetBytes(body, "metadata.user_id").String())
		source = session.SessionIsolationSourceGateway
	}
	if explicit != "" {
		c.Request = c.Request.WithContext(requeststate.WithSessionIsolation(c.Request.Context(), source, explicit))
		err := h.Isolate(c.Request.Context(), key, in.subject.UserID, source, explicit)
		if in.source == protocol.ProtocolAnthropicMessages {
			if h.handleAnthropicSessionIsolationError(c, err, in.started) {
				return
			}
		} else if h.handleOpenAISessionIsolationError(c, err, in.started) {
			return
		}
	}
	if in.source == protocol.ProtocolOpenAIResponses {
		c.Request = c.Request.WithContext(gatewayhttp.WithOpenAIGuardianParentAffinity(c.Request.Context(), c, body, call.reqModel))
	}
	timing.ObserveSubstage(c.Request.Context(), "session_ms", time.Since(start))
	h.executeText(c, in, key, log, call)
}

// moderateText inspects the client payload before any per-provider rewrite.
// Gemini observes the URL action before reading its content.
func (h *TextHandler) moderateText(c *gin.Context, in *textIngress, key *apikey.APIKey, log *zap.Logger, model string, stream bool, body []byte) bool {
	if in.source != protocol.ProtocolGeminiGenerateContent {
		gatewayhttp.SetOpsRequestContext(c, model, stream)
		gatewayhttp.SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(stream, false)))
		gatewayhttp.SetOpenAICyberWarningRequestSnapshot(c, textModerationProtocol(in.source), body)
	}
	decision := gatewayhttp.RunContentModeration(gatewayhttp.GatewayModerationEndpoints{}, c, log, h.bindings.Moderation, apikey.CopyAPIKey(key), in.subject, textModerationProtocol(in.source), model, body)
	if decision == nil || !decision.Blocked {
		return true
	}
	status := gatewayhttp.ModerationHTTPStatus(decision)
	switch in.source {
	case protocol.ProtocolGeminiGenerateContent:
		gatewayhttp.WriteGoogleError(c, status, decision.Message)
	case protocol.ProtocolAnthropicMessages:
		h.anthropicErrorResponse(c, status, "content_policy_violation", decision.Message)
	default:
		h.errorResponse(c, status, "content_policy_violation", decision.Message)
	}
	return false
}
