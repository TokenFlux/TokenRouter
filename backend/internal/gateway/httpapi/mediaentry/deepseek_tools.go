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
	requiredCap := deepSeekEndpointCapability(p.kind)
	model := p.input.Model
	if model == "" {
		model = p.kind.LogicalModel()
	}

	excluded := make(map[int64]struct{})
	retries := make(failover.ProviderRetries)
	var pin int64
	reportedFailures := make(map[int64]struct{})
	switches := 0
	var lastErr error
	routingStarted := time.Now()

	for {
		selected, _, err := p.h.bindings.Common.Selection.SelectProviderWithSchedulerForCapability(
			scheduler.WithRetryProvider(ctx, pin),
			p.key.GroupID,
			"",
			"",
			"",
			excluded,
			egress.OpenAIUpstreamTransportHTTPSSE,
			requiredCap,
			false,
			false,
			capability.PlatformDeepseek,
		)
		if pin != 0 && (errors.Is(err, scheduler.ErrNoAvailableProviders) || err == nil && (selected == nil || selected.Provider == nil)) {
			if switches >= maxSwitches {
				return lastErr
			}
			p.h.bindings.Common.Selection.RecordOpenAIProviderSwitchForSelection(p.selection)
			switches++
			excluded[pin] = struct{}{}
			pin = 0
			continue
		}
		pin = 0
		p.selection = selected
		if err != nil || selected == nil || selected.Provider == nil {
			if len(excluded) > 0 && lastErr != nil {
				return lastErr
			}
			return err
		}
		snapshot := gatewayprovider.ExecutionSnapshot(selected.Provider)
		gatewayhttp.SetOpsSelectedProvider(p.c, snapshot)

		release, acquired := p.h.bindings.Common.Support.AcquireResponsesProviderSlot(p.c, p.key.GroupID, "", selected, false, p.stream, p.log)
		if !acquired {
			return nil
		}
		if !retries.CanDispatch(ctx, snapshot.ID) {
			if release != nil {
				release()
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if switches >= maxSwitches {
				return lastErr
			}
			p.h.bindings.Common.Selection.RecordOpenAIProviderSwitchForSelection(selected)
			excluded[snapshot.ID] = struct{}{}
			switches++
			continue
		}
		gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsRoutingLatencyMsKey, time.Since(routingStarted).Milliseconds())

		attemptStarted := time.Now()
		sizeBefore := gatewayhttp.HeartbeatAdjustedWrittenSize(p.c)
		result, forwardErr := func() (deepseek.ToolResult, error) {
			if release != nil {
				defer release()
			}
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
			attemptCtx := ctx
			reqProvider := telemetry.RequestProvider(p.c.Request.Context())
			attemptCtx = telemetry.WithRequestProvider(attemptCtx, reqProvider.ProviderID, reqProvider.Header)
			return p.h.bindings.Platform.DeepSeekTools(attemptCtx, p.c, selected.Provider, p.kind, p.prepared)
		}()
		gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsResponseLatencyMsKey, time.Since(attemptStarted).Milliseconds())
		outputChanged := gatewayhttp.HeartbeatAdjustedWrittenSize(p.c) != sizeBefore

		if result.Served {
			p.reportToolScheduleResult(ctx, selected, snapshot.ID, model, true, nil, reportedFailures)
			p.complete(selected.Provider, result)
			return nil
		}

		// Skip negative scheduler feedback and health penalties on client
		// cancellation, disconnect, or non-failover client/target-site errors so
		// healthy DeepSeek keys stay schedulable.
		failoverErr, isFailover := errors.AsType[*failover.UpstreamFailoverError](forwardErr)
		if isFailover && ctx.Err() == nil && !gatewayhttp.FailoverClientGone(p.c) {
			p.reportToolScheduleResult(ctx, selected, snapshot.ID, model, false, forwardErr, reportedFailures)
		}
		if !isFailover || outputChanged || gatewayhttp.FailoverClientGone(p.c) {
			return forwardErr
		}

		retryInfo := failoverErr.RetryFailure()
		retryLimit := selected.Provider.View().GetPoolModeRetryCount()
		if selected.DegradedFastSwitch {
			// Suppress same-provider pool retries on already degraded targets so
			// the first upstream failure immediately switches to a healthy peer.
			retryLimit = 0
		}
		if retryInfo == nil || !retryInfo.RetryNext {
			return forwardErr
		}
		if retry, ok := retries.Reserve(ctx, snapshot.ID, retryInfo, retryLimit); ok {
			pin = snapshot.ID
			lastErr = forwardErr
			delay := retry.Delay
			p.log.Warn("deepseek_tools.same_provider_retry",
				zap.Int64("provider_id", snapshot.ID),
				zap.Int("upstream_status", retryInfo.StatusCode),
				zap.Int("retry_limit", retryLimit),
				zap.Int("retry_count", retry.Count),
				zap.Duration("retry_delay", delay),
			)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
			}
			continue
		}

		p.h.bindings.Common.Selection.RecordOpenAIProviderSwitchForSelection(selected)
		excluded[snapshot.ID] = struct{}{}
		lastErr = forwardErr
		if switches >= maxSwitches {
			return forwardErr
		}
		switches++
		p.log.Warn("deepseek_tools.upstream_failover_switching",
			zap.Int64("provider_id", snapshot.ID),
			zap.Int("upstream_status", failoverErr.StatusCode),
			zap.Int("switch_count", switches),
			zap.Int("max_switches", maxSwitches),
		)
	}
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

// shouldReportDeepSeekToolScheduleFailure reports whether observedErr represents
// a provider-attributable failover error eligible for negative scheduler EWMA
// feedback. Request-scoped and shared-scoped rejections return false so caller
// or global configuration errors do not penalize individual DeepSeek providers.
func shouldReportDeepSeekToolScheduleFailure(observedErr error) bool {
	failoverErr, ok := errors.AsType[*failover.UpstreamFailoverError](observedErr)
	if !ok {
		return false
	}
	return failoverErr.ShouldReportProviderScheduleFailure() &&
		failoverErr.Scope != failover.GatewayFailureScopeRequest &&
		failoverErr.Scope != failover.GatewayFailureScopeShared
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
