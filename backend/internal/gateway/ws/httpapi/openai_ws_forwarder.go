package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewayws "github.com/TokenFlux/TokenRouter/internal/gateway/ws"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
	openaiws "github.com/TokenFlux/TokenRouter/internal/upstream/openai/ws"
)

// openai_ws_forwarder.go resolves WebSocket turn models, transport budgets,
// response ownership, and upstream warning data. A supplied routing hook checks
// group eligibility before provider mapping, while response restoration and
// retry payloads retain the client model. The same execution adapter supplies
// transport budgets and provider warning observations to the pooled and
// dedicated paths.
//
// Missing option values select adapter defaults rather than disabling
// connection operations. Response-ID affinity uses a separate lifetime from
// session affinity. Warning bodies are copied for later observation, and
// ownership binding records both grouped user/key continuation ownership and
// the response ID's first group so follow-up HTTP or WebSocket requests can
// verify same-user ownership and group isolation.

// Handshake state and diagnostic limits identify retained turn metadata and bound
// payload summaries; idle and store mode values name session transport policies.
const (
	openAIWSTurnStateHeader               = "x-codex-turn-state" // opaque continuation state header
	openAIWSPayloadKeySizeTopN            = 6                    // largest payload fields reported
	openAIWSPassthroughIdleTimeoutDefault = time.Hour            // fallback relay idle duration

	openAIWSStoreDisabledConnModeStrict   = "strict"   // require saved connection affinity
	openAIWSStoreDisabledConnModeAdaptive = "adaptive" // adapt after selected transport failures
	openAIWSStoreDisabledConnModeOff      = "off"      // disable forced connection replacement
)

// openAIWSIngressPreflightPingIdle delays pooled health probes after a clean turn
// so immediately following requests reuse the connection without another ping.
var openAIWSIngressPreflightPingIdle = 20 * time.Second

// openAIWSFastModePolicyContext binds the refreshed Key Fast policy for the
// supplied turn. Absent hooks leave the context unchanged; the hook's returned
// policy overrides the Key value carried by the existing context.
func openAIWSFastModePolicyContext(ctx context.Context, hooks *gatewayws.OpenAIIngressHooks, turn int) context.Context {
	if hooks == nil || hooks.ResolveFastModePolicy == nil {
		return ctx
	}
	return gatewayprovider.
		WithAPIKeyFastModePolicy(ctx, hooks.ResolveFastModePolicy(turn))
}

// resolveOpenAIWSTurnModels returns routing and provider-normalized upstream
// models for a client request. When supplied, the routing hook runs first and
// can reject eligibility; otherwise the trimmed requested model supplies the
// routing name. A blank routing result produces a policy close. Provider
// mapping then selects the upstream spelling, with an empty normalized result
// retaining the routing model.
// The caller keeps the client model separately for response restoration and
// replacement-provider replay. Running provider mapping after the hook keeps
// its eligibility input at the routing stage. The hook receives both turn
// number and payload so later turns can recheck their actual intent.
func resolveOpenAIWSTurnModels(provider *gatewayprovider.ExecutionProvider, hooks *gatewayws.OpenAIIngressHooks, turn int, requestedModel string, payload []byte) (string, string, error) {
	routingModel := strings.TrimSpace(requestedModel)
	if hooks != nil && hooks.ResolveRoutingModel != nil {
		resolved, err := hooks.ResolveRoutingModel(turn, routingModel, payload)
		if err != nil {
			return "", "", err
		}
		routingModel = strings.TrimSpace(resolved)
	}
	if routingModel == "" {
		return "", "", gatewayhttp.NewOpenAIWSClientCloseError(
			coderws.StatusPolicyViolation,
			"model is required in response.create payload",
			nil,
		)
	}

	effort := requeststate.ExtractRoutingReasoningEffort(payload, protocol.ProtocolResponsesWebSocket)
	upstreamModel := gatewayprovider.ExecutionModelPolicy(provider).WithEffort(effort).NormalizeOpenAI(
		providercore.ResolveForwardMappedModelForEffort(gatewayprovider.ExecutionRecord(provider), routingModel, effort, provideradapter.ModelDefaults()),
	)
	// A provider mapping can normalize to no model; retain the eligible routing
	// name so upstream execution does not lose the client's accepted model choice.
	if upstreamModel == "" {
		upstreamModel = routingModel
	}
	return routingModel, upstreamModel, nil
}

// SnapshotOpenAIWSPoolMetrics returns current counters from the shared
// connection pool. An unavailable pool returns a zero snapshot; this accessor
// asks Connections for the pool and may trigger its lazy creation.
func (s *OpenAIWebSocketExecutor) SnapshotOpenAIWSPoolMetrics() openaiws.WSPoolMetricsSnapshot {
	pool := s.Connections.Pool()
	if pool == nil {
		return openaiws.WSPoolMetricsSnapshot{}
	}
	return pool.SnapshotMetrics()
}

// OpenAIHTTPResponseStickyTTL returns response-ID affinity lifetime for the
// captured turn options. A nil executor, nil Options, or nonpositive seconds
// selects one hour; session-hash records use Selection.SessionStickyTTL
// separately.
func (s *OpenAIWebSocketExecutor) OpenAIHTTPResponseStickyTTL() time.Duration {
	if s != nil && s.Options != nil {
		seconds := s.Options.StickyResponseIDTTLSeconds
		if seconds > 0 {
			// Convert configured seconds for response affinity expiry timestamps.
			return time.Duration(seconds) * time.Second
		}
	}
	return time.Hour
}

// openAIWSIngressPreviousResponseRecoveryEnabled reports permission for
// missing-response recovery. Nil executor or Options selects enabled;
// configured false remains false and does not govern the core's separate idle
// ping or transport retry rules.
func (s *OpenAIWebSocketExecutor) openAIWSIngressPreviousResponseRecoveryEnabled() bool {
	if s != nil && s.Options != nil {
		return s.Options.IngressPreviousResponseRecoveryEnabled
	}
	return true
}

// openAIWSReadTimeout returns the captured upstream read budget for the turn.
// Positive configured seconds take effect; nil executor, nil Options, or
// nonpositive seconds selects fifteen minutes.
func (s *OpenAIWebSocketExecutor) openAIWSReadTimeout() time.Duration {
	if s != nil && s.Options != nil && s.Options.ReadTimeoutSeconds > 0 {
		// Convert configured seconds for pooled event read deadlines.
		return time.Duration(s.Options.ReadTimeoutSeconds) * time.Second
	}
	return 15 * time.Minute
}

// openAIWSPassthroughIdleTimeout returns the dedicated relay's general idle
// budget. It uses openAIWSReadTimeout, including that accessor's fifteen minute
// default; the one-hour fallback applies only if that accessor returns a
// nonpositive duration.
func (s *OpenAIWebSocketExecutor) openAIWSPassthroughIdleTimeout() time.Duration {
	if timeout := s.openAIWSReadTimeout(); timeout > 0 {
		return timeout
	}
	return openAIWSPassthroughIdleTimeoutDefault
}

// openAIWSWriteTimeout returns the captured frame write budget for the turn.
// Positive configured seconds take effect; nil executor, nil Options, or
// nonpositive seconds selects two minutes.
func (s *OpenAIWebSocketExecutor) openAIWSWriteTimeout() time.Duration {
	if s != nil && s.Options != nil && s.Options.WriteTimeoutSeconds > 0 {
		// Convert configured seconds for downstream and upstream write deadlines.
		return time.Duration(s.Options.WriteTimeoutSeconds) * time.Second
	}
	return 2 * time.Minute
}

// openAIWSDialTimeout returns the captured upstream handshake budget for the
// turn. Positive configured seconds take effect; nil executor, nil Options, or
// nonpositive seconds selects ten seconds.
func (s *OpenAIWebSocketExecutor) openAIWSDialTimeout() time.Duration {
	if s != nil && s.Options != nil && s.Options.DialTimeoutSeconds > 0 {
		// Convert configured seconds for the upstream handshake context deadline.
		return time.Duration(s.Options.DialTimeoutSeconds) * time.Second
	}
	return 10 * time.Second
}

// openAIWSAcquireTimeout returns the pooled acquisition budget, including
// queueing and dialing. It adds two seconds to the dial budget, which lets
// pool acquisition include selection work while retaining the current turn's
// fixed deadline.
func (s *OpenAIWebSocketExecutor) openAIWSAcquireTimeout() time.Duration {
	// Reserve selection overhead beyond the handshake budget while retaining one
	// deadline across pool reuse, queue wakes, and any new dial for this acquisition.
	dial := s.openAIWSDialTimeout()
	if dial <= 0 {
		dial = 10 * time.Second
	}
	return dial + 2*time.Second
}

// detachedOpenAIWSBindContext detaches session cancellation so response
// affinity and owner persistence still succeed when a WebSocket client closes
// immediately after receiving response.id or during post-disconnect turn drain.
func detachedOpenAIWSBindContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(ctx)
}

// bindOpenAIWSResponseIdentity publishes provider affinity, user/Key ownership,
// and group isolation for a WebSocket response ID. Missing executor, request,
// or blank response ID skips binding; local synthetic HTTP-bridge warmup IDs
// (resp_ws_warmup_*) record user ownership without upstream provider affinity
// because no upstream response state exists. Provider affinity and user
// ownership writes stay independent best-effort operations under a
// cancellation-detached context.
func (s *OpenAIWebSocketExecutor) bindOpenAIWSResponseIdentity(ctx context.Context, c *gin.Context, provider *gatewayprovider.ExecutionProvider, responseID string) {
	if s == nil || c == nil {
		return
	}
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return
	}
	persistCtx := detachedOpenAIWSBindContext(ctx)
	// Synthetic local warmup IDs have no server-stored upstream state; omit
	// provider affinity so a reconnected movable turn strips the local ID cleanly.
	if s.State != nil && provider != nil && provider.Record.ID > 0 && !strings.HasPrefix(responseID, "resp_ws_warmup_") {
		groupID := gatewayhttp.OpenAIResponseGroupID(c)
		gatewayprovider.LogOpenAIWSBindResponseProviderWarn(
			groupID,
			provider.Record.ID,
			responseID,
			s.State.BindResponseProvider(persistCtx, groupID, responseID, provider.Record.ID, s.OpenAIHTTPResponseStickyTTL()),
		)
	}
	s.bindOpenAIWSResponseSessionOwner(persistCtx, c, responseID)
}

// bindOpenAIWSResponseSessionOwner records grouped user/Key continuation
// ownership and the response ID's first group under the authenticated user.
// User identity resolves from the Key owner ID, nested User record, or Gin
// authentication subject; storage and cache errors are logged or ignored under
// a cancellation-detached context so post-turn ownership publication cannot
// fail an already produced response or lose shared state on client disconnect.
func (s *OpenAIWebSocketExecutor) bindOpenAIWSResponseSessionOwner(ctx context.Context, c *gin.Context, responseID string) {
	if s == nil || c == nil {
		return
	}
	responseID = strings.TrimSpace(responseID)
	if responseID == "" {
		return
	}
	persistCtx := detachedOpenAIWSBindContext(ctx)
	apiKey := gatewayhttp.GetExecutionAPIKey(c)
	if apiKey == nil {
		return
	}
	userID := apiKey.UserID
	if userID <= 0 && apiKey.User != nil {
		userID = apiKey.User.ID
	}
	if userID <= 0 {
		if subject, ok := authctx.GetAuthSubjectFromContext(c); ok {
			userID = subject.UserID
		}
	}
	if userID <= 0 {
		return
	}
	if s.State != nil && apiKey.ID > 0 {
		groupID := gatewayhttp.OpenAIResponseGroupID(c)
		// Record user/Key ownership independently of group-isolation persistence so
		// follow-up HTTP and WebSocket continuations can authorize the same user.
		if err := s.State.BindHTTPResponseOwner(persistCtx, groupID, responseID, userID, apiKey.ID, s.OpenAIHTTPResponseStickyTTL()); err != nil {
			logging.L().Warn(
				"openai.ws_bind_response_owner_failed",
				zap.Int64("group_id", groupID),
				zap.Int64("user_id", userID),
				zap.Int64("api_key_id", apiKey.ID),
				zap.String("response_id", gatewayprovider.TruncateOpenAIWSLogValue(responseID, gatewayprovider.OpenAIWSIDValueMaxLen)),
				zap.Error(err),
			)
		}
	}
	responseHash, _ := scheduler.DeriveSessionHashes(responseID)
	if responseHash == "" {
		return
	}
	// The relay has already produced its response ID. Ignore storage failures here
	// so ownership observation cannot create another provider attempt after completion.
	_ = s.EnsureSessionIsolation(persistCtx, apiKey, userID, session.SessionIsolationSourceOpenAIPreviousResponse, responseHash)
}

// buildOpenAIWSUpstreamWarning returns an observation for error, failed, or
// incomplete events with nonempty bytes. Other events return nil. The body is
// copied; standalone errors derive their HTTP status while failed and
// incomplete observations use 502.
func buildOpenAIWSUpstreamWarning(eventType string, message []byte) *forwardcore.UpstreamWarning {
	if !openAIWSEventMayCarryUpstreamWarning(eventType) || len(message) == 0 {
		return nil
	}
	statusCode := http.StatusBadGateway
	if strings.TrimSpace(eventType) == "error" {
		statusCode = openai.WSErrorHTTPStatus(message)
	}
	return &forwardcore.UpstreamWarning{
		StatusCode:   statusCode,
		ResponseBody: append([]byte(nil), message...),
		Message:      extractOpenAIWSUpstreamWarningMessage(message),
	}
}

// extractOpenAIWSUpstreamWarningMessage returns the first trimmed message
// across top-level error, response error, status-details error, and incomplete
// reason paths. Empty bytes or absent nonblank values return an empty string
// for the caller's warning observation.
func extractOpenAIWSUpstreamWarningMessage(message []byte) string {
	if len(message) == 0 {
		return ""
	}
	paths := []string{
		"error.message",
		"response.error.message",
		"response.status_details.error.message",
		"response.incomplete_details.reason",
	}
	for _, path := range paths {
		if value := strings.TrimSpace(gjson.GetBytes(message, path).String()); value != "" {
			return value
		}
	}
	return ""
}

// openAIWSEventMayCarryUpstreamWarning reports whether a trimmed event label
// denotes an upstream error, failure, or incomplete response.
func openAIWSEventMayCarryUpstreamWarning(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "error", "response.failed", "response.incomplete":
		return true
	default:
		return false
	}
}
