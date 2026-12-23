package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	"github.com/TokenFlux/TokenRouter/internal/gateway/inference"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// alpha_search.go retains the original search payload, session and retry budget.

func (p *alphaRequest) Select(ctx context.Context, excluded map[int64]struct{}) (inference.Selection, bool, error) {
	selected, _, err := p.h.Common.Selection.SelectProviderWithSchedulerForCapability(ctx, p.apiKey.GroupID, "", p.sessionHash, p.requestedModel, excluded, egress.OpenAIUpstreamTransportHTTPSSE, providercore.OpenAIEndpointCapabilityAlphaSearch, false, false, "")
	p.selection = selected
	if selected == nil || selected.Provider == nil {
		return inference.Selection{}, false, err
	}
	return inference.Selection{Provider: gatewaycapture.ExecutionSnapshot(selected.Provider), RetryLimit: selected.Provider.View().GetPoolModeRetryCount()}, true, err
}

func (p *alphaRequest) Forward(ctx context.Context, _ inference.Selection, body []byte) inference.Outcome {
	selected := telemetry.RequestProvider(p.c.Request.Context())
	ctx = telemetry.WithRequestProvider(ctx, selected.ProviderID, selected.Header)
	size := gatewayhttp.HeartbeatAdjustedWrittenSize(p.c)
	provider := p.selection.Provider
	match := p.h.Common.Forward.MatchOpenAITLSFingerprintRouterForRequest(p.c, provider)
	var result *gatewayexecution.Observation
	err := p.h.Common.Forward.EnforceOpenAIClientPolicyForRequest(ctx, p.c, provider, body, match)
	if err == nil {
		result, err = p.h.ForwardAlphaSearch(ctx, p.c, provider, body, match)
	}
	outcome := inference.Outcome{Result: result, Err: err, OutputChanged: gatewayhttp.HeartbeatAdjustedWrittenSize(p.c) != size}
	if failure, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		outcome.Failure = failure.RetryFailure()
	}
	return outcome
}

func (p *alphaRequest) Complete(_ context.Context, _ inference.Selection, result *gatewayexecution.Observation) {
	p.h.Common.Support.Submission.SubmitMandatory(p.c, p.capture(result, billing.HashUsageRequestPayload(p.originalBody)))
}

func (p *alphaRequest) Switch(inference.Selection) {
	p.h.Common.Selection.RecordSwitch()
}

func (p *alphaRequest) renderFailure(f *inference.Failure) {
	if f == nil {
		return
	}
	switch f.Stage {
	case "selection", "empty_selection":
		if f.Excluded == 0 && f.Outcome.Err == nil {
			if f.Err != nil && p.h.Common.Support.HandleOpenAISelectionBusinessError(p.c, f.Err, p.streamStarted) {
				return
			}
			cls := attemptsupport.ClassifyNoProviderErrorFromGin(p.c, p.h.Common.Diagnoser, p.apiKey, p.requestedModel, p.requestedModel, "")
			if !cls.ModelNotFound {
				gatewayhttp.MarkOpsRoutingCapacityLimitedIfNoAvailable(p.c, f.Err)
			}
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, cls.Status, cls.ErrType, cls.Message)
			return
		}
		if last, ok := errors.AsType[*failover.UpstreamFailoverError](f.Outcome.Err); ok {
			p.h.Common.Support.HandleFailoverExhausted(p.c, last, false)
		} else {
			gatewayhttp.DefaultOpenAIErrorOutput().WriteError(p.c, http.StatusBadGateway, "upstream_error", "Upstream request failed")
		}
	default:
		p.finishFailure(f)
	}
}
