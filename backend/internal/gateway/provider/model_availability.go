package provider

import (
	"context"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// model_availability.go supplies persistent provider candidates and
// protocol-aware model checks for availability diagnosis.
// Model-availability diagnosis reads persistently active, schedulable
// providers even when transient health windows prevent execution. The adapter
// narrows platforms for forced entries, applies request protocol policy, and
// lets routing distinguish a missing model from temporary capacity using
// provider model rules.

// AvailabilityProviders supplies persistent candidate records for
// model-availability diagnosis and display.
type AvailabilityProviders interface {
	// ListModelAvailabilityCandidates reads active, schedulable records for diagnosis.
	// The optional group scopes memberships; with no group, grouped chooses all
	// matching records or those without memberships, while transient windows remain unfiltered.
	ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]provider.Record, error)
}

// modelRejectionRules adapts provider model configuration and a trace-free
// diagnostic request context to routing rejection diagnostics.
type modelRejectionRules struct {
	*provider.Record                 // borrowed provider diagnostic record
	ctx              context.Context // trace-free diagnostic request context
}

// NewModelAvailability binds group model mapping and optional persistent
// provider reads for diagnosis. A nil source leaves only mapping configured;
// forced request platforms replace the requested platform list before each
// read, and lookup errors propagate.
// @project-doc docs/architecture/provider_scheduling_and_cache.md#advanced_scheduler_selection
func NewModelAvailability(source AvailabilityProviders, groupPolicies *routing.PricingConfigService, compatible bool) *routing.ModelAvailability {
	result := &routing.ModelAvailability{
		MapModel: groupPolicies.ResolveRoutingModel,
	}
	if source == nil {
		return result
	}
	result.Read = func(ctx context.Context, group *int64, platforms []string, grouped bool) ([]routing.AvailabilityProvider, error) {
		if forced, ok := apikey.ForcePlatformFromContext(ctx); ok && strings.TrimSpace(forced) != "" {
			platforms = []string{forced}
		}
		values, err := source.ListModelAvailabilityCandidates(ctx, group, platforms, grouped)
		if err != nil {
			return nil, err
		}
		sourceProtocol, _ := requeststate.ClientProtocolFromContext(ctx)
		bypassClientRestriction := requeststate.IsClaudeCodeRestrictionBypassed(ctx)
		detectedClient := requeststate.GetClaudeCodeClientType(ctx)
		out := make([]routing.AvailabilityProvider, 0, len(values))
		for i := range values {
			record := &values[i]
			// Exclude client-restricted providers that do not admit this request's
			// surface from the diagnostic pool so groups containing only restricted
			// providers report capacity unavailability rather than missing model support.
			if !bypassClientRestriction && !record.AllowsClaudeCodeClient(sourceProtocol, detectedClient) {
				continue
			}
			out = append(out, routing.AvailabilityProvider{
				Platform: record.Platform,
				Supports: func(ctx context.Context, model string) bool {
					policy := ModelPolicy{Record: record}
					if !policy.AllowsProtocol(ctx, model) {
						return false
					}
					if record.IsQoderCosy() {
						// Missing catalog evidence is temporary unavailability, not proof
						// that the requested model is absent. Actual admission still rejects it.
						if _, err := record.QoderCatalog(time.Now()); err != nil {
							return true
						}
					}
					if compatible {
						return policy.SupportsCompatibleRouting(ctx, model)
					}
					return policy.Supports(ctx, model)
				},
			})
		}
		return out, nil
	}
	return result
}

// SupportsCompatibleRouting trims the candidate model before applying
// execution support rules. A blank model returns true even with a missing
// record; nonblank models require a record and its platform-specific support
// decision.
func (p ModelPolicy) SupportsCompatibleRouting(ctx context.Context, model string) bool {
	model = strings.TrimSpace(model)
	if model == "" {
		return true
	}
	if p.Record == nil {
		return false
	}
	return p.Supports(ctx, model)
}

// IsSchedulable reports persistent provider scheduling eligibility for
// rejection diagnostics. It delegates to IsConfiguredSchedulable so transient
// runtime rate limits, overload, temporary pauses, and quota exhaustion do not
// hide configured model or effort support when formatting group rejections.
func (r modelRejectionRules) IsSchedulable() bool {
	return r.IsConfiguredSchedulable()
}

// GetConfiguredRequestModels returns provider-configured candidates using the
// shared platform model defaults.
func (r modelRejectionRules) GetConfiguredRequestModels() []string {
	return r.Record.GetConfiguredRequestModels(provideradapter.ModelDefaults())
}

// IsModelSupported delegates provider support checks using the active request
// effort and thinking state bound at ModelRejectionProvider construction.
func (r modelRejectionRules) IsModelSupported(model string) bool {
	return (ModelPolicy{Record: r.Record}).Supports(r.ctx, model)
}

// UpstreamModel returns the final outbound model identity for model under the
// bound trace-free diagnostic context without mutating any request model trace.
func (r modelRejectionRules) UpstreamModel(model string) string {
	return (ModelPolicy{Record: r.Record}).UpstreamModel(r.ctx, model)
}

// SupportedEfforts returns canonical reasoning efforts from effort_model_mapping
// that pass provider support and the optional upstream allowlist predicate.
func (r modelRejectionRules) SupportedEfforts(model string, allowUpstream func(string) bool) []string {
	policy := ModelPolicy{Record: r.Record}
	matched := policy.matchedEfforts(model)
	if len(matched) == 0 {
		return nil
	}
	out := make([]string, 0, len(matched))
	for _, effort := range matched {
		variantCtx := requeststate.WithRoutingReasoningEffort(r.ctx, effort)
		candidate := policy.WithEffort(effort)
		if !candidate.Supports(variantCtx, model) {
			continue
		}
		if allowUpstream != nil && !allowUpstream(candidate.UpstreamModel(variantCtx, model)) {
			continue
		}
		out = append(out, effort)
	}
	return out
}

// ModelRejectionProvider binds a nonnil provider's platform, current model
// rules, and a trace-free diagnostic copy of ctx for routing diagnosis. Callers
// keep the record configuration stable while rejection checks run.
func ModelRejectionProvider(ctx context.Context, value *provider.Record) routing.ModelRejectionSource {
	diagCtx := diagnosticRejectionContext(ctx)
	return routing.ModelRejectionSource{Platform: value.Platform, Rules: modelRejectionRules{Record: value, ctx: diagCtx}, Defaults: func(platform string) ([]string, error) {
		return provideradapter.DefaultProviderModels(value), nil
	}}
}

// diagnosticRejectionContext copies only routing reasoning effort and thinking
// state onto context.Background so rejection diagnostics match execution
// admission without mutating any request modeltrace.
func diagnosticRejectionContext(ctx context.Context) context.Context {
	out := context.Background()
	if ctx == nil {
		return out
	}
	if effort := requeststate.RoutingReasoningEffortFromContext(ctx); effort != "" {
		out = requeststate.WithRoutingReasoningEffort(out, effort)
	}
	if thinking, ok := requeststate.ThinkingEnabledFromContext(ctx); ok {
		out = requeststate.WithThinkingEnabled(out, thinking)
	}
	return out
}
