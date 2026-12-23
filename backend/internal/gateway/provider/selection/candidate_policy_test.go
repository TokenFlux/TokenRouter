package selection

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	billingpricing "github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	routingtestkit "github.com/TokenFlux/TokenRouter/internal/routing/testkit"
	schedulercore "github.com/TokenFlux/TokenRouter/internal/scheduler"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
)

// candidate_policy_test.go checks provider selection against final model and
// protocol capabilities. Mixed-provider fixtures exercise model mapping,
// hosted image tools, and GIF restrictions while distinguishing a locally
// unsupported route from an available alternative.

// TestNativeChatFunctionToolsWithReasoning verifies candidate exhaustion
// and alternative selection in both scheduler modes. A relay or a configured
// bridge can still be selected, while official native Chat handles text.
func TestNativeChatFunctionToolsWithReasoning(t *testing.T) {
	const chat = protocol.ProtocolOpenAIChatCompletions
	const responses = protocol.ProtocolOpenAIResponses
	const alias = "client-model"
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		for _, model := range []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.3-astra", "gpt-6.1-terra", "gpt-5.6-sol", "gpt-5.6-luna", "gpt-5.5", "gpt-5.4"} {
			t.Run(string(mode)+"/"+model, func(t *testing.T) {
				group := &routing.Group{
					ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode,
					AllowedProtocols:  []protocol.ProtocolID{chat},
					ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{chat: {responses}},
				}
				official := mixedGroupProvider(1, capability.PlatformOpenAI, model, group.ID)
				official.Record.Credentials["model_mapping"] = map[string]any{alias: model}
				official.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat), string(responses)}
				relay := mixedGroupProvider(2, capability.PlatformOpenAI, model, group.ID)
				relay.Record.Credentials["model_mapping"] = map[string]any{alias: model}
				relay.Record.Credentials["base_url"] = " https://relay.example/v1 "
				relay.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}

				base := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), chat)
				plan := gatewayadapter.NewRoutePlanner(nil).PlanRoute(base, group, &group.ID, alias)
				base = requeststate.WithRoutePlan(base, plan)
				base = routing.WithModelAttributes(base, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
				functions := requeststate.WithRoutingReasoningEffort(requeststate.WithChatFunctionTools(base), "high")

				selectProvider := func(ctx context.Context, records ...gatewayadapter.ExecutionProvider) (*gatewayadapter.SelectionResult, error) {
					selector := NewCompatible(CompatibleDependencies{Reads: Reads{Providers: &mixedGroupProviders{values: records}}}, DefaultOptions())
					result, _, err := selector.SelectProviderWithSchedulerForCapability(ctx, &group.ID, "", "", alias, nil, egress.OpenAIUpstreamTransportAny, providercore.OpenAIEndpointCapabilityTextGeneration, false, false)
					if result != nil && result.ReleaseFunc != nil {
						result.ReleaseFunc()
					}
					return result, err
				}

				selected, err := selectProvider(base, official)
				require.NoError(t, err)
				require.Equal(t, int64(1), selected.Provider.Record.ID)

				selected, err = selectProvider(functions, official)
				require.Nil(t, selected)
				require.Equal(t, modelinput.NativeChatFunctionToolsUnsupported, apperror.Reason(err), "%v", err)
				require.Contains(t, err.Error(), "/v1/responses")

				selected, err = selectProvider(functions, official, relay)
				require.NoError(t, err)
				require.Equal(t, int64(2), selected.Provider.Record.ID)
				routed, err := gatewayadapter.ProviderForProtocolAttempt(functions, selected.Provider)
				require.NoError(t, err)
				require.Equal(t, chat, routed.Route.Protocol())

				selected, err = selectProvider(functions)
				require.Nil(t, selected)
				require.ErrorIs(t, err, schedulercore.ErrNoAvailableProviders)

				// Removing native Chat from this fixture explicitly selects the
				// configured Responses bridge through the original group policy.
				official.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(responses)}
				selected, err = selectProvider(functions, official)
				require.NoError(t, err)
				routed, err = gatewayadapter.ProviderForProtocolAttempt(functions, selected.Provider)
				require.NoError(t, err)
				require.Equal(t, responses, routed.Route.Protocol())
			})
		}
	}
}

// TestChatToolExhaustionRespectsUpstreamWhitelist uses final provider aliases
// to exercise both directions of the group gate. A forbidden original route
// contributes no tool error, and a forbidden relay cannot mask a valid one.
func TestChatToolExhaustionRespectsUpstreamWhitelist(t *testing.T) {
	const chat = protocol.ProtocolOpenAIChatCompletions
	const model = "gpt-6.2-sol"
	const alias = "request-alias"
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		t.Run(string(mode), func(t *testing.T) {
			group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode, AllowedProtocols: []protocol.ProtocolID{chat}}
			official := mixedGroupProvider(1, capability.PlatformOpenAI, model, group.ID)
			official.Record.Credentials["model_mapping"] = map[string]any{alias: model}
			official.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
			relay := mixedGroupProvider(2, capability.PlatformOpenAI, "gpt-6.2-astra", group.ID)
			relay.Record.Credentials["model_mapping"] = map[string]any{alias: "gpt-6.2-astra"}
			relay.Record.Credentials["base_url"] = "https://relay.example/v1"
			relay.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
			selectOne := func(withFunction bool, allowed string, records ...gatewayadapter.ExecutionProvider) error {
				pricing := routingtestkit.NewConfigServiceFixture(routingtestkit.StandardPricingConfigRepository(routingtestkit.Configuration{
					ID: 1, Status: routing.StatusActive, GroupIDs: []int64{group.ID},
					RestrictModels: true, BillingModelSource: routing.BillingModelSourceUpstream,
					ModelPricing: []billingpricing.ModelPricingEntry{{Models: []string{allowed}}},
				}, map[int64]string{group.ID: capability.PlatformOpenAI}))
				svc := NewCompatible(CompatibleDependencies{Reads: Reads{Providers: &mixedGroupProviders{values: records}}, Shared: Shared{GroupPolicies: pricing}}, DefaultOptions())
				base := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), chat)
				require.True(t, svc.NeedsUpstreamGroupRestriction(base, &group.ID))
				plan := gatewayadapter.NewRoutePlanner(pricing).PlanRoute(base, group, &group.ID, alias)
				ctx := requeststate.WithRoutePlan(base, plan)
				if withFunction {
					ctx = requeststate.WithChatFunctionTools(ctx)
				}
				result, _, err := svc.SelectProviderWithSchedulerForCapability(ctx, &group.ID, "", "", alias, nil, egress.OpenAIUpstreamTransportAny, providercore.OpenAIEndpointCapabilityTextGeneration, false, false)
				require.Nil(t, result)
				return err
			}
			t.Run("disallowed official appears incompatible", func(t *testing.T) {
				baseline := selectOne(false, "gpt-5.4", official)
				require.ErrorIs(t, baseline, schedulercore.ErrNoAvailableProviders)
				err := selectOne(true, "gpt-5.4", official)
				require.ErrorIs(t, err, schedulercore.ErrNoAvailableProviders)
			})
			t.Run("disallowed relay hides real incompatibility", func(t *testing.T) {
				baseline := selectOne(true, model, official)
				require.Equal(t, modelinput.NativeChatFunctionToolsUnsupported, apperror.Reason(baseline))
				err := selectOne(true, model, official, relay)
				require.Equal(t, modelinput.NativeChatFunctionToolsUnsupported, apperror.Reason(err))
			})
		})
	}
}

// TestChatToolExhaustionUsesAuthoritativeCandidate starts with a cached relay
// and reloads the same provider as first-party Chat. Its latest rejection must
// replace the cached tool support in the exhaustion diagnosis.
func TestChatToolExhaustionUsesAuthoritativeCandidate(t *testing.T) {
	const chat = protocol.ProtocolOpenAIChatCompletions
	const model = "gpt-6.2-sol"
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		t.Run(string(mode), func(t *testing.T) {
			group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode, AllowedProtocols: []protocol.ProtocolID{chat}}
			stale := mixedGroupProvider(1, capability.PlatformOpenAI, model, group.ID)
			stale.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
			stale.Record.Credentials["base_url"] = "https://relay.example/v1"
			current := mixedGroupProvider(1, capability.PlatformOpenAI, model, group.ID)
			current.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
			snap := &openAISnapshotCacheStub{snapshotProviders: []*gatewayadapter.ExecutionProvider{&stale}, providersByID: map[int64]*gatewayadapter.ExecutionProvider{1: &stale}}
			svc := NewCompatible(CompatibleDependencies{Reads: Reads{
				Providers: &mixedGroupProviders{values: []gatewayadapter.ExecutionProvider{current}},
				Snapshot:  schedulerredis.NewSnapshotReader(schedulercore.NewSnapshotService(snap, nil, nil, nil, nil)),
			}}, DefaultOptions())
			ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), chat)
			plan := gatewayadapter.NewRoutePlanner(nil).PlanRoute(ctx, group, &group.ID, model)
			ctx = requeststate.WithChatFunctionTools(requeststate.WithRoutePlan(ctx, plan))
			result, _, err := svc.SelectProviderWithSchedulerForCapability(ctx, &group.ID, "", "", model, nil, egress.OpenAIUpstreamTransportAny, providercore.OpenAIEndpointCapabilityTextGeneration, false, false)
			require.Nil(t, result)
			require.Equal(t, modelinput.NativeChatFunctionToolsUnsupported, apperror.Reason(err))
		})
	}
}

// TestMixedGroupImageCandidateUsesFinalMappedModel maps an image alias through
// a wildcard provider scope. A text target is rejected and an image-generation
// target passes, protecting final-model checks during image selection.
func TestMixedGroupImageCandidateUsesFinalMappedModel(t *testing.T) {
	selector := NewCompatible(CompatibleDependencies{}, DefaultOptions())
	value := mixedGroupProvider(1, capability.PlatformOpenAI, "*", 91)
	value.Record.Credentials["model_mapping"] = map[string]any{"image-alias": "gpt-test"}
	ctx := requeststate.WithImageIntent(routing.WithModelAttributes(context.Background(), &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}), protocol.ImageIntent{Explicit: true})
	require.Equal(t, "MODEL_CAPABILITY_UNKNOWN", selector.candidateEligibilityReason(ctx, &value, "", "image-alias", false, ""))
	value.Record.Credentials["model_mapping"] = map[string]any{"image-alias": "gpt-image-1"}
	require.Empty(t, selector.candidateEligibilityReason(ctx, &value, "", "image-alias", false, ""))
}

// TestImageCandidateProtocolOverride declares image output on one upstream protocol.
// Candidate filtering must apply the same override as the resolved forwarding route,
// while leaving the shared candidate's route unset.
func TestImageCandidateProtocolOverride(t *testing.T) {
	selector := NewCompatible(CompatibleDependencies{}, DefaultOptions())
	value := mixedGroupProvider(1, capability.PlatformOpenAI, "canvas", 91)
	value.Record.Credentials["upstream_protocols"] = []string{"openai_images_generations"}
	image := []string{"image"}
	svc := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}, Repo: candidateAttributeRepo{config: &routing.ModelAttributeConfig{Status: "active", Rules: []routing.ModelAttributeRule{{Models: []string{"canvas"}, Match: &routing.ModelAttributeMatch{UpstreamProtocol: "openai_images_generations"}, Attributes: modelcatalog.Attributes{OutputModalities: &image}}}}}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), &routing.Group{ID: 91, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}}), protocol.ProtocolImagesGenerations)
	ctx = routing.WithModelAttributes(ctx, svc)
	ctx = requeststate.WithImageIntent(ctx, protocol.ImageIntent{Explicit: true})
	routed, err := gatewayadapter.ProviderForProtocolAttempt(ctx, &value)
	require.NoError(t, err)
	attrs, err := gatewayadapter.ResolveModelAttributes(ctx, routed, "canvas", nil)
	require.NoError(t, err)
	require.NoError(t, routing.RequireImageOutput(attrs.Attributes))
	t.Logf("resolved route protocol=%q", routed.Route.Protocol())
	require.Empty(t, selector.candidateEligibilityReason(ctx, &value, "", "canvas", false, ""), "The candidate must use the same protocol-qualified override as forwarding")
}

// TestImageToolSelectionChecksEveryProvider gives the preferred provider no
// declaration and another provider a protocol-scoped image override. Both
// scheduler modes choose the valid provider and return typed errors when none qualify.
func TestImageToolSelectionChecksEveryProvider(t *testing.T) {
	for _, kind := range []string{"compatible", "generic"} {
		for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
			for _, source := range []protocol.ProtocolID{protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket} {
				t.Run(kind+"/"+string(mode)+"/"+string(source), func(t *testing.T) {
					group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode, AllowedProtocols: []protocol.ProtocolID{source}}
					first := mixedGroupProvider(1, capability.PlatformOpenAI, "driver", 91)
					second := mixedGroupProvider(2, capability.PlatformOpenAI, "driver", 91)
					second.Record.Type = capability.ProviderTypeOAuth
					for _, v := range []*gatewayadapter.ExecutionProvider{&first, &second} {
						v.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(source)}
					}
					first.Record.Priority = 0
					second.Record.Priority = 10
					repo := &mixedGroupProviders{values: []gatewayadapter.ExecutionProvider{first, second}}
					image := []string{"image"}
					attrs := &candidateAttributeRepo{config: &routing.ModelAttributeConfig{Status: "active", Rules: []routing.ModelAttributeRule{{Models: []string{"canvas"}, Match: &routing.ModelAttributeMatch{ProviderType: "oauth", UpstreamProtocol: string(source)}, Attributes: modelcatalog.Attributes{OutputModalities: &image}}}}}
					service := &routing.ModelAttributeService{Repo: attrs, Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
					base := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), group), source)
					selectModel := func(ctx context.Context) (*gatewayadapter.SelectionResult, error) {
						if kind == "generic" {
							return NewGeneric(GenericDependencies{Reads: Reads{Providers: repo}}, DefaultOptions()).SelectProviderWithLoadAwareness(ctx, &group.ID, "", "driver", nil)
						}
						selection, _, err := NewCompatible(CompatibleDependencies{Reads: Reads{Providers: repo}}, DefaultOptions()).SelectProviderWithSchedulerForCapability(ctx, &group.ID, "", "", "driver", nil, egress.OpenAIUpstreamTransportHTTPSSE, providercore.OpenAIEndpointCapabilityResponses, false, false)
						return selection, err
					}
					ctx := gatewayimage.WithResponsesImageSelection(routing.WithModelAttributes(base, service), []byte(`{"tools":[{"type":"image_generation","model":"canvas"}]}`), false)
					selected, err := selectModel(ctx)
					require.NoError(t, err)
					require.NotNil(t, selected)
					require.Equal(t, int64(2), selected.Provider.Record.ID)
					if selected.ReleaseFunc != nil {
						selected.ReleaseFunc()
					}
					// A new request observes the edited profile, while the first context keeps
					// its snapshot for any further attempts belonging to that request.
					attrs.config.Rules = nil
					ctx = gatewayimage.WithResponsesImageSelection(routing.WithModelAttributes(base, service), []byte(`{"tools":[{"type":"image_generation","model":"canvas"}]}`), false)
					_, err = selectModel(ctx)
					require.Equal(t, "MODEL_CAPABILITY_UNKNOWN", apperror.Reason(err))
					text := []string{"text"}
					attrs.config.Rules = []routing.ModelAttributeRule{{Models: []string{"canvas"}, Attributes: modelcatalog.Attributes{OutputModalities: &text}}}
					ctx = gatewayimage.WithResponsesImageSelection(routing.WithModelAttributes(base, service), []byte(`{"tools":[{"type":"image_generation","model":"canvas"}]}`), false)
					_, err = selectModel(ctx)
					require.Equal(t, "MODEL_CAPABILITY_UNSUPPORTED", apperror.Reason(err))
					attrs.failure = errors.New("profile read unavailable")
					ctx = gatewayimage.WithResponsesImageSelection(routing.WithModelAttributes(base, service), []byte(`{"tools":[{"type":"image_generation","model":"canvas"}]}`), false)
					_, err = selectModel(ctx)
					require.Equal(t, "MODEL_ATTRIBUTES_UNAVAILABLE", apperror.Reason(err))
				})
			}
		}
	}
}

// TestImageToolCandidateStripping compares provider stripping with client and
// group overrides. Only tools retained by forwarding require declared image
// output, so removing an unknown tool keeps its text route selectable.
func TestImageToolCandidateStripping(t *testing.T) {
	for _, tc := range []struct {
		name        string // selection scenario label
		codex       bool   // client uses Codex preparation
		groupPolicy string // group image policy setting
		want        string // expected capability rejection reason
	}{
		{"codex strips", true, "", ""},
		{"ordinary caller", false, "", "MODEL_CAPABILITY_UNKNOWN"},
		{"group blocks", false, "block", ""},
		{"group allows", true, "enabled", "MODEL_CAPABILITY_UNKNOWN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := mixedGroupProvider(1, capability.PlatformOpenAI, "gpt-5.4", 91)
			value.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(protocol.ProtocolOpenAIResponses)}
			value.Record.Extra = map[string]any{providercore.CodexImageGenerationExplicitToolPolicyKey: providercore.CodexImagePolicyStrip}
			group := &routing.Group{ID: 91, ResponsesImagePolicy: tc.groupPolicy}
			ctx := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), group), protocol.ProtocolOpenAIResponses)
			ctx = routing.WithModelAttributes(ctx, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
			ctx = gatewayimage.WithResponsesImageSelection(ctx, []byte(`{"tools":[{"type":"image_generation","model":"unknown-canvas"}]}`), tc.codex)
			require.Equal(t, tc.want, candidateOutputEligibility(ctx, &value, "gpt-5.4"))
		})
	}
}

// TestImageToolSelectionUsesConvertedDefault declares a custom image-only model
// and disables the hosted default. Managed Responses conversion supplies the
// custom model to its unspecified tool, so candidate admission must accept it.
func TestImageToolSelectionUsesConvertedDefault(t *testing.T) {
	image, empty := []string{"image"}, []string{}
	attrs := &candidateAttributeRepo{config: &routing.ModelAttributeConfig{Status: "active", Rules: []routing.ModelAttributeRule{
		{Models: []string{"canvas"}, Attributes: modelcatalog.Attributes{OutputModalities: &image}},
		{Models: []string{"gpt-image-2"}, Attributes: modelcatalog.Attributes{OutputModalities: &empty}},
	}}}
	service := &routing.ModelAttributeService{Repo: attrs, Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
	value := mixedGroupProvider(1, capability.PlatformOpenAI, "canvas", 91)
	value.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(protocol.ProtocolOpenAIResponses)}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), &routing.Group{ID: 91}), protocol.ProtocolOpenAIResponses)
	ctx = routing.WithModelAttributes(ctx, service)
	ctx = gatewayimage.WithResponsesImageSelection(ctx, []byte(`{"tools":[{"type":"image_generation"}]}`), false)
	require.Empty(t, candidateOutputEligibility(ctx, &value, "canvas"))
	require.Equal(t, []string{""}, gatewayimage.ResponsesImageSelectionFromContext(ctx).Models)
}

// TestGIFCandidateUsesProviderSwitch checks native and Responses GIF requirements.
// Disabled providers are rejected independently of model support; a new request
// sees an enabled switch while a streaming-only native endpoint remains ineligible.
func TestGIFCandidateUsesProviderSwitch(t *testing.T) {
	value := mixedGroupProvider(1, capability.PlatformOpenAI, "*", 91)
	value.Record.Type = capability.ProviderTypeAPIKey
	value.Record.Extra = map[string]any{"images_gif_enabled": false}
	group := &routing.Group{ID: 91, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolOpenAIResponses}}
	base := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), group), protocol.ProtocolImagesGenerations)
	ctx := requeststate.WithImageIntent(routing.WithModelAttributes(base, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}), protocol.ImageIntent{Explicit: true, GIF: true})
	require.Equal(t, "IMAGE_GIF_UNSUPPORTED", candidateOutputEligibility(ctx, &value, "gpt-image-2.6-flare"))
	value.Record.Extra["images_gif_enabled"] = true
	require.Empty(t, candidateOutputEligibility(ctx, &value, "gpt-image-2.6-flare"))
	value.Record.Credentials["images_generations_mode"] = "streaming"
	require.Equal(t, "IMAGE_GIF_UNSUPPORTED", candidateOutputEligibility(ctx, &value, "gpt-image-2.6-flare"))
	value.Record.Type = capability.ProviderTypeOAuth
	require.Empty(t, candidateOutputEligibility(ctx, &value, "gpt-image-2.6-flare"))
}

// TestNativeResponsesSelection verifies both schedulers skip Chat and a native
// route mapped to an incompatible model for media and persistent reasoning.
// Exhaustion must report a local capability error even when the group permits Chat.
func TestNativeResponsesSelection(t *testing.T) {
	const model = "gpt-6.3-astra"
	const responses = protocol.ProtocolOpenAIResponses
	const chat = protocol.ProtocolOpenAIChatCompletions
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		group := &routing.Group{
			ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode,
			AllowedProtocols:  []protocol.ProtocolID{responses},
			ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{responses: {chat}},
		}
		base := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), responses)
		base = requeststate.WithRoutePlan(base, gatewayadapter.NewRoutePlanner(nil).PlanRoute(base, group, &group.ID, model))
		fallback := mixedGroupProvider(1, capability.PlatformOpenAI, model, group.ID)
		fallback.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
		native := mixedGroupProvider(2, capability.PlatformOpenAI, model, group.ID)
		native.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(responses)}
		mapped := mixedGroupProvider(3, capability.PlatformOpenAI, "gpt-5.4", group.ID)
		mapped.Record.Credentials["model_mapping"] = map[string]any{model: "gpt-5.4"}
		mapped.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(responses)}
		mapped.Record.Credentials["base_url"] = "https://api.openai.com"
		for _, requirements := range []openai.ResponsesFeatures{{Audio: true}, {Video: true}, {Persistent: true}} {
			ctx := requeststate.WithResponsesFeatures(base, requirements)
			for _, candidates := range [][]gatewayadapter.ExecutionProvider{{fallback}, {mapped}, {fallback, mapped, native}} {
				selector := NewCompatible(CompatibleDependencies{Reads: Reads{Providers: &mixedGroupProviders{values: candidates}}}, DefaultOptions())
				result, _, err := selector.SelectProviderWithSchedulerForCapability(
					ctx, &group.ID, "", "", model, nil, egress.OpenAIUpstreamTransportAny,
					providercore.OpenAIEndpointCapabilityTextGeneration, false, false,
				)
				if len(candidates) == 1 {
					require.Equal(t, "MODEL_CAPABILITY_UNSUPPORTED", apperror.Reason(err), "%s %v", mode, err)
					continue
				}
				require.NoError(t, err)
				require.Equal(t, int64(2), result.Provider.Record.ID)
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
			}
		}
	}
}

// TestAstraLiteEligibility distinguishes a hosted clock from the Codex
// client namespace. OAuth Lite still accepts ordinary audio and client-managed
// Persistent turns when an API key handles hosted tools.
func TestAstraLiteEligibility(t *testing.T) {
	provider := mixedGroupProvider(1, capability.PlatformOpenAI, "gpt-6.3-astra", 91)
	provider.Record.Type = capability.ProviderTypeOAuth
	for _, features := range []openai.ResponsesFeatures{
		{Lite: true, HostedClock: true, Persistent: true}, {Lite: true, Video: true},
	} {
		ctx := requeststate.WithResponsesFeatures(t.Context(), features)
		require.Equal(t, "MODEL_CAPABILITY_UNSUPPORTED", candidateOutputEligibility(ctx, &provider, "gpt-6.3-astra"))
	}
	ctx := requeststate.WithResponsesFeatures(t.Context(), openai.ResponsesFeatures{Lite: true, Persistent: true, Audio: true})
	require.Empty(t, candidateOutputEligibility(ctx, &provider, "gpt-6.3-astra"))
}

// TestNativeResponsesRelayAttributes checks a custom upstream with an opaque
// model identifier. Missing attributes let the relay decide, while explicit
// negative declarations must block unsupported media before dispatch.
func TestNativeResponsesRelayAttributes(t *testing.T) {
	target := mixedGroupProvider(1, capability.PlatformOpenAI, "custom", 91)
	route := modelrules.Resolution{Target: modelrules.Target{
		Model: "custom", Platform: "openai", ProviderType: "apikey", BaseURL: "https://relay.example/v1",
	}}
	ctx := requeststate.WithResponsesFeatures(t.Context(), openai.ResponsesFeatures{Audio: true})
	require.NoError(t, modelinput.CheckResolvedResponsesFeatures(ctx, &target, route))
	route.Attributes.InputModalities = &[]string{"text", "image"}
	require.Equal(t, "MODEL_CAPABILITY_UNSUPPORTED", apperror.Reason(modelinput.CheckResolvedResponsesFeatures(ctx, &target, route)))
	route.Attributes.InputModalities = &[]string{"text", "audio"}
	require.NoError(t, modelinput.CheckResolvedResponsesFeatures(ctx, &target, route))
}

// TestChatFunctionToolSelectionHonorsResolvedToolCallAttributes evaluates
// modelinput.CheckNativeChatFunctionTools with profile rules disabling or conditionally
// gating tool_call on Chat Completions routes, as well as explicit positive
// overrides on first-party GPT-6.2 routes.
func TestChatFunctionToolSelectionHonorsResolvedToolCallAttributes(t *testing.T) {
	const chat = protocol.ProtocolOpenAIChatCompletions
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{chat}}
	yes, no := true, false
	attrs := &candidateAttributeRepo{config: &routing.ModelAttributeConfig{
		Status: "active",
		Rules: []routing.ModelAttributeRule{
			{
				Models:     []string{"no-tools-relay"},
				Attributes: modelcatalog.Attributes{ToolCall: &no},
			},
			{
				Models: []string{"conditional-tools-relay"},
				Attributes: modelcatalog.Attributes{
					ToolCall:               &yes,
					DefaultReasoningEffort: new("high"),
					Conditions: &modelcatalog.ParameterConditions{
						"tool_call": {Efforts: []string{"none"}},
					},
				},
			},
			{
				Models:     []string{"gpt-6.2-astra"},
				Attributes: modelcatalog.Attributes{ToolCall: &yes},
			},
		},
	}}
	service := &routing.ModelAttributeService{Repo: attrs, Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
	base := routing.WithModelAttributes(requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), chat), service)
	functions := requeststate.WithChatFunctionTools(base)

	relay := mixedGroupProvider(1, capability.PlatformOpenAI, "*", group.ID)
	relay.Record.Credentials["base_url"] = "https://relay.example/v1"
	relay.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
	routedRelay, err := gatewayadapter.ProviderForProtocolAttempt(functions, &relay)
	require.NoError(t, err)

	require.Equal(t, modelinput.NativeChatFunctionToolsUnsupported, apperror.Reason(modelinput.CheckNativeChatFunctionTools(functions, routedRelay, "no-tools-relay")))
	require.Equal(t, modelinput.NativeChatFunctionToolsUnsupported, apperror.Reason(modelinput.CheckNativeChatFunctionTools(functions, routedRelay, "conditional-tools-relay")))
	noneEffort := requeststate.WithRoutingReasoningEffort(functions, "none")
	require.NoError(t, modelinput.CheckNativeChatFunctionTools(noneEffort, routedRelay, "conditional-tools-relay"))

	official := mixedGroupProvider(2, capability.PlatformOpenAI, "gpt-6.2-astra", group.ID)
	official.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(chat)}
	routedOfficial, err := gatewayadapter.ProviderForProtocolAttempt(functions, &official)
	require.NoError(t, err)
	require.NoError(t, modelinput.CheckNativeChatFunctionTools(functions, routedOfficial, "gpt-6.2-astra"))
}

// TestImageOperationSelection exercises the real basic and advanced pools and
// verifies that selection and forwarding resolve the same operation.
func TestImageOperationSelection(t *testing.T) {
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		for _, tc := range []struct {
			name     string               // case label
			source   protocol.ProtocolID  // client entry
			intent   protocol.ImageIntent // inferred or explicit constraints
			platform string               // selected platform
			model    string               // final alias target
			want     protocol.ProtocolID  // expected wire protocol
		}{
			{"Gemini generation", protocol.ProtocolImagesGenerations, protocol.ImageIntent{Explicit: true}, "gemini", "gemini-3-pro-image-preview", protocol.ProtocolGeminiGenerateContent},
			{"Gemini edit", protocol.ProtocolImagesEdits, protocol.ImageIntent{Explicit: true, Edit: true, References: 1}, "gemini", "gemini-3-pro-image-preview", protocol.ProtocolGeminiGenerateContent},
			{"OpenAI generation", protocol.ProtocolGeminiGenerateContent, protocol.ImageIntent{Explicit: true}, "openai", "gpt-image-2", protocol.ProtocolImagesGenerations},
			{"OpenAI inferred edit", protocol.ProtocolGeminiGenerateContent, protocol.ImageIntent{Infer: true, Edit: true, References: 1}, "openai", "gpt-image-2", protocol.ProtocolImagesEdits},
			{"ordinary image understanding", protocol.ProtocolGeminiGenerateContent, protocol.ImageIntent{Infer: true, Edit: true, References: 1}, "openai", "gpt-5.4", protocol.ProtocolOpenAIResponses},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode, AllowedProtocols: []protocol.ProtocolID{tc.source}}
				candidate := mixedGroupProvider(1, tc.platform, tc.model, 91)
				candidate.Record.Credentials["model_mapping"] = map[string]any{"alias": tc.model}
				candidate.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(tc.want)}
				repo := &mixedGroupProviders{values: []gatewayadapter.ExecutionProvider{candidate}}
				ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), tc.source)
				ctx = requeststate.WithImageIntent(ctx, tc.intent)
				ctx = requeststate.WithRoutePlan(ctx, gatewayadapter.NewRoutePlanner(nil).PlanRoute(ctx, group, &group.ID, "alias"))
				ctx = routing.WithModelAttributes(ctx, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
				var selected *gatewayadapter.SelectionResult
				var err error
				if tc.source == protocol.ProtocolGeminiGenerateContent {
					selected, err = NewGeneric(GenericDependencies{Reads: Reads{Providers: repo}}, DefaultOptions()).SelectProviderWithLoadAwareness(ctx, &group.ID, "", "alias", nil)
				} else {
					selected, _, err = NewCompatible(CompatibleDependencies{Reads: Reads{Providers: repo}}, DefaultOptions()).SelectProviderWithSchedulerForImages(ctx, &group.ID, "", "alias", nil)
				}
				require.NoError(t, err)
				require.NotNil(t, selected)
				if selected.ReleaseFunc != nil {
					defer selected.ReleaseFunc()
				}
				target, err := gatewayadapter.ProviderForProtocolAttempt(ctx, selected.Provider)
				require.NoError(t, err)
				require.Equal(t, tc.want, target.Route.Protocol())
				require.Equal(t, tc.want != protocol.ProtocolOpenAIResponses, gatewayadapter.IsImageAttempt(ctx, target))
			})
		}
	}
}

// TestImageOperationExhaustion preserves local failure diagnostics for hard
// constraints when a mixed pool has only one cross-protocol route.
func TestImageOperationExhaustion(t *testing.T) {
	for _, mode := range []accessview.GroupSchedulerType{accessview.GroupSchedulerTypeBasic, accessview.GroupSchedulerTypeAdvanced} {
		for _, source := range []protocol.ProtocolID{protocol.ProtocolImagesEdits, protocol.ProtocolGeminiGenerateContent} {
			t.Run(string(mode)+"/"+string(source), func(t *testing.T) {
				group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, SchedulerType: mode, AllowedProtocols: []protocol.ProtocolID{source}}
				platform, model := "gemini", "gemini-3-pro-image-preview"
				if source == protocol.ProtocolGeminiGenerateContent {
					platform, model = "openai", "gpt-image-2"
				}
				candidate := mixedGroupProvider(1, platform, model, 91)
				repo := &mixedGroupProviders{values: []gatewayadapter.ExecutionProvider{candidate}}
				for _, intent := range []protocol.ImageIntent{{Remote: true}, {Mask: true}, {GIF: true}, {Count: 2}, {Preview: true}} {
					intent.Explicit = true
					intent.Edit = true
					ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), source)
					ctx = requeststate.WithImageIntent(ctx, intent)
					ctx = requeststate.WithRoutePlan(ctx, gatewayadapter.NewRoutePlanner(nil).PlanRoute(ctx, group, &group.ID, model))
					ctx = routing.WithModelAttributes(ctx, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
					var err error
					if source == protocol.ProtocolGeminiGenerateContent {
						_, err = NewGeneric(GenericDependencies{Reads: Reads{Providers: repo}}, DefaultOptions()).SelectProviderWithLoadAwareness(ctx, &group.ID, "", model, nil)
					} else {
						_, _, err = NewCompatible(CompatibleDependencies{Reads: Reads{Providers: repo}}, DefaultOptions()).SelectProviderWithSchedulerForImages(ctx, &group.ID, "", model, nil)
					}
					require.Equal(t, "MODEL_CAPABILITY_UNSUPPORTED", apperror.Reason(err), "%+v %v", intent, err)
				}
			})
		}
	}
}

// TestGeminiImageInferenceUsesQualifiedTarget exercises the model after
// provider mapping with an image-output declaration scoped to Images.
func TestGeminiImageInferenceUsesQualifiedTarget(t *testing.T) {
	source, images := protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesGenerations
	group := &routing.Group{ID: 91, Hydrated: true, Status: routing.StatusActive, AllowedProtocols: []protocol.ProtocolID{source}}
	value := mixedGroupProvider(1, capability.PlatformOpenAI, "canvas", group.ID)
	value.Record.Credentials["model_mapping"] = map[string]any{"alias": "canvas"}
	value.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{string(images), string(protocol.ProtocolOpenAIResponses)}
	repo := candidateAttributeRepo{config: &routing.ModelAttributeConfig{Status: "active", Rules: []routing.ModelAttributeRule{{
		Models: []string{"canvas"}, Match: &routing.ModelAttributeMatch{UpstreamProtocol: string(images)},
		Attributes: modelcatalog.Attributes{OutputModalities: new([]string{"image"})},
	}}}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(t.Context(), group), source)
	ctx = requeststate.WithRoutePlan(ctx, gatewayadapter.NewRoutePlanner(nil).PlanRoute(ctx, group, &group.ID, "alias"))
	ctx = routing.WithModelAttributes(ctx, &routing.ModelAttributeService{Repo: repo, Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}})
	infer := requeststate.WithImageIntent(ctx, protocol.ImageIntent{Infer: true})
	require.Empty(t, candidateOutputEligibility(infer, &value, "alias"))
	target, err := gatewayadapter.ProviderForProtocolAttempt(infer, &value)
	require.NoError(t, err)
	require.Equal(t, images, target.Route.Protocol())
	require.True(t, target.Route.Operation().IsImage())
	require.Empty(t, value.Route.Protocol())
	text, err := gatewayadapter.ProviderForProtocolAttempt(ctx, &value)
	require.NoError(t, err)
	require.Equal(t, protocol.ProtocolOpenAIResponses, text.Route.Protocol())
	require.False(t, text.Route.Operation().IsImage())
}
