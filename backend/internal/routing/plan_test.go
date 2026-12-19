package routing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// Retained group plans isolate client policy from later administrative edits
// while provider attempts use current snapshots. These cases check copied
// protocol settings and fixed model-stage values, then compare an attempt's
// one-hop mapping with a freshly captured provider mapping.

// TestRoutePlanCandidateRecalculationAndIsolation mutates group conversion
// settings and a returned admission slice after planning. The existing plan
// must retain its route, while a newly built plan observes the updated
// conversion target.
func TestRoutePlanCandidateRecalculationAndIsolation(t *testing.T) {
	group := &Group{
		ID: 7, SchedulerType: accessview.GroupSchedulerTypeAdvanced,
		AllowedProtocols:  []protocol.ProtocolID{protocol.ProtocolAnthropicMessages},
		ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolAnthropicMessages: {protocol.ProtocolOpenAIResponses}},
	}
	plan := Plan(PlanInput{Group: group, ClientProtocol: protocol.ProtocolAnthropicMessages})
	responses := provider.ProviderSnapshot{ID: 1, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}}
	chat := provider.ProviderSnapshot{ID: 2, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions}}
	first, ok := plan.ResolveCandidate(responses)
	require.True(t, ok)
	require.Equal(t, int64(1), first.ProviderID)
	require.Equal(t, protocol.ProtocolOpenAIResponses, first.UpstreamProtocol)
	_, ok = plan.ResolveCandidate(chat)
	require.False(t, ok)
	group.ProtocolFallbacks[protocol.ProtocolAnthropicMessages][0] = protocol.ProtocolOpenAIChatCompletions
	again, ok := plan.ResolveCandidate(responses)
	require.True(t, ok)
	require.Equal(t, first, again)
	fresh := Plan(PlanInput{Group: group, ClientProtocol: protocol.ProtocolAnthropicMessages})
	second, ok := fresh.ResolveCandidate(chat)
	require.True(t, ok)
	require.Equal(t, int64(2), second.ProviderID)
	require.Equal(t, protocol.ProtocolOpenAIChatCompletions, second.UpstreamProtocol)
	require.Equal(t, int64(7), plan.GroupID())
}

// TestRoutePlanModelChainAndAttemptSnapshots changes input group IDs and model
// mappings after snapshot creation. Retained plan identities must stay fixed,
// and each candidate copy must use one provider mapping from its supplied
// snapshot.
func TestRoutePlanModelChainAndAttemptSnapshots(t *testing.T) {
	groupID := int64(7)
	mapping := GroupMappingResult{MappedModel: "group-model", PricingConfigID: 9, Mapped: true, BillingModelSource: "requested", RestrictModels: true, RestrictionModelSource: BillingModelSourceUpstream, ClientModel: "prefix/client-model", APIKeyRedirected: true}
	plan := Plan(PlanInput{GroupID: &groupID, RequestedModel: "key-model", GroupMapping: mapping, ClientProtocol: protocol.ProtocolOpenAIResponses})
	groupID = 8
	require.Equal(t, int64(7), plan.GroupID())
	require.Equal(t, mapping, plan.Mapping())
	require.Equal(t, "prefix/client-model", plan.Models().ClientModel)
	require.Equal(t, "key-model", plan.Models().RequestedModel)
	rules := map[string]string{"group-model": "upstream-one", "upstream-one": "must-not-recurse"}
	snapshot := provider.ProviderSnapshot{ID: 1, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}, ModelPolicy: provider.NewModelRoutingSnapshotWithEffort(rules, nil)}
	rules["group-model"] = "upstream-two"
	first, ok := plan.ResolveCandidate(snapshot)
	require.True(t, ok)
	require.True(t, first.ModelMappingMatched)
	require.Equal(t, "upstream-one", first.Models.ProviderMappedModel)
	require.True(t, first.Models.RestrictModels)
	require.Equal(t, BillingModelSourceUpstream, first.Models.RestrictionModelSource)
	require.Empty(t, plan.Models().ProviderMappedModel)
	snapshot.ModelPolicy = provider.NewModelRoutingSnapshotWithEffort(rules, nil)
	second, ok := plan.ResolveCandidate(snapshot)
	require.True(t, ok)
	require.True(t, second.ModelMappingMatched)
	require.Equal(t, "upstream-two", second.Models.ProviderMappedModel)
}

// TestOpenCodeCandidateResolvesMappedModelProtocol supplies aliases and distinct
// native encodings for one model across service modes. Unknown models, disabled
// targets, and prohibited conversions cannot enter the candidate pool.
func TestOpenCodeCandidateResolvesMappedModelProtocol(t *testing.T) {
	record := &provider.Record{ID: 7, Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "test", "model_mapping": map[string]any{"alias": "minimax-m3", "minimax-m3": "unknown-second-hop"}}}
	plan := Plan(PlanInput{RequestedModel: "alias", ClientProtocol: protocol.ProtocolOpenAIChatCompletions})
	candidate, ok := plan.ResolveCandidate(record.RoutingSnapshot())
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolOpenAIChatCompletions, candidate.UpstreamProtocol)
	require.Equal(t, "minimax-m3", candidate.Models.ProviderMappedModel)
	record.Credentials["provider_mode"] = provider.ProviderModeGo
	candidate, ok = plan.ResolveCandidate(record.RoutingSnapshot())
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolAnthropicMessages, candidate.UpstreamProtocol)
	blocked := Plan(PlanInput{RequestedModel: "alias", ClientProtocol: protocol.ProtocolOpenAIChatCompletions, Group: &Group{ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions: {}}}})
	_, ok = blocked.ResolveCandidate(record.RoutingSnapshot())
	require.False(t, ok)
	record.Credentials[provider.UpstreamProtocolsKey] = []string{}
	_, ok = plan.ResolveCandidate(record.RoutingSnapshot())
	require.False(t, ok)
	record.Credentials[provider.UpstreamProtocolsKey] = []string{string(protocol.ProtocolAnthropicMessages)}
	unknown := Plan(PlanInput{RequestedModel: "unknown", ClientProtocol: protocol.ProtocolAnthropicMessages})
	_, ok = unknown.ResolveCandidate(record.RoutingSnapshot())
	require.False(t, ok)
}
