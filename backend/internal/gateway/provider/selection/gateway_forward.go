package selection

import (
	"context"
	"log/slog"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// gateway_forward.go applies group model restrictions at the requested,
// group-mapped, or upstream model stage.
// Group restrictions select their model stage separately from provider routing.
// Requested and group-mapped names can be checked before selection, while
// upstream restrictions need one group mapping followed by the chosen
// provider's final model resolution against the same group policy.

// checkGroupModelRestriction checks the group's allowlist at the configured model stage.
// The selection precheck handles requested and group_mapped models.
// Upstream models require per-provider checks, so this precheck returns false for that stage.
func (s *Generic) checkGroupModelRestriction(ctx context.Context, groupID *int64, requestedModel string) bool {
	return isGroupModelRestricted(ctx, s.groupPolicies, groupID, requestedModel)
}

// isUpstreamModelRestrictedByGroup checks the final upstream model against the
// group's allowlist. Pass the client model so this helper can apply one group
// mapping before provider rules; missing policy or final identity returns
// false.
func (s *Generic) isUpstreamModelRestrictedByGroup(ctx context.Context, groupID int64, provider *gatewayprovider.ExecutionProvider, requestedModel string) bool {
	if s.groupPolicies == nil {
		return false
	}
	routingModel := requestedModel
	if mapping := s.groupPolicies.ResolveGroupMapping(ctx, groupID, requestedModel); mapping.Mapped {
		routingModel = mapping.MappedModel
	}
	upstreamModel := resolveProviderUpstreamModel(ctx, provider, routingModel)
	if upstreamModel == "" {
		return false
	}
	return s.groupPolicies.IsModelRestricted(ctx, groupID, upstreamModel)
}

// groupMappedModelForGroup delegates one group mapping for provider selection.
// A nil selector, missing policy inputs, or an empty mapping retains
// requestedModel through PricingConfigService, so the provider stage still
// receives the available identity.
func (s *Generic) groupMappedModelForGroup(ctx context.Context, groupID *int64, requestedModel string) string {
	if s == nil {
		return requestedModel
	}
	return s.groupPolicies.ResolveRoutingModel(ctx, groupID, requestedModel)
}

// needsUpstreamGroupRestrictionCheck reports whether an enabled group policy
// uses upstream model restriction. Missing group or policy service returns
// false; policy read failures are logged and return true (fail-close) so an
// unreadable allowlist cannot bypass upstream model restrictions.
func (s *Generic) needsUpstreamGroupRestrictionCheck(ctx context.Context, groupID *int64) bool {
	return needsUpstreamGroupRestriction(ctx, s.groupPolicies, groupID, "failed to check group upstream model restriction")
}

// isGroupModelRestricted checks the group's model allowlist at the requested
// or group-mapped stage. Missing group, policy service, or model returns false;
// upstream restrictions wait for per-provider evaluation.
func isGroupModelRestricted(ctx context.Context, policies *routing.PricingConfigService, groupID *int64, requestedModel string) bool {
	if groupID == nil || policies == nil || requestedModel == "" {
		return false
	}
	mapping := policies.ResolveGroupMapping(ctx, *groupID, requestedModel)
	if mapping.MappingConflict {
		return true
	}
	billingModel := routing.ModelForRestriction(mapping.RestrictionModelSource, requestedModel, mapping.MappedModel)
	if billingModel == "" {
		return false
	}
	return policies.IsModelRestricted(ctx, *groupID, billingModel)
}

// needsUpstreamGroupRestriction reports whether an enabled group policy uses
// upstream model restriction. Policy read errors fail closed by logging the
// warning and returning true so callers proceed to IsModelRestricted.
func needsUpstreamGroupRestriction(ctx context.Context, policies *routing.PricingConfigService, groupID *int64, logMsg string) bool {
	if groupID == nil || policies == nil {
		return false
	}
	ch, err := policies.GetGroupPolicy(ctx, *groupID)
	if err != nil {
		// Fail closed on policy read errors so a transient outage cannot skip
		// configured upstream model allowlist checks.
		slog.Warn(logMsg, "group_id", *groupID, "error", err)
		return true
	}
	if ch == nil || !ch.RestrictModels {
		return false
	}
	return ch.RestrictionSource() == routing.BillingModelSourceUpstream
}
