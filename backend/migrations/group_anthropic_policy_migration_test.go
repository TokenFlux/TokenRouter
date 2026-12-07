package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// group_anthropic_policy_migration_test.go verifies the SQL contract of
// migration 331 directly from the embedded migration filesystem without a
// live database connection.

// TestGroupAnthropicPolicyMigration inspects 331_group_anthropic_policy_remove_global_tier_policies.sql
// to verify the new group Anthropic policy defaults, check constraints, and
// deletion of retired global policy setting rows. This guards existing groups
// against unintended default drift during upgrades.
func TestGroupAnthropicPolicyMigration(t *testing.T) {
	content, err := FS.ReadFile("331_group_anthropic_policy_remove_global_tier_policies.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS anthropic_fast_policy VARCHAR(20) NOT NULL DEFAULT 'filter'")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS anthropic_context_1m_policy VARCHAR(20) NOT NULL DEFAULT 'pass'")
	require.Contains(t, sql, "groups_anthropic_fast_policy_check")
	require.Contains(t, sql, "CHECK (anthropic_fast_policy IN ('follow_request', 'force_fast', 'filter', 'block'))")
	require.Contains(t, sql, "groups_anthropic_context_1m_policy_check")
	require.Contains(t, sql, "CHECK (anthropic_context_1m_policy IN ('pass', 'filter', 'block'))")
	require.Contains(t, sql, "DELETE FROM settings")
	require.Contains(t, sql, "'openai_fast_policy_settings', 'beta_policy_settings'")
}
