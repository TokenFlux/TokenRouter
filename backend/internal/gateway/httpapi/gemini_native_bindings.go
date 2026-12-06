package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/gateway/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// gemini_native_bindings.go binds Gemini request validation, moderation, and
// digest-session services to the native HTTP handler.
// Gemini native admission shares Messages funding and observation services,
// but uses Gemini content moderation and digest identity. Bound callbacks
// validate the model path segment and resolve or write the sticky provider
// association for that request.

// GeminiHTTPBindings supplies URL validation and persistent digest-session
// associations.
type GeminiHTTPBindings struct {
	SafeModelSegment func(string) bool // URL model validation
	// FindSession matches a group, prefix and conversation chain, returning the
	// session UUID, provider, matched chain and presence flag used by admission.
	FindSession func(context.Context, int64, string, string) (string, int64, string, bool)
	BindSticky  func(context.Context, *int64, string, int64) error // session-provider binding write
}

// geminiNativeHTTPBackend combines shared admission bindings with Gemini
// session callbacks.
type geminiNativeHTTPBackend struct {
	bindings MessagesBindings   // shared admission service bindings
	gemini   GeminiHTTPBindings // native Gemini callbacks
}

// NewBoundGeminiNativeHandler creates Gemini HTTP admission using the supplied
// Messages services and Gemini callbacks. It retains these dependencies;
// runtime preparation and provider switching execute through the supplied
// executor.
func NewBoundGeminiNativeHandler(options GeminiNativeOptions, bindings MessagesBindings, gemini GeminiHTTPBindings, prompt MessagesPrompt, concurrency *ConcurrencyHelper, newID func() string, executor execution.Executor) *GeminiNativeHandler {
	return NewGeminiNativeHandler(options, geminiNativeHTTPBackend{bindings: bindings, gemini: gemini}, prompt, concurrency, newID, executor)
}

// Access prefers the effective request key already installed for routing.
// Otherwise it copies the middleware authentication key and returns its
// presence flag so native admission can reject unauthenticated requests.
func (p geminiNativeHTTPBackend) Access(c *gin.Context) (*apikey.APIKey, bool) {
	return effectiveOrMiddlewareAPIKey(c)
}

// ResolveClientGroup delegates client-group fallback resolution to the shared
// Messages bindings before Gemini route planning runs. An unconfigured
// fallback callback returns the Claude Code-only policy error.
func (p geminiNativeHTTPBackend) ResolveClientGroup(ctx context.Context, key *apikey.APIKey, source protocol.ProtocolID) (*apikey.APIKey, *billing.UserSubscription, error) {
	return p.bindings.ResolveClientGroup(ctx, key, source)
}

// ObserveRequest stores the client model and stream intent in HTTP Ops state.
func (p geminiNativeHTTPBackend) ObserveRequest(c *gin.Context, model string, stream bool) {
	SetOpsRequestContext(c, model, stream)
}

// ObserveEndpoint stores the normalized endpoint and legacy streaming request
// category for Ops.
func (p geminiNativeHTTPBackend) ObserveEndpoint(c *gin.Context, stream bool) {
	SetOpsEndpointContext(c, "", int16(usage.RequestTypeFromLegacy(stream, false)))
}

// Plan resolves request routing through the configured planner using a copied
// Key. The returned plan retains the caller's original model and effective
// group mapping for downstream execution and completion.
func (p geminiNativeHTTPBackend) Plan(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	return p.bindings.PlanRoute(ctx, apikey.CopyAPIKey(key), model)
}

// BindPlan replaces the HTTP request context with the supplied route plan
// installed. Existing context values remain available, and later execution
// reads the plan rather than repeating group/model planning in the handler.
func (p geminiNativeHTTPBackend) BindPlan(c *gin.Context, plan routing.RoutePlan) {
	c.Request = c.Request.WithContext(requeststate.WithRoutePlan(c.Request.Context(), plan))
}

// BindErrors installs the shared final-response rule service on the current
// HTTP request. A nil configured service leaves current binding state
// unchanged; ordinary defaults apply when the request has no bound service.
func (p geminiNativeHTTPBackend) BindErrors(c *gin.Context) {
	if p.bindings.Errors != nil {
		BindErrorPassthroughService(c, p.bindings.Errors)
	}
}

// Eligibility checks funding using a copied Key and optional request
// subscription. It passes an empty model and skip-RPM=false to the bound
// funding service, leaving final-model pricing to the execution path.
func (p geminiNativeHTTPBackend) Eligibility(ctx context.Context, key *apikey.APIKey, sub *billing.UserSubscription) error {
	return p.bindings.Funding.CheckKey(ctx, apikey.CopyAPIKey(key), sub, "", false)
}

// CachedSession delegates group-scoped sticky provider lookup to the bound
// cache reader. It returns that provider identity and error unchanged,
// allowing the HTTP handler to apply its advisory lookup policy.
func (p geminiNativeHTTPBackend) CachedSession(ctx context.Context, groupID *int64, hash string) (int64, error) {
	return p.bindings.CachedSession(ctx, groupID, hash)
}

// Prefetch stores the sticky provider/group pair on the HTTP request context.
// Later selection reads these hints for this attempt while existing request
// values and its previously installed route plan remain available.
func (p geminiNativeHTTPBackend) Prefetch(c *gin.Context, providerID, groupID int64) {
	c.Request = c.Request.WithContext(requeststate.WithPrefetchedStickySession(c.Request.Context(), providerID, groupID))
}

// FailoverObservation forwards supplied provider-switch diagnostic values to
// request telemetry.
func (p geminiNativeHTTPBackend) FailoverObservation(ctx context.Context, event string, values map[string]any) {
	telemetry.Failover(ctx, event, values)
}

// HasForcedPlatform reports whether API-key middleware installed a forced
// platform.
func (p geminiNativeHTTPBackend) HasForcedPlatform(c *gin.Context) bool {
	return keyhttp.HasForcePlatform(c)
}

// SafeModelSegment delegates URL model validation to the bound Gemini
// callback.
func (p geminiNativeHTTPBackend) SafeModelSegment(model string) bool {
	return p.gemini.SafeModelSegment(model)
}

// Moderate submits the current Gemini body and authenticated subject to
// content moderation. It passes an API-key copy and returns the configured
// decision, including nil when moderation produces none.
func (p geminiNativeHTTPBackend) Moderate(c *gin.Context, log *zap.Logger, key *apikey.APIKey, subject authctx.AuthSubject, model string, body []byte) *moderation.Decision {
	return RunContentModeration(GatewayModerationEndpoints{}, c, log, p.bindings.Moderation, apikey.CopyAPIKey(key), subject, moderation.ContentModerationProtocolGemini, model, body)
}

// Isolate checks this Gemini session against the configured owner-isolation
// service. An absent callback permits the request; otherwise the returned
// error controls native Google-format admission rejection.
func (p geminiNativeHTTPBackend) Isolate(ctx context.Context, key *apikey.APIKey, userID int64, hash string) error {
	if p.bindings.IsolateSession == nil {
		return nil
	}
	return p.bindings.IsolateSession(ctx, apikey.CopyAPIKey(key), userID, session.SessionIsolationSourceGemini, hash)
}

// DigestChain returns the ordered content digests for Gemini conversation
// matching.
func (p geminiNativeHTTPBackend) DigestChain(request *protocolgemini.GeminiRequest) string {
	return session.BuildGeminiDigestChain(request)
}

// PrefixHash hashes caller, Key, client and model inputs for digest lookup.
func (p geminiNativeHTTPBackend) PrefixHash(userID, keyID int64, ip, agent, platform, model string) string {
	return session.GenerateGeminiPrefixHash(userID, keyID, ip, agent, platform, model)
}

// FindSession delegates group-scoped prefix and chain matching to the
// configured callback. Callers use its presence flag before interpreting the
// returned UUID, provider identity and matched chain.
func (p geminiNativeHTTPBackend) FindSession(ctx context.Context, groupID int64, prefix, chain string) (string, int64, string, bool) {
	return p.gemini.FindSession(ctx, groupID, prefix, chain)
}

// DigestSessionKey returns the sticky key for a digest prefix and UUID.
func (p geminiNativeHTTPBackend) DigestSessionKey(prefix, id string) string {
	return session.GenerateGeminiDigestSessionKey(prefix, id)
}

// BindSticky writes the selected provider association through the bound
// session callback. The callback owns persistence and expiration; native
// admission can continue after an unsuccessful best-effort binding write.
func (p geminiNativeHTTPBackend) BindSticky(ctx context.Context, groupID *int64, key string, providerID int64) error {
	return p.gemini.BindSticky(ctx, groupID, key, providerID)
}
