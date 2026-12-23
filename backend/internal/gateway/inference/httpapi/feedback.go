package httpapi

import (
	"context"
	"errors"
	"net/http"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/inference"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/capture"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// feedback.go reports scheduling only after releasing the provider slot.

func (p *request) Report(ctx context.Context, _ inference.Selection, result *gatewayexecution.Observation, success bool, err error) {
	// Skip negative scheduler feedback when request cancellation ended the attempt
	// so disconnected clients never degrade healthy providers.
	if !success && ctx != nil && ctx.Err() != nil {
		return
	}
	if p.selection == nil {
		return
	}
	provider := p.selection.Provider
	model := attemptsupport.OpenAIProviderScheduleModel(p.c, provider, p.requestedModel, false, result)
	if success {
		attemptsupport.ReportScheduleResult(ctx, p.h.Common.Selection, p.selection, provider, model, true, nil)
		return
	}
	attemptsupport.ReportScheduleResult(ctx, p.h.Common.Selection, p.selection, provider, model, false, nil, err)
}

func (p *request) ClientGone() bool { return gatewayhttp.FailoverClientGone(p.c) }

func (p *request) Acquire(_ context.Context, _ inference.Selection) (func(), bool) {
	return p.h.Common.Support.AcquireResponsesProviderSlot(p.c, p.apiKey.GroupID, p.sessionHash, p.selection, false, &p.streamStarted, p.reqLog)
}

// capture freezes the selected provider and all request metadata before
// handing a task to the worker. Only Alpha search fingerprints its payload.
func (p *request) capture(result *gatewayexecution.Observation, hash string) completion.UsageRecordTask {
	c, key, target := p.c, p.apiKey, p.selection.Provider
	input := capture.CaptureOpenAI(c.Request.Context(), &capture.OpenAICapture{
		Result: result, APIKey: key, User: key.User, Provider: gatewaycapture.ExecutionCompletionRecord(target),
		Subscription: p.subscription, InboundEndpoint: gatewayhttp.GetInboundEndpoint(c),
		UpstreamEndpoint: gatewayhttp.GetUpstreamEndpoint(c, target.Record.Platform),
		UserAgent:        c.GetHeader("User-Agent"), IPAddress: clientip.GetClientIP(c),
		RequestPayloadHash: hash, APIKeyService: p.h.Quota, ClientSessionID: gatewayhttp.ExtractClientSessionID(c),
		PricingUsageFields: p.groupMapping.ToUsageFields(p.requestedModel, result.UpstreamModel),
	})
	recorder := p.h.Common.Recorder
	log := logging.L().With(zap.String("component", "handler.openai_gateway."+p.name),
		zap.Int64("user_id", p.userID), zap.Int64("api_key_id", key.ID), zap.Any("group_id", key.GroupID),
		zap.String("model", p.requestedModel), zap.Int64("provider_id", target.Record.ID))
	event := "openai_" + p.name + ".record_usage_failed"
	return func(ctx context.Context) {
		if err := recorder.Record(ctx, input); err != nil {
			log.Error(event, zap.Error(err))
		}
	}
}

func (p *request) Observe(e inference.Event) {
	switch e.Kind {
	case "selected":
		gatewayhttp.SetOpsSelectedProvider(p.c, e.Provider)
	case "routing":
		// Ops phase fields use whole milliseconds for the retained duration observations.
		gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsRoutingLatencyMsKey, e.Elapsed.Milliseconds())
	case "response":
		// Keep response duration in the same millisecond unit as other Ops phase fields.
		gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsResponseLatencyMsKey, e.Elapsed.Milliseconds())
	case "select_canceled":
		p.reqLog.Info("openai_"+p.name+".provider_select_aborted_client_disconnected", zap.Error(e.Outcome.Err))
	case "forward_canceled":
		p.reqLog.Info("openai_"+p.name+".failover_aborted_client_disconnected", zap.Int64("provider_id", e.Provider.ID), zap.Int("upstream_status", e.Outcome.Failure.StatusCode))
	case "retry":
		p.reqLog.Warn("openai_"+p.name+".same_provider_retry", zap.Int64("provider_id", e.Provider.ID), zap.Int("upstream_status", e.Outcome.Failure.StatusCode), zap.Int("retry_limit", e.RetryLimit), zap.Int("retry_count", e.RetryCount), zap.Duration("retry_delay", e.RetryDelay))
	case "switch":
		p.reqLog.Warn("openai_"+p.name+".upstream_failover_switching", zap.Int64("provider_id", e.Provider.ID), zap.Int("upstream_status", e.Outcome.Failure.StatusCode), zap.Int("switch_count", e.Switches), zap.Int("max_switches", e.MaxSwitches))
	}
}

// finishFailure handles exhausted or failed exchanges. Selection diagnostics
// remain specific to the endpoint that selected the provider.
func (p *request) finishFailure(f *inference.Failure) {
	switch f.Stage {
	case "forward":
		// Stop before writing a 502 error when the client disconnected, retaining
		// committed bytes or selecting 499 for access observation.
		if gatewayhttp.FailoverClientGone(p.c) {
			p.reqLog.Info("openai_"+p.name+".client_disconnected", zap.Int64("provider_id", p.selection.Provider.Record.ID), zap.Error(f.Err))
			return
		}
		// A changed writer can already contain search output. Attempt the generic
		// failure before output only so another JSON object cannot append to that response.
		if !f.Outcome.OutputChanged {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
		}
		p.reqLog.Warn("openai_"+p.name+".forward_failed", zap.Int64("provider_id", p.selection.Provider.Record.ID), zap.Error(f.Err))
	case "exhausted":
		if last, ok := errors.AsType[*failover.UpstreamFailoverError](f.Outcome.Err); ok {
			p.h.Common.Support.HandleFailoverExhausted(p.c, last, f.Outcome.OutputChanged)
		}
	}
}
