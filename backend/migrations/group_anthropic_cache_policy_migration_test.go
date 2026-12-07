package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// group_anthropic_cache_policy_migration_test.go verifies the SQL schema and
// data-cleanup contract of migration 333 directly from the embedded migration
// filesystem. The checks run without a live database so group column defaults,
// constraints, and retired-key deletions stay protected in unit tests.

// TestGroupAnthropicCachePolicyMigration reads 333_group_anthropic_cache_policy.sql
// from the embedded migration filesystem. It checks the three new group
// Anthropic cache policy columns, their check constraints, deletion of retired
// global cache settings, and removal of provider-level cache TTL override keys
// from JSONB extra.
func TestGroupAnthropicCachePolicyMigration(t *testing.T) {
	content, err := FS.ReadFile("333_group_anthropic_cache_policy.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS anthropic_cache_breakpoint_policy VARCHAR(24) NOT NULL DEFAULT 'passthrough'")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS anthropic_cache_breakpoint_mode VARCHAR(16) NOT NULL DEFAULT 'explicit'")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS anthropic_cache_ttl_policy VARCHAR(20) NOT NULL DEFAULT 'follow_request'")
	require.Contains(t, sql, "groups_anthropic_cache_breakpoint_policy_check")
	require.Contains(t, sql, "CHECK (anthropic_cache_breakpoint_policy IN ('passthrough', 'converted_only', 'inject_if_missing', 'rewrite'))")
	require.Contains(t, sql, "groups_anthropic_cache_breakpoint_mode_check")
	require.Contains(t, sql, "CHECK (anthropic_cache_breakpoint_mode IN ('explicit', 'top_level'))")
	require.Contains(t, sql, "groups_anthropic_cache_ttl_policy_check")
	require.Contains(t, sql, "CHECK (anthropic_cache_ttl_policy IN ('follow_request', '5m', '1h'))")
	require.Contains(t, sql, "DELETE FROM settings")
	require.Contains(t, sql, "'enable_anthropic_cache_ttl_1h_injection', 'rewrite_message_cache_control'")
	require.Contains(t, sql, "extra - 'cache_ttl_override_enabled' - 'cache_ttl_override_target'")
}
