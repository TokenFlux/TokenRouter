package httpapi

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// reasoning_effort_policy_test.go verifies that group-level policy, request
// attribution and provider selection use the intended model and effort stages.

// TestPrepareTextRoute checks omitted controls, mapped names and a fallback
// group with a different ceiling against the original client payload.
func TestPrepareTextRoute(t *testing.T) {
	group := &routing.Group{MaxReasoningEffort: "medium", MaxReasoningEffortOverLimit: "deny", ReasoningEffortMappings: []accessview.ReasoningEffortMapping{
		{Model: "coding", From: "high", To: "medium"}, {Model: "coding", From: "medium", To: "high"}, {Model: "coding", From: "none", To: "low"},
	}}
	plan := routing.Plan(routing.PlanInput{RequestedModel: "customer", GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "coding"}})
	for _, tc := range []struct{ raw, want string }{{"high", "medium"}, {"none", "low"}, {"", ""}} {
		raw := []byte(`{"model":"customer"}`)
		if tc.raw != "" {
			raw = []byte(`{"model":"customer","reasoning":{"effort":"` + tc.raw + `"}}`)
		}
		ctx, route, body, err := PrepareTextRoute(t.Context(), group, plan, protocol.ProtocolOpenAIResponses, raw)
		require.NoError(t, err)
		require.Equal(t, tc.want, route.ReasoningEffort())
		require.Equal(t, tc.want, requeststate.RoutingReasoningEffortFromContext(ctx))
		require.Equal(t, tc.want, gjson.GetBytes(body, "reasoning.effort").String())
		if tc.raw == "" {
			require.Nil(t, requeststate.RequestedReasoningEffortFromContext(ctx))
			continue
		}
		require.Equal(t, tc.raw, *requeststate.RequestedReasoningEffortFromContext(ctx))
		next := &routing.Group{MaxReasoningEffort: "low", MaxReasoningEffortOverLimit: "deny"}
		_, _, _, err = PrepareTextRoute(ctx, next, plan, protocol.ProtocolOpenAIResponses, raw)
		if tc.raw == "high" {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
		}
	}
	raw := []byte(`{"model":"customer","reasoning":{"effort":"medium"}}`)
	ctx, _, _, err := PrepareTextRoute(t.Context(), group, plan, protocol.ProtocolOpenAIResponses, raw)
	require.Error(t, err)
	require.Equal(t, "medium", *requeststate.RequestedReasoningEffortFromContext(ctx))
}
