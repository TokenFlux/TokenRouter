package app

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	countinghttp "github.com/TokenFlux/TokenRouter/internal/gateway/counting/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	"github.com/TokenFlux/TokenRouter/internal/gateway/promptpolicy"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/catalogue"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// gateway_count_tokens.go constructs token-count HTTP admission and adapts
// selected providers for platform counting.
// Token counting selects an execution provider using the requested model and
// excluded-provider set. The selected target routes auxiliary counting to
// Messages, OpenAI, or Gemini using slot-free SelectOnly selection without
// releasing shared provider sessions on failure, and HTTP assembly shares
// funding, prompt replacement, and unified failure presentation.

// countExecution binds route planning and provider selection to token-count
// forwarding.
type countExecution struct {
	planner   *gatewayprovider.RoutePlanner                                 // Key route planner
	choices   *selection.Generic                                            // generic provider selection
	messages  *gatewayexchange.MessagesExecutor                             // Messages count execution
	auxiliary *gatewayexchange.OpenAIAuxiliary                              // OpenAI auxiliary execution
	gemini    *gatewayexchange.GeminiExecutor                               // Gemini count execution
	cooldown  func(context.Context, int64, *failover.UpstreamFailoverError) // provider retry cooldown
}

// countTarget carries one selected provider and its auxiliary counting
// dependencies.
type countTarget struct {
	gateway   *gatewayexchange.MessagesExecutor  // Messages count execution
	auxiliary *gatewayexchange.OpenAIAuxiliary   // OpenAI auxiliary execution
	gemini    *gatewayexchange.GeminiExecutor    // Gemini count execution
	provider  *gatewayprovider.ExecutionProvider // selected execution provider
}

// SelectCountTarget chooses a model-compatible provider in slot-free SelectOnly
// mode and returns its counting adapter. Selection errors end preparation; the
// adapter does not retain session-release access because SelectOnly never
// registers a provider session.
func (p countExecution) SelectCountTarget(ctx context.Context, id *int64, hash, model string, excluded map[int64]struct{}) (countinghttp.CountTarget, error) {
	value, err := p.choices.SelectProviderForModelWithExclusions(ctx, id, hash, model, excluded)
	if err != nil {
		return nil, err
	}
	return countTarget{gateway: p.messages, auxiliary: p.auxiliary, gemini: p.gemini, provider: value}, nil
}

// PlanCountRoute delegates Key and model routing to the shared planner.
func (p countExecution) PlanCountRoute(ctx context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	return p.planner.PlanKey(ctx, key, model)
}

// Snapshot returns the selected provider data used by count-attempt reporting.
func (t countTarget) Snapshot() provider.ProviderSnapshot {
	return gatewayprovider.ExecutionSnapshot(t.provider)
}

// RetryLimit returns the selected provider's configured same-provider retry
// count.
func (t countTarget) RetryLimit() int { return t.provider.View().GetPoolModeRetryCount() }

// ForwardCountTokens delegates one auxiliary count exchange to the platform
// executors. Pass the current Gin context and prepared request; platform
// dispatch chooses the supported counting path and returns its forwarding
// error.
func (t countTarget) ForwardCountTokens(ctx context.Context, c *gin.Context, parsed *requeststate.ParsedRequest) error {
	return countinghttp.ForwardSelectedCountTokens(ctx, c, t.provider, parsed, t.gateway, t.auxiliary, t.gemini)
}

// provideCountTokensHTTP binds counting preparation to shared admission and
// execution services. With nil cfg it supplies a zero body-limit input and ten
// provider switches; optional availability, client fallback, error rules, and
// activity tracking are bound when present.
func provideCountTokensHTTP(planner *gatewayprovider.RoutePlanner, messages *gatewayexchange.MessagesExecutor, funding *admission.FundingAdmission, rules *errorpolicy.ErrorPassthroughService, cfg *config.Config, activity *gatewayRequestActivity, prompts *promptpolicy.Service, availability *gatewayModelAvailability, choices *selection.Generic, cooldown *provider.RetryCooldown, auxiliary *gatewayexchange.OpenAIAuxiliary, gemini *gatewayexchange.GeminiExecutor, clientFallback gatewayhttp.ClientGroupFallbackResolver) *countinghttp.CountTokensHandler {
	limit := int64(0)
	switches := 10
	if cfg != nil {
		limit = cfg.Gateway.MaxRequestBodyBytes
		if cfg.Gateway.Failover.MaxProviderSwitches > 0 {
			switches = cfg.Gateway.Failover.MaxProviderSwitches
		}
	}
	ports := countinghttp.CountHTTPPorts{
		Executor: countExecution{planner: planner, choices: choices, messages: messages, auxiliary: auxiliary, gemini: gemini, cooldown: messageRetryCooldown(cooldown)}, Funding: funding, ReadAccess: keyhttp.GetAPIKeyFromContext,
		BusinessError: func(c *gin.Context, err error, started bool, write func(int, string, string, bool)) bool {
			return gatewayhttp.WriteGroupSelectionBusinessError(c, err, started, keyhttp.GetAPIKeyFromContext, catalogue.ModelDisplayCatalogue{}, write)
		},
		Failure: func(c *gin.Context, failure *failover.UpstreamFailoverError, platform string, started bool) {
			writeCountTokensFailure(c, rules, failure, platform, started)
		},
	}
	ports.ClientGroupFallback = clientFallback
	if availability != nil {
		ports.Diagnoser = availability.Messages
	}
	result := countinghttp.NewCountTokensHandler(limit, switches, ports, prompts)
	if activity != nil {
		result.BindRequestActivity(activity.Enter)
	}
	return result
}

// writeCountTokensFailure delegates exhausted token-count upstream failures to
// the unified WriteTextFailure pipeline, filling Platform when the caller
// supplies it outside the failover error snapshot.
func writeCountTokensFailure(c *gin.Context, rules *errorpolicy.ErrorPassthroughService, failure *failover.UpstreamFailoverError, platform string, started bool) {
	if failure != nil && failure.Platform == "" && platform != "" {
		copied := *failure
		copied.Platform = platform
		failure = &copied
	}
	gatewayhttp.WriteTextFailure(c, protocol.ProtocolAnthropicMessages, rules, failure, started)
}

// TempUnscheduleRetryableError passes the selected failure to the provider
// cooldown adapter.
func (p countExecution) TempUnscheduleRetryableError(ctx context.Context, id int64, failure *failover.UpstreamFailoverError) {
	p.cooldown(ctx, id, failure)
}
