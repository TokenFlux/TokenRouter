package dto

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestGroupMapperExposesOpenAIFastOnlyToAdmins serializes a group with forced
// Fast and tier restrictions through user and administrator mappers. User JSON
// omits all administrative Fast policy fields, and administrator JSON exposes
// them while still omitting removed legacy fields.
func TestGroupMapperExposesOpenAIFastOnlyToAdmins(t *testing.T) {
	group := &routing.Group{
		ID: 7, Name: "fast", Status: billing.StatusActive,
		DefaultImageModel:          "configured-image",
		ForceOpenAIFast:            true,
		OpenAIFastAllowedTiers:     []string{routing.GroupOpenAIFastTierPriority},
		OpenAIFastDisallowedAction: routing.GroupOpenAIFastDisallowedActionDowngrade,
	}

	userJSON, err := json.Marshal(GroupFromService(group))
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "default_image_model")
	require.NotContains(t, string(userJSON), "force_openai_fast")
	require.NotContains(t, string(userJSON), "openai_fast_allowed_tiers")
	require.NotContains(t, string(userJSON), "openai_fast_disallowed_action")
	require.NotContains(t, string(userJSON), "free_openai_fast")

	adminJSON, err := json.Marshal(GroupFromServiceAdmin(group))
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"default_image_model":"configured-image"`)
	require.Contains(t, string(adminJSON), `"force_openai_fast":true`)
	require.Contains(t, string(adminJSON), `"openai_fast_allowed_tiers":["priority"]`)
	require.Contains(t, string(adminJSON), `"openai_fast_disallowed_action":"downgrade"`)
	require.NotContains(t, string(adminJSON), `"free_openai_fast"`)
}

// TestGroupRateVisibility checks groups with and without a saved display
// preference. The response conveys the user's visibility rule without exposing
// the routing policy or changing the administrator's editable rate.
func TestGroupRateVisibility(t *testing.T) {
	group := &routing.Group{ID: 7, RateMultiplier: 1.25}
	require.False(t, GroupFromRouting(group).HideRateMultiplier)

	group.RoutingPolicy.FeaturesConfig = map[string]any{"hide_marketplace_rate_multiplier": true}
	body, err := json.Marshal(GroupFromRouting(group, "en"))
	require.NoError(t, err)
	require.Contains(t, string(body), `"hide_rate_multiplier":true`)
	require.NotContains(t, string(body), "routing_policy")
	require.Equal(t, 1.25, GroupFromServiceAdmin(group).RateMultiplier)
}

// GroupFromService clones the routing fixture before producing its user DTO.
// Nil inputs remain nil through the delegated helpers, so tests can use the
// same entry for absent groups.
func GroupFromService(v *routing.Group) *Group {
	return GroupFromRouting(routing.CloneGroup(v))
}

// GroupFromServiceAdmin clones the routing fixture before producing its
// administrator DTO. It uses json.RawMessage for provider details and
// preserves nil input through the delegated cloning and mapping helpers.
func GroupFromServiceAdmin(v *routing.Group) *AdminGroup[json.RawMessage] {
	return AdminGroupFromRouting[json.RawMessage](routing.CloneGroup(v))
}
