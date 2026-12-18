package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
)

// gemini_native_bindings.go supplies URL validation and signature affinity for Gemini actions.

// GeminiServices supplies the model-action dependencies of the text handler.
type GeminiServices struct {
	Sessions    GeminiSessions
	Images      *OpenAIHTTPResources
	Concurrency *ConcurrencyHelper
}

// GeminiSessions provides the current session binding for signature validation.
type GeminiSessions interface {
	SafeModelSegment(string) bool
	CachedSession(context.Context, *int64, string) (int64, error)
	Prefetch(*gin.Context, int64, int64)
}

// GeminiHTTPBindings supplies routing and persistent session callbacks.
type GeminiHTTPBindings struct {
	ValidateModel func(string) bool
	Lookup        func(context.Context, *int64, string) (int64, error)
}

func (p GeminiHTTPBindings) CachedSession(ctx context.Context, groupID *int64, hash string) (int64, error) {
	return p.Lookup(ctx, groupID, hash)
}

func (p GeminiHTTPBindings) SafeModelSegment(model string) bool { return p.ValidateModel(model) }

func (p GeminiHTTPBindings) Prefetch(c *gin.Context, providerID, groupID int64) {
	c.Request = c.Request.WithContext(requeststate.WithPrefetchedStickySession(c.Request.Context(), providerID, groupID))
}
