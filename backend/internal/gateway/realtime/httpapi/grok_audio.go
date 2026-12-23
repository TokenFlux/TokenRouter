package httpapi

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/gateway/realtime"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// grok_audio.go keeps provider selection and billing evidence for this realtime request.

// grokRealtimeAdapter retains one request's selected provider through Realtime
// setup and completion.
type grokRealtimeAdapter struct {
	h      *Handler       // shared HTTP handler
	c      *gin.Context   // active HTTP request
	apiKey *apikey.APIKey // authenticated caller key
	reqLog *zap.Logger    // request diagnostic logger
	// selection is replaced by SelectRealtime. Later operations require a
	// successful selection and use its provider rather than snapshot arguments.
	selection *gatewaycapture.SelectionResult
}

// realtimeClient projects only upstream error frames. Non-error frames and
// audio observation remain owned by the bidirectional relay.
type realtimeClient struct {
	upstream.FrameConn
	rules       *errorpolicy.ErrorPassthroughService
	mu          sync.Mutex
	inFlight    sync.WaitGroup // failure writes admitted before teardown
	record      func(gatewayhttp.OpsStreamError)
	turn        int
	responseIDs [gatewayhttp.MaxOpsStreamErrorsPerRequest]string
}

// grokRealtimeBillingResult returns a new Realtime billing result from elapsed
// time and observed audio. Missing audio or nonpositive duration returns nil;
// a new connection receives a generated prefixed request ID and minutes-based
// usage.
func grokRealtimeBillingResult(model string, elapsed time.Duration, audioObserved bool) *gatewayexecution.Observation {
	usage := realtime.RealtimeAudioUsage(elapsed, audioObserved)
	if usage == nil {
		return nil
	}
	return &gatewayexecution.Observation{RequestID: capture.StableRealtimeBillingRequestID(""), ModelIdentity: gatewayexecution.ModelIdentity{Model: model}, Duration: elapsed, AudioResult: gatewayexecution.AudioResult{AudioUsage: usage}}
}

// SelectRealtime selects a Grok provider under the current Key group, planned
// routing model, and exclusion set. It saves the selected execution target;
// absent selection/provider returns false with its error, and later setup
// requires true.
func (p *grokRealtimeAdapter) SelectRealtime(ctx context.Context, excluded map[int64]struct{}) (providercore.ProviderSnapshot, bool, error) {
	model := "grok-voice-latest"
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		if planned := requeststate.FirstNonEmpty(plan.Models().GroupMappedModel, plan.Models().RequestedModel); planned != "" {
			model = planned
		}
	}
	selected, _, err := p.h.Common.Selection.SelectProviderWithSchedulerForCapability(ctx, p.apiKey.GroupID, "", "", model, excluded, egress.OpenAIUpstreamTransportHTTPSSE, providercore.OpenAIEndpointCapabilityTextGeneration, false, false, capability.PlatformGrok)
	p.selection = selected
	if selected == nil || selected.Provider == nil {
		return providercore.ProviderSnapshot{}, false, err
	}
	return gatewaycapture.ExecutionSnapshot(selected.Provider), true, err
}

// AcquireRealtime acquires or waits for the saved selection's provider slot
// through the HTTP support adapter. It ignores context/snapshot arguments,
// uses the active request and requires SelectRealtime to have captured a
// provider.
func (p *grokRealtimeAdapter) AcquireRealtime(_ context.Context, _ providercore.ProviderSnapshot) (func(), bool) {
	var started bool
	return p.h.Common.Support.AcquireResponsesProviderSlot(p.c, p.apiKey.GroupID, "", p.selection, false, &started, p.reqLog)
}

// RealtimeCredential resolves credentials for the provider saved by successful
// Realtime selection. It returns that callback's token and error, ignoring the
// supplied snapshot because execution continues against the captured request
// target.
func (p *grokRealtimeAdapter) RealtimeCredential(ctx context.Context, _ providercore.ProviderSnapshot) (string, error) {
	token, _, err := p.h.Credential(ctx, p.c, p.selection.Provider)
	return token, err
}

// OpenRealtime opens the saved provider using supplied token and model. A
// platform opening error returns no connection; the successful result is
// passed to Realtime orchestration, which owns closing its acquired session.
func (p *grokRealtimeAdapter) OpenRealtime(ctx context.Context, _ providercore.ProviderSnapshot, token, model string) (upstream.FrameConn, error) {
	upstreamModel := gatewaycapture.ExecutionModelPolicy(p.selection.Provider).WithContext(ctx).Mapped(model)
	conn, err := p.h.OpenRealtime(ctx, p.selection.Provider, token, upstreamModel)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// RealtimeOpenFailed logs failed pre-accept setup and observes provider health
// for the saved selection. A positive RealtimeDialError status overrides the
// 502 default; the snapshot argument supplies the diagnostic provider ID.
func (p *grokRealtimeAdapter) RealtimeOpenFailed(ctx context.Context, selected providercore.ProviderSnapshot, err error) {
	p.reqLog.Warn("grok_realtime.pre_accept_failed", zap.Int64("provider_id", selected.ID), zap.Error(err))
	status := http.StatusBadGateway
	var dialErr *grok.RealtimeDialError
	if errors.As(err, &dialErr) && dialErr.StatusCode > 0 {
		status = dialErr.StatusCode
	}
	p.h.RealtimeError(ctx, p.selection.Provider, status, []byte(err.Error()))
}

// Relay delegates the saved runtime's bidirectional Realtime frame handling
// and audio-observed result.
func (p *grokRealtimeAdapter) Relay(ctx context.Context, client, server upstream.FrameConn) (bool, error) {
	gatewayhttp.SetOpenAIClientTransport(p.c, gatewayhttp.OpenAIClientTransportWS)
	out := &realtimeClient{FrameConn: client, rules: gatewayhttp.BoundErrorPassthroughService(p.c)}
	// The relay returns when either direction ends. Detach the observer
	// before Gin can recycle the request, without waiting for a blocked read.
	out.record = func(failure gatewayhttp.OpsStreamError) {
		gatewayhttp.RecordOpsStreamError(p.c, failure)
	}
	defer out.detach()
	return p.h.RelayRealtime(ctx, out, server)
}

// CompleteRealtime records a selected provider's audio session using elapsed
// duration. Callers invoke it after relay has confirmed audio; the method
// supplies that observed flag itself, reads the current optional subscription
// and skips a nonpositive duration before capturing completion.
func (p *grokRealtimeAdapter) CompleteRealtime(_ context.Context, _ providercore.ProviderSnapshot, model string, elapsed time.Duration) {
	subscription, _ := gatewayhttp.SubscriptionFromContext(p.c)
	result := grokRealtimeBillingResult(model, elapsed, true)
	if result != nil {
		p.h.RecordAudioUsage(p.c, p.apiKey, p.selection.Provider, subscription, "realtime", nil, result)
	}
}

// detach closes admission under the same lock as Add. The relay has
// already canceled both directions. Only accepted error writes can still
// touch Gin, so blocked upstream reads never delay request teardown.
func (c *realtimeClient) detach() {
	c.mu.Lock()
	c.record = nil
	c.mu.Unlock()
	c.inFlight.Wait()
}

// WriteFrame records delivered failures, keeping paired error and failed
// events with the same response ID in one turn.
func (c *realtimeClient) WriteFrame(ctx context.Context, kind upstream.FrameKind, body []byte) error {
	event := gjson.GetBytes(body, "type").String()
	if kind != upstream.FrameText || (event != "error" && event != "response.failed") {
		return c.FrameConn.WriteFrame(ctx, kind, body)
	}
	c.mu.Lock()
	record := c.record
	if record != nil {
		c.inFlight.Add(1)
	}
	c.mu.Unlock()
	if record != nil {
		defer c.inFlight.Done()
	}
	frame, failure := gatewayhttp.ProjectWebSocketFailure(c.rules, capability.PlatformGrok, body)
	if err := c.FrameConn.WriteFrame(ctx, kind, frame); err != nil {
		return err
	}
	id := gjson.GetBytes(body, "response.id").String()
	if id == "" {
		id = gjson.GetBytes(body, "response_id").String()
	}
	failure.Turn = c.failureTurn(id)
	if record != nil {
		record(failure)
	}
	return nil
}

// failureTurn retains exactly the IDs covered by the Ops failure history.
// The upstream-to-client relay serializes delivery, including paired events.
// @project-doc docs/operations/ops_monitoring_and_alerting.md#gateway_wire_status
func (c *realtimeClient) failureTurn(id string) int {
	if id != "" {
		for turn := c.turn; turn > max(0, c.turn-len(c.responseIDs)); turn-- {
			if c.responseIDs[(turn-1)%len(c.responseIDs)] == id {
				return turn
			}
		}
	}
	c.responseIDs[c.turn%len(c.responseIDs)] = id
	c.turn++
	return c.turn
}
