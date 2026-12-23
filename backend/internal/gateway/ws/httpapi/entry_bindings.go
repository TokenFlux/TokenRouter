package httpapi

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/moderationflow"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiwire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// entry_bindings.go binds WebSocket entry operations to HTTP authentication,
// routing, admission, and completion services. Later turns reauthenticate
// against current identity and funding data. The refreshed Key is published
// separately for request allowance checks. Routing and completion retain the
// connection's original Key, while automatic cost holds reload the grants
// available to that payer and group before reserving each turn. An accepted
// request's background completion therefore needs a turn-specific request ID
// and capture context even when several turns share one Gin request.
//
// Provider selection binds its execution target to the same provider and
// scheduler observations. The target checks model pricing after routing
// eligibility, translates per-turn hooks between gateway and HTTP
// representations, and captures completion before submission. Logger adaptation
// lets detached completion errors use retained log fields while turn settlement
// obtains its own request record and payload snapshot.

// Bindings connects WebSocket entry, admission, provider execution and completion
// to services owned by app. The adapters retain the supplied callback and service
// references for a connection; callers finish binding them before serving requests.
type Bindings struct {
	BindSticky func(context.Context, *int64, string, int64) error // optional session provider binder
	Pricing    *admission.ModelPricing                            // selected model price admission
	CostGuard  *admission.APICostGuard                            // optional per-turn cost guard and hold

	Resources        *gatewayhttp.AttemptResources
	Recorder         *completion.Recorder
	Policy           gatewayhttp.ClientPolicy
	SelectProvider   gatewayhttp.SelectProvider
	RecordSwitch     func(*gatewayprovider.SelectionResult)
	UpdateCodexUsage func(context.Context, int64, http.Header)

	Dependencies gatewayhttp.OpenAIDependencies // entry service availability checks
	Prompt       gatewayhttp.MessagesPrompt     // user prompt replacement dependency
	// Keys supplies current authentication and request allowance operations. Nil
	// disables refreshed Fast reads and makes Key admission or reauthorization fail.
	Keys interface {
		// GetByKey loads a Key for the supplied secret when per-turn Fast policy
		// refresh is enabled. Missing or errored results make RefreshFast return false
		// so the entry loop retains its last usable policy.
		GetByKey(context.Context, string) (*apikey.APIKey, error)
		// Reauthenticate checks current Key identity and limits against the
		// connection's authenticated Key. AuthorizeTurn passes the client IP and
		// member-limit flag; success supplies a candidate for funding checks before
		// requestKey changes.
		Reauthenticate(context.Context, *apikey.APIKey, apikey.AuthenticationInput) (*apikey.APIKey, error)
		// AcquireRequest reserves this turn's Key concurrency and RPM allowance and
		// returns its admitted context and release callback. Entry retains admission
		// across provider retries; the adapter discards the reported wait duration and
		// presents limiter errors as close instructions.
		AcquireRequest(context.Context, *apikey.APIKey) (context.Context, func(), time.Duration, error)
	}
	Subscriptions   admission.SubscriptionReader                                                                                                                // current subscription funding reader
	CheckFunding    func(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error                                                        // funding and limit eligibility check
	Blocks          *session.CyberBlocks                                                                                                                        // shared blocked Cyber sessions
	PlanRoute       func(context.Context, *apikey.APIKey, string) routing.RoutePlan                                                                             // Key and group route planner
	Isolate         func(context.Context, *apikey.APIKey, int64, string, string) error                                                                          // session group ownership checker
	ResponseOwner   func() session.HTTPResponseOwnerReader                                                                                                      // grouped response ownership reader
	ReportSelection func(*gatewayprovider.SelectionResult, int64, string, bool, *int)                                                                           // selected provider outcome reporter
	Credential      func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider) (string, string, error)                                             // provider request credential resolver
	ResolveRouting  func(context.Context, *int64, *gatewayprovider.ExecutionProvider, string, provider.OpenAIEndpointCapability) (string, error)                // selected provider eligibility resolver
	BeginPreemption func(context.Context, *gin.Context, *gatewayprovider.ExecutionProvider, []byte) (context.Context, func(), bool)                             // session replacement registration callback
	Relay           func(context.Context, *gin.Context, *coderws.Conn, *gatewayprovider.ExecutionProvider, string, []byte, *gatewayws.OpenAIIngressHooks) error // upgraded session execution callback
}

// openAIWSEntryAdapter supplies entry operations; gateway/ws owns the loop and turn callbacks.
type openAIWSEntryAdapter struct {
	bindings            Bindings     // retained app entry dependencies
	c                   *gin.Context // shared upgraded Gin request
	conn                *coderws.Conn
	clientIP, userAgent string
	// key is the original connection authentication reference used by routing and
	// completion. AuthorizeTurn publishes a separate requestKey after current checks.
	key *apikey.APIKey // initial authenticated connection Key
	// requestKey changes only after successful reauthentication and funding checks.
	// AcquireKey prefers this view for later allowance reservations over key.
	requestKey *apikey.APIKey
	subject    authctx.AuthSubject // initial user admission subject
	// subscription is loaded from Gin for initial funding and completion capture.
	// Later reauthorization checks current funding without replacing this retained reference.
	subscription *billing.UserSubscription // initial loaded funding subscription
	log          *zap.Logger               // current session diagnostic logger
}

// openAIWSEntryTarget exposes execution steps for the selected provider.
type openAIWSEntryTarget struct {
	// provider and selection identify the same scheduler attempt created by Select.
	// root retains the shared connection inputs; feedback and completion use this
	// target so another provider's record cannot be substituted for its outcome.
	root      *openAIWSEntryAdapter              // owning connection entry adapter
	provider  *gatewayprovider.ExecutionProvider // selected provider execution target
	selection *gatewayprovider.SelectionResult   // matching scheduler selection data
	// token changes only after Credential succeeds. A failed resolution leaves it
	// unchanged, and entry stops before Run can use that previous credential.
	token string // last successfully resolved credential
}

// New constructs a Responses WS handler using the supplied entry bindings.
// Resources.Concurrency must be available at construction; the handler
// creates ingress leases and upgraded transports only when serving requests.
func New(options ResponsesWSOptions, b Bindings) *ResponsesWSHandler {
	return &ResponsesWSHandler{options: options, bindings: b}
}

// entryKey snapshots the middleware-authenticated Key once for all turns.
// model mappings and reasoning mapping slice storage are copied, while scalar
// values and the GroupID pointer are retained. RefreshFastPolicy records
// whether later secret lookup is possible without performing that lookup.
//
// The gateway core retains this view for the connection, so copying mutable
// map and slice storage prevents its tool-model or effort state from aliasing
// those collections in the authenticated Key. Group data is projected only
// when a Group exists, and callers keep the shared GroupID target stable while
// the connection runs.
func (p *ResponsesWSHandler) entryKey(key *apikey.APIKey) *gatewayws.EntryKey {
	out := &gatewayws.EntryKey{
		ID: key.ID,

		GroupID:           key.GroupID,
		ModelMapping:      apikey.CloneModelMapping(key.ModelMapping),
		FastModePolicy:    key.FastModePolicy,
		RefreshFastPolicy: p.bindings.Keys != nil && strings.TrimSpace(key.Key) != "",
	}
	if key.Group != nil {
		out.Group = &gatewayws.EntryGroup{
			OpenAIPersistentDisabled: !key.Group.AllowsOpenAIPersistent(),
			EffortPolicy:             key.Group.EffortPolicy(),
			ImagesAllowed:            routing.GroupAllowsResponsesImages(key.Group),
		}
	}
	return out
}

// entry retains the authenticated subject and original key for this socket.
// Later turns can refresh authorization without replacing that initial identity.
func (h *ResponsesWSHandler) entry(c *gin.Context, key *apikey.APIKey, subject authctx.AuthSubject, conn *coderws.Conn, log *zap.Logger, clientIP, userAgent string) *openAIWSEntryAdapter {
	if support := h.bindings.Resources; support != nil {
		gatewayhttp.BindErrorPassthroughService(c, support.Rules)
	}
	return &openAIWSEntryAdapter{bindings: h.bindings, c: c, key: key, subject: subject, conn: conn, log: log, clientIP: clientIP, userAgent: userAgent}
}

// Prompt applies configured user prompt replacement to a Responses request
// body.
func (p *openAIWSEntryAdapter) Prompt(ctx context.Context, body []byte) []byte {
	return p.bindings.Prompt.ApplyUserPromptReplacementToBody(ctx, body, "openai_responses")
}

// Redirect applies the connection Key's model redirect and returns its trace
// context.
func (p *openAIWSEntryAdapter) Redirect(ctx context.Context, model string) (context.Context, string) {
	return gatewayhttp.APIKeyModelRedirectContext(ctx, p.key, model)
}

// BindContext publishes the gateway control context to the shared Gin request.
func (p *openAIWSEntryAdapter) BindContext(ctx context.Context) {
	p.c.Request = p.c.Request.WithContext(ctx)
}

// ObserveFirst records the initial model, streaming mode and WS request type
// for Ops.
func (p *openAIWSEntryAdapter) ObserveFirst(model string, log *zap.Logger) {
	p.log = log
	gatewayhttp.SetOpsRequestContext(p.c, model, true)
	gatewayhttp.SetOpsEndpointContext(p.c, "", int16(usage.RequestTypeWSV2))
}

// CaptureCyber snapshots the current Responses prompt and moderation input for
// turn warnings. It updates the Gin observation first, then returns the
// captured excerpt and input that entry retains across provider work.
func (p *openAIWSEntryAdapter) CaptureCyber(body []byte) gatewayws.EntryCyberSnapshot {
	gatewayhttp.SetOpenAICyberWarningRequestSnapshot(p.c, moderation.ContentModerationProtocolOpenAIResponses, body)
	return gatewayws.EntryCyberSnapshot{Excerpt: gatewayhttp.CurrentOpenAICyberWarningPromptExcerpt(p.c), Input: gatewayhttp.CurrentOpenAICyberWarningSnapshot(p.c)}
}

// Moderate writes a local denial before returning the selected close.
func (p *openAIWSEntryAdapter) Moderate(ctx context.Context, model string, body []byte) *gatewayws.ClientCloseError {
	decision := gatewayhttp.RunContentModeration(gatewayhttp.GatewayModerationEndpoints{}, p.c, p.log, p.bindings.Resources.Moderation, p.key, p.subject, moderation.ContentModerationProtocolOpenAIResponses, model, body)
	if decision == nil || !decision.Blocked {
		return nil
	}
	message := strings.TrimSpace(decision.Message)
	if message == "" {
		message = "content moderation blocked this request"
	}
	writeEntryError(ctx, p.conn, "evt_content_moderation_blocked", 0, "invalid_request_error", "content_policy_violation", message)
	return gatewayws.NewClientCloseError(1008, decision.Message, nil)
}

// RejectBlockedSession checks explicit and derived session identity before
// any provider selection. The event precedes closure and asynchronous Ops.
func (p *openAIWSEntryAdapter) RejectBlockedSession(ctx context.Context, model string, body []byte) bool {
	key := gatewayhttp.FindBlockedCyberSession(ctx, p.bindings.Blocks, p.key.ID, p.c, body)
	if key == "" {
		return false
	}
	message := moderationflow.SessionBlockedClientMessage
	writeEntryError(ctx, p.conn, "evt_cyber_session_blocked", 0, "permission_error", "session_blocked_by_cyber_policy", message)
	p.Close(1008, message)
	p.bindings.Resources.Cyber.EnqueueBlocked(p.c, p.key, model, key)
	return true
}

// BlockedMessage returns the explanation used when a prior turn blocked the socket.
func (p *openAIWSEntryAdapter) BlockedMessage() string {
	return moderationflow.SessionBlockedClientMessage
}

// Plan computes a Key and group route and returns its model mapping. The
// returned context carries that same plan so selected-provider eligibility and
// completion tracing read the route chosen for this request.
func (p *openAIWSEntryAdapter) Plan(ctx context.Context, model string) (context.Context, routing.GroupMappingResult) {
	plan := p.bindings.PlanRoute(ctx, p.key, model)
	return requeststate.WithRoutePlan(ctx, plan), plan.Mapping()
}

// ImageIntent checks the same group-mapped bytes used in routing.
func (p *openAIWSEntryAdapter) ImageIntent(model string, body []byte, mapping routing.GroupMappingResult) ([]byte, bool) {
	target := requeststate.GroupMappedModel(model, mapping)
	payload := requeststate.ModelMappedBody(body, mapping.Mapped, target, openaiwire.ReplaceModelInBody)
	return payload, modelinput.ImageIntent().IsExplicitImageGenerationIntent("/v1/responses", target, payload)
}

// PolicyDenied marks a local policy refusal in the Gin request's Ops
// observations.
func (p *openAIWSEntryAdapter) PolicyDenied() {
	gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
}

// FeatureDenied marks a local feature gate refusal in the Gin request's Ops
// observations.
func (p *openAIWSEntryAdapter) FeatureDenied() {
	gatewayhttp.MarkOpsClientBusinessLimited(p.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalFeatureGate)
}

// AcquireKey reserves the turn's Key allowance and returns its admitted
// context and release callback. It prefers the last successfully authorized
// requestKey, otherwise the initial key. Missing Keys produces an
// internal-error close; concurrency and RPM failures use try-again-later,
// while other limiter errors use internal-error. Entry owns release after this
// result and retains it across provider retries.
func (p *openAIWSEntryAdapter) AcquireKey(ctx context.Context) (context.Context, func(), error) {
	if p.bindings.Keys == nil {
		return ctx, nil, gatewayws.NewClientCloseError(1011, "API key request limiter unavailable", apikey.ErrKeyLimiterUnavailable)
	}
	key := p.requestKey
	if key == nil {
		key = p.key
	}
	admitted, release, _, err := p.bindings.Keys.AcquireRequest(ctx, key)
	if err != nil {
		status := 1011
		if errors.Is(err, apikey.ErrKeyConcurrencyExceeded) || errors.Is(err, apikey.ErrKeyRPMExceeded) {
			status = 1013
		}
		return ctx, nil, gatewayws.NewClientCloseError(status, err.Error(), err)
	}
	return admitted, release, nil
}

// AcquireUser attempts the initial subject's user slot for this connection
// Key. Its release callback belongs to the gateway turn lifecycle, which
// returns the slot after that turn finishes or is rejected.
func (p *openAIWSEntryAdapter) AcquireUser(ctx context.Context) (func(), bool, error) {
	return p.bindings.Resources.Concurrency.TryAcquireUserSlotForAPIKey(ctx, p.subject.UserID, p.subject.Concurrency, p.key.ID)
}

// AcquireProvider attempts the supplied provider's concurrent request slot
// immediately. The entry loop owns its release callback and uses the acquired
// flag to distinguish capacity rejection from a storage or lease error.
func (p *openAIWSEntryAdapter) AcquireProvider(ctx context.Context, id int64, limit int) (func(), bool, error) {
	return p.bindings.Resources.Concurrency.TryAcquireProviderSlot(ctx, id, limit)
}

// Eligibility checks initial funding with the retained Key and subscription.
// It supplies an empty model and false after-wait flag; current later-turn
// funding checks are performed separately by AuthorizeTurn before Key
// allowance admission.
func (p *openAIWSEntryAdapter) Eligibility(ctx context.Context) error {
	p.subscription, _ = gatewayhttp.SubscriptionFromContext(p.c)
	return p.bindings.CheckFunding(ctx, p.key, p.subscription, "", false)
}

// AuthorizeTurn verifies current Key identity, WS group permission and funding
// before publishing requestKey for later allowance reservation. Missing
// authentication or funding services fail closed. Reauthentication receives
// the client IP and member-limit check flag; revoked protocol permission stops
// before subscription resolution or funding checks.
//
// Current funding is resolved from the reauthenticated Key and checked before
// requestKey changes. Any failure leaves the previously published requestKey
// available but causes entry to reject the turn. The adapter retains its
// initial key and subscription for routing and completion, so this operation
// updates request allowance inputs separately from those connection
// references.
func (p *openAIWSEntryAdapter) AuthorizeTurn(ctx context.Context) error {
	if p.bindings.Keys == nil || p.bindings.CheckFunding == nil {
		return apikey.ErrAuthenticationStopped
	}
	key, err := p.bindings.Keys.Reauthenticate(ctx, p.key, apikey.AuthenticationInput{
		ClientIP: p.clientIP, CheckMemberLimits: true,
	})
	if err != nil {
		return err
	}
	if key == nil || key.Group == nil || !key.Group.AllowsClientProtocol(protocol.ProtocolResponsesWebSocket) {
		return errors.New("responses websocket protocol is not allowed by group")
	}
	if requeststate.ResponsesFeatures(ctx).Persistent && !key.Group.AllowsOpenAIPersistent() {
		return gatewayws.ErrPersistentReasoningDisabled
	}
	funding, err := admission.ResolveFundingFromKey(ctx, key, p.bindings.Subscriptions, true)
	if err != nil {
		return err
	}
	if err := p.bindings.CheckFunding(ctx, key, funding.Subscription, "", false); err != nil {
		return err
	}
	p.requestKey = key
	return nil
}

// SessionHash derives request affinity from normal explicit session and content
// signals before using the supplied fallback seed. When both normal lookup and
// the trimmed seed are empty, it returns an empty hash.
func (p *openAIWSEntryAdapter) SessionHash(body []byte, seed string) string {
	return gatewayhttp.GenerateOpenAISessionHashWithFallback(p.c, body, seed)
}

// ExplicitHash derives affinity only from declared session signals.
func (p *openAIWSEntryAdapter) ExplicitHash(body []byte) string {
	return gatewayhttp.GenerateExplicitOpenAISessionHash(p.c, body)
}

// Isolate checks first-group ownership using the original Key and
// authenticated subject.
func (p *openAIWSEntryAdapter) Isolate(ctx context.Context, source, hash string) *gatewayws.ClientCloseError {
	if err := p.bindings.Isolate(ctx, p.key, p.subject.UserID, source, hash); err != nil {
		return p.isolationError(ctx, err)
	}
	return nil
}

// ValidateOwner checks grouped continuation ownership for the connection Key
// and authenticated subject. Missing Key returns false; group absence uses zero
// and user identity falls back to Key owner fields before delegating comparison
// to session.ValidateHTTPResponseOwner.
func (p *openAIWSEntryAdapter) ValidateOwner(ctx context.Context, id string) (bool, error) {
	if p.key == nil {
		return false, nil
	}
	var group int64
	if p.key.GroupID != nil {
		group = *p.key.GroupID
	}
	userID := p.subject.UserID
	if userID <= 0 {
		userID = p.key.UserID
	}
	if userID <= 0 && p.key.User != nil {
		userID = p.key.User.ID
	}
	return session.ValidateHTTPResponseOwner(ctx, p.bindings.ResponseOwner, group, id, userID, p.key.ID)
}

// Guardian adds the shared HTTP Guardian parent-affinity hint to the request
// context.
func (p *openAIWSEntryAdapter) Guardian(ctx context.Context, body []byte, model string) context.Context {
	return gatewayhttp.WithOpenAIGuardianParentAffinity(ctx, p.c, body, model)
}

// Select asks the compatible scheduler for a WS ingress provider and exposes
// its slot and wait outcome to RunEntry. The responses flag chooses Responses
// versus general text capability, while previous ID, affinity hash, exclusions
// and platform constrain candidates. A missing selection retains the scheduler
// decision and error without constructing a target.
//
// A selected provider yields both a credential-free EntryProvider snapshot and
// an openAIWSEntryTarget retaining that exact execution provider and
// selection. Keeping them together lets admission use the snapshot while
// credential, model, feedback and completion operations use the corresponding
// selected attempt. Existing slot release and wait-plan values remain owned by
// the entry loop.
func (p *openAIWSEntryAdapter) Select(ctx context.Context, previous, hash, model string, excluded map[int64]struct{}, responses, move bool, platform string) (*gatewayws.EntrySelection, gatewayws.EntryDecision, error) {
	capability := provider.OpenAIEndpointCapabilityTextGeneration
	if responses {
		capability = provider.OpenAIEndpointCapabilityResponses
	}
	selection, decision, err := p.bindings.SelectProvider(ctx, p.key.GroupID, previous, hash, model, excluded, egress.OpenAIUpstreamTransportResponsesWebsocketV2Ingress, capability, false, move, platform)
	d := gatewayws.EntryDecision{Layer: decision.Layer, CandidateCount: decision.CandidateCount, StickyPreviousHit: decision.StickyPreviousHit}
	if selection == nil {
		return nil, d, err
	}
	out := &gatewayws.EntrySelection{Acquired: selection.Acquired, ReleaseFunc: selection.ReleaseFunc, WaitPlan: selection.WaitPlan}
	if a := selection.Provider; a != nil {
		out.Provider = &gatewayws.EntryProvider{
			ProviderSnapshot: provider.ProviderSnapshot{ID: a.Record.ID, Platform: a.Record.Platform, Type: a.Record.Type, Concurrency: a.Record.Concurrency, RequestIDHeader: provider.UpstreamRequestIDHeaderName(a.View())},
			Name:             a.Record.Name,
		}
		out.Target = &openAIWSEntryTarget{root: p, provider: a, selection: selection}
	}
	return out, d, err
}

// SelectionLogError returns the platform-compatible scheduling error used by
// entry diagnostics.
func (p *openAIWSEntryAdapter) SelectionLogError(err error, platform string) error {
	return gatewayhttp.OpenAICompatibleSelectionErrorForLog(err, platform)
}

// BindSticky binds the session hash to the selected provider for this Key
// group. A supplied callback takes precedence; otherwise the shared attempt
// Sticky service performs the binding and returns its storage error.
func (p *openAIWSEntryAdapter) BindSticky(ctx context.Context, hash string, id int64) error {
	// Tests and app can provide a direct sticky binder; otherwise use the shared
	// attempt service so this connection participates in the same affinity storage.
	if p.bindings.BindSticky != nil {
		return p.bindings.BindSticky(ctx, p.key.GroupID, hash, id)
	}
	return p.bindings.Resources.Sticky.BindStickySession(ctx, p.key.GroupID, hash, id)
}

// RefreshFast loads current Key policy by its authenticated secret and returns
// normalized Fast policy with its usable flag. Lookup error or absent Key
// returns false so the core keeps its last accepted policy; callers require
// Keys when enabling refresh.
func (p *openAIWSEntryAdapter) RefreshFast(ctx context.Context) (string, bool) {
	key, err := p.bindings.Keys.GetByKey(ctx, p.key.Key)
	// Failed refresh supplies no replacement policy; entry retains its last
	// usable Fast value instead of admitting a turn under an invented policy.
	if err != nil || key == nil {
		return "", false
	}
	return apikey.NormalizeAPIKeyFastModePolicy(key.FastModePolicy)
}

// CloseFailover delivers the classified upstream failure directly. The
// renderer borrows the original body only for synchronous rule selection.
func (p *openAIWSEntryAdapter) CloseFailover(failure *failover.UpstreamFailoverError) {
	CloseResponsesWSFailure(p.c, p.conn, failure)
}

// Close sends the supplied WebSocket status and reason through the HTTP close
// helper.
func (p *openAIWSEntryAdapter) Close(status int, reason string) {
	CloseResponsesWS(p.conn, coderws.StatusCode(status), reason)
}

// CloseInfo inspects the error chain once for the client close instruction.
// Only abnormal provider exits can affect provider health.
func (p *openAIWSEntryAdapter) CloseInfo(err error) gatewayws.EntryClose {
	close := ResponsesWSCloseInfo(err)
	close.ClientEnded = ResponsesWSEndedByClient(err, close)
	close.ProviderFault = !close.ClientEnded && gatewayws.EntryShouldReportFailure(err)
	return close
}

// ClearCyber clears the completed turn's Cyber observations on the shared Gin
// request.
func (p *openAIWSEntryAdapter) ClearCyber() {
	gatewayhttp.ClearCyberTurnState(p.c, gatewayhttp.ClearOpsCyberPolicy)
}

// SubmitCompletion captures the recorder and logger, never the connection.
func (p *openAIWSEntryAdapter) SubmitCompletion(source context.Context, input *completion.Input, images int) {
	recorder, log := p.bindings.Recorder, p.log
	p.bindings.Resources.Submission.SubmitImages(source, images, func(ctx context.Context) {
		if err := recorder.Record(ctx, input); err != nil {
			log.Error("openai.websocket_record_usage_failed", zap.Int64("provider_id", input.Provider.ID), zap.String("request_id", input.Result.RequestID), zap.Error(err))
		}
	})
}

// MappedModel resolves the selected provider's effort-aware mapped model for
// entry feedback using ctx when supplied and otherwise the connection request
// context.
func (t *openAIWSEntryTarget) MappedModel(ctx context.Context, model string) string {
	policy := gatewayprovider.ExecutionModelPolicy(t.provider)
	if ctx != nil {
		policy = policy.WithContext(ctx)
	} else if t.root != nil && t.root.c != nil && t.root.c.Request != nil {
		policy = policy.WithContext(t.root.c.Request.Context())
	}
	return policy.Mapped(model)
}

// Report submits the selected provider outcome and optional TTFT
// observation to the bound reporter.
func (t *openAIWSEntryTarget) Report(model string, ok bool, first *int) {
	t.root.bindings.ReportSelection(t.selection, t.provider.Record.ID, model, ok, first)
}

// Switched records this selection's provider replacement in the shared
// scheduler statistics.
func (t *openAIWSEntryTarget) Switched() {
	t.root.bindings.RecordSwitch(t.selection)
}

// Credential resolves request credentials for the selected provider and
// retains the token on success. A resolution error leaves the prior token
// unchanged; entry returns the error before invoking the target's session Run.
func (t *openAIWSEntryTarget) Credential(ctx context.Context) error {
	token, _, err := t.root.bindings.Credential(ctx, t.root.c, t.provider)
	if err == nil {
		t.token = token
	}
	return err
}

// EnforceClient evaluates the selected provider's client restrictions using
// its request TLS-router match. It passes the first body and authenticated Gin
// request to the shared forward helper before WS execution begins.
func (t *openAIWSEntryTarget) EnforceClient(ctx context.Context, first []byte) error {
	router := t.root.bindings.Policy.MatchTLS(t.root.c, t.provider)
	return t.root.bindings.Policy.EnforceClient(ctx, t.root.c, t.provider, first, router)
}

// ResolveRouting rechecks the selected provider's model capability, verifies
// pricing, and enforces per-turn API cost guard admission for WS ingress.
// Automatic holds need current grants because earlier turns may have exhausted
// one or more subscriptions since the connection opened.
//
// Passthrough can resolve models before the turn's Key reauthorization. Read
// funding independently for the connection's fixed payer and group without
// replacing the subscription captured for completion. A failed lookup cannot
// establish wallet-only funding and stops the turn.
func (t *openAIWSEntryTarget) ResolveRouting(ctx context.Context, model string, responses bool, payload []byte) (string, error) {
	capability := provider.OpenAIEndpointCapabilityTextGeneration
	if responses {
		capability = provider.OpenAIEndpointCapabilityResponses
	}
	mapped, err := t.root.bindings.ResolveRouting(ctx, t.root.key.GroupID, t.provider, model, capability)
	if err != nil {
		return "", err
	}
	billingModel, resolved, err := gatewayhttp.ResolveTextModelPricing(ctx, t.root.bindings.Pricing, t.root.key, t.provider, model, mapped, nil, protocol.ProtocolResponsesWebSocket)
	if err != nil {
		gatewayhttp.MarkOpsClientBusinessLimited(t.root.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return "", err
	}
	if t.root.bindings.CostGuard != nil {
		guard := t.root.bindings.CostGuard
		sub := t.root.subscription
		if reader := t.root.bindings.Subscriptions; reader != nil &&
			apikey.APIKeyEffectiveBillingMode(t.root.key) == billing.APIKeyBillingModeAuto && guard.Enabled(ctx) {
			funding, fundingErr := admission.ResolveFundingFromKey(ctx, t.root.key, reader, true)
			if fundingErr != nil {
				return "", errors.Join(admission.ErrAPICostRejected, billing.ErrBillingServiceUnavailable.WithCause(fundingErr))
			}
			sub = funding.Subscription
		}
		if err = gatewayhttp.CheckWSGenerationCost(ctx, guard, t.root.bindings.Pricing, t.provider, mapped, admission.APICostGuardInput{RequestID: telemetry.RequestIDValue(ctx), Key: t.root.key, Subscription: sub, ResolvedPricing: resolved, BillingModel: billingModel, Body: payload}); err != nil {
			status, _, _, _ := gatewayhttp.BillingErrorDetails(err)
			if status < http.StatusInternalServerError {
				gatewayhttp.MarkOpsClientBusinessLimited(t.root.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
			}
			if denial, ok := errors.AsType[*admission.APICostRejection](err); ok {
				writeEntryError(ctx, t.root.conn, "evt_"+denial.Code, status, gatewayhttp.APICostErrorType(status), denial.Code, denial.Message)
			}
			return "", err
		}
	}
	return mapped, nil
}

// Warning records a selected-provider Cyber warning using the captured prompt
// excerpt and input. The supplied context is unused; recording uses the
// retained Gin request, Key and logger plus this target's provider identity.
func (t *openAIWSEntryTarget) Warning(_ context.Context, model string, status int, body []byte, message string, snapshot gatewayws.EntryCyberSnapshot) {
	p := t.root
	p.bindings.Resources.RecordOpenAICyberWarningWithSnapshot(p.c, p.log, p.key, t.provider, model, status, body, message, snapshot.Excerpt, snapshot.Input)
}

// RecordMarked handles marked Cyber policy for this target and turn body using
// the turn context when supplied, together with the retained subscription, Key,
// pricing mapping and payload hash. True reports handling or prior deduplication;
// newly recorded or updated Gin keys are copied back onto the connection context.
func (t *openAIWSEntryTarget) RecordMarked(ctx context.Context, model string, failed bool, body []byte, mapping routing.PricingUsageFields, hash string) bool {
	p := t.root
	if ctx == nil || p.c == nil || p.c.Request == nil {
		return p.bindings.Resources.RecordCyberPolicyIfMarked(p.c, p.key, t.provider, p.subscription, model, failed, body, mapping, hash)
	}
	turnGin := p.c.Copy()
	turnGin.Request = turnGin.Request.WithContext(ctx)
	prior := maps.Clone(turnGin.Keys)
	handled := p.bindings.Resources.RecordCyberPolicyIfMarked(turnGin, p.key, t.provider, p.subscription, model, failed, body, mapping, hash)
	for k, v := range turnGin.Keys {
		if prev, existed := prior[k]; !existed || !reflect.DeepEqual(prev, v) {
			p.c.Set(k, v)
		}
	}
	return handled
}

// UpdateUsage records Codex quota observations for this selected provider from
// response headers.
func (t *openAIWSEntryTarget) UpdateUsage(ctx context.Context, headers map[string][]string) {
	t.root.bindings.UpdateCodexUsage(ctx, t.provider.Record.ID, headers)
}

// PrepareCompletion captures settlement input for the supplied completed turn
// and selected provider. It carries the turn's request ID and request-record
// capture into the Gin-derived completion context, along with Key redirect
// tracing, so a connection ID cannot replace the child's identity. Request
// body bytes are copied before background submission.
//
// The capture uses the initial Key and retained subscription, this target's
// provider record, the supplied group mapping, and the actual upstream model.
// PricingAt comes from this turn's StartedAt. CaptureOpenAI constructs the
// completion snapshot with client endpoint, upstream endpoint, client session
// and network metadata; result must be nonnil because mapping reads its
// UpstreamModel.
func (t *openAIWSEntryTarget) PrepareCompletion(ctx context.Context, result *gatewayexecution.Observation, capture gatewayws.TurnCapture, model string, mapping routing.GroupMappingResult, body []byte, cyber bool) *completion.Input {
	p := t.root
	// Restore this child request's identity and record before CaptureOpenAI reads
	// them; the shared Gin context still carries the connection-level request ID.
	captureContext := gatewayhttp.PropagateAPIKeyModelRedirectTrace(gatewayhttp.CompletionContext(p.c), ctx)
	if id := telemetry.RequestIDValue(ctx); id != "" {
		captureContext = context.WithValue(captureContext, telemetry.RequestID, id)
	}
	captureContext = telemetry.CopyRequestCapture(captureContext, ctx)
	return gatewaycapture.CaptureOpenAI(captureContext, &gatewaycapture.OpenAICapture{
		Result: result, APIKey: p.key, User: p.key.User, Provider: gatewayprovider.ExecutionCompletionRecord(t.provider), Subscription: p.subscription,
		InboundEndpoint: gatewayhttp.GetInboundEndpoint(p.c), UpstreamEndpoint: gatewayhttp.ResolveOpenAIUpstreamEndpoint(p.c, t.provider, result), UserAgent: p.userAgent, IPAddress: p.clientIP,
		RequestPayloadHash: billing.HashUsageRequestPayload(body), RequestBody: append([]byte(nil), body...), PricingAt: capture.StartedAt, APIKeyService: p.bindings.Resources.Quota,
		ClientSessionID: gatewayhttp.ExtractClientSessionID(p.c), PricingUsageFields: mapping.ToUsageFields(model, result.UpstreamModel), CyberBlocked: cyber,
	})
}

// BeginPreemption delegates scoped registration for this provider and first
// client message. The returned cleanup belongs to the entry loop across
// provider attempts, and nested execution adapters reuse an already armed
// context.
func (t *openAIWSEntryTarget) BeginPreemption(ctx context.Context, first []byte) (context.Context, func(), bool) {
	return t.root.bindings.BeginPreemption(ctx, t.root.c, t.provider, first)
}

// Run invokes the bound WS relay with this selected provider and resolved
// token. Client must be the value-form WSClientFrames adapter; an unsupported
// transport returns an error. Hooks is required, and its optional AfterTurn
// callback is forwarded directly without copying turn results.
func (t *openAIWSEntryTarget) Run(ctx context.Context, client gatewayws.ClientSocket, first []byte, hooks *gatewayws.EntryHooks) error {
	frames, ok := client.(gatewayhttp.WSClientFrames)
	if !ok {
		return errors.New("unsupported websocket HTTP frame adapter")
	}
	old := &gatewayws.OpenAIIngressHooks{
		Chain:                  hooks.Chain,
		ContextForTurn:         hooks.ContextForTurn,
		ClientLifecycleContext: hooks.ClientLifecycleContext,
		InitialRequestModel:    hooks.InitialRequestModel,
		InitialTurnStartedAt:   hooks.InitialTurnStartedAt,
		EffortPolicy:           hooks.EffortPolicy,
		EffortModel:            hooks.EffortModel,
		ResolveFastModePolicy:  hooks.ResolveFastModePolicy,
		ResolveRoutingModel:    hooks.ResolveRoutingModel,
		TurnStarted: func(turn int, at time.Time) {
			if hooks.TurnStarted != nil {
				hooks.TurnStarted(turn, at)
			}
			turnCtx := ctx
			if hooks.ContextForTurn != nil {
				if child := hooks.ContextForTurn(turn); child != nil {
					turnCtx = child
				}
			}
			gatewayhttp.BeginOpsTurnRequest(t.root.c, turn, telemetry.RequestIDValue(turnCtx))
			gatewayhttp.BeginOpsTurnAttempt(t.root.c, turnCtx, t.provider.Record.ID)
		},
		BeforeTurn:      hooks.BeforeTurn,
		BeforeRequest:   hooks.BeforeRequest,
		OnUpstreamError: hooks.OnUpstreamError,
		AfterTurn:       hooks.AfterTurn,
	}
	return t.root.bindings.Relay(ctx, t.root.c, frames.Conn, t.provider, t.token, first, old)
}

// LogFailure records the selected provider's WS error and summarized close
// labels. Shared proxy fields are appended before writing the warning so
// provider failure diagnostics retain the egress route used by this attempt.
func (t *openAIWSEntryTarget) LogFailure(err error) {
	status, reason := SummarizeWSCloseErrorForLog(err)
	fields := []zap.Field{zap.Int64("provider_id", t.provider.Record.ID), zap.Error(err), zap.String("close_status", status), zap.String("close_reason", reason)}
	fields = gatewayhttp.AppendOpenAIProviderProxyLogFields(fields, t.provider)
	t.root.log.Warn("openai.websocket_proxy_failed", fields...)
}
