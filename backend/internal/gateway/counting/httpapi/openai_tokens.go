package httpapi

import (
	"github.com/gin-gonic/gin"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
)

// openai_tokens.go defines token-count HTTP handlers and their
// protocol-specific error output.
// Token-count HTTP entries read authenticated routing and funding state before
// opening dedicated count attempts. The backend interface supplies synchronous
// observation and selection adapters; the handler keeps generation completion
// out of its available operations and shares protocol-specific error output.

// OpenAITokenOptions defines request-body and provider-switch budgets for
// auxiliary counting.
type OpenAITokenOptions struct {
	MaxBodyBytes int64 // maximum inbound body bytes
	// MaxSwitches bounds provider changes in Responses preflight. A
	// nonpositive allowance still permits the initial selection and its
	// same-provider retry budget.
	MaxSwitches int
}

// OpenAITokensHandler serves auxiliary token counts with protocol-specific HTTP
// errors.
type OpenAITokensHandler struct {
	gatewayhttp.RequestLifetime                            // shared request activity admission
	options                     OpenAITokenOptions         // auxiliary request-counting budgets
	backend                     OpenAITokenPorts           // app-bound token entry operations
	prompt                      gatewayhttp.MessagesPrompt // Messages prompt-replacement capability
}

// NewOpenAITokensHandler binds auxiliary counting budgets, backend operations,
// and prompt replacement. Dependencies remain shared references supplied by app
// assembly. The constructor performs no readiness checks; handlers invoke
// backend dependency validation when required.
func NewOpenAITokensHandler(options OpenAITokenOptions, backend OpenAITokenPorts, prompt gatewayhttp.MessagesPrompt) *OpenAITokensHandler {
	return &OpenAITokensHandler{options: options, backend: backend, prompt: prompt}
}

// errorResponse writes an OpenAI token-entry error through the shared request
// output.
func (h *OpenAITokensHandler) errorResponse(c *gin.Context, status int, kind, message string) {
	writeOpenAITokenError(c, status, kind, message)
}

// writeOpenAITokenError writes token-entry errors with request correlation and
// Compact output handling. A committed Compact keepalive uses the shared
// streaming-aware writer and Ops error marking; callers supply the desired
// status, error kind, and safe client message.
func writeOpenAITokenError(c *gin.Context, status int, kind, message string) {
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, status, kind, message)
}
