package httpapi

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/realtime"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// handler.go holds the user and provider slots for one Realtime connection.

// Handler owns the HTTP entry and its selected provider exchanges.
type Handler struct {
	gatewayhttp.Operation

	OpenRealtime  func(context.Context, *gatewayadapter.ExecutionProvider, string, string) (upstream.FrameConn, error)
	RealtimeError func(context.Context, *gatewayadapter.ExecutionProvider, int, []byte)
	RelayRealtime func(context.Context, upstream.FrameConn, upstream.FrameConn) (bool, error)
	Credential    func(context.Context, *gin.Context, *gatewayadapter.ExecutionProvider) (string, string, error)
}

func (h *Handler) GrokRealtime(c *gin.Context) {
	done, accepted := h.BeginRequest(c, "openai")
	if !accepted {
		return
	}
	defer done()

	if c == nil || c.Request == nil || !gatewayhttp.IsResponsesWSUpgrade(c.Request) {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 426, "invalid_request_error", "WebSocket upgrade required (Upgrade: websocket)")
		return
	}
	admitStarted := time.Now()
	access, ok := keyhttp.GetAPIKeyFromContext(c)
	if !ok || access.Group == nil {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 404, "not_found_error", "Realtime API is not supported for this platform")
		return
	}
	subject, ok := authctx.GetAuthSubjectFromContext(c)
	if !ok {
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 500, "api_error", "User context not found")
		return
	}
	log := gatewayhttp.RequestLogger(c, "handler.openai_gateway.grok_realtime", zap.Int64("user_id", subject.UserID), zap.Int64("api_key_id", access.ID), zap.Any("group_id", access.GroupID))
	if !h.Dependencies.Ensure(c, log) {
		return
	}
	model := strings.TrimSpace(c.Query("model"))
	if model == "" {
		model = "grok-voice-latest"
	}
	log = log.With(zap.String("model", model))
	gatewayhttp.ObserveOperationRequest(c, model, false, true)
	_, mapping := h.Plan(c, access, model, true)
	gatewayhttp.SetOpsLatencyMs(c, gatewayhttp.OpsAuthLatencyMsKey, time.Since(admitStarted).Milliseconds())
	routingModel := strings.TrimSpace(mapping.MappedModel)
	if routingModel == "" {
		routingModel = model
	}
	streamStarted := false
	releaseUser, ok := h.AcquireUser(c, subject.UserID, subject.Concurrency, false, &streamStarted, log)
	if !ok {
		return
	}
	if releaseUser != nil {
		defer releaseUser()
	}
	if f := h.FundingFailure(c, false); f != nil {
		if f.RetryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(f.RetryAfter))
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, f.Status, f.Code, f.Message)
		return
	}
	p := &grokRealtimeAdapter{h: h, c: c, apiKey: access, reqLog: log}
	admitted := realtime.OpenRealtime(c.Request.Context(), routingModel, realtime.DefaultRealtimeDialTimeout, h.MaxSwitches, p)
	if admitted.WaitRejected {
		return
	}
	lease := admitted.Lease
	if lease == nil {
		if !admitted.CandidateSeen {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 503, "api_error", "No available Grok providers")
		} else {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, 502, "upstream_error", "Grok realtime upstream unavailable")
		}
		return
	}
	// Retain upstream connection and provider ownership through relay and completion.
	// Request-exit cleanup releases that lease even when client upgrade or copying fails.
	defer func() { _ = lease.Close() }()
	conn, err := websocket.Accept(c.Writer, c.Request, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	started := time.Now()
	observed, err := p.Relay(c.Request.Context(), gatewayhttp.WSClientFrames{Conn: conn}.FrameConn(), lease.Conn)
	elapsed := time.Since(started)
	if err != nil {
		log.Info("grok_realtime.proxy_failed", zap.Error(err))
		// An unexpected relay failure is terminal before completion. Accepted departure
		// codes still permit recording observed audio over the measured session interval.
		if !isExpectedGrokRealtimeClose(err) {
			_ = conn.Close(websocket.StatusInternalError, "upstream realtime websocket failed")
			return
		}
	}
	if realtime.RealtimeAudioUsage(elapsed, observed) != nil {
		p.CompleteRealtime(c.Request.Context(), lease.Provider, model, elapsed)
	}
}

// isExpectedGrokRealtimeClose reports whether relay completion permits the
// HTTP Realtime path to retain observed audio usage. Nil and normal,
// going-away, no-status, or abnormal close codes qualify; other codes end
// that completion path.
func isExpectedGrokRealtimeClose(err error) bool {
	if err == nil {
		return true
	}
	// The Realtime handler records observed audio for these ordinary departure
	// codes, including missing or abnormal close frames after a connection ends.
	switch websocket.CloseStatus(err) {
	case websocket.StatusNormalClosure, websocket.StatusGoingAway,
		websocket.StatusNoStatusRcvd, websocket.StatusAbnormalClosure:
		return true
	default:
		return false
	}
}
