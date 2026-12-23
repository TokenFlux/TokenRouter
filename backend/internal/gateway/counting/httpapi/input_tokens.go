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
	"github.com/TokenFlux/TokenRouter/internal/gateway/clientmeta"
	"github.com/TokenFlux/TokenRouter/internal/gateway/counting"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	gatewaysession "github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewaytelemetry "github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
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
	reqLog := gatewayhttp.RequestLogger(c, "handler.openai_gateway.responses_input_tokens",
		zap.Int64("user_id", subject.UserID),
		zap.Int64("api_key_id", apiKey.ID),
		zap.Any("group_id", apiKey.GroupID))
	if apiKey.Group != nil && !(&routing.Group{AllowedProtocols: apiKey.Group.AllowedProtocols}).AllowsClientProtocol(protocol.ProtocolOpenAIResponses) {
		gatewayhttp.MarkOpsClientBusinessLimited(c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		h.errorResponse(c, http.StatusForbidden, "permission_error", "This group does not allow OpenAI Responses requests")
		return
	}
	if !h.backend.Dependencies(c, reqLog) {
		return
	}

	gatewayhttp.EnsureRequestValidationMemo(c)
	body, err := gatewayhttp.ReadLenientJSONRequestBodyWithPrealloc(c.Request, h.options.MaxBodyBytes)
	if err != nil {
		if maxErr, ok := gatewayhttp.RequestBodyLimitError(err); ok {
			h.errorResponse(c, http.StatusRequestEntityTooLarge, "invalid_request_error", gatewayhttp.BodyTooLargeMessage(maxErr.Limit))
			return
		}
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.RequestBodyReadErrorMessage(err))
		return
	}
	if len(body) == 0 {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return
	}
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.RequestBodyParseErrorMessage(err))
		return
	}
	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || strings.TrimSpace(modelResult.String()) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := strings.TrimSpace(modelResult.String())
	codex := clientmeta.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator"))
	if outcome := gatewayhttp.BindResponsesFeatures(c, apiKey, body, codex); outcome != nil {
		h.errorResponse(c, outcome.Status, outcome.Type, outcome.Message)
		return
	}
	prevField := wirejson.ParseView(body).Get("previous_response_id")
	if prevField.Exists() && prevField.Type != gjson.Null && prevField.Type != gjson.String {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id must be a string")
		return
	}
	previousResponseID := strings.Clone(strings.TrimSpace(prevField.String()))
	if previousResponseID != "" {
		previousResponseIDKind := protocolopenai.ClassifyOpenAIPreviousResponseIDKind(previousResponseID)
		if previousResponseIDKind == "message_id" {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id must be a response.id (resp_*), not a message id")
			return
		}
		groupID := int64(0)
		if apiKey.GroupID != nil {
			groupID = *apiKey.GroupID
		}
		owned, ownershipErr := gatewaysession.ValidateHTTPResponseOwner(c.Request.Context(), h.backend.ResponseOwner, groupID, previousResponseID, subject.UserID, apiKey.ID)
		if ownershipErr != nil {
			reqLog.Warn("openai_responses_input_tokens.previous_response_owner_lookup_failed", zap.Error(ownershipErr))
		}
		if !owned {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "previous_response_id is not available for this user")
			return
		}
	}
	gatewayhttp.SetOpsRequestContext(c, reqModel, false)
	gatewayhttp.SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(false, false)))

	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	if err := h.backend.Funding.CheckKey(c.Request.Context(), apikey.CopyAPIKey(apiKey), subscription, "", false); err != nil {
		reqLog.Info("openai_responses_input_tokens.billing_eligibility_check_failed", zap.Error(err))
		status, code, message, retryAfter := gatewayhttp.BillingErrorDetails(err)
		if retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		h.errorResponse(c, status, code, message)
		return
	}
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(requestStart).Milliseconds())

	// Plan after funding eligibility and retain the client model
	// separately, so mapped request bytes and selection use the group route
	// without losing request attribution.
	groupMappingRoutePlan := h.backend.Execution.PlanTokenRoute(c.Request.Context(), apikey.CopyAPIKey(apiKey), reqModel).WithClientProtocol(protocol.ProtocolOpenAIResponses)
	groupMappingRoutePlan, body, err = gatewayhttp.BindTextRoute(c, apiKey.Group, groupMappingRoutePlan, protocol.ProtocolOpenAIResponses, body)
	if err != nil {
		h.errorResponse(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}
	groupMapping := groupMappingRoutePlan.Mapping()

	routingModel := reqModel
	if strings.TrimSpace(groupMapping.MappedModel) != "" {
		routingModel = strings.TrimSpace(groupMapping.MappedModel)
		body = protocolopenai.ReplaceModelInBody(body, routingModel)
	}
	// Count selection is intentionally unrestricted by platform. The resolved
	// group and protocol determine which providers are available.
	call := InputTokensCall{
		Key: apikey.CopyAPIKey(apiKey), Body: body, Model: reqModel, RoutingModel: routingModel,
		PreviousResponseID: previousResponseID, SessionHash: h.backend.Execution.TokenSessionHash(c, body), Log: reqLog,
	}
	counting.RunInputTokens(&inputTokensAttempt{ports: h.backend, c: c, call: call}, h.options.MaxSwitches, gatewaytelemetry.Failover)
}
