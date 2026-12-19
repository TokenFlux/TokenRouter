package provider

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// Threshold reason text carries a source marker alongside readable
// administration details. These cases verify marker recognition, blank and
// partial stored reasons, the system-rule sentinel, and detailed JSON fields
// so decoding older data keeps a usable message and storage deadline.

// TestBuildDetailedProviderSchedulingThresholdReason_IncludesReadableFields
// builds a weekly OpenAI reason at fixed trigger and reset times. It verifies
// source, window, percentages, Unix timestamps, and readable percentage
// comparison in the JSON.
func TestBuildDetailedProviderSchedulingThresholdReason_IncludesReadableFields(t *testing.T) {
	now := time.Unix(1735689600, 0).UTC()
	until := now.Add(5 * time.Hour)

	raw := BuildDetailedProviderSchedulingThresholdReason(ProviderSchedulingThresholdReasonInput{
		Platform:         capability.PlatformOpenAI,
		Window:           "7d",
		ThresholdPercent: 90,
		UsedPercent:      92.5,
		Until:            until,
		Now:              now,
	})

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &payload))
	require.Equal(t, ProviderSchedulingThresholdReasonSource, payload["source"])
	require.Equal(t, capability.PlatformOpenAI, payload["platform"])
	require.Equal(t, "7d", payload["window"])
	require.Equal(t, float64(90), payload["threshold_percent"])
	require.Equal(t, float64(92.5), payload["used_percent"])
	require.Equal(t, float64(until.Unix()), payload["until_unix"])
	require.Equal(t, float64(now.Unix()), payload["triggered_at_unix"])
	require.Contains(t, payload["error_message"], "openai scheduling threshold reached")
	require.Contains(t, payload["error_message"], "92.5% used >= 90%")
}
