package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/counting"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	gatewaytelemetry "github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// input_tokens.go validates Responses input-token requests and prepares mapped
// counting input after funding admission.
// Responses input-token preflight checks a request without generating an answer
// or submitting usage completion. Continuation references are validated for
// response-ID spelling and grouped user ownership before funding eligibility
// and group route planning, and the original requested model remains separate
// from the mapped routing name passed into the counting attempt adapter.
//
// A nonempty mapped model rewrites the counting body and supplies
// RoutingModel, while Model retains the trimmed client name for subsequent
// error presentation. Session hashing uses those prepared bytes after mapping,
// matching the body passed to the count adapter. The handler binds the same
// route plan and client protocol in request context before constructing that
// adapter, so downstream selection can interpret the mapped payload and any
// continuation target with the group decision that produced it.

// InputTokensCall retains requested and routed identity for Responses counting
// execution.
type InputTokensCall struct {
	Key  *apikey.APIKey // authenticated effective API Key
	Body []byte         // mapped counting request bytes
	// Model, RoutingModel, PreviousResponseID, Platform and SessionHash
	// describe the same counting request. Model retains the client request
	// name; RoutingModel names the mapped selection model; PreviousResponseID
	// names an optional validated continuation response; Platform constrains
	// eligible provider candidates; SessionHash is the sticky selection seed
	// for that counting request.
	Model, RoutingModel, PreviousResponseID, Platform, SessionHash string
	// request counting diagnostic logger
	Log *zap.Logger
}

// ResponsesInputTokens executes authenticated Responses input-token preflight
// under the request activity barrier. It validates protocol permission, JSON
// model input, and any supplied previous_response_id ownership, checks funding
// eligibility, then binds the group route and mapped body before opening the
// bounded text counting loop. This path performs no generation completion
// submission; selected resource handling belongs to its execution adapter.
func (h *OpenAITokensHandler) ResponsesInputTokens(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	requestStart := time.Now()
	apiKey, ok := h.backend.Access(c)
	if !ok {
		h.errorResponse(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	reqLog := RequestLogger(c, "handler.openai_gateway.responses_input_tokens",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID))
	if apiKey.Group != nil && !(&routing.Group{AllowedProtocols: apiKey.Group.AllowedProtocols}).AllowsClientProtocol(capability.ProtocolOpenAIResponses) {
		h.backend.PolicyDenied(c)
		h.errorResponse(c, http.StatusForbidden, "permission_error", "This group does not allow OpenAI Responses requests")
		return
	}
	if !h.backend.Dependencies(c, reqLog) {
		return
	}

	ensureRequestValidationMemo(c)
	body, err := ReadLenientJSONRequestBodyWithPrealloc(c.Request, h.options.MaxBodyBytes)
	if err != nil {
		if maxErr, ok := openAITextMaxBytesError(err); ok {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", BodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyReadErrorMessage(err))
		return
	}
	if len(body) == 0 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyParseErrorMessage(err))
		return
	}
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || strings.TrimSpace(modelResult.String()) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := strings.TrimSpace(modelResult.String())
	codex := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
	if outcome := bindResponsesFeatures(c, apiKey, body, codex); outcome.status != 0 {
		if outcome.policyDenied {
			h.backend.PolicyDenied(c)
		}
		h.errorResponse(c, outcome.status, outcome.kind, outcome.message)
		return
	}
	prevField := wirejson.ParseView(body).Get("previous_response_id")
	if prevField.Exists() && prevField.Type != gjson.Null && prevField.Type != gjson.String {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id must be a string")
		return
	}
	previousResponseID := strings.Clone(strings.TrimSpace(prevField.String()))
	if previousResponseID != "" {
		previousResponseIDKind := h.backend.PreviousKind(previousResponseID)
		if previousResponseIDKind == "message_id" {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id must be a response.id (resp_*), not a message id")
			return
		}
		groupID := int64(0)
		if apiKey.GroupID != nil {
			groupID = *apiKey.GroupID
		}
		owned, ownershipErr := h.backend.ValidateOwner(c.Request.Context(), groupID, previousResponseID, subject.UserID, apiKey.ID)
		if ownershipErr != nil {
			reqLog.Warn("openai_responses_input_tokens.previous_response_owner_lookup_failed", zap.Error(ownershipErr))
		}
		if !owned {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id is not available for this user")
			return
		}
	}
	h.backend.ObserveRequest(c, reqModel, false)
	h.backend.ObserveEndpoint(c, false)

	subscription, _ := SubscriptionFromContext(c)
	if err := h.backend.Eligibility(c.Request.Context(), apiKey, subscription); err != nil {
		reqLog.Info("openai_responses_input_tokens.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := BillingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	h.backend.AuthLatency(c, time.Since(requestStart).Milliseconds())

	// Plan after funding eligibility and retain the client model
	// separately, so mapped request bytes and selection use the group route
	// without losing request attribution.
	groupMappingRoutePlan := h.backend.Plan(c.Request.Context(), apiKey, reqModel).WithClientProtocol(capability.ProtocolOpenAIResponses)
	groupMappingRoutePlan, body, err = bindTextRoute(c, apiKey.Group, groupMappingRoutePlan, capability.ProtocolOpenAIResponses, body)
	if err != nil {
		h.errorResponse(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}
	groupMapping := groupMappingRoutePlan.Mapping()

	routingModel := reqModel
	if strings.TrimSpace(groupMapping.MappedModel) != "" {
		routingModel = strings.TrimSpace(groupMapping.MappedModel)
		body = h.backend.MappedBodyCache(body)(true, routingModel)
	}
	requestPlatform := h.backend.Platform(apiKey)
	sessionHash := h.backend.SessionHash(c, OpenAISelectionSession, body)
	observe := failover.Observe(gatewaytelemetry.Failover)
	if observer, ok := h.backend.(interface {
		FailoverObservation(context.Context, string, map[string]any)
	}); ok {
		observe = observer.FailoverObservation
	}
	counting.RunInputTokens(
		h.backend.InputTokensExecution(c, InputTokensCall{Key: apiKey, Body: body, Model: reqModel, RoutingModel: routingModel, PreviousResponseID: previousResponseID, Platform: requestPlatform, SessionHash: sessionHash, Log: reqLog}),
		h.options.MaxSwitches,
		observe,
	)
}
