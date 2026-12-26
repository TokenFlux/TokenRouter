package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// handler.go admits standalone DeepSeek tools before upload parsing.

const deepSeekUploadBodyLimit = 104 << 20

// Handler owns the HTTP entry and its selected provider exchanges.
type Handler struct {
	gatewayhttp.Operation

	DeepSeekTools func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider, deepseek.ToolKind, deepseek.PreparedToolRequest) (deepseek.ToolResult, error)
}

// Media-bearing requests have endpoint-specific limits and must stay out
// of parse diagnostics, including malformed JSON containing inline images.
func toolUploadLimit(kind deepseek.ToolKind) int64 {
	switch kind {
	case deepseek.ToolSearch:
		return deepseek.MaxSearchBodyBytes
	case deepseek.ToolOCR, deepseek.ToolASR:
		return deepSeekUploadBodyLimit
	default:
		return 0
	}
}

// DeepSeekSearch handles POST /v1/tools/search and its /tools/search alias.
func (h *Handler) DeepSeekSearch(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolSearch)
}

// DeepSeekFetch handles POST /v1/tools/fetch and its /tools/fetch alias.
func (h *Handler) DeepSeekFetch(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolFetch)
}

// DeepSeekOCR handles POST /v1/tools/ocr and its /tools/ocr alias.
func (h *Handler) DeepSeekOCR(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolOCR)
}

// DeepSeekTTS handles POST /v1/tools/tts and its /tools/tts alias.
func (h *Handler) DeepSeekTTS(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolTTS)
}

// DeepSeekASR handles POST /v1/tools/asr and its /tools/asr alias.
func (h *Handler) DeepSeekASR(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolASR)
}

// handleDeepSeekTool validates standalone DeepSeek tool admission, acquires
// user concurrency, rechecks post-wait funding, bounds and validates the JSON
// or multipart body, moderates text and images, and executes
// serial DeepSeek provider failover. User admission and funding precede body
// reads so concurrency-limited or unfunded callers cannot buffer large uploads.
func (h *Handler) handleDeepSeekTool(c *gin.Context, kind deepseek.ToolKind) {
	done, accepted := h.BeginRequest(c, "deepseek")
	if !accepted {
		return
	}
	defer done()

	stream := false
	defer gatewayhttp.RecoverOutput(c, &stream)
	started := time.Now()
	access, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok || access.Group == nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	logicalModel := kind.LogicalModel()
	log := gatewayhttp.RequestLogger(c, "handler.deepseek_tools."+string(kind), zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID), zap.String("model", logicalModel))
	if !h.Dependencies.Ensure(c, log) {
		return
	}
	gatewayhttp.ObserveOperationRequest(c, logicalModel, false, true)
	h.BindErrors(c)
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(started).Milliseconds())
	// Acquire user concurrency and recheck post-wait funding before reading the
	// request body so queued or zero-balance callers cannot buffer large uploads.
	release, ok := h.AcquireUser(c, subject.UserID, subject.Concurrency, false, &stream, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	if failure := h.FundingFailure(c, false); failure != nil {
		if failure.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, failure.Status, failure.Code, failure.Message)
		return
	}
	limit := toolUploadLimit(kind)
	if limit > 0 && c.Request.Body != nil {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	}
	body, ok := gatewayhttp.ReadOperationBody(c, gatewayhttp.DefaultOpenAIErrorOutput().WriteError)
	if !ok {
		return
	}
	// Compressed bodies can grow past the transport limit during decoding.
	if limit > 0 && int64(len(body)) > limit {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusRequestEntityTooLarge, "invalid_request_error", gatewayhttp.BodyTooLargeMessage(limit))
		return
	}
	prepared, err := deepseek.PrepareToolRequest(kind, c.GetHeader("Content-Type"), body)
	if err != nil {
		if limit == 0 {
			gatewayhttp.LogRequestBodyParseFailure(log, body, nil)
		}
		errMsg := gatewayhttp.RequestBodyParseErrorMessage(err)
		if validationErr, isValidation := errors.AsType[*deepseek.RequestValidationError](err); isValidation {
			errMsg = validationErr.Error()
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, http.StatusBadRequest, "invalid_request_error", errMsg)
		return
	}
	if h.moderate(c, log, kind, &prepared) {
		return
	}
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	run := &deepSeekToolRun{h: h, c: c, key: access, subscription: subscription, log: log, stream: &stream, kind: kind, prepared: prepared, userID: subject.UserID}
	run.renderFailure(run.Execute(c.Request.Context(), h.MaxSwitches))
}
