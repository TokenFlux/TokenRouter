package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// messages.go prepares Messages requests for policy checks, user admission,
// session selection, and text execution.
// Messages admission keeps the client model and rewritten body available while
// preparing provider execution. Prompt replacement precedes parsing,
// moderation and session hashing; client-group resolution and reasoning policy
// establish the route plan before the selected text executor receives the
// request.
//
// Funding is checked after the user-slot wait because eligibility can change
// while the request is queued. Explicit metadata session identity is checked
// for ownership, while content/session hashing supplies sticky selection
// hints. The original model, group mapping, provider binding and optional
// Gemini attempt body remain separate fields so conversion and completion can
// interpret each representation after provider selection.

// MessagesHTTPOptions retains body normalization, provider-switch limits, and
// the client preparation settings used when selecting compatible Responses routes.
type MessagesHTTPOptions struct {
	ForceCodexCLI bool // configured Codex client preparation
	// MaxBodyBytes limits lenient JSON normalization output, after the shared
	// body reader runs. Nonpositive selects the protocol normalizer's 64 MiB default.
	MaxBodyBytes int64
	// MaxSwitches and MaxGeminiSwitches retain configured switch counts from
	// assembly. Messages HTTP preparation stores them while execution owns attempt loops.
	// MaxSwitches: general provider switch allowance.
	// MaxGeminiSwitches: Gemini provider switch allowance.
	MaxSwitches, MaxGeminiSwitches int
}

// MessagesPrompt supplies request-body prompt replacement before admission
// reads its contents.
type MessagesPrompt interface {
	// ApplyUserPromptReplacementToBody returns request bytes with the configured
	// user-prompt policy applied for its protocol. Admission uses those bytes for
	// parsing, moderation and hashing, so callers pass the returned body onward.
	ApplyUserPromptReplacementToBody(context.Context, []byte, string) []byte
}

// MessagesCall holds identity, routing, and execution state for one request.
type MessagesCall struct {
	Key     *apikey.APIKey      // effective authenticated request key
	Subject authctx.AuthSubject // authenticated request subject
	// Subscription carries the request's optional funding choice; nil permits
	// balance-funded eligibility and completion through the corresponding services.
	Subscription *billing.UserSubscription
	Parsed       *requeststate.ParsedRequest // parsed client request
	// Body and GeminiBody retain client input and the separately prepared
	// attempt for forced Gemini execution. Group mapping can change GeminiBody
	// while Body remains available for request metadata and completion input.
	// Body: retained client request bytes.
	// GeminiBody: prepared group-mapped attempt bytes.
	Body, GeminiBody []byte
	// Model and GeminiModel distinguish client identity from the prepared mapped
	// target. Platform is empty for ordinary mixed-provider selection; SessionKey
	// retains the sticky lookup identity independently of either model name.
	// Model: original client model. GeminiModel: prepared mapped model.
	// Platform: optional forced platform. SessionKey: sticky provider key.
	Model, GeminiModel, Platform, SessionKey string
	// HasBoundSession relates SessionKey to BoundProviderID: Messages admission sets
	// it after a nonempty key and positive provider lookup, while Stream and
	// ClaudeCode retain independent client execution and detection flags.
	// Stream: client streaming intent. ClaudeCode: detected client flag.
	// HasBoundSession: observed sticky provider presence.
	Stream, ClaudeCode, HasBoundSession bool
	BoundProviderID                     int64 // cached sticky provider identity
	// StreamStarted is shared with the synchronous HTTP output adapter; slot
	// waits can update it before later error handling selects its protocol response.
	StreamStarted *bool
	Log           *zap.Logger                // request diagnostic logger
	Route         routing.RoutePlan          // resolved request routing plan
	Mapping       routing.GroupMappingResult // group model mapping
}

// MessagesBindings provides routing, funding, isolation, and moderation dependencies.
type MessagesBindings struct {
	PlanRoute           func(context.Context, *apikey.APIKey, string) routing.RoutePlan // request route planning callback
	ClientVersions      func(context.Context) (string, string)                          // runtime client version bounds
	ClientGroupFallback ClientGroupFallbackResolver                                     // authorized client group resolver
	Funding             interface {
		// CheckKey validates the supplied Key and optional subscription for funding
		// admission. Its final bool selects skipped RPM counting; Messages admission
		// passes false with an empty model and returns the admission error.
		CheckKey(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error
	} // request funding admission service
	Moderation ModerationPort // content moderation service
	// Errors is optional; nil retains existing request state so ordinary
	// protocol defaults apply when no service has been bound by another caller.
	Errors *errorpolicy.ErrorPassthroughService
	// IsolateSession is optional; an absent callback permits session admission.
	// A configured callback receives a copied key and the gateway isolation source.
	IsolateSession func(context.Context, *apikey.APIKey, int64, string, string) error
	CachedSession  func(context.Context, *int64, string) (int64, error) // sticky provider lookup callback
	// ObserveCompatibility runs when Messages returns after authenticated request
	// logging is created, including later admission errors; that path requires a callback.
	ObserveCompatibility func(*zap.Logger)
}

// MessagesHandler uses application-bound dependencies and allocates execution state per request.
type MessagesHandler struct {
	executor        execution.Executor // shared text execution
	RequestLifetime                    // application request barrier

	options     MessagesHTTPOptions // retained HTTP admission settings
	bindings    MessagesBindings    // bound admission service callbacks
	prompt      MessagesPrompt      // request prompt replacement
	concurrency *ConcurrencyHelper  // shared user concurrency support
}

// NewMessagesHandler retains HTTP admission and execution dependencies for
// Messages requests. Callers supply usable bindings, prompt, concurrency and
// executor services; the handler allocates request-specific state while
// retaining the bound shared services.
func NewMessagesHandler(options MessagesHTTPOptions, bindings MessagesBindings, prompt MessagesPrompt, concurrency *ConcurrencyHelper, executor execution.Executor) *MessagesHandler {
	return &MessagesHandler{options: options, bindings: bindings, prompt: prompt, concurrency: concurrency, executor: executor}
}

// Messages prepares a Claude-compatible request after middleware
// authentication and subject binding. Prompt replacement precedes parsing,
// client detection, reasoning policy and moderation. The user slot is acquired
// before the final funding check and released on request exit or cancellation.
//
// Metadata identity supplies session isolation, while the generated session
// key and advisory provider lookup establish sticky hints. Forced Gemini
// retains its own prepared model/body beside the client request; other routes
// pass parsed Messages input. The shared executor owns provider attempts and
// completion using the captured route, funding and client state.
func (h *MessagesHandler) Messages(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "anthropic")
	if !accepted {
		return
	}
	defer done()

	// Authentication middleware supplies the key and user context.
	apiKey, ok := effectiveOrMiddlewareAPIKey(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}

	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := RequestLogger(
		c,
		"handler.gateway.messages",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID),
	)
	defer h.bindings.ObserveCompatibility(reqLog)

	ensureRequestValidationMemo(c)
	body, err := ReadLenientJSONRequestBodyWithPrealloc(c.Request, h.options.MaxBodyBytes)
	if err != nil {
		if maxErr, ok := errors.AsType[*http.MaxBytesError](err); ok {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", BodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyReadErrorMessage(err))
		return
	}

	if len(body) == 0 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Request body is empty")
		return
	}

	SetOpsRequestContext(c, "", false)
	ingressValidateStart := time.Now()
	recordIngressValidate := func() {
		timing.ObserveSubstage(c.Request.Context(), "ingress_validate_ms", time.Since(ingressValidateStart))
	}
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		recordIngressValidate()
		LogRequestBodyParseFailure(reqLog, body, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyParseErrorMessage(err))
		return
	}

	// Apply prompt replacement before constructing parsed state so moderation and
	// sticky identity both describe the content later forwarded for this request.
	body = h.prompt.ApplyUserPromptReplacementToBody(c.Request.Context(), body, "anthropic_messages")

	bodyRef := requeststate.NewRequestBodyRefWithContext(c.Request.Context(), body)
	parsedReq, err := requeststate.ParseGatewayRequest(bodyRef, capability.PlatformAnthropic)
	if err != nil {
		recordIngressValidate()
		LogRequestBodyParseFailure(reqLog, body, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	// Release cached validation entries once ingress parsing finishes so
	// streaming execution retains no admission memo state.
	requeststate.ClearBodyValidationMemo(c.Request.Context())
	body = parsedReq.Body.Bytes()
	reqModel := parsedReq.Model
	reqStream := parsedReq.Stream
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	// Mark max_tokens=1 Haiku probes before client detection.
	// The Claude Code validator uses this marker to skip probe validation.
	if clientmeta.IsHaikuProbe(reqModel, parsedReq.MaxTokens) {
		c.Request = c.Request.WithContext(requeststate.WithIsMaxTokensOneHaikuRequest(c.Request.Context(), true))
	}

	isHaikuProbe, _ := requeststate.IsMaxTokensOneHaikuRequestFromContext(c.Request.Context())
	detection := DetectClaudeCodeRequest(c, body, parsedReq, isHaikuProbe)
	ctx := requeststate.SetClaudeCodeClient(c.Request.Context(), detection.ClaudeCode)
	// Update version state only for a usable Claude detection so an unrelated
	// client or missing version does not erase an already installed version.
	if detection.ClaudeCode && detection.Version != "" {
		ctx = requeststate.SetClaudeCodeVersion(ctx, detection.Version)
	}
	c.Request = c.Request.WithContext(ctx)
	isClaudeCodeClient := detection.ClaudeCode

	// Apply configured version bounds to Claude Code clients.
	if !h.checkClientVersion(c, detection) {
		recordIngressValidate()
		return
	}

	apiKey, err = resolveClientGroupForRequest(c, h.bindings, apiKey, protocol.ProtocolAnthropicMessages)
	if err != nil {
		recordIngressValidate()
		writeClientGroupFallbackError(c, err, h.errorResponse)
		return
	}
	if policyBody, changed, policyErr := ApplyAnthropicReasoningEffortPolicyForRequest(c, apikey.CopyAPIKey(apiKey), body); policyErr != nil {
		recordIngressValidate()
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		h.errorResponse(c, http.StatusForbidden, "permission_error", policyErr.Error())
		return
	} else if changed {
		if err := parsedReq.ReplaceBody(policyBody); err != nil {
			recordIngressValidate()
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to apply reasoning effort policy")
			return
		}
		body = parsedReq.Body.Bytes()
	}
	// Capture the post-policy request effort before planning so provider
	// effort_model_mapping rules participate in route resolution and selection.
	c.Request = c.Request.WithContext(requeststate.WithRoutingReasoningEffort(
		c.Request.Context(),
		requeststate.ExtractRoutingReasoningEffort(body, protocol.ProtocolAnthropicMessages),
	))
	// Capture the group and model mapping in this request's route plan.
	groupMappingRoutePlan := h.bindings.PlanRoute(c.Request.Context(), apikey.CopyAPIKey(apiKey), reqModel)
	groupMapping := groupMappingRoutePlan.Mapping()
	c.Request = c.Request.WithContext(requeststate.WithRoutePlan(c.Request.Context(), groupMappingRoutePlan))

	// Antigravity uses thinking state to derive the final model key and model rate limits.
	c.Request = c.Request.WithContext(requeststate.WithThinkingEnabled(c.Request.Context(), parsedReq.ThinkingEnabled))

	SetOpsRequestContext(c, reqModel, reqStream)
	SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(reqStream, false)))

	if reqModel == "" {
		recordIngressValidate()
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	recordIngressValidate()

	if decision := RunContentModeration(GatewayModerationEndpoints{}, c, reqLog, h.bindings.Moderation, apikey.CopyAPIKey(apiKey), subject, moderation.ContentModerationProtocolAnthropicMessages, reqModel, body); decision != nil && decision.Blocked {
		h.errorResponse(c, ModerationHTTPStatus(decision), "content_policy_violation", decision.Message)
		return
	}

	streamStarted := false

	// Bind error rules for failures that do not trigger provider failover.
	if h.bindings.Errors != nil {
		BindErrorPassthroughService(c, h.bindings.Errors)
	}

	// The subscription may be nil for balance-funded requests.
	subscription, _ := SubscriptionFromContext(c)

	userReleaseFunc, err := h.concurrency.AcquireUserSlotWithWait(c, subject.UserID, subject.Concurrency, reqStream, &streamStarted)
	if err != nil {
		reqLog.Warn("gateway.user_slot_acquire_failed", zap.Error(err))
		h.concurrencyError(c, err, "user", streamStarted)
		return
	}
	// Request exit and client cancellation can both release this user slot;
	// the wrapped callback makes those cleanup paths share one release operation.
	userReleaseFunc = scheduler.WrapRelease(c.Request.Context(), scheduler.ReleaseOnCancel, userReleaseFunc)
	if userReleaseFunc != nil {
		defer userReleaseFunc()
	}

	// Check funding after admission to the user slot so a balance or subscription
	// change during that wait can stop the request before provider execution.
	if err := h.bindings.Funding.CheckKey(c.Request.Context(), apikey.CopyAPIKey(apiKey), subscription, "", false); err != nil {
		reqLog.Info("gateway.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := BillingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.streamingError(c, status, code, message, streamStarted)
		return
	}

	// Group features such as web search emulation read this ID; publish parsedReq
	// on Gin context so downstream native Messages execution clones in O(1) when
	// body bytes remain unchanged.
	parsedReq.GroupID = apiKey.GroupID
	c.Set("parsed_request", parsedReq)

	sessionStart := time.Now()
	parsedReq.SessionContext = &requeststate.SessionContext{
		ClientIP:  clientip.GetClientIP(c),
		UserAgent: c.GetHeader("User-Agent"),
		APIKeyID:  apiKey.ID,
	}
	sessionHash := session.GenerateSessionHash(parsedReq, slog.Info)

	reqLog.Info("sticky.session_hash_generated",
		zap.String("session_hash", sessionHash),
		zap.String("metadata_user_id_raw", parsedReq.MetadataUserID),
	)

	// Dedicated endpoints can force a platform; ordinary requests select across platforms.
	platform := ""
	if forcePlatform, ok := keyhttp.GetForcePlatformFromContext(c); ok {
		platform = forcePlatform
	} else if apiKey.Group != nil {
		platform = ""
	}
	sessionKey := sessionHash
	// Separate forced Gemini sticky identities from the ordinary Messages cache
	// namespace while retaining the same underlying conversation hash for this route.
	if platform == capability.PlatformGemini && sessionHash != "" {
		sessionKey = "gemini:" + sessionHash
	}
	if isolationSessionID := MetadataSessionID(parsedReq.MetadataUserID); isolationSessionID != "" && h.bindings.IsolateSession != nil {
		if err := h.bindings.IsolateSession(c.Request.Context(), apikey.CopyAPIKey(apiKey), subject.UserID, session.SessionIsolationSourceGateway, isolationSessionID); h.isolationError(c, err, streamStarted) {
			timing.ObserveSubstage(c.Request.Context(), "session_ms", time.Since(sessionStart))
			return
		}
	}

	var sessionBoundProviderID int64
	if sessionKey != "" {
		// Sticky lookup is advisory: discard its error and use the returned identity
		// to prefetch a bound provider when one is available for this request.
		sessionBoundProviderID, _ = h.bindings.CachedSession(c.Request.Context(), apiKey.GroupID, sessionKey)
		reqLog.Info("sticky.cache_lookup",
			zap.String("session_key", sessionKey),
			zap.Int64("bound_provider_id", sessionBoundProviderID),
		)
		if sessionBoundProviderID > 0 {
			prefetchedGroupID := int64(0)
			if apiKey.GroupID != nil {
				prefetchedGroupID = *apiKey.GroupID
			}
			c.Request = c.Request.WithContext(requeststate.WithPrefetchedStickySession(c.Request.Context(), sessionBoundProviderID, prefetchedGroupID))
		}
	} else {
		reqLog.Info("sticky.no_session_key", zap.String("session_hash", sessionHash))
	}
	timing.ObserveSubstage(c.Request.Context(), "session_ms", time.Since(sessionStart))
	hasBoundSession := sessionKey != "" && sessionBoundProviderID > 0

	call := MessagesCall{Key: apiKey, Subject: subject, Subscription: subscription, Parsed: parsedReq, Body: body, Model: reqModel, Stream: reqStream, ClaudeCode: isClaudeCodeClient, Platform: platform, SessionKey: sessionKey, BoundProviderID: sessionBoundProviderID, HasBoundSession: hasBoundSession, StreamStarted: &streamStarted, Log: reqLog, Route: groupMappingRoutePlan, Mapping: groupMapping}
	kind := execution.TextMessages
	// Forced Gemini forwards a separately prepared group-mapped representation;
	// retaining the client body and model lets execution record the original request.
	if platform == capability.PlatformGemini {
		// The route plan already captures group mapping for completion; retain only
		// the prepared request and error from this second representation-building step.
		attempt, _, err := PrepareGroupAttempt(c.Request.Context(), call.Parsed, call.Body, apikey.CopyAPIKey(call.Key), call.Model, h.bindings.PlanRoute)
		if err != nil {
			reqLog.Warn("gateway.prepare_gemini_group_mapping_failed", zap.Error(err))
			h.streamingError(c, http.StatusBadRequest, "invalid_request_error", "Failed to apply group model mapping", streamStarted)
			return
		}
		call.GeminiBody = attempt.Body.Bytes()
		call.GeminiModel = attempt.Model
		kind = execution.TextGeminiMessages
	}
	request := execution.Request{
		Hints:   requeststate.ExecutionHintsFromContext(c.Request.Context()),
		Routing: requeststate.RoutingStateFromContext(c.Request.Context()),
		Route:   call.Route, UserID: subject.UserID, Concurrency: subject.Concurrency, Stream: reqStream, Body: body, Model: reqModel,
		Funding: execution.FundingState{Key: apiKey, Subscription: subscription}, SessionHash: sessionKey,
		Metadata: execution.RequestMetadata{ClaudeCode: isClaudeCodeClient},
		Text:     execution.TextState{Kind: kind, Parsed: parsedReq, Platform: platform, BoundProviderID: sessionBoundProviderID, HasBoundSession: hasBoundSession, GeminiBody: call.GeminiBody, GeminiModel: call.GeminiModel},
	}
	output := &MessagesOutput{ResponseSink: NewResponseSink(c), HTTP: c, Log: reqLog, StreamStarted: &streamStarted}
	// The bound executor is responsible for completion and terminal protocol
	// output. This admission adapter supplies active HTTP output and discards
	// the returned result and error after execution finishes.
	_, _ = h.executor.Execute(c.Request.Context(), request, output)
}

// errorResponse writes the supplied Anthropic JSON error through shared
// presentation. The caller supplies client status and category, while the
// shared writer applies any model-attribute error override before delivery.
func (h *MessagesHandler) errorResponse(c *gin.Context, status int, kind, message string) {
	WriteAnthropicError(c, status, kind, "", message)
}

// streamingError delegates protocol error output using the supplied
// stream-started flag. The shared writer chooses JSON or route-appropriate SSE
// and records stream error observation in request-local Ops state.
func (h *MessagesHandler) streamingError(c *gin.Context, status int, kind, message string, started bool) {
	WriteAnthropicStreamError(c, status, kind, "", message, started, MarkOpsStreamError)
}

// concurrencyError maps a slot-acquisition failure and delegates
// Anthropic-compatible error output. It retains the slot-specific code and
// stream-started state so queue/admission errors use the client's current
// response format.
func (h *MessagesHandler) concurrencyError(c *gin.Context, err error, slot string, started bool) {
	status, kind, code, message := ConcurrencyErrorResponse(err, slot)
	WriteAnthropicStreamError(c, status, kind, code, message, started, MarkOpsStreamError)
}

// isolationError reports whether a supplied isolation failure was presented.
// Nil permits admission, a known session conflict writes 403 and other
// failures write 503, using current streaming state for output.
func (h *MessagesHandler) isolationError(c *gin.Context, err error, started bool) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, session.ErrSessionIsolationConflict) {
		h.streamingError(c, http.StatusForbidden, "permission_error", session.SessionIsolationConflictMessage, started)
	} else {
		h.streamingError(c, http.StatusServiceUnavailable, "api_error", "Service temporarily unavailable", started)
	}
	return true
}

// checkClientVersion permits non-Claude clients, count_tokens paths and absent
// configured bounds. Otherwise the stored version is checked against current
// bounds; rejection writes a 400 error and returns false before further
// admission.
func (h *MessagesHandler) checkClientVersion(c *gin.Context, detected ClientDetection) bool {
	if !detected.ClaudeCode || strings.HasSuffix(c.Request.URL.Path, "/count_tokens") {
		return true
	}
	min, max := h.bindings.ClientVersions(c.Request.Context())
	if min == "" && max == "" {
		return true
	}
	message := clientmeta.ClaudeVersionRejection(requeststate.GetClaudeCodeVersion(c.Request.Context()), min, max)
	if message == "" {
		return true
	}
	h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", message)
	return false
}

// SubscriptionFromContext returns the stored subscription pointer and whether
// its type matches. Missing or differently typed values return false; a stored
// typed-nil pointer returns nil with true, allowing callers to retain optional
// funding.
func SubscriptionFromContext(c *gin.Context) (*billing.UserSubscription, bool) {
	value, exists := c.Get("subscription")
	if !exists {
		return nil, false
	}
	sub, ok := value.(*billing.UserSubscription)
	return sub, ok
}

// MetadataSessionID returns the trimmed session identity from recognized
// Anthropic metadata text. Empty, malformed or unrecognized metadata returns
// empty, so the handler can skip explicit-session ownership checks for that
// input.
func MetadataSessionID(raw string) string {
	parsed := anthropic.ParseMetadataUserID(raw)
	// Unrecognized metadata supplies no explicit session identity, leaving this
	// handler to rely on ordinary sticky hashing without an ownership check.
	if parsed == nil {
		return ""
	}
	return strings.TrimSpace(parsed.SessionID)
}

// ModerationHTTPStatus returns the decision's HTTP error status when it is
// between 400 and 599. Nil or out-of-range status uses 403; callers separately
// decide whether the decision blocks the request.
func ModerationHTTPStatus(decision *moderation.Decision) int {
	// Accept only HTTP error statuses from moderation decisions.
	if decision == nil || decision.StatusCode < 400 || decision.StatusCode > 599 {
		return http.StatusForbidden
	}
	return decision.StatusCode
}

// effectiveOrMiddlewareAPIKey prefers the effective request Key already
// installed for routing. Otherwise it reads middleware authentication and
// returns a Key copy with its presence flag, leaving missing authentication
// for the handler to reject.
func effectiveOrMiddlewareAPIKey(c *gin.Context) (*apikey.APIKey, bool) {
	if key, ok := EffectiveAPIKey(c); ok {
		return key, true
	}
	// Middleware authentication remains the fallback when no effective route key
	// exists; copy that key before request-specific routing can replace its state.
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	return apikey.CopyAPIKey(key), ok
}
