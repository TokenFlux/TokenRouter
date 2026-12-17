package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// text_responses.go admits Responses requests while retaining canonical
// session and mapped attempt input.
// Responses admission keeps canonical session input separate from
// effort/bootstrap rewrites and group-mapped attempt bytes. Prompt replacement
// follows Compact normalization, and the resulting bytes are retained for
// affinity and cyber checks so those identities do not change when later
// forwarding controls are adjusted.
//
// Continuation ownership is checked in the effective group before moderation
// and selection. Explicit image intent chooses permission, image admission and
// capability requirements, while broad intent supplies transformation hints.
// User-slot acquisition can change request context and output state, so its
// lease is copied into the earlier selection context and eligibility is
// checked after waiting. The admitted client model, mapped attempt model and
// prepared route then reach synchronous execution with image, user and request
// cleanup held until handler return.

// Responses admits HTTP input, continuation ownership and image/capability
// requirements before text execution. Authentication and dependencies precede
// body reading; Compact normalization and heartbeat startup occur before
// structural JSON validation, letting committed wait output use a protocol
// terminal on later failure.
//
// Prompt-replaced input is retained as SessionHashBody before effort and
// bootstrap rewrites. The current effective group validates ownership, and its
// mapped body/model drives explicit image admission while client identity
// remains available for observations. Image and user resources are held
// through the configured post-wait eligibility call, cyber/session handling
// and Execute. The selection context receives the acquired lease, and later
// request-context hints reach execution separately. All acquired cleanup
// remains deferred until the handler exits.
// @project-doc docs/interfaces/openai_upstream.md#openai_protocol_dispatch
func (h *TextHandler) Responses(c *gin.Context) {
	h.serveText(c, protocol.ProtocolOpenAIResponses)
}

func (h *TextHandler) prepareResponses(c *gin.Context, in *textIngress) {
	apiKey, subject, reqLog, body := in.key, in.subject, in.log, in.body
	var err error
	var ok bool
	h.backend.ObserveRequest(c, "", false)
	ingressValidateStart := time.Now()
	var bootstrapElapsed time.Duration
	recordIngressValidate := func() {
		timing.ObserveSubstage(c.Request.Context(), "ingress_validate_ms", time.Since(ingressValidateStart)-bootstrapElapsed)
	}
	rawClientBody := body
	body, ok = h.normalizeOpenAIResponsesCompactRequest(c, reqLog, body)
	if !ok {
		recordIngressValidate()
		return
	}
	legacyCompact, nativeCompactionV2 := IsOpenAIResponsesCompactPath(c), IsBareOpenAIResponsesPath(c) && IsOpenAIRemoteCompactionV2Request(body)
	// A normalized body-signaled Compact stream can wait through admission and
	// execution. Start its delayed heartbeat here and stop it on return; errors
	// before the first beat can still choose JSON status, while later errors need a terminal.
	stopCompactKeepalive := h.backend.StartCompact(c, h.options.CompactKeepaliveInterval)
	defer stopCompactKeepalive()

	// Validate the original client JSON before accepting any compact-rewritten
	// copy so compact normalization cannot collapse duplicate or ambiguous keys.
	if err := requeststate.ValidateRequestObject(c.Request.Context(), rawClientBody); err != nil {
		recordIngressValidate()
		LogRequestBodyParseFailure(reqLog, rawClientBody, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyParseErrorMessage(err))
		return
	}
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		recordIngressValidate()
		LogRequestBodyParseFailure(reqLog, body, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyParseErrorMessage(err))
		return
	}
	// Release cached validation entries once ingress validation finishes so
	// streaming execution retains no admission memo state.
	requeststate.ClearBodyValidationMemo(c.Request.Context())
	// Retain prompt-replaced bytes for identity before effort and bootstrap
	// edits; affinity and cyber checks later use this view of the admitted client input.
	body = h.prompt.ApplyUserPromptReplacementToBody(c.Request.Context(), body, "openai_responses")
	sessionHashBody := body

	// Extract fields needed for validation using a borrowed view and cloned short string.
	modelResult := wirejson.ParseView(body).Get("model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		recordIngressValidate()
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := strings.Clone(modelResult.String())
	apiKey, err = resolveClientGroupForRequest(c, h.backend, apiKey, protocol.ProtocolOpenAIResponses)
	if err != nil {
		recordIngressValidate()
		writeClientGroupFallbackError(c, err, h.errorResponse)
		return
	}
	isCodexClient := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) || h.options.ForceCodexCLI
	if outcome := bindResponsesFeatures(c, apiKey, body, isCodexClient); outcome.status != 0 {
		recordIngressValidate()
		if outcome.policyDenied {
			h.backend.PolicyDenied(c)
		}
		h.errorResponse(c, outcome.status, outcome.kind, outcome.message)
		return
	}
	// Repair automation, delegation, and official Codex standalone missing-call-ID
	// outputs in one pass; session identity retains the pre-repair bytes.
	bootstrapStart := time.Now()
	normalizedBody, bootstrapResult := h.backend.NormalizeBootstraps(body, isCodexClient)
	if bootstrapResult.Changed() {
		body = normalizedBody
	}
	if bootstrapResult.AutomationChanged {
		reqLog.Info("openai.codex_automation_bootstrap_normalized",
			zap.String("normalization", "call_output_to_user_message"),
		)
	}
	if bootstrapResult.DelegationChanged {
		reqLog.Info("openai.codex_delegation_bootstrap_normalized",
			zap.String("normalization", "call_output_to_user_message"),
		)
	}
	if bootstrapResult.StandaloneChanged {
		reqLog.Info("openai.codex_standalone_output_normalized",
			zap.Int("rewritten_count", bootstrapResult.RewrittenCount),
			zap.Int("dropped_count", bootstrapResult.DroppedCount),
			zap.Strings("item_labels", bootstrapResult.ItemLabels),
		)
	}
	bootstrapElapsed = time.Since(bootstrapStart)
	timing.ObserveSubstage(c.Request.Context(), "bootstrap_ms", bootstrapElapsed)

	reqStream, ok := ParseOpenAICompatibleStream(body)
	if !ok {
		recordIngressValidate()
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", InvalidStreamFieldTypeMessage)
		return
	}
	if err := h.backend.ValidateTier(body); err != nil {
		recordIngressValidate()
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))
	previousResponseID := strings.Clone(strings.TrimSpace(wirejson.ParseView(body).Get("previous_response_id").String()))
	if previousResponseID != "" {
		previousResponseIDKind := h.backend.PreviousKind(previousResponseID)
		reqLog = reqLog.With(
			zap.Bool("has_previous_response_id", true),
			zap.String("previous_response_id_kind", previousResponseIDKind),
			zap.Int("previous_response_id_len", len(previousResponseID)),
		)
		if previousResponseIDKind == "message_id" {
			recordIngressValidate()
			reqLog.Warn("openai.request_validation_failed",
				zap.String("reason", "previous_response_id_looks_like_message_id"),
			)
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id must be a response.id (resp_*), not a message id")
			return
		}
		groupID := int64(0)
		if apiKey.GroupID != nil {
			groupID = *apiKey.GroupID
		}
		owned, ownershipErr := h.backend.ValidateOwner(
			c.Request.Context(),
			groupID,
			previousResponseID,
			subject.UserID,
			apiKey.ID,
		)
		if ownershipErr != nil {
			reqLog.Warn("openai.previous_response_owner_lookup_failed", zap.Error(ownershipErr))
		}
		if !owned {
			recordIngressValidate()
			reqLog.Warn("openai.request_validation_failed", zap.String("reason", "previous_response_owner_mismatch"))
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id is not available for this user")
			return
		}
	}
	h.backend.SetOwner(c, subject.UserID, apiKey.ID)
	recordIngressValidate()

	if !h.moderateText(c, in, apiKey, reqLog, reqModel, reqStream, body) {
		return
	}

	groupMappingRoutePlan, admitted, err := bindTextRoute(c, apiKey.Group, h.backend.Plan(c.Request.Context(), apiKey, reqModel), protocol.ProtocolOpenAIResponses, body)
	if err != nil {
		h.errorResponse(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}
	groupMapping := groupMappingRoutePlan.Mapping()
	forwardBody, routingModel, forwardImageIntent := h.backend.ImageIntent(reqModel, admitted, groupMapping, h.backend.Platform(apiKey))
	forwardModel := strings.TrimSpace(routingModel)
	if forwardModel == "" {
		forwardModel = reqModel
	}
	// Client-declared image intent controls permissions, concurrency, and provider capability; broader intent
	// guides tools and billing.
	imageIntent := h.backend.ExplicitImageIntent("/v1/responses", routingModel, forwardBody)
	selectionCtx := media.WithResponsesImageSelection(c.Request.Context(), forwardBody, isCodexClient)
	if imageIntent {
		// Use group-mapped client image intent for the image-family concurrency marker.
		selectionCtx = h.backend.ImageContext(selectionCtx)
	}
	if imageIntent && !h.backend.AllowsImages(apiKey) {
		h.backend.FeatureDenied(c)
		h.errorResponse(c, http.StatusForbidden, "permission_error", h.backend.ImagePermissionMessage())
		return
	}
	var releaseImage func()
	defer func() {
		if releaseImage != nil {
			releaseImage()
		}
	}()
	if imageIntent {
		var acquired bool
		releaseImage, acquired = h.backend.ImageSlot(c, in.started, true)
		if !acquired {
			return
		}
	}
	in.acquireImage = func() bool {
		if releaseImage != nil || imageIntent {
			return true
		}
		var acquired bool
		releaseImage, acquired = h.backend.ImageSlot(c, in.started, false)
		return acquired
	}

	h.backend.SeedImageIntent(c, groupMapping.Mapped, forwardImageIntent)

	// Validate function_call_output context before forwarding to prevent upstream 400 errors.
	if !h.backend.ValidateTools(c, body, reqLog) {
		return
	}

	requestPlatform := EffectiveAPIKeyPlatform(c, apiKey)
	capability := textflow.RequiredResponsesCapability(imageIntent, nativeCompactionV2, legacyCompact, requestPlatform)
	h.dispatchText(c, in, apiKey, reqLog, execution.Request{
		Route: groupMappingRoutePlan, Body: body, Model: reqModel, Stream: reqStream,
		AttemptBody: forwardBody, Text: execution.TextState{
			SessionHashBody: sessionHashBody, ForwardModel: forwardModel,
			PreviousResponseID: previousResponseID, NativeCompactionV2: nativeCompactionV2,
			LegacyCompact: legacyCompact, RequireCompact: legacyCompact,
			SelectionContext: selectionCtx, RequiredCapability: capability,
		},
	})
}
