package mediaentry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools.go adapts DeepSeek standalone Search, Fetch, OCR, TTS, and ASR
// requests to provider selection, slot acquisition, serial failover, and
// mandatory usage completion. Each request selects only DeepSeek API-key
// providers advertising the matching tool capability without applying
// model-whitelist filters.
//
// Same-provider pool retries respect failure delays under context cancellation
// unless the selected candidate carries DegradedFastSwitch, which clamps the
// retry budget to zero so degraded nodes fail over immediately to healthy peers.
// Scheduling feedback routes through selection-scoped ReportSelection with nil
// TTFT so group EWMA alphas apply without polluting basic-group or text-latency
// statistics, and repeated pool retries on one provider charge at most one
// negative runtime sample while keeping per-attempt API-key health observations.
// Served HTTP 200 exchanges submit mandatory completion records with
// DeepSeekToolStandalone set across calls, pages, characters, and audio hours.

// deepSeekToolRun retains request identity, validated tool input, and selected
// provider state across serial failover attempts.
type deepSeekToolRun struct {
	routingStarted   time.Time
	reportedFailures map[int64]struct{}

	h            *Runtime                         // shared media runtime bindings
	c            *gin.Context                     // active HTTP request context
	kind         deepseek.ToolKind                // selected DeepSeek tool operation
	input        gatewayhttp.AuxiliaryHTTPInput   // validated request body and logical model
	prepared     deepseek.PreparedToolRequest     // validated headers and precounted TTS runes
	key          *apikey.APIKey                   // authenticated API key snapshot
	subscription *billing.UserSubscription        // optional resolved subscription
	log          *zap.Logger                      // request-scoped diagnostic logger
	stream       *bool                            // shared admission output-start flag
	selection    *gatewayprovider.SelectionResult // latest provider selection snapshot
}

type toolOutcome struct {
	result        deepseek.ToolResult
	err           error
	outputChanged bool
	started       time.Time
}

// NewDeepSeekTool constructs a request-scoped DeepSeek standalone tool runner
// carrying the authenticated Key, optional subscription, and validated payload.
func (p mediaHTTPAdapter) NewDeepSeekTool(c *gin.Context, kind deepseek.ToolKind, input gatewayhttp.AuxiliaryHTTPInput, prepared deepseek.PreparedToolRequest, log *zap.Logger, stream *bool) gatewayhttp.DeepSeekToolsHTTPExecution {
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	subscription, _ := gatewayhttp.SubscriptionFromContext(c)
	return &deepSeekToolRun{
		h:            p.h,
		c:            c,
		kind:         kind,
		input:        input,
		prepared:     prepared,
		key:          key,
		subscription: subscription,
		log:          log,
		stream:       stream,
	}
}

// ModerateDeepSeekTool evaluates extracted Search query, Fetch URL, or TTS
// speech text using the shared moderation service. A blocked decision writes an
// OpenAI-shaped error response and returns true to halt admission.
func (p mediaHTTPAdapter) ModerateDeepSeekTool(c *gin.Context, log *zap.Logger, model string, text string) bool {
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	subject, _ := authctx.GetAuthSubjectFromContext(c)
	auditBody, err := json.Marshal(map[string]any{
		"messages": []map[string]string{
			{"role": "user", "content": text},
		},
	})
	if err != nil {
		return false
	}
	decision := p.h.checkContentModeration(c, log, key, subject, moderation.ContentModerationProtocolOpenAIChat, model, auditBody)
	if decision == nil || !decision.Blocked {
		return false
	}
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(c, gatewayhttp.ContentModerationStatus(decision), gatewayhttp.ContentModerationErrorCode(decision), decision.Message)
	return true
}

// Execute runs serial DeepSeek provider selection, slot acquisition, forwarding,
// scheduling feedback, and mandatory usage completion up to maxSwitches
// provider transitions. Nonpositive maxSwitches values default to three
// switches, and served HTTP 200 exchanges record usage before returning nil.
//
// Each selected attempt rechecks funding after slot waits so concurrent charges
// cannot overrun user balances before upstream dispatch. Pool-mode retryable
// failures wait for Retry-After or backoff on the same provider within its pool
// limit unless ctx cancels or DegradedFastSwitch clamps retryLimit to zero for
// immediate peer failover. Selection-scoped feedback omits TTFT samples and
// deduplicates negative EWMA penalties per provider within one request while
// preserving per-attempt API-key health observations.
func (p *deepSeekToolRun) Execute(ctx context.Context, maxSwitches int) error {
	if p.h == nil || p.h.bindings.Platform.DeepSeekTools == nil {
		return errors.New("DeepSeek tools execution is not configured")
	}
	if maxSwitches <= 0 {
		maxSwitches = 3
	}
	p.routingStarted = time.Now()
	p.reportedFailures = make(map[int64]struct{})
	return failover.RunRequest(ctx, maxSwitches, p)
}

func (p *deepSeekToolRun) SelectRequest(ctx context.Context, excluded map[int64]struct{}, pin int64) (failover.Attempt[*gatewayprovider.SelectionResult], error) {
	selected, _, err := p.h.bindings.Common.Selection.SelectProviderWithSchedulerForCapability(
		scheduler.WithRetryProvider(ctx, pin), p.key.GroupID, "", "", "", excluded, egress.OpenAIUpstreamTransportHTTPSSE,
		deepSeekEndpointCapability(p.kind), false, false, capability.PlatformDeepseek)
	if err != nil || selected == nil || selected.Provider == nil {
		if pin == 0 || err != nil && !errors.Is(err, scheduler.ErrNoAvailableProviders) {
			p.selection = selected
		}
		return failover.Attempt[*gatewayprovider.SelectionResult]{}, err
	}
	p.selection = selected
	snapshot := gatewayprovider.ExecutionSnapshot(selected.Provider)
	gatewayhttp.SetOpsSelectedProvider(p.c, snapshot)
	limit := selected.Provider.View().GetPoolModeRetryCount()
	if selected.DegradedFastSwitch {
		limit = 0
	}
	return failover.Attempt[*gatewayprovider.SelectionResult]{Target: selected, Available: true, ProviderID: snapshot.ID, PoolRetryLimit: &limit}, nil
}

func (p *deepSeekToolRun) AcquireRequest(_ context.Context, selected *gatewayprovider.SelectionResult) (func(), bool) {
	return p.h.bindings.Common.Support.AcquireResponsesProviderSlot(p.c, p.key.GroupID, "", selected, false, p.stream, p.log)
}

func (p *deepSeekToolRun) ExchangeRequest(ctx context.Context, selected *gatewayprovider.SelectionResult) toolOutcome {
	gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsRoutingLatencyMsKey, time.Since(p.routingStarted).Milliseconds())
	started := time.Now()
	before := gatewayhttp.HeartbeatAdjustedWrittenSize(p.c)
	result, err := p.dispatch(ctx, selected)
	return toolOutcome{result: result, err: err, started: started, outputChanged: gatewayhttp.HeartbeatAdjustedWrittenSize(p.c) != before}
}

func (p *deepSeekToolRun) dispatch(ctx context.Context, selected *gatewayprovider.SelectionResult) (deepseek.ToolResult, error) {
	// Funds can drain during a slot wait or earlier failover attempt; recheck
	// funding with RPM skipped before sending an upstream request.
	if p.h.bindings.CheckFunding != nil {
		if failure := (mediaHTTPAdapter{p.h}).checkFunding(p.c, true); failure != nil {
			if failure.RetryAfter > 0 {
				p.c.Header("Retry-After", strconv.Itoa(failure.RetryAfter))
			}
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, failure.Status, failure.Code, failure.Message)
			return deepseek.ToolResult{}, failure.Err
		}
	}
	reqProvider := telemetry.RequestProvider(p.c.Request.Context())
	attemptCtx := telemetry.WithRequestProvider(ctx, reqProvider.ProviderID, reqProvider.Header)
	return p.h.bindings.Platform.DeepSeekTools(attemptCtx, p.c, selected.Provider, p.kind, p.prepared)
}

func (p *deepSeekToolRun) FinishRequest(ctx context.Context, selected *gatewayprovider.SelectionResult, outcome toolOutcome) (*failover.FailureInfo, error) {
	gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsResponseLatencyMsKey, time.Since(outcome.started).Milliseconds())
	model := p.input.Model
	if model == "" {
		model = p.kind.LogicalModel()
	}
	id := selected.Provider.Record.ID
	if outcome.result.Served {
		p.reportToolScheduleResult(ctx, selected, id, model, true, nil, p.reportedFailures)
		p.complete(selected.Provider, outcome.result)
		return nil, nil
	}
	failure, ok := errors.AsType[*failover.UpstreamFailoverError](outcome.err)
	if !ok {
		return nil, outcome.err
	}
	if ctx.Err() == nil && !gatewayhttp.FailoverClientGone(p.c) {
		p.reportToolScheduleResult(ctx, selected, id, model, false, outcome.err, p.reportedFailures)
	}
	if outcome.outputChanged || gatewayhttp.FailoverClientGone(p.c) {
		return nil, outcome.err
	}
	return failure.RetryFailure(), outcome.err
}

func (p *deepSeekToolRun) RequestSwitch() {
	p.h.bindings.Common.Selection.RecordOpenAIProviderSwitchForSelection(p.selection)
}

func (p *deepSeekToolRun) RequestRetried(id int64, status, limit int, retry failover.RetryWindow) {
	p.log.Warn("deepseek_tools.same_provider_retry", zap.Int64("provider_id", id), zap.Int("upstream_status", status), zap.Int("retry_limit", limit), zap.Int("retry_count", retry.Count), zap.Duration("retry_delay", retry.Delay))
}

func (p *deepSeekToolRun) RequestSwitched(id int64, status, count, limit int) {
	p.log.Warn("deepseek_tools.upstream_failover_switching", zap.Int64("provider_id", id), zap.Int("upstream_status", status), zap.Int("switch_count", count), zap.Int("max_switches", limit))
}

// reportToolScheduleResult routes standalone DeepSeek tool outcomes through
// selection-scoped scheduler feedback with nil TTFT while keeping API-key
// health counting separate from runtime EWMA deduplication. Client-canceled or
// request/shared-scoped failures skip negative EWMA updates, and repeated pool
// retries against the same provider record at most one negative runtime sample
// per request while still observing each API-key health failure.
//
// When ReportSelection is bound, failed attempts invoke
// ObserveOpenAIProviderHealthFailure before forwarding the selection's group
// EWMA alphas and clearing successful model cooldowns. Isolated unit fixtures
// without ReportSelection fall back to ReportOpenAIProviderScheduleResult.
func (p *deepSeekToolRun) reportToolScheduleResult(
	ctx context.Context,
	selected *gatewayprovider.SelectionResult,
	providerID int64,
	model string,
	success bool,
	observedErr error,
	reportedFailures map[int64]struct{},
) {
	selectionPorts := p.h.bindings.Common.Selection
	if !success {
		if errors.Is(observedErr, context.Canceled) {
			return
		}
		if selectionPorts.ObserveOpenAIProviderHealthFailure != nil && selected != nil && selected.Provider != nil && observedErr != nil {
			selectionPorts.ObserveOpenAIProviderHealthFailure(ctx, selected.Provider, observedErr)
		}
		// Suppress negative EWMA samples for request/shared-scoped credential
		// rejections and duplicate same-provider pool retries after health counting.
		if !shouldReportDeepSeekToolScheduleFailure(observedErr) {
			return
		}
		if _, alreadyReported := reportedFailures[providerID]; alreadyReported {
			return
		}
		reportedFailures[providerID] = struct{}{}
		if selectionPorts.ReportSelection != nil {
			selectionPorts.ReportSelection(selected, providerID, model, false, nil)
			return
		}
		if selectionPorts.ReportOpenAIProviderScheduleResult != nil && selected != nil {
			selectionPorts.ReportOpenAIProviderScheduleResult(selected.Provider, model, false, nil, observedErr)
		}
		return
	}

	delete(reportedFailures, providerID)
	if selectionPorts.ReportSelection != nil {
		selectionPorts.ReportSelection(selected, providerID, model, true, nil)
		return
	}
	if selectionPorts.ReportOpenAIProviderScheduleResult != nil && selected != nil {
		selectionPorts.ReportOpenAIProviderScheduleResult(selected.Provider, model, true, nil)
	}
}

// reportMediaScheduleResult reports a media attempt outcome using the
// typed selection-aware reporter when available so only advanced-scheduler
// selections update EWMA statistics (a nil selection records basic cooldown
// recovery without EWMA updates). Non-provider faults skip negative feedback.
// Callers without ReportSelection fall back to the legacy
// ReportOpenAIProviderScheduleResult callback.
func reportMediaScheduleResult(
	ctx context.Context,
	ports attemptsupport.SelectionPorts,
	selected *gatewayprovider.SelectionResult,
	provider *gatewayprovider.ExecutionProvider,
	model string,
	success bool,
	ttftMs *int,
	observedErr ...error,
) {
	if provider == nil || provider.Record.ID == 0 {
		return
	}
	var err error
	if len(observedErr) > 0 {
		err = observedErr[0]
	}
	if !success {
		// Read the latest dispatch for this provider, never the HTTP status
		// possibly overridden by a client-facing administrator rule.
		status := 0
		if observed := telemetry.UpstreamHTTPStatus(ctx, provider.Record.ID); observed != nil && *observed >= 400 {
			status = *observed
		}
		if gatewayhttp.IsAnthropicBetaBlockedError(err) || !failover.IsProviderFault(err, status) {
			return
		}
	}
	if ports.ReportSelection != nil {
		if !success && err != nil && ports.ObserveOpenAIProviderHealthFailure != nil {
			ports.ObserveOpenAIProviderHealthFailure(ctx, provider, err)
		}
		ports.ReportSelection(selected, provider.Record.ID, model, success, ttftMs)
		return
	}
	if ports.ReportOpenAIProviderScheduleResult != nil {
		if err != nil {
			ports.ReportOpenAIProviderScheduleResult(provider, model, success, ttftMs, err)
			return
		}
		ports.ReportOpenAIProviderScheduleResult(provider, model, success, ttftMs)
	}
}

// shouldReportDeepSeekToolScheduleFailure reports whether observedErr represents
// a provider-attributable failover error eligible for negative scheduler EWMA
// feedback. Request-scoped and shared-scoped rejections return false so caller
// or global configuration errors do not penalize individual DeepSeek providers.
func shouldReportDeepSeekToolScheduleFailure(observedErr error) bool {
	if _, ok := errors.AsType[*failover.UpstreamFailoverError](observedErr); !ok {
		return false
	}
	return failover.IsProviderFault(observedErr, 0)
}

// deepSeekEndpointCapability maps a DeepSeek standalone tool kind to the
// provider endpoint capability required during scheduler selection.
func deepSeekEndpointCapability(kind deepseek.ToolKind) provider.OpenAIEndpointCapability {
	switch kind {
	case deepseek.ToolFetch:
		return provider.OpenAIEndpointCapabilityDeepSeekFetch
	case deepseek.ToolOCR:
		return provider.OpenAIEndpointCapabilityDeepSeekOCR
	case deepseek.ToolTTS:
		return provider.OpenAIEndpointCapabilityDeepSeekTTS
	case deepseek.ToolASR:
		return provider.OpenAIEndpointCapabilityDeepSeekASR
	default:
		return provider.OpenAIEndpointCapabilityDeepSeekSearch
	}
}

// complete captures served standalone DeepSeek tool observations and submits a
// mandatory completion task for billing and usage logging. Request metadata and
// payload hashes are snapshotted synchronously before asynchronous queueing.
func (p *deepSeekToolRun) complete(execProvider *gatewayprovider.ExecutionProvider, result deepseek.ToolResult) {
	openAIResult := &gatewayexecution.Observation{
		RequestAttempt:   result.RequestAttempt,
		RequestID:        result.RequestID,
		UpstreamHeaders:  result.UpstreamHeaders,
		ModelIdentity:    gatewayexecution.ModelIdentity{Model: p.kind.LogicalModel(), UpstreamModel: p.kind.LogicalModel()},
		UpstreamEndpoint: p.kind.EndpointPath(),
		Duration:         result.Duration,
		ToolResult:       gatewayexecution.ToolResult{DeepSeekSearchCalls: result.SearchCount, DeepSeekFetchCalls: result.FetchCount, DeepSeekOCRPages: result.OCRPages, DeepSeekToolStandalone: true},
		AudioResult:      gatewayexecution.AudioResult{DeepSeekTTSChars: result.TTSChars, DeepSeekASRHours: result.ASRHours},
	}
	userAgent := p.c.GetHeader("User-Agent")
	clientIP := clientip.GetClientIP(p.c)
	sessionID := gatewayhttp.ExtractClientSessionID(p.c)
	requestPayloadHash := billing.HashUsageRequestPayload(p.input.Body)
	inboundEndpoint := gatewayhttp.GetInboundEndpoint(p.c)
	upstreamEndpoint := p.kind.EndpointPath()

	completionInput := gatewayprovider.CaptureOpenAI(p.c.Request.Context(), &gatewayprovider.OpenAICapture{
		Result:             openAIResult,
		APIKey:             p.key,
		User:               p.key.User,
		Provider:           gatewayprovider.ExecutionCompletionRecord(execProvider),
		Subscription:       p.subscription,
		InboundEndpoint:    inboundEndpoint,
		UpstreamEndpoint:   upstreamEndpoint,
		UserAgent:          userAgent,
		IPAddress:          clientIP,
		RequestPayloadHash: requestPayloadHash,
		APIKeyService:      p.h.bindings.Quota,
		ClientSessionID:    sessionID,
	})
	recorder := p.h.bindings.Common.Recorder
	completionLog := logging.L().With(
		zap.String("component", "handler.deepseek_tools."+string(p.kind)),
		zap.Int64("user_id", p.input.Subject.UserID),
		zap.Int64("api_key_id", p.key.ID),
		zap.Any("group_id", p.key.GroupID),
		zap.String("model", p.kind.LogicalModel()),
		zap.Int64("provider_id", execProvider.Record.ID),
	)
	p.h.bindings.Common.Support.Submission.SubmitMandatory(p.c, func(ctx context.Context) {
		if recorder == nil {
			return
		}
		if err := recorder.Record(ctx, completionInput); err != nil {
			completionLog.Error("deepseek_tools.record_usage_failed", zap.Error(err))
		}
	})
}

// End writes a terminal error when execution failed before any client output
// was committed. Client disconnects observe 499 without writing JSON; exhausted
// failover errors use DeepSeek tool error mapping; missing providers report 503.
func (p *deepSeekToolRun) End(err error) {
	if err == nil || p.c.Writer.Written() {
		return
	}
	if gatewayhttp.FailoverClientGone(p.c) {
		p.log.Info("deepseek_tools.client_disconnected", zap.Error(err))
		return
	}
	if failure, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		gatewayhttp.WriteDeepSeekToolsFailoverExhausted(p.c, failure)
		return
	}
	if p.h.bindings.Common.Support.HandleOpenAISelectionBusinessError(p.c, err, false) {
		return
	}
	status := http.StatusBadGateway
	errType := "upstream_error"
	message := "DeepSeek tool upstream request failed"
	if p.selection == nil || p.selection.Provider == nil {
		status = http.StatusServiceUnavailable
		errType = "api_error"
		message = "No available DeepSeek providers"
		gatewayhttp.MarkOpsRoutingCapacityLimited(p.c)
	}
	gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, status, errType, message)
}
