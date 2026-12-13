package ws

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResponseChainBranchesAndEviction follows two continuation branches from a
// Codex Persistent activation and verifies FIFO eviction once capacity fills.
// Each branch must retain its own pre-policy and post-policy labels, while
// evicted IDs lose local ownership without disturbing newer continuations.
func TestResponseChainBranchesAndEviction(t *testing.T) {
	chain := NewResponseChain(true)
	chain.limit = 3

	start := []byte(`{"reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"disabled"}}]}`)
	chain.Record("resp_1", start, new("persistent"))
	require.True(t, chain.Owns("resp_1"))

	delta := []byte(`{"previous_response_id":"resp_1","reasoning":{"effort":"low"},"input":[{"role":"user","content":"continue"}]}`)
	chain.Record("resp_2", delta, chain.RequestedReasoningEffort(delta, true))

	branch := []byte(`{"previous_response_id":"resp_1","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"medium"}}]}`)
	chain.Record("resp_3", branch, new("high"))

	follow := []byte(`{"previous_response_id":"resp_3","reasoning":{"effort":"low"}}`)
	require.Equal(t, new("high"), chain.RequestedReasoningEffort(follow, true))
	require.Equal(t, new("medium"), chain.ReasoningEffort(follow, true))
	require.Equal(t, "medium", chain.RoutingEffort(follow, true))

	next := []byte(`{"previous_response_id":"resp_2","reasoning":{"effort":"low"}}`)
	features, err := chain.Inspect(next)
	require.NoError(t, err)
	require.True(t, features.Persistent)
	require.True(t, features.InheritedEffort)
	require.True(t, features.Codex)

	_, bgErr := chain.Inspect([]byte(`{"previous_response_id":"resp_2","background":"true","reasoning":{"effort":"low"}}`))
	require.ErrorContains(t, bgErr, "background mode")

	// Recording a fourth response must evict resp_1 while keeping resp_2 and resp_3.
	chain.Record(fmt.Sprintf("resp_%d", 4), follow, chain.RequestedReasoningEffort(follow, true))
	require.False(t, chain.Owns("resp_1"))
	require.True(t, chain.Owns("resp_2"))
	require.True(t, chain.Owns("resp_3"))
	require.True(t, chain.Owns("resp_4"))
}
