package ws

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestOpenAIWSNextAttemptMessageUsesCurrentTurnPayload supplies distinct first
// and later-turn requests. The selected retry equals the current turn, and
// mutating returned bytes leaves the supplied retry buffer intact.
func TestOpenAIWSNextAttemptMessageUsesCurrentTurnPayload(t *testing.T) {
	firstMessage := []byte(`{"type":"response.create","input":"first"}`)
	currentTurn := []byte(`{"type":"response.create","input":"turn-281"}`)

	next, ok := EntryNextAttemptMessage(firstMessage, currentTurn, true)

	require.True(t, ok)
	require.Equal(t, currentTurn, next)
	next[0] = 'x'
	require.Equal(t, byte('{'), currentTurn[0], "retry payload must be cloned")
}

// TestOpenAIWSNextAttemptMessageRejectsMissingCurrentTurnPayload marks a
// later-turn failure with no replay bytes. Selection returns false and nil,
// preventing the first frame from being reused for that turn.
func TestOpenAIWSNextAttemptMessageRejectsMissingCurrentTurnPayload(t *testing.T) {
	next, ok := EntryNextAttemptMessage([]byte(`{"type":"response.create"}`), nil, true)

	require.False(t, ok)
	require.Nil(t, next)
}

// TestOpenAIWSNextAttemptMessageKeepsInitialMessageForFirstTurnFailover
// supplies an initial request without later-turn replay data. Selection
// succeeds and returns bytes equal to that first request for a replacement
// provider.
func TestOpenAIWSNextAttemptMessageKeepsInitialMessageForFirstTurnFailover(t *testing.T) {
	firstMessage := []byte(`{"type":"response.create","input":"first"}`)

	next, ok := EntryNextAttemptMessage(firstMessage, nil, false)

	require.True(t, ok)
	require.Equal(t, firstMessage, next)
}

// TestEntryCapabilityErrorsDoNotPenalizeProviders wraps local capability failures
// as they leave turn preparation. Neither missing declarations nor configuration
// outages establish an upstream failure for scheduler feedback.
func TestEntryCapabilityErrorsDoNotPenalizeProviders(t *testing.T) {
	for _, reason := range []string{"MODEL_CAPABILITY_UNKNOWN", "MODEL_CAPABILITY_UNSUPPORTED", "MODEL_ATTRIBUTES_UNAVAILABLE"} {
		err := fmt.Errorf("prepare websocket turn: %w", apperror.BadRequest(reason, "capability rejected"))
		require.False(t, EntryShouldReportFailure(err), reason)
		closed := EntryModelAttributeClose(err)
		require.True(t, closed.Present)
		require.Contains(t, closed.Reason, reason)
		if reason == "MODEL_ATTRIBUTES_UNAVAILABLE" {
			require.Equal(t, 1013, closed.Status)
		} else {
			require.Equal(t, 1008, closed.Status)
		}
	}
}

// TestEntryBillingModelHonorsConfiguredSources compares preflight and completed
// WebSocket turns across requested, group-mapped, upstream, and blank billing
// sources. It ensures unmapped group billing ignores provider remapping while
// image-tool turns still keep distinct image billing identities.
func TestEntryBillingModelHonorsConfiguredSources(t *testing.T) {
	tests := []struct {
		name      string                        // billing-source scenario label
		result    *gatewayexecution.Observation // optional completed turn result
		mapping   routing.GroupMappingResult    // group mapping and billing source
		requested string                        // post-redirect requested model
		upstream  string                        // provider-mapped upstream model
		want      string                        // expected selected billing model
	}{
		{
			name:      "preflight unmapped group_mapped ignores provider mapping",
			mapping:   routing.GroupMappingResult{MappedModel: "muse-ember-1.1-free", BillingModelSource: routing.BillingModelSourceGroupMapped},
			requested: "muse-ember-1.1-free",
			upstream:  "meta/muse-ember-1.1:free",
			want:      "muse-ember-1.1-free",
		},
		{
			name:      "preflight mapped group_mapped uses group model",
			mapping:   routing.GroupMappingResult{Mapped: true, MappedModel: "group-model", BillingModelSource: routing.BillingModelSourceGroupMapped},
			requested: "client-alias",
			upstream:  "provider-model",
			want:      "group-model",
		},
		{
			name:      "preflight requested source selects requested model",
			mapping:   routing.GroupMappingResult{Mapped: true, MappedModel: "group-model", BillingModelSource: routing.BillingModelSourceRequested},
			requested: "client-alias",
			upstream:  "provider-model",
			want:      "client-alias",
		},
		{
			name:      "preflight upstream source selects upstream model",
			mapping:   routing.GroupMappingResult{Mapped: true, MappedModel: "group-model", BillingModelSource: routing.BillingModelSourceUpstream},
			requested: "client-alias",
			upstream:  "provider-model",
			want:      "provider-model",
		},
		{
			name:      "preflight blank source keeps upstream fallback",
			mapping:   routing.GroupMappingResult{MappedModel: "codex-auto-review"},
			requested: "codex-auto-review",
			upstream:  "gpt-5.6-luna",
			want:      "gpt-5.6-luna",
		},
		{
			name:      "completed text turn with unmapped group_mapped ignores provider mapping",
			result:    &gatewayexecution.Observation{ModelIdentity: gatewayexecution.ModelIdentity{BillingModel: "meta/muse-ember-1.1:free", UpstreamModel: "meta/muse-ember-1.1:free"}},
			mapping:   routing.GroupMappingResult{MappedModel: "muse-ember-1.1-free", BillingModelSource: routing.BillingModelSourceGroupMapped},
			requested: "muse-ember-1.1-free",
			upstream:  "meta/muse-ember-1.1:free",
			want:      "muse-ember-1.1-free",
		},
		{
			name:      "completed image tool turn keeps distinct image model when group unmapped",
			result:    &gatewayexecution.Observation{ModelIdentity: gatewayexecution.ModelIdentity{BillingModel: "gpt-image-2", UpstreamModel: "gpt-5.6-sol"}, ImageResult: gatewayexecution.ImageResult{ImageCount: 1}},
			mapping:   routing.GroupMappingResult{MappedModel: "gpt-5.6-sol", BillingModelSource: routing.BillingModelSourceGroupMapped},
			requested: "gpt-5.6-sol",
			upstream:  "gpt-5.6-sol",
			want:      "gpt-image-2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, EntryBillingModel(tt.result, tt.mapping, tt.requested, tt.upstream))
		})
	}
}

// TestTurnCompletionEvidence checks partials independently of scheduling success.
func TestTurnCompletionEvidence(t *testing.T) {
	r := &gatewayexecution.Observation{}
	turn := TurnCapture{Result: r, Err: fmt.Errorf("interrupted")}
	require.False(t, turn.canComplete(false))
	r.UsageState = protocol.UsageInvalid
	require.False(t, turn.canComplete(false))
	r.UsageState = protocol.UsageValid
	require.True(t, turn.canComplete(false), "an explicit zero is a receipt")
	require.False(t, turn.canComplete(true))
	r.LocalWarmup = true
	require.False(t, turn.canComplete(false))
	r.LocalWarmup = false
	r.UsageState = protocol.UsageMissing
	r.ImageCount = 1
	require.True(t, turn.canComplete(false))
	r.ImageCount = 0
	r.WebSearchCalls = 1
	require.True(t, turn.canComplete(false))
	r.WebSearchCalls = 0
	turn.Err = nil
	r.UpstreamTerminalEvent = "response.failed"
	require.False(t, turn.canComplete(false))
}
