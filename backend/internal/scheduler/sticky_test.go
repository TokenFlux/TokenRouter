package scheduler

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// TestDefaultOpenAIProviderScheduler_ShouldEscapeStickyProvider_ThresholdBoundary
// supplies a TTFT sample exactly at its threshold and evolves error feedback
// through successes and failures. It checks that equality remains accepted and
// verifies the expected EWMA values after the additional failures.
func TestDefaultOpenAIProviderScheduler_ShouldEscapeStickyProvider_ThresholdBoundary(t *testing.T) {
	stats := NewRuntimeStats(time.Now)
	providerID := int64(21501)
	ttft := 15000
	stats.Report(providerID, true, &ttft)
	stats.Report(providerID, false, nil)
	stats.Report(providerID, true, nil)
	reason, errorRate, observedTTFT, shouldEscape := ShouldEscapeStickyModelsAt(stats, providerID, policy.StickyEscapeConfig{
		Enabled:   true,
		TtftMs:    15000,
		ErrorRate: 0.5,
	}, stats.nowTime())
	require.False(t, shouldEscape)
	require.Empty(t, reason)
	require.InDelta(t, 0.16, errorRate, 1e-9)
	require.InDelta(t, 15000, observedTTFT, 1e-9)

	for range 4 {
		stats.Report(providerID, false, nil)
	}
	reason, errorRate, _, shouldEscape = ShouldEscapeStickyModelsAt(stats, providerID, policy.StickyEscapeConfig{
		Enabled:   true,
		TtftMs:    15000,
		ErrorRate: 1,
	}, stats.nowTime())
	require.False(t, shouldEscape)
	require.Empty(t, reason)
	reason, errorRate, observedTTFT, shouldEscape = ShouldEscapeStickyModelsAt(stats, providerID, policy.StickyEscapeConfig{
		Enabled:   true,
		TtftMs:    15000,
		ErrorRate: errorRate,
	}, stats.nowTime())
	require.False(t, shouldEscape)
	require.Empty(t, reason)
	require.InDelta(t, 0.655936, errorRate, 1e-9)
	require.InDelta(t, 15000, observedTTFT, 1e-9)
}

// TestShouldEscapeStickyAt_ConsecutiveFailuresAndStaleTTFT reproduces a bound
// provider experiencing consecutive upstream errors under low EWMA alpha and a
// later stale latency spike. It verifies that two consecutive failures trigger
// immediate health escape while aged TTFT observations stop escaping once
// freshness decays below 0.25.
func TestShouldEscapeStickyAt_ConsecutiveFailuresAndStaleTTFT(t *testing.T) {
	now := time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC)
	stats := NewRuntimeStats(func() time.Time { return now })
	providerID := int64(21502)
	lowAlpha := policy.FeedbackConfig{ErrorRateAlpha: 0.05, TtftAlpha: 0.2}

	stats.ReportForModel(providerID, "gpt-5.4", false, nil, lowAlpha)
	stats.ReportForModel(providerID, "gpt-5.4", false, nil, lowAlpha)

	reason, errorRate, _, shouldEscape := ShouldEscapeStickyModelsAt(stats, providerID, policy.StickyEscapeConfig{
		Enabled:             true,
		TtftMs:              15000,
		ErrorRate:           0.25,
		ConsecutiveFailures: 2,
	}, now, "gpt-5.4")
	require.True(t, shouldEscape)
	require.Equal(t, "consecutive_failures", reason)
	require.True(t, IsHealthStickyEscapeReason(reason))
	require.Less(t, errorRate, 0.25)

	slowTTFT := 22000
	stats.ReportForModel(providerID, "gpt-5.4", true, &slowTTFT, lowAlpha)
	reason, _, observedTTFT, shouldEscape := ShouldEscapeStickyModelsAt(stats, providerID, policy.StickyEscapeConfig{
		Enabled:   true,
		TtftMs:    15000,
		ErrorRate: 0.5,
	}, now, "unmapped-alias", "gpt-5.4")
	require.True(t, shouldEscape)
	require.Equal(t, "ttft", reason)
	require.False(t, IsHealthStickyEscapeReason(reason))
	require.InDelta(t, 22000, observedTTFT, 1e-9)

	// After 25 idle minutes, TTFT freshness drops below 0.25 so stale slowness
	// no longer forces permanent sticky escape.
	reason, _, _, shouldEscape = ShouldEscapeStickyModelsAt(stats, providerID, policy.StickyEscapeConfig{
		Enabled:   true,
		TtftMs:    15000,
		ErrorRate: 0.5,
	}, now.Add(25*time.Minute), "gpt-5.4")
	require.False(t, shouldEscape)
	require.Empty(t, reason)
}
