package app

import (
	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	countinghttp "github.com/TokenFlux/TokenRouter/internal/gateway/counting/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	"github.com/TokenFlux/TokenRouter/internal/gateway/promptpolicy"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// gateway_openai_tokens.go binds the native Responses token counter.

// provideOpenAITokensHTTP constructs auxiliary counting with three provider
// switches by default. It records missing source, funding, Key, and concurrency
// dependencies for HTTP rejection, binds optional diagnostics, error rules, and
// response ownership (returning untyped nil when source.Output.Responses is
// absent), and attaches request activity when supplied.
func provideOpenAITokensHTTP(source *gatewayexchange.TokenCounter, funding *admission.FundingAdmission, keys *apikey.APIKeyService, concurrency *scheduler.ConcurrencyService, rules *errorpolicy.ErrorPassthroughService, cfg *config.Config, activity *gatewayRequestActivity, prompts *promptpolicy.Service, availability *gatewayModelAvailability, choices *selection.Compatible, planner *gatewayprovider.RoutePlanner) *countinghttp.OpenAITokensHandler {
	options := countinghttp.OpenAITokenOptions{MaxSwitches: 3}
	if cfg != nil {
		options.MaxBodyBytes = cfg.Gateway.MaxRequestBodyBytes
		if cfg.Gateway.Failover.MaxProviderSwitches > 0 {
			options.MaxSwitches = cfg.Gateway.Failover.MaxProviderSwitches
		}
	}
	ports := countinghttp.OpenAITokenPorts{Execution: countinghttp.ResponsesSelection{Counter: source, Choices: choices, Planner: planner}, Funding: funding}
	if source != nil && source.Output != nil {
		ports.ResponseOwner = func() session.HTTPResponseOwnerReader {
			if source.Output.Responses == nil {
				return nil
			}
			return source.Output.Responses
		}
	}
	if availability != nil {
		ports.Diagnoser = availability.Compatible
		ports.ResolvedDiagnoser = availability.Resolved
	}
	if rules != nil {
		ports.Rules = rules
	}
	if source == nil {
		ports.MissingDependencies = append(ports.MissingDependencies, "gatewayService")
	}
	if funding == nil {
		ports.MissingDependencies = append(ports.MissingDependencies, "billingCacheService")
	}
	if keys == nil {
		ports.MissingDependencies = append(ports.MissingDependencies, "apiKeyService")
	}
	if concurrency == nil {
		ports.MissingDependencies = append(ports.MissingDependencies, "concurrencyHelper")
	}
	result := countinghttp.NewOpenAITokensHandler(options, ports, prompts)
	if activity != nil {
		result.BindRequestActivity(activity.Enter)
	}
	return result
}
