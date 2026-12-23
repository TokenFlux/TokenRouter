package app

import (
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	countinghttp "github.com/TokenFlux/TokenRouter/internal/gateway/counting/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	"github.com/TokenFlux/TokenRouter/internal/gateway/promptpolicy"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// gateway_count_tokens.go binds Messages count admission and provider services.

// provideCountTokensHTTP binds counting preparation to shared admission and
// execution services. With nil cfg it supplies a zero body-limit input and ten
// provider switches; optional availability, client fallback, error rules, and
// activity tracking are bound when present.
func provideCountTokensHTTP(planner *gatewayprovider.RoutePlanner, messages *gatewayexchange.MessagesExecutor, funding *admission.FundingAdmission, rules *errorpolicy.ErrorPassthroughService, cfg *config.Config, activity *gatewayRequestActivity, prompts *promptpolicy.Service, availability *gatewayModelAvailability, choices *selection.Generic, cooldown *provider.RetryCooldown, counter *gatewayexchange.TokenCounter, gemini *gatewayexchange.GeminiExecutor, clientFallback gatewayhttp.ClientGroupFallbackResolver) *countinghttp.CountTokensHandler {
	limit := int64(0)
	switches := 10
	if cfg != nil {
		limit = cfg.Gateway.MaxRequestBodyBytes
		if cfg.Gateway.Failover.MaxProviderSwitches > 0 {
			switches = cfg.Gateway.Failover.MaxProviderSwitches
		}
	}
	ports := countinghttp.CountHTTPPorts{
		Executor: countinghttp.MessagesSelection{Planner: planner, Choices: choices, Messages: messages, Counter: counter, Gemini: gemini, Cooldown: messageRetryCooldown(cooldown)},
		Funding:  funding, Rules: rules, ClientGroupFallback: clientFallback,
	}
	if availability != nil {
		ports.Diagnoser = availability.Messages
	}
	result := countinghttp.NewCountTokensHandler(limit, switches, ports, prompts)
	if activity != nil {
		result.BindRequestActivity(activity.Enter)
	}
	return result
}
