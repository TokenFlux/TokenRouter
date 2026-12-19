package ir

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResponseJSONRoundTrip marshals a buffered Response with stop-sequence
// finish metadata and token usage counters. It checks deterministic JSON
// round-trip preservation across all response envelope fields.
func TestResponseJSONRoundTrip(t *testing.T) {
	write5m := int64(120)
	resp := Response{
		ID:        "resp_01",
		Model:     "gpt-5",
		CreatedAt: 1760000000,
		Parts: []Part{
			{Kind: PartText, Text: "Completed answer."},
		},
		Finish: Finish{
			Reason:       FinishStopSequence,
			StopSequence: "END",
		},
		Usage: &Usage{
			Input:        300,
			CacheRead:    100,
			CacheWrite:   120,
			CacheWrite5m: &write5m,
			Output:       80,
		},
		ServiceTier: "priority",
	}

	data, err := json.Marshal(resp, json.Deterministic(true))
	require.NoError(t, err)

	var got Response
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, resp, got)
}

// TestFinishReasonIsValid checks FinishReason.IsValid on all canonical and
// unknown reasons.
func TestFinishReasonIsValid(t *testing.T) {
	for _, valid := range []FinishReason{
		FinishStop, FinishLength, FinishToolCalls, FinishContentFilter,
		FinishStopSequence, FinishPause, FinishError, FinishOther,
	} {
		require.True(t, valid.IsValid(), "expected %q to be valid", valid)
	}
	require.False(t, FinishReason("").IsValid())
	require.False(t, FinishReason("unknown_reason").IsValid())
}
