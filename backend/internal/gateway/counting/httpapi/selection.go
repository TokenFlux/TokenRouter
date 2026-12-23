package httpapi

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// selection.go keeps token counting slot-free. The Messages selector never
// owns a shared provider session. The Responses selector can return a separate
// release callback and must respect previous-response affinity.

// MessagesSelection uses the generic scheduler and platform-native counters.
type MessagesSelection struct {
	Planner  *gatewayprovider.RoutePlanner
	Choices  *selection.Generic
	Messages *gatewayexchange.MessagesExecutor
	Counter  *gatewayexchange.TokenCounter
	Gemini   *gatewayexchange.GeminiExecutor
	Cooldown func(context.Context, int64, *failover.UpstreamFailoverError)
}

// ResponsesSelection uses compatible selection and native input counting.
type ResponsesSelection struct {
	Planner *gatewayprovider.RoutePlanner
	Choices *selection.Compatible
	Counter *gatewayexchange.TokenCounter
}

// selectedProvider exposes the same diagnostic identity and retry limit for
// either count protocol without giving the caller any session cleanup rights.
type selectedProvider struct {
	value *gatewayprovider.ExecutionProvider
}

type messageTarget struct {
	selectedProvider
	source MessagesSelection
}

type inputTarget struct {
	selectedProvider
	counter *gatewayexchange.TokenCounter
}

func (t selectedProvider) Snapshot() provider.ProviderSnapshot {
	return gatewayprovider.ExecutionSnapshot(t.value)
}
func (t selectedProvider) RetryLimit() int { return t.value.View().GetPoolModeRetryCount() }

func (p MessagesSelection) SelectCountTarget(ctx context.Context, id *int64, hash, model string, excluded map[int64]struct{}) (CountTarget, error) {
	value, err := p.Choices.SelectProviderForModelWithExclusions(ctx, id, hash, model, excluded)
	if err != nil {
		return nil, err
	}
	return messageTarget{selectedProvider: selectedProvider{value: value}, source: p}, nil
}

func (p MessagesSelection) PlanCountRoute(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	return p.Planner.PlanKey(ctx, key, model)
}

func (p MessagesSelection) TempUnscheduleRetryableError(ctx context.Context, id int64, failure *failover.UpstreamFailoverError) {
	p.Cooldown(ctx, id, failure)
}

func (t messageTarget) ForwardCountTokens(ctx context.Context, c *gin.Context, parsed *requeststate.ParsedRequest) error {
	return forwardSelectedCountTokens(ctx, c, t.value, parsed, t.source.Messages, t.source.Counter, t.source.Gemini)
}

// PlanTokenRoute delegates the authenticated Key and model to route planning.
func (p ResponsesSelection) PlanTokenRoute(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	return p.Planner.PlanKey(ctx, key, model)
}

// TokenSessionHash derives the OpenAI session identifier from HTTP input.
func (p ResponsesSelection) TokenSessionHash(c *gin.Context, body []byte) string {
	return gatewayhttp.GenerateOpenAISessionHash(c, body)
}

// SelectInputTokens selects a counting provider with select-only scheduler
// context, enforcing Responses continuation affinity when previousResponseID is
// supplied. Absent or failed selection returns an empty result; when selection
// reports an acquired resource, its release callback is returned for cleanup.
func (p ResponsesSelection) SelectInputTokens(ctx context.Context, group *int64, previousResponseID, hash, model, routingModel string, excluded map[int64]struct{}, platform string) (InputTokensSelection, error) {
	capability := provider.OpenAIEndpointCapabilityTextGeneration
	transport := egress.OpenAIUpstreamTransportAny
	if previousResponseID != "" {
		capability = provider.OpenAIEndpointCapabilityResponses
		transport = egress.OpenAIUpstreamTransportHTTPSSE
	}
	// Input counts use select-only scheduling. Retain any reported
	// acquisition callback so the caller can release resources returned by selection.
	selected, _, err := p.Choices.SelectProviderWithSchedulerForCapabilityAndRoutingModel(scheduler.WithSelectOnly(ctx), group, previousResponseID, hash, model, routingModel, excluded, transport, capability, false, false, platform)
	if err != nil || selected == nil || selected.Provider == nil {
		return InputTokensSelection{}, err
	}
	result := InputTokensSelection{Target: inputTarget{selectedProvider: selectedProvider{value: selected.Provider}, counter: p.Counter}}
	if selected.Acquired {
		result.Release = selected.ReleaseFunc
	}
	return result, nil
}

// ForwardInputTokens delegates Responses input-token forwarding using the
// selected provider.
func (t inputTarget) ForwardInputTokens(ctx context.Context, c *gin.Context, body []byte) error {
	return t.counter.ForwardResponsesInputTokens(ctx, c, t.value, body)
}
