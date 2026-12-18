package completion

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestVideoSettlementIdentity covers task aliases, repeated polling and
// historical completions that lack an explicit operation ID.
func TestVideoSettlementIdentity(t *testing.T) {
	const key = "grok-video:task"
	require.Empty(t, StableVideoRequestID("  "))
	require.Equal(t, key, StableVideoRequestID(" task "))
	require.Equal(t, key, StableVideoRequestID(" "+key+" "))
	require.Equal(t, key, ResolveBillingKey(RequestIdentity{Local: "poll", Upstream: key}, nil))

	for _, tc := range []struct {
		operation, response, captured string
	}{
		{key, "response", "poll"},
		{" task ", "response", "poll"},
		{"", " task ", "poll"},
		{"", "", key},
	} {
		in := Input{
			RequestID: "diagnostic", BillingKey: tc.captured,
			Result: &Result{RequestID: tc.operation, ResponseID: tc.response, VideoCount: 1},
		}
		require.Equal(t, key, in.SettlementKey(), "%+v", tc)
		require.Equal(t, "diagnostic", in.RequestID)
	}
}
