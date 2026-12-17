package httpapi

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// openai_text_messages.go admits Messages requests and prepares group mapping
// and session isolation.
// Messages protocol permission is checked before body reading and dependency
// processing in this entry. Admission reads streaming preference through gjson
// coercion, while Chat uses a stricter field parser; later Messages conversion
// still owns its own protocol decoding and compatibility decisions.
//
// Moderation precedes group route planning here, and the normalized group
// model is retained for provider-layer mapping while client model identity
// stays available for observations. User-slot admission precedes the
// configured eligibility call. Selection and prompt-cache seeds can use Claude
// Code metadata, but explicit session isolation follows its own
// header/metadata precedence. The handler then passes this admitted state and
// live output flag into synchronous execution, retaining request and slot
// cleanup until return.

// Messages admits HTTP Messages input for compatible text execution. It
// validates key, acting subject and group protocol permission before body
// reading. It resolves client identity and applies effort to the group model
// before selection. Stream preference uses gjson Bool coercion.
//
// Moderation runs before group model mapping and provider-layer model
// preparation. After user-slot waiting, the configured Eligibility call checks
// admission before cyber/session handling and Execute. Claude Code metadata
// can refine affinity/cache identity, and missing explicit header identity can
// use metadata session isolation under its gateway source. Client model,
// mapped provider model and prompt-cache seed remain separate execution
// values, with request and slot cleanup deferred through all exits.
func (h *TextHandler) Messages(c *gin.Context) {
	h.serveText(c, protocol.ProtocolAnthropicMessages)
}

func (h *TextHandler) prepareMessages(c *gin.Context, in *textIngress) {
	apiKey, reqLog, body := in.key, in.log, in.body
	var err error
	if err := requeststate.ValidateRequestObject(c.Request.Context(), body); err != nil {
		LogRequestBodyParseFailure(reqLog, body, err)
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", RequestBodyParseErrorMessage(err))
		return
	}
	// Replace user prompts before model resolution, moderation, and session hashing so later steps share the
	// rewritten body.
	body = h.prompt.ApplyUserPromptReplacementToBody(c.Request.Context(), body, "anthropic_messages")

	modelResult := gjson.GetBytes(body, "model")
	if !modelResult.Exists() || modelResult.Type != gjson.String || modelResult.String() == "" {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return
	}
	reqModel := modelResult.String()
	// Custom test/backends can omit the optional preparer. Use the shared
	// client-context validation so this entry still binds identity before group selection.
	if preparer, ok := h.backend.(interface {
		// PrepareMessages binds and validates client identity before group fallback
		// and provider selection. A returned error produces this entry's Messages
		// validation rejection before moderation or the execution loop can run.
		PrepareMessages(*gin.Context, []byte) error
	}); ok {
		if err := preparer.PrepareMessages(c, body); err != nil {
			h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
	} else if err := PrepareMessageClientContext(c, body, nil); err != nil {
		h.anthropicErrorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	apiKey, err = resolveClientGroupForRequest(c, h.backend, apiKey, protocol.ProtocolAnthropicMessages)
	if err != nil {
		writeClientGroupFallbackError(c, err, h.anthropicErrorResponse)
		return
	}
	reqStream := gjson.GetBytes(body, "stream").Bool()

	reqLog = reqLog.With(zap.String("model", reqModel), zap.Bool("stream", reqStream))

	if !h.moderateText(c, in, apiKey, reqLog, reqModel, reqStream, body) {
		return
	}

	groupMappingMsgRoutePlan, admitted, err := bindTextRoute(c, apiKey.Group, h.backend.Plan(c.Request.Context(), apiKey, reqModel), protocol.ProtocolAnthropicMessages, body)
	if err != nil {
		h.anthropicErrorResponse(c, http.StatusForbidden, "permission_error", err.Error())
		return
	}
	groupMappingMsg := groupMappingMsgRoutePlan.Mapping()
	groupMappedModel := strings.TrimSpace(groupMappingMsg.MappedModel)
	if groupMappedModel == "" {
		groupMappedModel = reqModel
	}
	providerLayerModel := h.backend.MessageProviderModel(c.Request.Context(), apiKey, groupMappedModel)

	h.dispatchText(c, in, TextCall{
		Route: groupMappingMsgRoutePlan, Mapping: groupMappingMsg, Key: apiKey, Log: reqLog, Body: body, Model: reqModel, Stream: reqStream,
		ForwardBody: admitted, ProviderLayerModel: providerLayerModel,
	})
}
