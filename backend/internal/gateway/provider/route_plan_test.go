package provider

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestGroupMappingChainIncludesAPIKeyRedirectAndDeduplicatesStages combines a
// Key redirect with group and upstream names. Usage fields retain the
// requested and group names, while repeated stages appear once in the model
// chain.
func TestGroupMappingChainIncludesAPIKeyRedirectAndDeduplicatesStages(t *testing.T) {
	ctx := modeltrace.WithContext(
		context.Background(),
		modeltrace.NewAPIKeyModelRedirectTrace("codex-auto-review", "codex-auto-review", "gpt-5.6-luna"),
	)
	mapping := modeltrace.WithGroupRedirect(routing.GroupMappingResult{
		MappedModel:        "gpt-5.6-luna-channel",
		Mapped:             true,
		BillingModelSource: routing.BillingModelSourceGroupMapped,
	}, ctx, "gpt-5.6-luna")

	fields := mapping.ToUsageFields("gpt-5.6-luna", "gpt-5.6-luna-upstream")
	require.Equal(t, "gpt-5.6-luna", fields.OriginalModel)
	require.Equal(t, "gpt-5.6-luna-channel", fields.GroupMappedModel)
	require.Equal(t, "codex-auto-review→gpt-5.6-luna→gpt-5.6-luna-channel→gpt-5.6-luna-upstream", fields.ModelMappingChain)

	// Record only the first occurrence of each model in the mapping chain.
	require.Equal(t, "codex-auto-review→gpt-5.6-luna→gpt-5.6-luna-channel", mapping.BuildModelMappingChain("gpt-5.6-luna", "codex-auto-review"))
	require.Equal(t, []string{"gpt-5.6-luna", "gpt-5.6-luna-channel"}, mustAPIKeyResponseModels(t, ctx))
}

// TestRoutePlannerWithoutGroupDoesNotReadConfiguration invokes a planner with
// no group and an otherwise unusable policy repository. The returned mapping
// keeps the requested model and the route has a zero group ID.
func TestRoutePlannerWithoutGroupDoesNotReadConfiguration(t *testing.T) {
	planner := NewRoutePlanner(routing.NewPricingConfigService(nil, nil))
	plan := planner.PlanRoute(context.Background(), nil, nil, "request-model")
	require.Equal(t, routing.GroupMappingResult{MappedModel: "request-model"}, plan.Mapping())
	require.Zero(t, plan.GroupID())
}

// TestProtocolRouteNativeFirstAndExplicitFallback selects Messages before an
// allowed Responses conversion for a relay with both protocols. Removing
// native support selects the configured conversion, while an unrelated Chat
// candidate and a native-only group policy are rejected.
func TestProtocolRouteNativeFirstAndExplicitFallback(t *testing.T) {
	provider := &ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformDeepseek, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{providercore.UpstreamProtocolsKey: []string{"anthropic_messages", "openai_responses"}, "api_base_urls": map[string]any{"anthropic": "https://relay.example/messages", "responses": "https://relay.example/responses"}}}}
	group := &routing.Group{AllowedProtocols: []protocolcore.ProtocolID{protocolcore.ProtocolAnthropicMessages}, ProtocolFallbacks: map[protocolcore.ProtocolID][]protocolcore.ProtocolID{protocolcore.ProtocolAnthropicMessages: {protocolcore.ProtocolOpenAIResponses}}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), group), protocolcore.ProtocolAnthropicMessages)
	selected, err := ProviderForProtocolAttempt(ctx, provider)
	require.NoError(t, err)
	require.Equal(t, providercore.APIProtocolAnthropic, ExecutionProtocolTarget(selected).GetAPIProtocol())
	require.Empty(t, provider.Route.Protocol())
	require.Equal(t, "https://relay.example/messages", ExecutionProtocolTarget(selected).GetAnthropicProtocolBaseURL())
	provider.Record.Credentials[providercore.UpstreamProtocolsKey] = []string{"openai_responses"}
	selected, err = ProviderForProtocolAttempt(ctx, provider)
	require.NoError(t, err)
	require.Equal(t, providercore.APIProtocolResponses, ExecutionProtocolTarget(selected).GetAPIProtocol())
	require.Equal(t, "https://relay.example/responses", ExecutionProtocolTarget(selected).GetTextAPIKeyProtocolBaseURL(providercore.APIProtocolResponses))
	// Conversion targets need not be exposed to clients; each failover candidate supplies its own protocol set.
	require.False(t, group.AllowsClientProtocol(protocolcore.ProtocolOpenAIResponses))
	next := *provider
	next.Record.Credentials = map[string]any{providercore.UpstreamProtocolsKey: []string{"openai_chat_completions"}}
	require.False(t, ExecutionModelPolicy(&next).AllowsProtocol(ctx, ""))
	group.ProtocolFallbacks[protocolcore.ProtocolAnthropicMessages] = []protocolcore.ProtocolID{}
	ctx = requeststate.WithGroup(ctx, group)
	require.False(t, ExecutionModelPolicy(provider).AllowsProtocol(ctx, ""))
}

// TestRoutePlanRebuildsCandidateAndRetainsModelSnapshot creates an attempt
// from a shared provider target and changes its model rules. Candidate state
// stays on the attempt, later mapping reads retain the captured identity,
// and incompatible fresh protocols return an error.
func TestRoutePlanRebuildsCandidateAndRetainsModelSnapshot(t *testing.T) {
	group := &routing.Group{ID: 7, AllowedProtocols: []protocolcore.ProtocolID{protocolcore.ProtocolAnthropicMessages}, ProtocolFallbacks: map[protocolcore.ProtocolID][]protocolcore.ProtocolID{protocolcore.ProtocolAnthropicMessages: {protocolcore.ProtocolOpenAIResponses}}}
	ctx := requeststate.WithClientProtocol(requeststate.WithGroup(context.Background(), group), protocolcore.ProtocolAnthropicMessages)
	mapping := routing.GroupMappingResult{MappedModel: "group-model", Mapped: true, PricingConfigID: 9, BillingModelSource: "requested"}
	plan := RoutePlanForMapping(ctx, group, &group.ID, "key-model", mapping)
	ctx = requeststate.WithRoutePlan(ctx, plan)
	shared := &ExecutionProvider{Record: providercore.Record{LoadLocation: time.LoadLocation, ID: 1, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{providercore.UpstreamProtocolsKey: []string{"openai_responses"}, "model_mapping": map[string]any{"group-model": "first"}}}}
	first, err := ProviderForProtocolAttempt(ctx, shared)
	require.NoError(t, err)
	require.NotSame(t, shared, first)
	_, captured := shared.Route.Candidate()
	require.False(t, captured)
	_, captured = first.Route.Candidate()
	require.True(t, captured)
	require.Equal(t, "first", ExecutionModelPolicy(first).Mapped("group-model"))
	first.Record.Credentials = map[string]any{providercore.UpstreamProtocolsKey: []string{"openai_responses"}, "model_mapping": map[string]any{"group-model": "latest"}}
	require.Equal(t, "first", ExecutionModelPolicy(first).Mapped("group-model"))
	refreshed, err := ProviderForProtocolAttempt(ctx, first)
	require.NoError(t, err)
	require.Equal(t, "latest", ExecutionModelPolicy(refreshed).Mapped("group-model"))
	require.Equal(t, "first", ExecutionModelPolicy(shared).Mapped("group-model"))
	first.Record.Credentials = map[string]any{providercore.UpstreamProtocolsKey: []string{"openai_chat_completions"}}
	_, err = ProviderForProtocolAttempt(ctx, first)
	require.Error(t, err, "已有尝试副本也须复核 fresh 能力")
}

// TestOpenCodeAttemptRetainsFinalModel binds an alias whose target is another
// alias key. Mapping the requested or final spelling again keeps the admitted
// model, so a captured target never takes a second alias hop.
func TestOpenCodeAttemptRetainsFinalModel(t *testing.T) {
	value := &ExecutionProvider{Record: providercore.Record{ID: 7, Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "test", "model_mapping": map[string]any{"a": "minimax-m3", "minimax-m3": "claude-opus-4-7"}}}}
	plan := routing.Plan(routing.PlanInput{RequestedModel: "a", ClientProtocol: protocolcore.ProtocolOpenAIChatCompletions})
	ctx := requeststate.WithRoutePlan(requeststate.WithClientProtocol(context.Background(), protocolcore.ProtocolOpenAIChatCompletions), plan)
	attempt, err := ProviderForProtocolAttempt(ctx, value)
	require.NoError(t, err)
	policy := ExecutionModelPolicy(attempt)
	require.Equal(t, "minimax-m3", policy.UpstreamModel(ctx, "a"))
	require.Equal(t, "minimax-m3", policy.UpstreamModel(ctx, "minimax-m3"))
}

// TestTextPlanIsPrivate verifies that dispatch cannot remap the priced
// route. A new selection must still observe refreshed capabilities.
func TestTextPlanIsPrivate(t *testing.T) {
	ctx := requeststate.WithClientProtocol(t.Context(), protocolcore.ProtocolAnthropicMessages)
	ctx = requeststate.WithRoutePlan(ctx, routing.Plan(routing.PlanInput{ClientProtocol: protocolcore.ProtocolAnthropicMessages, RequestedModel: "example"}))
	original := NewExecutionProvider(&providercore.Record{ID: 12, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{providercore.UpstreamProtocolsKey: []string{"openai_responses"}}})
	bound, err := BindTextAttempt(ctx, original)
	require.NoError(t, err)
	require.NotSame(t, original, bound)
	require.False(t, original.boundTextPlan)
	require.Equal(t, protocolcore.ProtocolOpenAIResponses, bound.Route.Protocol())
	bound.Record.Credentials = map[string]any{providercore.UpstreamProtocolsKey: []string{"openai_chat_completions"}}
	dispatch, err := TextDispatchTarget(ctx, bound)
	require.NoError(t, err)
	require.Same(t, bound, dispatch)
	require.Equal(t, protocolcore.ProtocolOpenAIResponses, dispatch.Route.Protocol())
	next, err := BindTextAttempt(ctx, bound)
	require.NoError(t, err)
	require.Equal(t, protocolcore.ProtocolOpenAIChatCompletions, next.Route.Protocol())
}
