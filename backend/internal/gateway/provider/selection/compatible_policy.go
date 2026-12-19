package selection

import (
	"context"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
)

// compatible_policy.go applies group model restrictions during compatible selection.
// Group model restrictions can target the client name, the group-mapped name,
// or each provider's final upstream name. Compatible selection checks the first
// two before candidate choice, then uses provider mapping and Compact rules for
// upstream restrictions.

// openaiStickySessionTTL supplies the basic compatible binding lifetime used by
// scheduler sticky operations.
const openaiStickySessionTTL = time.Hour

// CheckGroupModelRestriction checks the group's model policy at the requested
// or group-mapped stage. Missing group, policy service, or model inputs return
// false; upstream restrictions wait until a provider supplies its final model.
func (s *Compatible) CheckGroupModelRestriction(ctx context.Context, groupID *int64, requestedModel string) bool {
	return isGroupModelRestricted(ctx, s.groupPolicies, groupID, requestedModel)
}

// resolveGroupRoutingModel returns the group's single-hop routing model for
// candidate selection. A nil selector or unavailable mapping retains
// requestedModel through PricingConfigService, so callers can continue using
// the incoming identity.
func (s *Compatible) resolveGroupRoutingModel(ctx context.Context, groupID *int64, requestedModel string) string {
	if s == nil {
		return requestedModel
	}
	return s.groupPolicies.ResolveRoutingModel(ctx, groupID,
		requestedModel,
	)
}

// UpstreamRoutingModelRestricted checks the provider's final model against the
// group's allowlist. Pass an already group-mapped routingModel; Compact
// requests use the provider's Compact mapping and an empty final name returns
// false.
func (s *Compatible) UpstreamRoutingModelRestricted(ctx context.Context, groupID int64, provider *gatewayprovider.ExecutionProvider, routingModel string, requireCompact bool) bool {
	if s.groupPolicies == nil {
		return false
	}
	upstreamModel := gatewayprovider.ExecutionModelPolicy(provider).UpstreamModel(ctx, routingModel)
	if requireCompact {
		upstreamModel = gatewayprovider.ExecutionModelPolicy(provider).WithContext(ctx).OpenAIUpstream(routingModel, true)
	}
	if upstreamModel == "" {
		return false
	}
	return s.groupPolicies.IsModelRestricted(ctx, groupID, upstreamModel)
}

// NeedsUpstreamGroupRestriction reports whether an enabled group policy uses
// the upstream model stage. Missing inputs return false; policy read failures
// are logged and fail closed by returning true.
func (s *Compatible) NeedsUpstreamGroupRestriction(ctx context.Context, groupID *int64) bool {
	return needsUpstreamGroupRestriction(ctx, s.groupPolicies, groupID, "failed to check openai group upstream model restriction")
}
