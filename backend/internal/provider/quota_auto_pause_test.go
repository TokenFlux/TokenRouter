package provider

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// quota_auto_pause_test.go verifies OAuth snapshot identity checks, shared
// reset/staleness rules, and per-window precedence for OpenAI quota auto-pause.

func TestEvaluateQuotaAutoPauseForRecord_ChecksOAuthIdentity(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 13, 8, 50, 0, 0, time.UTC)
	settings := QuotaAutoPauseSettings{DefaultThreshold5h: 0.9, DefaultThreshold7d: 0.9}

	require.False(t, func() bool {
		paused, _ := EvaluateQuotaAutoPauseForRecord(nil, settings, now)
		return paused
	}())

	mismatched := &Record{
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeOAuth,
		Credentials: map[string]any{
			"email":              "new@example.com",
			"chatgpt_account_id": "acct-new",
			"workspace_id":       "org-new",
		},
		Extra: map[string]any{
			"email":                  "old@example.com",
			"chatgpt_account_id":     "acct-old",
			"workspace_id":           "org-old",
			"codex_usage_updated_at": now.Add(-time.Minute).Format(time.RFC3339),
			"codex_5h_used_percent":  98.0,
			"codex_5h_reset_at":      now.Add(2 * time.Hour).Format(time.RFC3339),
		},
	}
	paused, decision := EvaluateQuotaAutoPauseForRecord(mismatched, settings, now)
	require.False(t, paused)
	require.Empty(t, decision.Window)

	matching := &Record{
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeOAuth,
		Credentials: map[string]any{
			"email":              "same@example.com",
			"chatgpt_account_id": "acct-same",
		},
		Extra: map[string]any{
			"email":                  "SAME@example.com",
			"chatgpt_account_id":     "acct-same",
			"codex_usage_updated_at": now.Add(-time.Minute).Format(time.RFC3339),
			"codex_5h_used_percent":  95.0,
			"codex_5h_reset_at":      now.Add(2 * time.Hour).Format(time.RFC3339),
		},
	}
	paused, decision = EvaluateQuotaAutoPauseForRecord(matching, settings, now)
	require.True(t, paused)
	require.Equal(t, "5h", decision.Window)
	require.InDelta(t, 0.9, decision.Threshold, 1e-9)
	require.InDelta(t, 0.95, decision.Utilization, 1e-9)
}

func TestEvaluateQuotaAutoPause_RespectsSharedResetAndStaleness(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 13, 12, 0, 0, 0, time.UTC)
	settings := QuotaAutoPauseSettings{DefaultThreshold5h: 0.8, DefaultThreshold7d: 0.8}

	// Elapsed numeric Unix reset on 5h skips 5h and evaluates 7d.
	extra := map[string]any{
		"codex_usage_updated_at":       now.Add(-5 * time.Minute).Format(time.RFC3339),
		"codex_5h_used_percent":        99.0,
		"codex_5h_reset_at":            float64(now.Add(-time.Second).Unix()),
		"codex_7d_used_percent":        85.0,
		"codex_7d_reset_after_seconds": 3600,
	}
	paused, decision := EvaluateQuotaAutoPause(capability.PlatformOpenAI, extra, settings, now)
	require.True(t, paused)
	require.Equal(t, "7d", decision.Window)

	// Elapsed relative reset clears 7d as well.
	extra["codex_7d_reset_after_seconds"] = 60
	paused, _ = EvaluateQuotaAutoPause(capability.PlatformOpenAI, extra, settings, now)
	require.False(t, paused)

	// Stale observation suppresses pause even with future reset.
	stale := map[string]any{
		"codex_usage_updated_at": now.Add(-CodexAutoPauseStaleAfter).Format(time.RFC3339),
		"codex_5h_used_percent":  100.0,
		"codex_5h_reset_at":      now.Add(2 * time.Hour).Format(time.RFC3339),
	}
	paused, _ = EvaluateQuotaAutoPause(capability.PlatformOpenAI, stale, settings, now)
	require.False(t, paused)

	// Explicit disable flag exempts 5h without disabling 7d.
	disabled := map[string]any{
		"auto_pause_5h_disabled": true,
		"codex_5h_used_percent":  100.0,
		"codex_7d_used_percent":  82.0,
	}
	paused, decision = EvaluateQuotaAutoPause(capability.PlatformOpenAI, disabled, settings, now)
	require.True(t, paused)
	require.Equal(t, "7d", decision.Window)
}
