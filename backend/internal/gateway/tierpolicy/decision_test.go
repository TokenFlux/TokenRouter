package tierpolicy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestDecisionPreservesLazyPolicyOrder records key and price callback order
// for group restrictions and key overrides. It protects early termination when
// group policy disables or rejects a requested tier before reading key policy.
func TestDecisionPreservesLazyPolicyOrder(t *testing.T) {
	for _, tc := range []struct {
		// name labels the subtest, group supplies its group policy, key its API Key
		// policy, and original its request tier.
		name, group, key, original string
		allowedTiers               []string // optional group allowed accelerated tiers
		disallowedAction           string   // optional group disallowed-tier action
		want                       []string // expected policy callback sequence
	}{
		{name: "分组关闭", group: "force_off", key: "force_on", want: nil},
		{name: "分组拒绝Ultrafast不读Key", original: "ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "block", key: "force_on", want: nil},
		{name: "分组过滤Ultrafast不读Key", original: "ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "filter", key: "force_on", want: nil},
		{name: "分组降级Ultrafast后读Key", original: "ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "downgrade", key: "follow_request", want: []string{"key"}},
		{name: "分组降级Ultrafast后Key强制Ultrafast不重复查价", original: "ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "downgrade", key: "force_ultrafast", want: []string{"key"}},
		{name: "Key开启Fast查价", key: "force_on", want: []string{"key", "price:priority"}},
		{name: "Key开启Ultrafast查价", key: "force_ultrafast", want: []string{"key", "price:ultrafast"}},
		{name: "Key开启Ultrafast被分组降级", key: "force_ultrafast", allowedTiers: []string{"priority"}, disallowedAction: "downgrade", want: []string{"key", "price:ultrafast"}},
		{name: "Key关闭不查价", key: "force_off", original: "priority", want: []string{"key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			input := DecisionInput{
				Model: "gpt-5.5",
				Group: routing.GroupOpenAIFastSettings{
					Policy:           tc.group,
					AllowedTiers:     tc.allowedTiers,
					DisallowedAction: tc.disallowedAction,
				},
				OpenAI:    true,
				KeyPolicy: func() string { calls = append(calls, "key"); return tc.key },
				CanForceTier: func(tier string) bool {
					calls = append(calls, "price:"+tier)
					return true
				},
			}
			Resolve(input, tc.original, tc.original != "")
			require.Equal(t, tc.want, calls)
		})
	}
}

// TestResolveGroupAllowedTierRestrictions covers priority-only, ultrafast-only,
// and empty allowed-tier sets across block, downgrade, and filter actions. It
// protects standard pass-through, alias normalization, and key override
// enforcement under group-level OpenAI Fast policy.
func TestResolveGroupAllowedTierRestrictions(t *testing.T) {
	for _, tc := range []struct {
		name             string                          // subtest description
		group            routing.GroupOpenAIFastSettings // configured group Fast settings
		keyPolicy        string                          // authenticated API Key Fast preference
		rawTier          string                          // incoming client service_tier value
		wantTier         string                          // expected selected tier
		wantDelete       bool                            // expected service_tier removal flag
		wantBlockedSubst string                          // expected substring in BlockedError
	}{
		{
			name:             "priority_only_blocks_ultrafast",
			group:            routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "block"},
			rawTier:          "ultrafast",
			wantBlockedSubst: "openai service_tier=ultrafast is not allowed for this group",
		},
		{
			name:     "priority_only_downgrades_ultrafast_to_priority",
			group:    routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "downgrade"},
			rawTier:  "ultrafast",
			wantTier: openai.ServiceTierPriority,
		},
		{
			name:       "priority_only_downgrade_respects_key_force_off",
			group:      routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "downgrade"},
			keyPolicy:  "force_off",
			rawTier:    "ultrafast",
			wantDelete: true,
		},
		{
			name:       "priority_only_filters_ultrafast_to_standard",
			group:      routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "filter"},
			rawTier:    "ultrafast",
			wantDelete: true,
		},
		{
			name:     "priority_only_allows_fast_alias",
			group:    routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "block"},
			rawTier:  "fast",
			wantTier: openai.ServiceTierPriority,
		},
		{
			name:     "empty_allowed_tiers_keeps_default_untouched",
			group:    routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{}, DisallowedAction: "block"},
			rawTier:  "default",
			wantTier: "default",
		},
		{
			name:             "ultrafast_only_blocks_fast_alias",
			group:            routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"ultrafast"}, DisallowedAction: "block"},
			rawTier:          "fast",
			wantBlockedSubst: "openai service_tier=priority is not allowed for this group",
		},
		{
			name:       "ultrafast_only_downgrades_priority_to_standard",
			group:      routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"ultrafast"}, DisallowedAction: "downgrade"},
			rawTier:    "priority",
			wantDelete: true,
		},
		{
			name:             "key_force_ultrafast_blocked_when_group_disallows_ultrafast",
			group:            routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyForcePriority, AllowedTiers: []string{"priority"}, DisallowedAction: "block"},
			keyPolicy:        "force_ultrafast",
			wantBlockedSubst: "openai service_tier=ultrafast is not allowed for this group",
		},
		{
			name:      "key_force_ultrafast_downgraded_to_priority",
			group:     routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "downgrade"},
			keyPolicy: "force_ultrafast",
			wantTier:  openai.ServiceTierPriority,
		},
		{
			name:      "key_force_ultrafast_filtered_without_incoming_field_keeps_body_unchanged",
			group:     routing.GroupOpenAIFastSettings{Policy: routing.GroupOpenAIFastPolicyFollowRequest, AllowedTiers: []string{"priority"}, DisallowedAction: "filter"},
			keyPolicy: "force_ultrafast",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decision := Resolve(DecisionInput{
				Model:  "gpt-5.6-sol",
				Group:  tc.group,
				OpenAI: true,
				KeyPolicy: func() string {
					return tc.keyPolicy
				},
				CanForceTier: func(string) bool {
					return true
				},
			}, tc.rawTier, tc.rawTier != "")
			if tc.wantBlockedSubst != "" {
				require.NotNil(t, decision.Blocked)
				require.Contains(t, decision.Blocked.Message, tc.wantBlockedSubst)
				return
			}
			require.Nil(t, decision.Blocked)
			require.Equal(t, tc.wantDelete, decision.DeleteField)
			require.Equal(t, tc.wantTier, decision.Tier)
		})
	}
}

// TestEmptyBodyDoesNotReadFastPolicy supplies nil body and callbacks to
// ApplyBody. Empty input must return nil successfully before any policy read
// can occur.
func TestEmptyBodyDoesNotReadFastPolicy(t *testing.T) {
	result, err := ApplyBody(nil, DecisionInput{})
	require.NoError(t, err)
	require.Nil(t, result)
}
