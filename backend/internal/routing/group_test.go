package routing

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// Nested JSON-like group feature values can contain objects inside arrays and
// arrays inside arrays. The copy case mutates a boolean and a string through
// the returned nested containers, then checks the corresponding source values
// to detect shared storage.

// TestPricingConfigNestedSnapshotIsolation mutates a nested object and array
// returned by GroupRoutingPolicy.Clone. It checks that the source boolean and
// string remain unchanged in this supported JSON-shaped copying case.
func TestPricingConfigNestedSnapshotIsolation(t *testing.T) {
	source := &accessview.GroupRoutingPolicy{FeaturesConfig: map[string]any{"extension": []any{map[string]any{"enabled": true}, []any{"original"}}}}
	copied := source.Clone()
	values, ok := copied.FeaturesConfig["extension"].([]any)
	require.True(t, ok)
	object, ok := values[0].(map[string]any)
	require.True(t, ok)
	array, ok := values[1].([]any)
	require.True(t, ok)
	object["enabled"] = false
	array[0] = "changed"
	originalValues, ok := source.FeaturesConfig["extension"].([]any)
	require.True(t, ok)
	originalObject, ok := originalValues[0].(map[string]any)
	require.True(t, ok)
	originalArray, ok := originalValues[1].([]any)
	require.True(t, ok)
	require.Equal(t, true, originalObject["enabled"])
	require.Equal(t, "original", originalArray[0])
}

// TestGroupGetRoutingProviderIDs_DeterministicLongestPrefix verifies that
// overlapping wildcards resolve deterministically to the longest populated
// prefix regardless of Go map iteration order, while an empty exact entry falls
// through to the longest populated wildcard.
func TestGroupGetRoutingProviderIDs_DeterministicLongestPrefix(t *testing.T) {
	group := &Group{
		ModelRoutingEnabled: true,
		ModelRouting: map[string][]int64{
			"*":       {1},
			"gpt-*":   {2},
			"gpt-4*":  {3, 4},
			"gpt-4o":  {},
			"gpt-4o*": {},
			"claude":  {9},
		},
	}
	for range 100 {
		require.Equal(t, []int64{3, 4}, group.GetRoutingProviderIDs("gpt-4o"))
		require.Equal(t, []int64{2}, group.GetRoutingProviderIDs("gpt-5"))
		require.Equal(t, []int64{1}, group.GetRoutingProviderIDs("gemini-2.5"))
		require.Equal(t, []int64{9}, group.GetRoutingProviderIDs("claude"))
	}
	require.Nil(t, group.GetRoutingProviderIDs(""))
}

// TestNormalizeGroupModelRouting_TrimsKeysDeterministically checks that
// write-side normalization trims whitespace, drops blank keys, and prefers an
// already-trimmed key when untrimmed duplicates collide.
func TestNormalizeGroupModelRouting_TrimsKeysDeterministically(t *testing.T) {
	normalized := normalizeGroupModelRouting(map[string][]int64{
		"   ":       {1},
		" gpt-4* ":  {2},
		"gpt-4*":    {3},
		" claude-*": {4},
	})
	require.Equal(t, map[string][]int64{
		"gpt-4*":   {3},
		"claude-*": {4},
	}, normalized)
}
