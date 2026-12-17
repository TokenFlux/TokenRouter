package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
)

// gemini_native_bindings.go supplies URL validation and digest recovery for Gemini actions.

// GeminiServices supplies the model-action dependencies of the text handler.
type GeminiServices struct {
	Sessions    GeminiSessions
	Images      *OpenAIHTTPResources
	Concurrency *ConcurrencyHelper
	NewID       func() string
	Executor    execution.Executor
}

// GeminiSessions provides the digest fallback after a sticky miss.
type GeminiSessions interface {
	SafeModelSegment(string) bool
	CachedSession(context.Context, *int64, string) (int64, error)
	Prefetch(*gin.Context, int64, int64)
	DigestChain(*protocolgemini.GeminiRequest) string
	PrefixHash(int64, int64, string, string, string, string) string
	FindSession(context.Context, int64, string, string) (string, int64, string, bool)
	DigestSessionKey(string, string) string
	BindSticky(context.Context, *int64, string, int64) error
}

// GeminiHTTPBindings supplies routing and persistent session callbacks.
type GeminiHTTPBindings struct {
	ValidateModel func(string) bool
	Lookup        func(context.Context, *int64, string) (int64, error)
	Find          func(context.Context, int64, string, string) (string, int64, string, bool)
	Bind          func(context.Context, *int64, string, int64) error
}

func (p GeminiHTTPBindings) CachedSession(ctx context.Context, groupID *int64, hash string) (int64, error) {
	return p.Lookup(ctx, groupID, hash)
}

func (p GeminiHTTPBindings) SafeModelSegment(model string) bool { return p.ValidateModel(model) }

func (p GeminiHTTPBindings) Prefetch(c *gin.Context, providerID, groupID int64) {
	c.Request = c.Request.WithContext(requeststate.WithPrefetchedStickySession(c.Request.Context(), providerID, groupID))
}

func (p GeminiHTTPBindings) DigestChain(request *protocolgemini.GeminiRequest) string {
	return session.BuildGeminiDigestChain(request)
}

// PrefixHash hashes caller, Key, client and model inputs for digest lookup.
func (p GeminiHTTPBindings) PrefixHash(userID, keyID int64, ip, agent, platform, model string) string {
	return session.GenerateGeminiPrefixHash(userID, keyID, ip, agent, platform, model)
}

// FindSession delegates group-scoped prefix and chain matching to the
// configured callback. Callers use its presence flag before interpreting the
// returned UUID, provider identity and matched chain.
func (p GeminiHTTPBindings) FindSession(ctx context.Context, groupID int64, prefix, chain string) (string, int64, string, bool) {
	return p.Find(ctx, groupID, prefix, chain)
}

// DigestSessionKey returns the sticky key for a digest prefix and UUID.
func (p GeminiHTTPBindings) DigestSessionKey(prefix, id string) string {
	return session.GenerateGeminiDigestSessionKey(prefix, id)
}

// BindSticky writes the selected provider association through the bound
// session callback. The callback owns persistence and expiration; native
// admission can continue after an unsuccessful best-effort binding write.
func (p GeminiHTTPBindings) BindSticky(ctx context.Context, groupID *int64, key string, providerID int64) error {
	return p.Bind(ctx, groupID, key, providerID)
}
