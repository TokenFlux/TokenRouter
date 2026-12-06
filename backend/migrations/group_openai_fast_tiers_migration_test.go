package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestGroupOpenAIFastTiersMigration reads the group Fast tier restriction SQL.
// It checks the priority-only and downgrade defaults, the force_ultrafast
// backfill, the allowed-action check constraint, and column comments.
func TestGroupOpenAIFastTiersMigration(t *testing.T) {
	content, err := FS.ReadFile("329_group_openai_fast_tiers.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, `ADD COLUMN openai_fast_allowed_tiers JSONB NOT NULL DEFAULT '["priority"]'::jsonb`)
	require.Contains(t, sql, `UPDATE groups SET openai_fast_allowed_tiers = '["priority","ultrafast"]'::jsonb WHERE openai_fast_policy = 'force_ultrafast'`)
	require.Contains(t, sql, `ADD COLUMN IF NOT EXISTS openai_fast_disallowed_action VARCHAR(20) NOT NULL DEFAULT 'downgrade'`)
	require.Contains(t, sql, `groups_openai_fast_disallowed_action_check`)
	require.Contains(t, sql, `CHECK (openai_fast_disallowed_action IN ('block', 'downgrade', 'filter'))`)
	require.Contains(t, sql, "COMMENT ON COLUMN groups.openai_fast_allowed_tiers")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.openai_fast_disallowed_action")
}
