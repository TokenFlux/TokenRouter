package modelinput

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/tierpolicy"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// execution_fast_policy.go binds admitted group policies and model-price
// capability checks to OpenAI and Anthropic request execution.
//
// Group OpenAI acceleration settings apply only to OpenAI targets and fall
// back to unrestricted follow_request defaults when the context carries no
// valid group or selects another platform. Group Anthropic settings read the
// admitted group directly and fall back to safe defaults (filter Fast Mode,
// pass 1M Context, passthrough cache breakpoints, explicit breakpoint mode,
// and follow_request cache TTL) when no valid group context is available.

// ExecutionFastPolicy supplies model-price capability checks to OpenAI tier
// decisions.
type ExecutionFastPolicy struct {
	Attributes *routing.ModelAttributeService // final model tier capabilities
	Prices     *billing.PriceResolver         // forced Fast price capability reader
}

// GroupFastSettings reads the admitted group's effective OpenAI acceleration
// settings for OpenAI targets. Missing context or target, another platform,
// or an invalid group context selects follow_request with unrestricted
// accelerated tiers instead of applying unavailable group data.
func GroupFastSettings(ctx context.Context, provider *gatewayprovider.ExecutionProvider) routing.GroupOpenAIFastSettings {
	if ctx == nil || provider == nil || !provider.View().IsOpenAI() {
		return routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest}
	}
	group, _ := requeststate.GroupFromContext(ctx)
	if !routing.IsGroupContextValid(group) {
		return routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest}
	}
	return group.EffectiveOpenAIFastSettings()
}

// GroupAnthropicSettings reads the admitted group's effective Anthropic Fast
// Mode, 1M Context, and prompt-cache policies. Missing context or an invalid
// group context returns the schema defaults (filter for Fast Mode, pass for
// 1M Context, passthrough for cache breakpoints, explicit for breakpoint mode,
// and follow_request for cache TTL).
func GroupAnthropicSettings(ctx context.Context) routing.GroupAnthropicPolicySettings {
	defaults := routing.GroupAnthropicPolicySettings{
		FastPolicy:            routing.GroupAnthropicFastPolicyFilter,
		Context1MPolicy:       routing.GroupAnthropicContext1MPolicyPass,
		CacheBreakpointPolicy: routing.GroupAnthropicCacheBreakpointPolicyPassthrough,
		CacheBreakpointMode:   routing.GroupAnthropicCacheBreakpointModeExplicit,
		CacheTTLPolicy:        routing.GroupAnthropicCacheTTLPolicyFollowRequest,
	}
	if ctx == nil {
		return defaults
	}
	group, _ := requeststate.GroupFromContext(ctx)
	if !routing.IsGroupContextValid(group) {
		return defaults
	}
	return group.EffectiveAnthropicPolicySettings()
}

// Input binds group, Key, and forced-Fast capability callbacks for
// tierpolicy.Resolve. The callbacks read their context and provider when
// invoked, so callers keep those request inputs stable during a decision.
func (s *ExecutionFastPolicy) Input(ctx context.Context, value *gatewayprovider.ExecutionProvider, model string) tierpolicy.DecisionInput {
	var tiers *[]string
	if value != nil && value.View().IsOpenAI() && gatewayprovider.ExecutionProtocolRecord(value).ModelAttributeTarget(model, string(value.Route.Protocol())).ServiceID() == "openai" {
		if resolution := gatewayprovider.ExecutionModelResolution(ctx, value, model, s.Attributes); resolution != nil {
			tiers = resolution.Attributes.ServiceTiers
		}
	}
	return tierpolicy.DecisionInput{
		ServiceTiers: tiers,
		Model:        model,
		Group:        GroupFastSettings(ctx, value),
		OpenAI:       value != nil && value.View().IsOpenAI(),
		KeyPolicy: func() string {
			return APIKeyFastModePolicy(ctx)
		},
		CanForceTier: func(tier string) bool {
			return s.canForceTier(ctx, value, model, tier)
		},
	}
}

// canForceTier checks the selected OpenAI target against effective group
// pricing. Priority accepts the model's service-tier flag. Ultrafast requires
// a configured multiplier or catalog declaration, and missing prices or other
// tiers are ineligible.
func (s *ExecutionFastPolicy) canForceTier(ctx context.Context, provider *gatewayprovider.ExecutionProvider, model, tier string) bool {
	if provider == nil || !provider.View().IsOpenAI() {
		return false
	}
	switch tier {
	case openai.ServiceTierPriority:
		return SupportsFastMode(ctx, s.Prices, model)
	case openai.ServiceTierUltrafast:
		resolved := resolveFastModePricing(ctx, s.Prices, model)
		return resolved.SupportsUltrafast()
	default:
		return false
	}
}
