package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// group_claude_code_allowed_clients_migration_test.go verifies the SQL column
// addition and default allowlist of migration 337 from the embedded migration
// filesystem. Checking the embedded DDL in unit tests ensures existing
// claude_code_only groups inherit all five official surfaces without requiring
// a live PostgreSQL instance.

// TestGroupClaudeCodeAllowedClientsMigration reads 337_group_claude_code_allowed_clients.sql
// from the embedded migration filesystem. It verifies the idempotent JSONB
// column definition, full five-surface default array, and column documentation.
func TestGroupClaudeCodeAllowedClientsMigration(t *testing.T) {
	content, err := FS.ReadFile("337_group_claude_code_allowed_clients.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, `ADD COLUMN IF NOT EXISTS claude_code_allowed_clients JSONB NOT NULL DEFAULT '["cli","desktop","vscode","sdk","other"]'::jsonb`)
	require.Contains(t, sql, "COMMENT ON COLUMN groups.claude_code_allowed_clients IS")
}
