package provider

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFieldPolicyExcludesSecretsOtherThanAPIKeyFromSchedulerMetadata inspects
// every registered credential policy. Only api_key may combine secret redaction
// with scheduler metadata inclusion, keeping OAuth, session, password, and
// cloud signing tokens out of slim cache payloads.
func TestFieldPolicyExcludesSecretsOtherThanAPIKeyFromSchedulerMetadata(t *testing.T) {
	seen := make(map[string]CredentialFieldPolicy, len(credentialFieldPolicyEntries))
	for _, entry := range credentialFieldPolicyEntries {
		seen[entry.key] = entry.policy
		if entry.policy.Secret && entry.key != "api_key" {
			require.Falsef(t, entry.policy.IncludeInSchedulerMeta, "secret credential %q must never enter scheduler metadata", entry.key)
		}
		if entry.policy.EphemeralLoginInput {
			require.Truef(t, entry.policy.Secret, "ephemeral login credential %q must also be marked secret", entry.key)
		}
	}
	require.Len(t, credentialFieldPolicyEntries, len(seen), "credential policy entries must not contain duplicate keys")

	apiKeyPolicy, ok := seen["api_key"]
	require.True(t, ok)
	require.True(t, apiKeyPolicy.Secret)
	require.True(t, apiKeyPolicy.IncludeInSchedulerMeta)
}

// TestFieldPolicyExtraUniquenessAndManagedIsolation verifies unique Extra
// registrations and checks that RestoreManagedConfigurationExtra clones nested
// maps instead of aliasing the current provider record.
func TestFieldPolicyExtraUniquenessAndManagedIsolation(t *testing.T) {
	require.Len(t, extraFieldPolicyEntries, len(extraFieldPolicies), "extra policy entries must not contain duplicate keys")

	privacyPolicy, ok := extraFieldPolicies["privacy_mode"]
	require.True(t, ok)
	require.False(t, privacyPolicy.ManagedConfiguration)
	require.True(t, privacyPolicy.IncludeInSchedulerMeta)

	current := map[string]any{
		"model_rate_limits": map[string]any{
			"AICredits": map[string]any{"rate_limit_reset_at": "2026-12-01T00:00:00Z"},
		},
		"quota_used": float64(12),
	}
	dst := map[string]any{
		"quota_limit":          float64(50),
		"grok_observed_models": []any{"stale"},
	}
	RestoreManagedConfigurationExtra(dst, current)
	require.Equal(t, float64(12), dst["quota_used"])
	require.NotContains(t, dst, "grok_observed_models")

	// Mutating the restored map must not alter the source record's nested container.
	dstLimits, ok := dst["model_rate_limits"].(map[string]any)
	require.True(t, ok)
	delete(dstLimits, "AICredits")
	srcLimits, ok := current["model_rate_limits"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, srcLimits, "AICredits")
}

// TestFieldPolicyIncludesEffortModelMappingInSchedulerMeta verifies that
// effort_model_mapping and its wire-stripping flag are nonsecret scheduler
// metadata keys retained by FilterSchedulerCredentials.
func TestFieldPolicyIncludesEffortModelMappingInSchedulerMeta(t *testing.T) {
	filtered := FilterSchedulerCredentials(map[string]any{
		"api_key":                       "secret",
		"refresh_token":                 "hidden",
		EffortModelMappingCredentialKey: map[string]any{"claude-opus-5-5": map[string]any{"high": "claude-opus-5-5-high"}},
		EffortModelMappingStripEffortCredentialKey: true,
	})
	require.Contains(t, filtered, EffortModelMappingCredentialKey)
	require.Contains(t, filtered, EffortModelMappingStripEffortCredentialKey)
	require.NotContains(t, filtered, "refresh_token")
}

// TestFieldPolicySchedulerSyncAndManagedDiscardInvariants verifies that every
// Extra key included in slim scheduler metadata requires durable sync (never
// SchedulerSyncNone), that ManagedConfiguration keys are discarded from
// external admin patches by default, and that DeprecatedExtraKeys aligns with
// DiscardDeprecatedExtra.
func TestFieldPolicySchedulerSyncAndManagedDiscardInvariants(t *testing.T) {
	t.Parallel()

	for key, policy := range extraFieldPolicies {
		if policy.IncludeInSchedulerMeta {
			require.NotEqualf(t, SchedulerSyncNone, policy.SchedulerSync,
				"scheduler metadata key %q must be MetaOnly or Bucket, never None", key)
		}
		if policy.ManagedConfiguration {
			patch := map[string]any{key: "forged", "custom_keep": true}
			DiscardManagedConfigurationExtra(patch)
			require.NotContainsf(t, patch, key, "managed key %q must be discarded from external admin input", key)
			require.Equal(t, true, patch["custom_keep"])
		}
	}

	// Spot-check three-state classification and prefix fallbacks.
	require.Equal(t, SchedulerSyncNone, LookupExtraSchedulerSyncMode("ollama_cloud_usage_snapshot"))
	require.Equal(t, SchedulerSyncNone, LookupExtraSchedulerSyncMode("codex_reset_credit_snapshot"))
	require.Equal(t, SchedulerSyncMetaOnly, LookupExtraSchedulerSyncMode("codex_5h_used_percent"))
	require.Equal(t, SchedulerSyncMetaOnly, LookupExtraSchedulerSyncMode("grok_billing_snapshot"))
	require.Equal(t, SchedulerSyncMetaOnly, LookupExtraSchedulerSyncMode(UsageMonitorSnapshotExtraKey))
	require.Equal(t, SchedulerSyncBucket, LookupExtraSchedulerSyncMode("openai_compact_mode"))
	require.Equal(t, SchedulerSyncBucket, LookupExtraSchedulerSyncMode("unknown_future_flag"))
	require.Equal(t, SchedulerSyncBucket, LookupExtraSchedulerSyncMode(""))
	require.Equal(t, SchedulerSyncNone, SchedulerSyncModeForExtraUpdates(nil))
	require.Equal(t, SchedulerSyncMetaOnly, SchedulerSyncModeForExtraUpdates(map[string]any{
		"codex_reset_credit_snapshot": map[string]any{},
		"codex_5h_used_percent":       50,
	}))
	require.Equal(t, SchedulerSyncBucket, SchedulerSyncModeForExtraUpdates(map[string]any{
		"codex_5h_used_percent": 50,
		"privacy_mode":          "blocked",
	}))

	// Verify DeprecatedExtraKeys is stripped by DiscardDeprecatedExtra and registered.
	sample := make(map[string]any, len(DeprecatedExtraKeys))
	for _, key := range DeprecatedExtraKeys {
		sample[key] = true
		p, ok := extraFieldPolicies[key]
		require.Truef(t, ok, "deprecated key %q should be registered in extraFieldPolicies", key)
		require.Truef(t, p.DiscardOnDuplicate, "deprecated key %q should have DiscardOnDuplicate", key)
	}
	DiscardDeprecatedExtra(sample)
	require.Empty(t, sample)
}
