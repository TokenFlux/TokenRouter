package selection

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// native_dependencies.go adapts provider snapshots, resolves persistent model
// rejection pools, and exposes the shared services used during selection.
// Selection keeps provider credentials in gateway execution targets while
// scheduler inputs carry metadata. Snapshot reads use the gateway constructors
// to recover full targets, and accessors expose the app-bound block stores,
// response state, parameters, and platform model rules needed at each call
// site.
//
// Unsupported-model diagnosis must stay decoupled from transient scheduling
// state. The shared rejection-pool resolver checks static eligibility on the
// in-memory candidate list first and then re-verifies against persistent
// active, schedulable group members when available, preventing rate-limited,
// quota-blocked, or failover-excluded providers from producing false
// unsupported-model errors.

// availabilityCandidateReader optionally reads persistently active, schedulable
// group providers without transient runtime filters for unsupported-model
// confirmation.
type availabilityCandidateReader interface {
	// ListModelAvailabilityCandidates returns active, schedulable targets for
	// groupID across platforms while ignoring runtime rate-limit, overload,
	// temporary pause, and expiry windows.
	ListModelAvailabilityCandidates(ctx context.Context, groupID *int64, platforms []string, includeGrouped bool) ([]gatewayprovider.ExecutionProvider, error)
}

// selectionGroupIDFromContext extracts the admitted positive group ID captured
// by Gemini, Compatible, or general request context. Missing or nonpositive
// values return nil.
func selectionGroupIDFromContext(ctx context.Context) *int64 {
	if ctx == nil {
		return nil
	}
	if reqInput, ok := ctx.Value(selectionRequestKey{}).(selectionRequest); ok && reqInput.groupID != nil && *reqInput.groupID > 0 {
		return reqInput.groupID
	}
	if state, ok := ctx.Value(candidatePolicyKey{}).(candidatePolicy); ok && state.groupID != nil && *state.groupID > 0 {
		return state.groupID
	}
	if group, ok := requeststate.GroupFromContext(ctx); ok && group != nil && group.ID > 0 {
		id := group.ID
		return &id
	}
	return nil
}

// resolveModelRejectionPool determines whether a group statically lacks model
// support and returns the candidate slice for rejection formatting. Callers
// supply static relevance and configured model-support predicates that ignore
// runtime state and request exclusions.
//
// In-memory candidates are checked first so any locally visible supporting
// provider returns nil and false without storage I/O. When none supports the
// model and repo supplies ListModelAvailabilityCandidates for a positive
// groupID, persistent active, schedulable members are rechecked to catch
// providers omitted by snapshot, SQL, threshold, or quota filters. Storage
// read errors return nil and false conservatively so outages never become
// false unsupported-model rejections.
func resolveModelRejectionPool(
	ctx context.Context,
	repo Providers,
	groupID *int64,
	platform string,
	providers []gatewayprovider.ExecutionProvider,
	isRelevant func(*gatewayprovider.ExecutionProvider) bool,
	supports func(*gatewayprovider.ExecutionProvider) bool,
) ([]gatewayprovider.ExecutionProvider, bool) {
	if len(providers) == 0 {
		return nil, false
	}
	hasRelevant := false
	for i := range providers {
		acc := &providers[i]
		if !isRelevant(acc) {
			continue
		}
		hasRelevant = true
		if supports(acc) {
			return nil, false
		}
	}
	if !hasRelevant {
		return nil, false
	}

	if groupID != nil && *groupID > 0 {
		if reader, ok := repo.(availabilityCandidateReader); ok {
			platforms := capability.ProviderPlatforms()
			if trimmed := strings.TrimSpace(platform); trimmed != "" {
				platforms = []string{trimmed}
			}
			// Recheck persistent active, schedulable group members because
			// snapshots and schedulable queries already omit rate-limited,
			// overloaded, or temporarily unschedulable providers. Keep read
			// errors conservative so storage failures never emit a false 403.
			persistent, err := reader.ListModelAvailabilityCandidates(ctx, groupID, platforms, false)
			if err != nil {
				return nil, false
			}
			if len(persistent) > 0 {
				hasPersistentRelevant := false
				for i := range persistent {
					acc := &persistent[i]
					if !isRelevant(acc) {
						continue
					}
					hasPersistentRelevant = true
					if supports(acc) {
						return nil, false
					}
				}
				if !hasPersistentRelevant {
					return nil, false
				}
				return persistent, true
			}
		}
	}
	return providers, true
}

// providerHasUnsyncedQoderCatalog reports whether acc is a Qoder Cosy record
// whose account catalog is currently unavailable. Callers treat missing catalog
// evidence as temporary unavailability rather than proven model absence.
func providerHasUnsyncedQoderCatalog(acc *gatewayprovider.ExecutionProvider) bool {
	if acc == nil || !acc.Record.IsQoderCosy() {
		return false
	}
	_, err := acc.Record.QoderCatalog(time.Now())
	return err != nil
}

// modelRejectionSources converts candidates to model-rejection inputs for
// routing under the supplied request context.
func modelRejectionSources(ctx context.Context, providers []gatewayprovider.ExecutionProvider) []routing.ModelRejectionSource {
	sources := make([]routing.ModelRejectionSource, len(providers))
	for i := range providers {
		value := &providers[i]
		sources[i] = gatewayprovider.ModelRejectionProvider(ctx, gatewayprovider.ExecutionRecord(value))
	}
	return sources
}

// rejectionPolicy resolves the effective group policy view for rejection
// diagnostics from groupID, the request context group, or the pricing policy
// service. Missing or unreadable policies fall back to the context group view
// when available.
func rejectionPolicy(ctx context.Context, policies *routing.PricingConfigService, groupID *int64) *routing.GroupPolicyView {
	var ctxGroup *routing.Group
	if g, ok := requeststate.GroupFromContext(ctx); ok && routing.IsGroupContextValid(g) {
		ctxGroup = g
	}
	var resolvedID int64
	if groupID != nil && *groupID > 0 {
		resolvedID = *groupID
	} else if ctxGroup != nil {
		resolvedID = ctxGroup.ID
	}
	if policies != nil && resolvedID > 0 {
		view, err := policies.GetGroupPolicy(ctx, resolvedID)
		if err != nil {
			// Policy read errors must not suppress the original model-rejection error;
			// fall back to any matching context group snapshot.
			slog.Warn("failed to load group routing policy for model rejection", "group_id", resolvedID, "error", err)
		} else if view != nil {
			return view
		}
	}
	if ctxGroup != nil && (groupID == nil || *groupID <= 0 || ctxGroup.ID == *groupID) {
		return routing.BuildGroupPolicyView(ctxGroup)
	}
	return nil
}

// readSnapshotProvider decodes one cached provider and wraps its record as an
// execution target. A nil cached record remains nil, and the source error
// accompanies the converted target for the selection caller.
func readSnapshotProvider(ctx context.Context, source Snapshots, id int64) (*gatewayprovider.ExecutionProvider, error) {
	value, err := source.GetProvider(ctx, id)
	return gatewayprovider.NewExecutionProvider(value), err
}

// readSnapshotProviders decodes the source's candidate records into gateway
// execution values. Nil and empty slice distinctions, the mixed-scheduling
// flag, and the source error pass through to the selector consuming the result.
func readSnapshotProviders(ctx context.Context, source Snapshots, group *int64, platform string, forced bool) ([]gatewayprovider.ExecutionProvider, bool, error) {
	values, mixed, err := source.ListProviders(ctx, group, platform, forced)
	return gatewayprovider.ExecutionProviders(values), mixed, err
}

// debugModelRoutingEnabled reports whether startup options request
// model-routing diagnostics for this selector. A nil selector returns false,
// letting optional diagnostic callers skip detailed routing output when no
// instance is bound.
func (s *Generic) debugModelRoutingEnabled() bool { return s != nil && s.options.DebugRouting }

// windowCostGuard returns the window guard bound when the generic selector was
// constructed.
func (s *Generic) windowCostGuard() *billing.WindowCostGuard { return s.window }

// runtimeBlockState returns the compatible selector's bound credential failure
// observation store.
func (s *Compatible) runtimeBlockState() *providercore.RuntimeBlockState { return s.runtime }

// getOpenAIProviderModelTransientState returns the selector's bound
// provider-model cooldown store. A nil selector returns nil so callers can skip
// optional cooldown observations when no compatible runtime is available.
func (s *Compatible) getOpenAIProviderModelTransientState() *providercore.ModelTransientState {
	if s == nil {
		return nil
	}
	return s.modelTransient
}

// getOpenAIProxyStreamCircuit returns the bound stream-quarantine circuit for
// compatible selection. A nil selector returns nil, allowing callers that
// already guard optional circuit access to handle an unavailable runtime.
func (s *Compatible) getOpenAIProxyStreamCircuit() *egress.ProxyStreamCircuit {
	if s == nil {
		return nil
	}
	return s.proxyCircuit
}

// ResponseStateStore returns the selector's shared OpenAI response state store.
// A nil selector returns nil; callers using continuation bindings handle an
// unavailable store before looking up response ownership.
func (s *Compatible) ResponseStateStore() *session.OpenAIWSStateStore {
	if s == nil {
		return nil
	}
	return s.responseState
}

// OpenAIHTTPResponseStickyTTL returns the positive configured response-binding
// lifetime when supplied. A nil selector or nonpositive configured value uses
// one hour, as required by continuation-binding callers refreshing response
// affinity.
func (s *Compatible) OpenAIHTTPResponseStickyTTL() time.Duration {
	if s != nil && s.options.ResponseTTL > 0 {
		return s.options.ResponseTTL
	}
	return time.Hour
}

// stickyStats returns the constructed selector's hash-migration counters for
// sticky operations. A nil selector gets a fresh empty counter set, so
// incidental fallback observations do not retain shared runtime state.
func (s *Compatible) stickyStats() *schedulercore.StickyStats {
	if s == nil {
		return &schedulercore.StickyStats{}
	}
	return s.stickyMetrics
}

// resolveProviderUpstreamModel delegates final upstream identity resolution to
// the execution target's model policy.
func resolveProviderUpstreamModel(ctx context.Context, value *gatewayprovider.ExecutionProvider, model string) string {
	return gatewayprovider.ExecutionModelPolicy(value).UpstreamModel(ctx, model)
}

// defaultWindowCostGuard constructs the default Anthropic window-cost guard for
// generic selection. It has no external cache or usage reader, uses the shared
// billing metrics, and sends logs through gateway diagnostics.
func defaultWindowCostGuard() *billing.WindowCostGuard {
	return billing.NewWindowCostGuard(nil, nil, billing.WindowCostGuardOptions{Now: time.Now, Stats: billing.SharedWindowCostMetrics(), Log: func(format string, args ...any) { logging.LegacyPrintf("service.gateway", format, args...) }, Debug: slog.Debug})
}
