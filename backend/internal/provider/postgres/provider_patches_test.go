package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"

	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// provider_patches_test.go checks Extra key scheduler propagation (delegated
// to provider's three-state SchedulerSyncMode policy) and the usage-monitor
// platform SQL predicate.

// TestMetaOnlySnapshotsEnqueueSchedulerOutbox verifies that Extra keys marked
// IncludeInSchedulerMeta=true (including Grok billing, Qoder quota, Codex
// windows, and cn_usage_monitor_snapshot) are classified as MetaOnly and
// enqueue durable scheduler outbox updates rather than being skipped.
func TestMetaOnlySnapshotsEnqueueSchedulerOutbox(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"grok_billing_snapshot",
		"qoder_quota_snapshot",
		"qoder_quota_updated_at",
		"codex_5h_used_percent",
		"codex_usage_updated_at",
		"session_window_utilization",
		acctcore.UsageMonitorSnapshotExtraKey,
	} {
		require.Equalf(t, acctcore.SchedulerSyncMetaOnly, acctcore.LookupExtraSchedulerSyncMode(key), "key=%s", key)
		require.NotEqualf(t, acctcore.SchedulerSyncNone, acctcore.LookupExtraSchedulerSyncMode(key), "key=%s", key)
		require.NotEqualf(t, acctcore.SchedulerSyncNone, acctcore.SchedulerSyncModeForExtraUpdates(map[string]any{key: "v"}), "key=%s", key)
	}
}

// TestDisplayOnlyKeysRemainSchedulerNeutral verifies that keys absent from
// slim scheduler metadata (such as codex_reset_credit_* and
// ollama_cloud_usage_*) remain SchedulerSyncNone and skip outbox insertion.
func TestDisplayOnlyKeysRemainSchedulerNeutral(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"codex_reset_credit_snapshot",
		acctcore.OllamaCloudUsageSnapshotExtraKey,
	} {
		require.Equalf(t, acctcore.SchedulerSyncNone, acctcore.LookupExtraSchedulerSyncMode(key), "key=%s", key)
		require.Equalf(t, acctcore.SchedulerSyncNone, acctcore.SchedulerSyncModeForExtraUpdates(map[string]any{key: map[string]any{}}), "key=%s", key)
	}
}

// TestShouldEnqueueSchedulerOutboxForExtraUpdates_BucketKeysAreRelevant checks
// that compaction and text-route configuration keys remain SchedulerSyncBucket.
func TestShouldEnqueueSchedulerOutboxForExtraUpdates_BucketKeysAreRelevant(t *testing.T) {
	t.Parallel()

	for _, key := range []string{
		"openai_compact_mode",
		"openai_native_compaction_v2_mode",
		"openai_text_route_mode",
		"unknown_custom_key",
	} {
		require.Equalf(t, acctcore.SchedulerSyncBucket, acctcore.LookupExtraSchedulerSyncMode(key), "key=%s", key)
		require.NotEqualf(t, acctcore.SchedulerSyncNone, acctcore.SchedulerSyncModeForExtraUpdates(map[string]any{key: "v"}), "key=%s", key)
	}
}

// TestUsageMonitorPlatformsSQLPredicateCoversRegisteredPlatforms compares the
// generated SQL platform predicate against acctcore.UsageMonitorPlatforms.
func TestUsageMonitorPlatformsSQLPredicateCoversRegisteredPlatforms(t *testing.T) {
	t.Parallel()

	predicate := usageMonitorPlatformsSQLPredicate()
	require.Equal(t, "platform IN ('kimi', 'zhipu', 'deepseek', 'minimax')", predicate)
	for _, platform := range acctcore.UsageMonitorPlatforms() {
		require.Contains(t, predicate, "'"+platform+"'")
	}
}

// TestStripDeprecatedAndProxyScopedExtraKeysSQLIncludesAllCanonicalKeys verifies
// that the shared proxy cleanup SQL strips every retired Extra key and both
// Ollama Cloud and cn_usage_monitor_snapshot.
func TestStripDeprecatedAndProxyScopedExtraKeysSQLIncludesAllCanonicalKeys(t *testing.T) {
	t.Parallel()

	expr := stripDeprecatedAndProxyScopedExtraKeysSQL("COALESCE(extra, '{}'::jsonb)")
	for _, key := range acctcore.DeprecatedExtraKeys {
		require.Contains(t, expr, "'"+key+"'")
	}
	require.Contains(t, expr, "'"+acctcore.OllamaCloudUsageSnapshotExtraKey+"'")
	require.Contains(t, expr, "'"+acctcore.UsageMonitorSnapshotExtraKey+"'")
}
