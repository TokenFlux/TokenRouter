package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// text_chat.go admits Chat Completions requests and prepares their
// routing and session identities.
// Chat admission validates stream and tier before provider execution. Prompt
// replacement occurs before model policy and session derivation so later
// checks use the rewritten client body, while logs and client errors retain
// the original requested model. Image-only eligibility uses the final provider
// model during selection.
//
// Group route mapping and function-tool use are captured before moderation. User
// admission can wait and start output, so eligibility is checked afterward and
// its rejection uses the resulting started flag. Provider affinity, explicit
// session isolation and upstream prompt-cache seeds are then derived
// separately. Only explicit identity enters session isolation, while the
// admitted body, route and output-state pointer reach one synchronous
// execution call with deferred request and slot cleanup.

// ChatCompletions admits a Chat HTTP request and invokes the bound text
// executor. Authentication and dependency checks precede lenient body reading;
// prompt replacement, model/group resolution, effort policy and strict
// stream/tier validation prepare the canonical request.
//
// Request context retains function-tool use for candidate checks after each
// provider's model mapping. Observations and execution attribution keep the
// client model. After user-slot waiting, Eligibility runs the configured
// funding admission and its normal RPM path. Session affinity and cache seeds
// are distinct from explicit isolation identity, and cyber/session rejection
// stops before Execute. Returned request and slot cleanup remain deferred
// until synchronous execution or an earlier rejection ends the handler.
func (h *TextHandler) ChatCompletions(c *gin.Context) {
	h.serveText(c, protocol.ProtocolOpenAIChatCompletions)
}

func (h *TextHandler) prepareChat(c *gin.Context, in *textIngress) {
	apiKey, reqLog, body := in.key, in.log, in.body
	var err error
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		gatewayhttp.LogRequestBodyParseFailure(reqLog, body, err)
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.RequestBodyParseErrorMessage(err))
		return
	}
	// Release cached validation entries once ingress validation finishes so
	// streaming execution retains no admission memo state.
	requeststate.ClearBodyValidationMemo(c.Request.Context())
	// Replace user prompts before model resolution, moderation, and session hashing so later steps share the
	// rewritten body.
	body = h.prompt.ApplyUserPromptReplacementToBody(c.Request.Context(), body, "chat_completions")

	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := modelResult.String()
	apiKey, err = gatewayhttp.ResolveClientGroupForRequest(c, h.bindings.ClientGroupFallback, apiKey, protocol.ProtocolOpenAIChatCompletions)
	if err != nil {
		gatewayhttp.WriteClientGroupFallbackError(c, err, h.errorResponse)
		return
	}
	// Responses-shaped Cursor requests enter here before conversion. Enforce
	// the same file boundary and reject controls a Chat response cannot express.
	if gjson.GetBytes(body, "input").Exists() {
		if outcome := gatewayhttp.BindResponsesFeatures(c, apiKey, body, false); outcome != nil {
			h.errorResponse(c, outcome.Status, outcome.Type, outcome.Message)
			return
		}
		if requeststate.ResponsesFeatures(c.Request.Context()).Native() {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "Use /v1/responses for native Responses features")
			return
		}
	}
	reqStream, ok := gatewayhttp.ParseOpenAICompatibleStream(body)
	if !ok {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", gatewayhttp.InvalidStreamFieldTypeMessage)
		return
	}
	if _, err := protocolopenai.ValidateServiceTierField(body); err != nil {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	// Capture function-tool use once so candidate filtering can check the final
	// provider route without parsing the body again after model mapping.
	if protocolopenai.ChatUsesFunctionTools(body) {
		c.Request = c.Request.WithContext(requeststate.WithChatFunctionTools(c.Request.Context()))
	}
	groupMappingRoutePlan, admitted, err := gatewayhttp.BindTextRoute(c, apiKey.Group, h.Plan(c.Request.Context(), apiKey, reqModel), protocol.ProtocolOpenAIChatCompletions, body)
	if err != nil {
		h.errorResponse(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}

	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	if !h.moderateText(c, in, apiKey, reqLog, reqModel, reqStream, body) {
		return
	}

	h.dispatchText(c, in, apiKey, reqLog, &textSession{
		groupMapping: groupMappingRoutePlan.Mapping(), body: body, reqModel: reqModel, reqStream: reqStream,
		forwardBody: admitted,
	})
}
