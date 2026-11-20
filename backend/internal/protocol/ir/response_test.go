package ir

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResponseAndUsageJSONRoundTrip marshals a Response with explicit zero and
// positive TTL cache-write pointers alongside nil TTL pointers. It checks that
// nil TTL buckets are omitted while non-nil buckets and finish metadata survive
// round-trip decoding.
func TestResponseAndUsageJSONRoundTrip(t *testing.T) {
	zero := int64(0)
	write5m := int64(120)
	write30m := int64(45)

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
			Input:         300,
			CacheRead:     100,
			CacheWrite:    165,
			CacheWrite5m:  &write5m,
			CacheWrite30m: &write30m,
			CacheWrite1h:  &zero,
			Output:        80,
			Reasoning:     30,
			Speed:         "fast",
		},
		ServiceTier: "priority",
	}

	data, err := json.Marshal(resp, json.Deterministic(true))
	require.NoError(t, err)
	require.Contains(t, string(data), `"cache_write_1h":0`)
	require.NotContains(t, string(data), `"cache_write_12h"`)

	var got Response
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, resp, got)
}
