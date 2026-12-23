package httpapi

import (
	"context"
	"errors"
	"net/http"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/inference"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// embeddings.go applies the vector endpoint mapping on each provider exchange.

func (p *embeddingRequest) Select(ctx context.Context, excluded map[int64]struct{}) (inference.Selection, bool, error) {
	selection, _, err := p.h.Common.Selection.SelectProviderWithSchedulerForCapability(ctx, p.apiKey.GroupID, "", "", p.requestedModel, excluded, egress.OpenAIUpstreamTransportHTTPSSE, providercore.OpenAIEndpointCapabilityEmbeddings, false, false)
	p.selection = selection
	if selection == nil || selection.Provider == nil {
		return inference.Selection{}, false, err
	}
	return inference.Selection{Provider: gatewaycapture.ExecutionSnapshot(selection.Provider)}, true, err
}

func (p *embeddingRequest) Forward(ctx context.Context, _ inference.Selection, body []byte) inference.Outcome {
	selected := telemetry.RequestProvider(p.c.Request.Context())
	ctx = telemetry.WithRequestProvider(ctx, selected.ProviderID, selected.Header)
	forwardBody := body
	// Group substitution precedes the platform's provider mapping. Derive it from
	// the loop's source body on each attempt so these two mapping stages stay separate.
	if p.groupMapping.Mapped {
		forwardBody = p.h.Common.Forward.ReplaceModelInBody(body, p.groupMapping.MappedModel)
	}
	size := gatewayhttp.HeartbeatAdjustedWrittenSize(p.c)
	result, err := p.h.ForwardEmbeddings(ctx, p.c, p.selection.Provider, forwardBody, "")
	outcome := inference.Outcome{Result: result, Err: err, OutputChanged: gatewayhttp.HeartbeatAdjustedWrittenSize(p.c) != size}
	if failure, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		outcome.Failure = &failover.FailureInfo{StatusCode: failure.StatusCode, RetryNext: true}
	}
	return outcome
}

func (p *embeddingRequest) Switch(_ inference.Selection) {
	p.h.Common.Selection.RecordOpenAIProviderSwitchForSelection(p.selection)
}

func (p *embeddingRequest) Observe(event inference.Event) {
	switch event.Kind {
	case "response":
		elapsed := event.Elapsed.Milliseconds()
		upstream, _ := attemptsupport.GetContextInt64(p.c, gatewayhttp.OpsUpstreamLatencyMsKey)
		// Keep response handling separate from upstream time when both observations
		// permit subtraction; otherwise retain the measured total as reported by the loop.
		if upstream > 0 && elapsed > upstream {
			elapsed -= upstream
		}
		gatewayhttp.SetOpsLatencyMs(p.c, gatewayhttp.OpsResponseLatencyMsKey, elapsed)
	case "select_failed":
		p.reqLog.Warn("openai_embeddings.provider_select_failed", zap.Error(event.Outcome.Err), zap.Int("excluded_provider_count", event.Excluded))
	case "completed":
		p.reqLog.Debug("openai_embeddings.request_completed", zap.Int64("provider_id", event.Provider.ID), zap.Int("switch_count", event.Switches))
	default:
		p.request.Observe(event)
	}
}

func (p *embeddingRequest) renderFailure(f *inference.Failure) {
	if f == nil {
		return
	}
	switch f.Stage {
	case "selection":
		if f.Excluded == 0 {
			if p.h.Common.Support.HandleOpenAISelectionBusinessError(p.c, f.Err, p.streamStarted) {
				return
			}
			cls := attemptsupport.ClassifyNoProviderErrorFromGin(p.c, p.h.Common.Diagnoser, p.apiKey, p.requestedModel, p.requestedModel, capability.PlatformOpenAI)
			if !cls.ModelNotFound {
				gatewayhttp.MarkOpsRoutingCapacityLimitedIfNoAvailable(p.c, f.Err)
			}
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, cls.Status, cls.ErrType, cls.Message)
			return
		}
		if failure, ok := errors.AsType[*failover.UpstreamFailoverError](f.Outcome.Err); ok {
			p.h.Common.Support.HandleFailoverExhausted(p.c, failure, false)
		} else {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, http.StatusBadGateway, "api_error", "Upstream request failed")
		}
	case "empty_selection":
		cls := attemptsupport.ClassifyNoProviderErrorFromGin(p.c, p.h.Common.Diagnoser, p.apiKey, p.requestedModel, p.requestedModel, capability.PlatformOpenAI)
		if !cls.ModelNotFound {
			gatewayhttp.MarkOpsRoutingCapacityLimited(p.c)
		}
		gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, cls.Status, cls.ErrType, cls.Message)
	default:
		p.finishFailure(f)
	}
}

func (p *embeddingRequest) Complete(_ context.Context, _ inference.Selection, result *gatewayexecution.Observation) {
	p.h.Common.Support.Submission.Submit(p.c, p.capture(result, ""))
}
