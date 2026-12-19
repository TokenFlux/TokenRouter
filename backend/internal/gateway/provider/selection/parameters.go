package selection

import (
	"context"
	"strings"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// parameters.go resolves request-group overrides for effective advanced
// scheduler settings.
// Advanced scheduler overrides apply to the request's final group after
// admission. Valid group context takes precedence over repository lookup, and a
// missing group supplies empty overrides so Parameters can resolve global
// process and runtime settings.

// advancedSchedulerEffectiveSettingsForGroup delegates group overrides to the
// selector's scheduler parameters. A nil selector uses Parameters defaults, and
// basic or missing groups contribute empty overrides so their retained advanced
// settings do not apply.
func (s *Compatible) advancedSchedulerEffectiveSettingsForGroup(ctx context.Context, group *routing.Group) policy.EffectiveSettings {
	var parameters *schedulercore.Parameters
	if s != nil {
		parameters = s.schedulerParameters
	}
	return parameters.Effective(ctx, schedulerGroupOverrides(group))
}

// advancedSchedulerEffectiveSettingsForRequest resolves the request's final
// group before applying advanced overrides. A nil context becomes Background,
// and an unavailable group leaves Parameters to use global settings for this
// call.
func (s *Compatible) advancedSchedulerEffectiveSettingsForRequest(
	ctx context.Context,
	groupID *int64,
) policy.EffectiveSettings {
	if ctx == nil {
		ctx = context.Background()
	}
	return s.advancedSchedulerEffectiveSettingsForGroup(ctx, s.advancedSchedulerGroupForRequest(ctx, groupID))
}

// advancedSchedulerGroupForRequest reuses a matching valid group or permits a
// scheduling-group read when snapshots are configured. Missing request IDs,
// unavailable snapshot reads, and read failures produce nil for global-setting
// resolution.
func (s *Compatible) advancedSchedulerGroupForRequest(ctx context.Context, id *int64) *routing.Group {
	return schedulerRequestGroup(ctx, id, s != nil && s.schedulerSnapshot != nil, s.readSchedulingGroup)
}

// schedulerGroupOverrides returns the override value attached to an advanced
// group. Basic and missing groups return empty overrides, leaving every
// effective field to inherit the process and runtime settings.
func schedulerGroupOverrides(group *routing.Group) policy.GroupAdvancedSchedulerOverrides {
	if group != nil && group.UsesAdvancedScheduler() {
		return group.AdvancedSchedulerOverrides
	}
	return policy.GroupAdvancedSchedulerOverrides{}
}

// schedulerRequestGroup prefers a valid context group whose ID matches the
// requested positive ID. Otherwise it invokes read when snapshotAvailable is
// true; absent eligibility or a read error returns nil. Callers supply a
// callable reader when resolution can reach that repository branch.
func schedulerRequestGroup(ctx context.Context, id *int64, snapshotAvailable bool, read func(context.Context, int64) (*routing.Group, error)) *routing.Group {
	if id == nil || *id <= 0 {
		return nil
	}
	if ctx != nil {
		if group, ok := requeststate.GroupFromContext(ctx); ok && routing.IsGroupContextValid(group) && group.ID == *id {
			return group
		}
	}
	if !snapshotAvailable {
		return nil
	}
	// The scheduling snapshot binding enables this full group read for overrides.
	// Failed reads yield no group, allowing Parameters to resolve its global settings.
	group, err := read(ctx, *id)
	if err != nil {
		return nil
	}
	return group
}

// groupUsesAdvancedMode resolves whether the final positive group uses advanced
// scheduling from valid context, a full snapshot-bound read, or an optional
// lightweight fallback reader.
func groupUsesAdvancedMode(
	ctx context.Context,
	groupID *int64,
	snapshotAvailable bool,
	readFull func(context.Context, int64) (*routing.Group, error),
	readLite func(context.Context, int64) (*routing.Group, error),
) bool {
	group, ok := resolveSchedulingGroupForMode(ctx, groupID, snapshotAvailable, readFull, readLite)
	return ok && group.UsesAdvancedScheduler()
}

// resolveSchedulingGroupForMode obtains the final group record from valid
// context, a full snapshot-bound read, or an optional lightweight fallback.
func resolveSchedulingGroupForMode(
	ctx context.Context,
	groupID *int64,
	snapshotAvailable bool,
	readFull func(context.Context, int64) (*routing.Group, error),
	readLite func(context.Context, int64) (*routing.Group, error),
) (*routing.Group, bool) {
	if groupID == nil || *groupID <= 0 {
		return nil, false
	}
	if group, ok := requeststate.GroupFromContext(ctx); ok && routing.IsGroupContextValid(group) && group.ID == *groupID {
		return group, true
	}
	if snapshotAvailable && readFull != nil {
		if group, err := readFull(ctx, *groupID); err == nil && group != nil {
			return group, true
		}
	}
	if readLite == nil {
		return nil, false
	}
	group, err := readLite(ctx, *groupID)
	return group, err == nil && group != nil
}

// readSchedulingGroupByID reads the full group record when repo is configured.
func readSchedulingGroupByID(ctx context.Context, repo Groups, id int64) (*routing.Group, error) {
	if repo == nil {
		return nil, nil
	}
	return repo.GetByID(ctx, id)
}

// ensureRuntimeStats returns the bound feedback store, lazily allocating a
// local instance when nil. Callers coordinate any concurrent first access.
func ensureRuntimeStats(stats **schedulercore.RuntimeStats) *schedulercore.RuntimeStats {
	if *stats == nil {
		*stats = schedulercore.NewRuntimeStats(time.Now)
	}
	return *stats
}

// readSchedulableProviderPool loads a positive group's candidate records from
// the configured snapshot or repository. Empty platform queries all known
// provider platforms; nil or nonpositive group IDs return nil without reading.
func readSchedulableProviderPool(
	ctx context.Context,
	snapshot Snapshots,
	repo Providers,
	groupID *int64,
	platform string,
	hasForcePlatform bool,
) ([]gatewayprovider.ExecutionProvider, error) {
	if groupID == nil || *groupID <= 0 {
		return nil, nil
	}
	if snapshot != nil {
		providers, _, err := readSnapshotProviders(ctx, snapshot, groupID, platform, hasForcePlatform)
		return providers, err
	}
	if platform == "" {
		return repo.ListSchedulableByGroupIDAndPlatforms(ctx, *groupID, capability.ProviderPlatforms())
	}
	return repo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, platform)
}

// hydrateValidatedProvider reloads a snapshot-selected provider from repo
// (preferred) or snapshot and rechecks captured selectionRequest group
// membership, scheduling, and model support when present on ctx.
func hydrateValidatedProvider(
	ctx context.Context,
	snapshot Snapshots,
	repo Providers,
	provider *gatewayprovider.ExecutionProvider,
	mapModel func(*int64, string) string,
) (*gatewayprovider.ExecutionProvider, error) {
	if provider == nil || snapshot == nil {
		return provider, nil
	}
	var hydrated *gatewayprovider.ExecutionProvider
	var err error
	if repo != nil {
		hydrated, err = repo.GetByID(ctx, provider.Record.ID)
	} else {
		hydrated, err = readSnapshotProvider(ctx, snapshot, provider.Record.ID)
	}
	if err != nil {
		return nil, err
	}
	if hydrated == nil {
		return nil, schedulercore.ErrNoAvailableProviders
	}
	if input, ok := ctx.Value(selectionRequestKey{}).(selectionRequest); ok {
		groupID := input.groupID
		if group, ok := requeststate.GroupFromContext(ctx); ok && group != nil {
			groupID = &group.ID
		}
		model := input.model
		if mapModel != nil {
			model = mapModel(groupID, model)
		}
		modelPolicy := gatewayprovider.ExecutionModelPolicy(hydrated)
		if !openAIStickyProviderMatchesGroup(hydrated, groupID) || !modelPolicy.Schedulable(ctx, model) || !modelPolicy.Supports(ctx, model) {
			return nil, schedulercore.ErrNoAvailableProviders
		}
	}
	return hydrated, nil
}

// windowCostAndRPMRejection returns the first window-cost or RPM gate rejection
// for provider, keeping live compatible selection and diagnostics aligned.
func windowCostAndRPMRejection(ctx context.Context, generic *Generic, provider *gatewayprovider.ExecutionProvider, isSticky bool) string {
	if generic == nil || provider == nil {
		return ""
	}
	if !generic.isProviderSchedulableForWindowCost(ctx, provider, isSticky) {
		return "window_cost_exceeded"
	}
	if !generic.isProviderSchedulableForRPM(ctx, provider, isSticky) {
		return "rpm_exceeded"
	}
	return ""
}

// grokModelCooldownRejection returns the first active Grok team rate limit or
// per-model quota block for provider and routingModel so live selection and
// diagnostics apply the same read-only cooldown predicate.
func grokModelCooldownRejection(ctx context.Context, provider *gatewayprovider.ExecutionProvider, routingModel string, now time.Time) string {
	if provider == nil || strings.TrimSpace(routingModel) == "" {
		return ""
	}
	upstreamModel := gatewayprovider.ExecutionModelPolicy(provider).WithContext(ctx).CanonicalSchedulingModel(routingModel)
	if provider.View().IsGrokOAuth() && isGrokTeamModelRateLimited(provider, upstreamModel, now) {
		return "model_runtime_blocked"
	}
	if provider.View().IsGrok() && providercore.IsGrokModelQuotaBlocked(provider.Record.ID, upstreamModel, now) {
		return "grok_model_quota_block"
	}
	return ""
}
