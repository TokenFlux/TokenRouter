package selection

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// generic_select_only_scenario_test.go verifies that scheduler.GenericSelector.SelectOnly
// propagates SelectionInput.RoutePlan on context without acquiring slots or
// sessions.

// TestGenericSelectorSelectOnlyPropagatesRoutePlan confirms that SelectOnly
// attaches a supplied RoutePlan to the context seen by downstream selection
// ports for both basic and advanced scheduler groups.
func TestGenericSelectorSelectOnlyPropagatesRoutePlan(t *testing.T) {
	for _, schedulerType := range []routing.GroupSchedulerType{routing.GroupSchedulerTypeBasic, routing.GroupSchedulerTypeAdvanced} {
		t.Run(string(schedulerType), func(t *testing.T) {
			groupID := int64(77)
			plan := routing.Plan(routing.PlanInput{
				GroupID:        &groupID,
				RequestedModel: "alias-model",
				ClientProtocol: protocol.ProtocolAnthropicMessages,
				GroupMapping: routing.GroupMappingResult{
					Mapped:      true,
					MappedModel: "claude-sonnet-4-5",
				},
			})
			var observedPlan routing.RoutePlan
			var observedOK bool
			var observedSelectOnly bool
			group := &schedulercore.FlowGroup{
				ProjectionID: 1,
				Group: routing.Group{
					ID:            groupID,
					Status:        routing.StatusActive,
					SchedulerType: schedulerType,
				},
			}
			candidate := schedulercore.FlowProvider{
				ProjectionID: 1,
				ID:           10,
				Platform:     capability.PlatformAnthropic,
				Type:         capability.ProviderTypeAPIKey,
				Concurrency:  1,
			}
			ports := schedulercore.GenericSelectionPorts{
				ForcePlatform: func(context.Context) (string, bool) { return "", false },
				ResolveGatewayGroup: func(ctx context.Context, id *int64) (*schedulercore.FlowGroup, *int64, error) {
					return group, id, nil
				},
				CheckClaudeCodeRestriction: func(ctx context.Context, id *int64) (*schedulercore.FlowGroup, *int64, error) {
					return group, id, nil
				},
				WithGroupContext: func(ctx context.Context, _ *schedulercore.FlowGroup) context.Context {
					return ctx
				},
				ResolvePlatform: func(context.Context, *int64, *schedulercore.FlowGroup) (string, bool, error) {
					return "", false, nil
				},
				SchedulingConfig:         func() schedulercore.FlowOptions { return schedulercore.FlowOptions{} },
				DebugModelRoutingEnabled: func() bool { return false },
				AdvancedSchedulerStats: func() *schedulercore.RuntimeStats {
					return schedulercore.NewRuntimeStats(time.Now)
				},
				AdvancedSchedulerEffectiveSettingsForRequest: func(context.Context, *int64) policy.EffectiveSettings {
					return policy.EffectiveSettings{}
				},
				PrefetchedSticky: func(context.Context, *int64) int64 { return 0 },
				CheckGroupModelRestriction: func(ctx context.Context, _ *int64, _ string) bool {
					observedSelectOnly = schedulercore.IsSelectOnly(ctx)
					observedPlan, observedOK = schedulercore.SelectionRoutePlanFromContext(ctx)
					return false
				},
				RoutingProviderIDsForRequest: func(context.Context, *int64, string, string) []int64 { return nil },
				NeedsUpstreamGroupRestrictionCheck: func(context.Context, *int64) bool {
					return false
				},
				ListSchedulableProviders: func(context.Context, *int64, string, bool) ([]schedulercore.FlowProvider, bool, error) {
					return []schedulercore.FlowProvider{candidate}, false, nil
				},
				WithWindowCostPrefetch: func(ctx context.Context, _ []schedulercore.FlowProvider) context.Context { return ctx },
				WithRPMPrefetch:        func(ctx context.Context, _ []schedulercore.FlowProvider) context.Context { return ctx },
				IsProviderAllowedForPlatform: func(*schedulercore.FlowProvider, string, bool) bool {
					return true
				},
				IsProviderSchedulableForSelection:      func(*schedulercore.FlowProvider) bool { return true },
				IsProviderSchedulableForQuota:          func(*schedulercore.FlowProvider) bool { return true },
				IsProviderSchedulableForModelSelection: func(context.Context, *schedulercore.FlowProvider, string) bool { return true },
				IsProviderSchedulableForWindowCost:     func(context.Context, *schedulercore.FlowProvider, bool) bool { return true },
				IsProviderSchedulableForRPM:            func(context.Context, *schedulercore.FlowProvider, bool) bool { return true },
				IsModelSupportedByProviderWithContext:  func(context.Context, *schedulercore.FlowProvider, string) bool { return true },
				ProviderFeedbackModel:                  func(_ context.Context, _ *schedulercore.FlowProvider, m string) string { return m },
				TryAcquireProviderSlot: func(ctx context.Context, _ int64, _ int) (*schedulercore.AcquireResult, error) {
					require.True(t, schedulercore.IsSelectOnly(ctx))
					return &schedulercore.AcquireResult{Acquired: true, ReleaseFunc: func() {}}, nil
				},
				CheckAndRegisterSession: func(ctx context.Context, _ *schedulercore.FlowProvider, _ string) bool {
					require.True(t, schedulercore.IsSelectOnly(ctx))
					return true
				},
				HydrateSelectedProvider: func(_ context.Context, p *schedulercore.FlowProvider) (*schedulercore.FlowProvider, error) {
					return p, nil
				},
				NewSelectionResult: func(_ context.Context, p *schedulercore.FlowProvider, acquired bool, release func(), _ *schedulercore.ProviderWaitPlan) (*schedulercore.FlowSelection, error) {
					return &schedulercore.FlowSelection{Provider: p, Acquired: acquired, ReleaseFunc: release}, nil
				},
			}
			selector := schedulercore.NewGenericSelector(ports, nil, nil, schedulercore.Diagnostics{}, time.Now)
			selected, err := selector.SelectOnly(t.Context(), schedulercore.SelectionInput{
				RoutePlan:      plan,
				GroupID:        &groupID,
				RequestedModel: "alias-model",
			})
			require.NoError(t, err)
			require.NotNil(t, selected)
			require.Equal(t, int64(10), selected.ID)
			require.True(t, observedSelectOnly)
			require.True(t, observedOK)
			require.Equal(t, "claude-sonnet-4-5", observedPlan.Models().GroupMappedModel)
			require.Equal(t, protocol.ProtocolAnthropicMessages, observedPlan.ClientProtocol())
		})
	}
}
