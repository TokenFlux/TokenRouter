package ir

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestEventJSONVariants round-trips every canonical EventKind through JSON v2.
// It verifies that start metadata, part indices, deltas, usage snapshots,
// terminal finishes, and stream errors preserve their values without leaking
// unrelated union branches.
func TestEventJSONVariants(t *testing.T) {
	events := []Event{
		{
			Kind: EventResponseStart,
			Response: &ResponseMeta{
				ID:          "msg_1",
				Model:       "claude-sonnet-4-5",
				CreatedAt:   1760000100,
				ServiceTier: "standard",
			},
		},
		{
			Kind:  EventPartStart,
			Index: 0,
			Part:  &Part{Kind: PartText},
		},
		{
			Kind:  EventPartDelta,
			Index: 0,
			Delta: &Delta{Text: "hello"},
		},
		{
			Kind:  EventPartEnd,
			Index: 0,
			Part:  &Part{Kind: PartText, Text: "hello"},
		},
		{
			Kind:  EventUsage,
			Usage: &Usage{Input: 10, Output: 5},
		},
		{
			Kind:        EventResponseEnd,
			Finish:      &Finish{Reason: FinishStop},
			ServiceTier: "priority",
		},
		{
			Kind: EventError,
			Err: &StreamError{
				Type:    "overloaded_error",
				Code:    "overloaded",
				Message: "upstream overloaded",
				Status:  529,
			},
		},
	}

	raw, err := json.Marshal(events, json.Deterministic(true))
	require.NoError(t, err)

	var decoded []Event
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, events, decoded)
}
