package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDropUnusedIndexesMigration inspects 321_drop_unused_indexes_notx.sql to
// protect concurrent non-transactional drops of the three verified unused
// indexes while preserving idx_usage_logs_billing_type.
func TestDropUnusedIndexesMigration(t *testing.T) {
	content, err := FS.ReadFile("321_drop_unused_indexes_notx.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "DROP INDEX CONCURRENTLY IF EXISTS idx_ops_system_logs_message_search;")
	require.Contains(t, sql, "DROP INDEX CONCURRENTLY IF EXISTS idx_usage_user_activity_last_used;")
	require.Contains(t, sql, "DROP INDEX CONCURRENTLY IF EXISTS idx_api_keys_last_used_at;")
	require.NotContains(t, strings.ToUpper(sql), "BEGIN")
	require.NotContains(t, strings.ToUpper(sql), "COMMIT")
	require.NotContains(t, sql, "idx_usage_logs_billing_type")
}
