package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools_handler.go admits DeepSeek standalone Search and Fetch HTTP
// requests and delegates provider failover execution to request-scoped ports.
// Both endpoints accept model-less JSON payloads, validate required fields
// before moderation and user-slot acquisition, recheck funding after waiting,
// and present terminal errors when no upstream response was committed.

// DeepSeekToolsHTTPExecution runs one DeepSeek Search or Fetch failover loop
// and presents its terminal error when no output has been written.
type DeepSeekToolsHTTPExecution interface {
	// Execute selects DeepSeek providers, retries eligible failures up to
	// maxSwitches transitions, and submits mandatory usage recording on success.
	Execute(ctx context.Context, maxSwitches int) error
	// End presents a terminal execution error while the HTTP response remains
	// unwritten, leaving committed upstream payloads untouched.
	End(err error)
}

// DeepSeekToolsHTTPPorts supplies moderation and per-request execution
// construction for DeepSeek standalone Search and Fetch handlers.
type DeepSeekToolsHTTPPorts interface {
	// NewDeepSeekTool captures authenticated request state and validated tool
	// input for one serial provider failover execution.
	NewDeepSeekTool(c *gin.Context, kind deepseek.ToolKind, input AuxiliaryHTTPInput, log *zap.Logger, stream *bool) DeepSeekToolsHTTPExecution
	// ModerateDeepSeekTool checks extracted query or URL text and reports
	// whether the request was blocked with a client error already written.
	ModerateDeepSeekTool(c *gin.Context, log *zap.Logger, model string, text string) bool
}

// DeepSeekSearch handles POST /v1/tools/search and its /tools/search alias.
func (h *AuxiliaryHandler) DeepSeekSearch(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolSearch)
}

// DeepSeekFetch handles POST /v1/tools/fetch and its /tools/fetch alias.
func (h *AuxiliaryHandler) DeepSeekFetch(c *gin.Context) {
	h.handleDeepSeekTool(c, deepseek.ToolFetch)
}

// handleDeepSeekTool validates standalone Search or Fetch admission, runs
// content moderation, acquires user concurrency, checks funding, and executes
// serial DeepSeek provider failover.
func (h *AuxiliaryHandler) handleDeepSeekTool(c *gin.Context, kind deepseek.ToolKind) {
	done, accepted := h.BeginRequest(c, "deepseek")
	if !accepted {
		return
	}
	defer done()

	stream := false
	defer h.base.recoverMedia(c, &stream)
	started := time.Now()
	access, ok := h.ports.Access(c)
	if !ok || !access.HasGroup {
		h.ports.Error(c, http.StatusUnauthorized, "authentication_error", "Invalid API key")
		return
	}
	subject, ok := h.ports.Subject(c)
	if !ok {
		h.ports.Error(c, http.StatusInternalServerError, "api_error", "User context not found")
		return
	}
	log := h.ports.Logger(c, "handler.deepseek_tools."+string(kind), zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID))
	ports, ok := h.ports.(DeepSeekToolsHTTPPorts)
	if !ok {
		h.ports.Error(c, http.StatusServiceUnavailable, "api_error", "DeepSeek tools are not configured")
		return
	}
	if !h.ports.Dependencies(c, log) {
		return
	}
	h.ports.BindErrors(c)
	body, ok := h.base.readBody(c)
	if !ok {
		return
	}
	moderationText, err := deepseek.ValidateToolRequest(kind, body)
	if err != nil {
		h.ports.ParseFailure(log, body)
		h.ports.Error(c, http.StatusBadRequest, "invalid_request_error", RequestBodyParseErrorMessage(err))
		return
	}
	logicalModel := kind.LogicalModel()
	h.ports.ObserveRequest(c, logicalModel, false, true)
	if ports.ModerateDeepSeekTool(c, log, logicalModel, moderationText) {
		return
	}
	h.ports.AuthLatency(c, time.Since(started))
	release, ok := h.ports.AcquireUser(c, subject, false, &stream, log)
	if !ok {
		return
	}
	if release != nil {
		defer release()
	}
	if failure := h.ports.Billing(c); failure != nil {
		if failure.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
		}
		h.ports.Error(c, failure.Status, failure.Code, failure.Message)
		return
	}
	run := ports.NewDeepSeekTool(c, kind, AuxiliaryHTTPInput{Subject: subject, Model: logicalModel, Body: body}, log, &stream)
	run.End(run.Execute(c.Request.Context(), h.ports.MaxSwitches()))
}
