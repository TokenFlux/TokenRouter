package app

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/images"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// creative_executor_test.go verifies deferred group loading, upstream model
// mapping, and group policy enforcement when preparing Creative Studio tasks.
// Scenarios inspect assembled timeout configuration, deferred database reads,
// and encoded provider payloads against group routing constraints.

// creativeExecutionGroupProbe counts group reads performed while preparing
// creative tasks.
type creativeExecutionGroupProbe struct {
	reads int // completed group reads
}

// creativePolicyGroups supplies a stored group for creative policy scenarios.
type creativePolicyGroups struct {
	group *routing.Group // configured policy group
}

// creativePolicyProviders supplies one execution provider to the image
// scheduler.
type creativePolicyProviders struct {
	// Providers supplies unused methods; the fixture implements the two reads
	// needed by these image-selection scenarios and leaves other calls unconfigured.
	selection.Providers
	value *gatewayprovider.ExecutionProvider // configured execution provider
}

// creativeNoPrices supplies empty pricing data for group-policy execution
// scenarios.
type creativeNoPrices struct {
	// PricingConfigRepository supplies unused methods; the fixture implements
	// empty configuration and platform reads for the pricing-service initialization.
	routing.PricingConfigRepository
}

type countingPolicyGroups struct {
	reads int
	group *routing.Group
}

// GetByIDLite counts the lookup and returns an active Gemini image group.
func (p *creativeExecutionGroupProbe) GetByIDLite(context.Context, int64) (*routing.Group, error) {
	p.reads++
	return &routing.Group{ID: 12, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}, ResponsesImagePolicy: "inherit"}, nil
}

// TestCreativeExecutorNativeAssemblyPreservesPrepareReads assembles an executor
// before preparing a Gemini task. It checks deferred group lookup, the
// configured execution timeout, the unavailable-provider error, and the
// default timeout of five minutes.
func TestCreativeExecutorNativeAssemblyPreservesPrepareReads(t *testing.T) {
	groups := &creativeExecutionGroupProbe{}
	cfg := &config.Config{}
	cfg.Creative.ExecuteTimeoutSeconds = 17
	executor := provideCreativeExecutor(cfg, groups, nil, nil, nil, nil)
	require.Zero(t, groups.reads)
	require.Equal(t, 17*time.Second, executor.Timeout)
	_, err := executor.Prepare(context.Background(), creative.CreativeRun{GroupID: 12, Model: "gemini-3.1-flash-image", Operation: gatewayimage.OperationGenerate}, gatewayimage.TaskPayload{})
	require.ErrorContains(t, err, "no compatible creative provider available")
	require.Equal(t, 1, groups.reads, "load full group policy once across candidates")
	require.Equal(t, 5*time.Minute, provideCreativeExecutor(nil, nil, nil, nil, nil, nil).Timeout)
}

// GetByID returns a cloned fixture group for creative policy reads.
func (s creativePolicyGroups) GetByID(context.Context, int64) (*routing.Group, error) {
	return routing.CloneGroup(s.group), nil
}

// GetByIDLite delegates to the fixture's cloned full-group read.
func (s creativePolicyGroups) GetByIDLite(ctx context.Context, id int64) (*routing.Group, error) {
	return s.GetByID(ctx, id)
}

// GetByID returns the configured execution-provider pointer for scheduler
// lookup.
func (s creativePolicyProviders) GetByID(context.Context, int64) (*gatewayprovider.ExecutionProvider, error) {
	return s.value, nil
}

// ListSchedulableByGroupIDAndPlatform returns a value copy of the fixture
// provider.
func (s creativePolicyProviders) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]gatewayprovider.ExecutionProvider, error) {
	return []gatewayprovider.ExecutionProvider{*s.value}, nil
}

// ListAll returns no pricing configurations for this group-policy fixture.
func (creativeNoPrices) ListAll(context.Context) ([]routing.PricingConfig, error) {
	return nil, nil
}

// GetGroupPlatforms returns no pricing-platform overrides for the requested
// groups.
func (creativeNoPrices) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return nil, nil
}

// TestCreativeExecutorForwardsModelAllowedByGroupScheduler prepares an image
// task whose group maps the client model. It checks the selected upstream model
// and request body, then verifies copied catalog and execution policies leave
// the stored group unchanged.
func TestCreativeExecutorForwardsModelAllowedByGroupScheduler(t *testing.T) {
	ctx := context.Background()
	group := &routing.Group{ID: 12, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}, RoutingPolicy: accessview.GroupRoutingPolicy{
		Enabled: true, RestrictModels: true, RestrictionModelSource: routing.BillingModelSourceUpstream,
		ModelMapping:  map[string]string{"gpt-image-1": "gpt-image-2"},
		AllowedModels: []string{"gpt-image-2"},
	}}
	groups := creativePolicyGroups{group}
	policies := routing.NewPricingConfigService(creativeNoPrices{}, nil, routing.PricingConfigOptions{ReadGroup: groups.GetByIDLite})
	providers := creativePolicyProviders{value: gatewayprovider.NewExecutionProvider(&provider.Record{
		ID: 55, Platform: capability.PlatformOpenAI, Type: "apikey", Status: "active", Schedulable: true,
		GroupIDs: []int64{group.ID}, Credentials: map[string]any{"model_whitelist": []string{"gpt-image-1", "gpt-image-2"}},
	})}
	choices := selection.NewCompatible(selection.CompatibleDependencies{
		Reads: selection.Reads{Providers: providers, Groups: groups}, Shared: selection.Shared{GroupPolicies: policies},
	}, selection.DefaultOptions())
	executor := provideCreativeExecutor(nil, groups, &images.Dependencies{}, nil, choices, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
	run := creative.CreativeRun{GroupID: group.ID, Model: "gpt-image-1", Operation: gatewayimage.OperationGenerate, ImageSize: "1K"}
	prepared, err := executor.Prepare(ctx, run, gatewayimage.TaskPayload{})
	require.NoError(t, err)
	t.Cleanup(prepared.ReleaseFunc)
	require.Equal(t, "gpt-image-2", prepared.UpstreamModel)
	req := gatewayimage.ConstructIR(run.Task(), gatewayimage.TaskPayload{Prompt: "cat"})
	require.Equal(t, run.Model, req.Model)
	req.Model = prepared.UpstreamModel
	body, _, _, err := convert.EncodeImageRequest(req, convert.Route{Upstream: protocol.ProtocolImagesGenerations})
	require.NoError(t, err)
	require.Equal(t, "gpt-image-2", gjson.GetBytes(body, "model").String())

	// Mutate different policy collections in the catalog and execution views to
	// check both copies leave the repository group's mapping and allowlist intact.
	view := creativeGroupView(group, "en")
	executionGroup, err := executor.Group(ctx, group.ID)
	require.NoError(t, err)
	view.RoutingPolicy.ModelMapping["gpt-image-1"] = "changed"
	executionGroup.RoutingPolicy.AllowedModels[0] = "changed"
	require.Equal(t, "gpt-image-2", group.RoutingPolicy.ModelMapping["gpt-image-1"])
	require.Equal(t, []string{"gpt-image-2"}, group.RoutingPolicy.AllowedModels)
}

// TestCreativeExecutorKeepsPersistedGroupWhenClientRestricted prepares a task
// in a Claude-Code-only group with a fallback configured. Preparation must
// reject the task before selection, and its catalog view must retain the
// restriction.
func TestCreativeExecutorKeepsPersistedGroupWhenClientRestricted(t *testing.T) {
	fallback := int64(99)
	group := &routing.Group{
		ID: 12, Status: "active", ClaudeCodeOnly: true, FallbackGroupID: &fallback,
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations},
	}
	executor := provideCreativeExecutor(nil, creativePolicyGroups{group}, nil, nil, nil, nil)
	selected := false
	executor.Select = func(context.Context, string, creative.CreativeRun) (*creative.Selection, error) {
		selected = true
		return nil, nil
	}
	_, err := executor.Prepare(context.Background(), creative.CreativeRun{
		GroupID: group.ID, Platform: capability.PlatformOpenAI,
		Model: "gpt-image-2", Operation: gatewayimage.OperationGenerate,
	}, gatewayimage.TaskPayload{})
	require.ErrorContains(t, err, "no compatible creative provider")
	require.False(t, selected)
	require.True(t, creativeGroupView(group, "en").ClaudeCodeOnly)
}

// TestCreativeExecutionThroughAllowedImageEntry checks actual worker admission
// for each direction when the target's own client entry is closed. Switching
// the permitted entry to native-only must revoke the same route.
func TestCreativeExecutionThroughAllowedImageEntry(t *testing.T) {
	for _, tc := range []struct {
		source    protocol.ProtocolID // only allowed client entry
		platform  string              // provider serving the task
		model     string              // image model on the selected provider
		operation string              // stored image task operation
	}{
		{protocol.ProtocolImagesGenerations, capability.PlatformGemini, "gemini-3-pro-image-preview", gatewayimage.OperationGenerate},
		{protocol.ProtocolImagesEdits, capability.PlatformGemini, "gemini-3-pro-image-preview", gatewayimage.OperationEdit},
		{protocol.ProtocolGeminiGenerateContent, capability.PlatformOpenAI, "gpt-image-2", gatewayimage.OperationGenerate},
		{protocol.ProtocolGeminiGenerateContent, capability.PlatformOpenAI, "gpt-image-2", gatewayimage.OperationEdit},
	} {
		t.Run(string(tc.source)+"/"+tc.operation, func(t *testing.T) {
			group := &routing.Group{ID: 12, Hydrated: true, Status: "active", AllowedProtocols: []protocol.ProtocolID{tc.source}, AllowImageGeneration: true}
			groups := creativePolicyGroups{group}
			providers := creativePolicyProviders{value: gatewayprovider.NewExecutionProvider(&provider.Record{
				ID: 55, Platform: tc.platform, Type: "apikey", Status: "active", Schedulable: true, GroupIDs: []int64{group.ID}, Credentials: map[string]any{"model_whitelist": []string{tc.model}},
			})}
			reads := selection.Reads{Providers: providers, Groups: groups}
			generic := selection.NewGeneric(selection.GenericDependencies{Reads: reads}, selection.DefaultOptions())
			choices := selection.NewCompatible(selection.CompatibleDependencies{Reads: reads}, selection.DefaultOptions())
			attrs := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
			executor := provideCreativeExecutor(nil, groups, &images.Dependencies{}, generic, choices, attrs)
			run := creative.CreativeRun{GroupID: group.ID, Model: tc.model, Operation: tc.operation}
			prepared, err := executor.Prepare(t.Context(), run, gatewayimage.TaskPayload{})
			require.NoError(t, err)
			require.Equal(t, tc.platform, prepared.Platform)
			if prepared.ReleaseFunc != nil {
				prepared.ReleaseFunc()
			}
			group.ProtocolFallbacks = map[protocol.ProtocolID][]protocol.ProtocolID{tc.source: {}}
			_, err = executor.Prepare(t.Context(), run, gatewayimage.TaskPayload{})
			require.Error(t, err)
		})
	}
}

func (g *countingPolicyGroups) GetByID(context.Context, int64) (*routing.Group, error) {
	return routing.CloneGroup(g.group), nil
}

func (g *countingPolicyGroups) GetByIDLite(context.Context, int64) (*routing.Group, error) {
	g.reads++
	return routing.CloneGroup(g.group), nil
}

// TestCreativeExecutorSingleGroupReadAcrossPrepareAndExecute confirms that
// Prepare loads the group once and Execute reuses that cloned snapshot without
// issuing a second GetByIDLite query.
func TestCreativeExecutorSingleGroupReadAcrossPrepareAndExecute(t *testing.T) {
	group := &routing.Group{
		ID:               12,
		Hydrated:         true,
		Status:           "active",
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations},
	}
	groups := &countingPolicyGroups{group: group}
	providers := creativePolicyProviders{value: gatewayprovider.NewExecutionProvider(&provider.Record{
		ID: 55, Platform: capability.PlatformOpenAI, Type: "apikey", Status: "active", Schedulable: true,
		GroupIDs: []int64{group.ID}, Credentials: map[string]any{"model_whitelist": []string{"gpt-image-2"}},
	})}
	choices := selection.NewCompatible(selection.CompatibleDependencies{
		Reads: selection.Reads{Providers: providers, Groups: groups},
	}, selection.DefaultOptions())
	attrs := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
	executor := provideCreativeExecutor(nil, groups, &images.Dependencies{}, nil, choices, attrs)
	run := creative.CreativeRun{GroupID: group.ID, Model: "gpt-image-2", Operation: gatewayimage.OperationGenerate}

	prepared, err := executor.Prepare(t.Context(), run, gatewayimage.TaskPayload{})
	require.NoError(t, err)
	defer prepared.ReleaseFunc()
	require.Equal(t, 1, groups.reads)

	// Mutate the backing store's group after Prepare so Execute can only pass
	// the protocol check if it reuses the cloned snapshot captured in Prepare.
	group.AllowedProtocols = nil
	_, err = prepared.Target.Execute(t.Context(), run, gatewayimage.TaskPayload{})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "does not permit image generation")
	require.Equal(t, 1, groups.reads, "Execute must reuse the group snapshot captured during Prepare")
}
