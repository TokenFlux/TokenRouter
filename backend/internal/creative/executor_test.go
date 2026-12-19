package creative

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// executor_test.go verifies group policy admission and provider slot release.

// TestCreativeExecutorGroupPolicyUsesFinalModel verifies that preparation
// checks the final model once and leaves execution to the selected callback.
func TestCreativeExecutorGroupPolicyUsesFinalModel(t *testing.T) {
	for _, platform := range []string{capability.PlatformOpenAI, capability.PlatformGemini, capability.PlatformGrok} {
		t.Run(platform, func(t *testing.T) {
			final := map[string]string{capability.PlatformOpenAI: "gpt-image-2", capability.PlatformGemini: "gemini-3-pro-image", capability.PlatformGrok: "grok-imagine-image-2.0"}[platform]
			group := &ExecutionGroup{RoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled: true, RestrictModels: true, RestrictionModelSource: routing.BillingModelSourceUpstream,
				ModelMapping:  map[string]string{"draw": "provider-alias", "provider-alias": "forbidden-group-hop"},
				AllowedModels: []string{final},
			}}
			mapping := map[string]string{"provider-alias": final, final: "forbidden-provider-hop"}
			calls := 0
			var admitted string
			selectProvider := func(_ context.Context, selected string, run CreativeRun) (*Selection, error) {
				require.Equal(t, platform, selected)
				require.Equal(t, "draw", run.Model, "调度器仍从原始请求模型解析分组规则")
				return &Selection{
					ProviderID: 55, Platform: platform, Acquired: true,
					Resolve: func(_ context.Context, model string) (modelrules.Resolution, error) {
						require.Equal(t, "provider-alias", model)
						calls++
						admitted = mapping[model]
						return testkit.OfflineView().Resolve(modelrules.Target{Model: admitted}, modelcatalog.Attributes{}), nil
					},
					ExecuteAttempt: func(context.Context, CreativeRun, gatewayimage.TaskPayload) (*gatewayimage.ExecuteResult, error) {
						require.Equal(t, final, admitted, "发送的必须是通过上游白名单检查的模型")
						return &gatewayimage.ExecuteResult{UpstreamModel: admitted, Outputs: []images.Output{{Mime: "image/png", Bytes: []byte("image")}}}, nil
					},
				}, nil
			}
			executor := &Executor{
				Group:  func(context.Context, int64) (*ExecutionGroup, error) { return group, nil },
				Select: selectProvider,
			}
			run := CreativeRun{Platform: platform, GroupID: 12, Model: "draw", Operation: gatewayimage.OperationGenerate}
			prepared, err := executor.Prepare(context.Background(), run, gatewayimage.TaskPayload{})
			require.NoError(t, err)
			require.Equal(t, final, prepared.UpstreamModel)
			require.Equal(t, platform, prepared.Platform)
			// The callback owns execution-time revalidation. The preparation
			// layer must not apply its old mapping again.
			mapping["provider-alias"] = "changed-after-prepare"
			result, err := prepared.Target.Execute(t.Context(), run, gatewayimage.TaskPayload{})
			require.NoError(t, err)
			require.Equal(t, final, result.UpstreamModel)
			require.Equal(t, 1, calls)
		})
	}
}

// TestCreativeExecutorGroupPolicyRestrictionStages exercises requested,
// group-mapped, upstream, empty-list, and disabled policies during
// preparation. Rejected upstream routes release the acquired slot, while
// earlier restriction failures skip provider selection.
func TestCreativeExecutorGroupPolicyRestrictionStages(t *testing.T) {
	for _, tc := range []struct {
		name, source string   // name labels the case; source selects restriction stage
		allowed      []string // configured group model allowlist
		blocked      bool     // expected route rejection flag
		disabled     bool     // disabled policy draft flag
	}{
		{name: "请求阶段允许", source: routing.BillingModelSourceRequested, allowed: []string{"GPT-IMAGE-1"}},
		{name: "请求阶段拒绝", source: routing.BillingModelSourceRequested, allowed: []string{"gpt-image-2"}, blocked: true},
		{name: "分组阶段允许", source: routing.BillingModelSourceGroupMapped, allowed: []string{"group-*"}},
		{name: "分组阶段空白名单", source: routing.BillingModelSourceGroupMapped, blocked: true},
		{name: "上游阶段允许", source: routing.BillingModelSourceUpstream, allowed: []string{"gpt-image-2"}},
		{name: "上游阶段拒绝", source: routing.BillingModelSourceUpstream, allowed: []string{"group-model"}, blocked: true},
		{name: "上游阶段空白名单", source: routing.BillingModelSourceUpstream, blocked: true},
		{name: "关闭策略保留草稿", source: routing.BillingModelSourceUpstream, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, released := 0, 0
			group := &ExecutionGroup{RoutingPolicy: accessview.GroupRoutingPolicy{
				Enabled: !tc.disabled, RestrictModels: true, RestrictionModelSource: tc.source,
				ModelMapping:  map[string]string{"gpt-image-1": "group-model"},
				AllowedModels: tc.allowed,
			}}
			executor := &Executor{
				Group: func(context.Context, int64) (*ExecutionGroup, error) { return group, nil },
				Select: func(_ context.Context, platform string, _ CreativeRun) (*Selection, error) {
					if platform != capability.PlatformOpenAI {
						return nil, nil
					}
					selected++
					return &Selection{
						Acquired: true, Platform: capability.PlatformOpenAI,
						Release: func() { released++ },
						Resolve: func(_ context.Context, model string) (modelrules.Resolution, error) {
							if tc.disabled {
								require.Equal(t, "gpt-image-1", model)
								return testkit.OfflineView().Resolve(modelrules.Target{Model: model}, modelcatalog.Attributes{}), nil
							}
							require.Equal(t, "group-model", model)
							return testkit.OfflineView().Resolve(modelrules.Target{Model: "gpt-image-2"}, modelcatalog.Attributes{}), nil
						},
					}, nil
				},
			}
			prepared, err := executor.Prepare(context.Background(), CreativeRun{GroupID: 12, Model: "gpt-image-1"}, gatewayimage.TaskPayload{})
			if tc.blocked {
				require.Error(t, err)
				require.False(t, gatewayimage.IsRetryableError(err))
				require.Nil(t, prepared)
				if tc.source == routing.BillingModelSourceUpstream {
					require.Equal(t, 1, selected)
					require.Equal(t, 1, released)
				} else {
					require.Zero(t, selected)
				}
				return
			}
			require.NoError(t, err)
			require.Zero(t, released)
			prepared.ReleaseFunc()
			require.Equal(t, 1, released)
		})
	}
}

// TestCreativeExecutorPolicyReadFailureStopsSelection makes the current group
// reader fail before admission. Preparation returns a policy-unavailable error
// and the provider-selection callback fails the test if invoked.
func TestCreativeExecutorPolicyReadFailureStopsSelection(t *testing.T) {
	executor := &Executor{Group: func(context.Context, int64) (*ExecutionGroup, error) {
		return nil, errors.New("group store unavailable")
	}, Select: func(context.Context, string, CreativeRun) (*Selection, error) {
		t.Fatal("无法取得分组策略时不能继续选提供商")
		return nil, nil
	}}
	_, err := executor.Prepare(context.Background(), CreativeRun{GroupID: 12, Model: "gpt-image-1"}, gatewayimage.TaskPayload{})
	require.ErrorContains(t, err, "policy is unavailable")
}

// TestPreferredPlatformsForModelHonorsReferenceHintsAndPublisherPaths verifies
// that Vertex publisher paths, resolved reference_model IDs, and canonical
// author hints select the native execution platform first in mixed groups.
func TestPreferredPlatformsForModelHonorsReferenceHintsAndPublisherPaths(t *testing.T) {
	require.Equal(
		t,
		[]string{capability.PlatformGemini, capability.PlatformOpenAI, capability.PlatformGrok},
		gatewayimage.PreferredPlatformsForModel("projects/p/locations/global/publishers/google/models/gemini-3.1-flash-image", ""),
	)
	require.Equal(
		t,
		[]string{capability.PlatformGemini, capability.PlatformOpenAI, capability.PlatformGrok},
		gatewayimage.PreferredPlatformsForModel("custom-banana-alias", "", "gemini-nano-banana-3", "google"),
	)
	require.Equal(
		t,
		[]string{capability.PlatformGrok, capability.PlatformOpenAI, capability.PlatformGemini},
		gatewayimage.PreferredPlatformsForModel("custom-grok-draw", "", "grok-imagine-image-2.0", "xai"),
	)
	require.Equal(
		t,
		[]string{capability.PlatformOpenAI, capability.PlatformGemini, capability.PlatformGrok},
		gatewayimage.PreferredPlatformsForModel("custom-gpt-draw", "", "gpt-image-2.6", "openai"),
	)
}
