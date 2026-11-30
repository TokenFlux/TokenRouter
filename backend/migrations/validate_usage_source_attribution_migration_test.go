package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestValidateUsageSourceAttributionMigration inspects
// 322_validate_usage_source_attribution.sql to protect transactional validation
// of usage_logs_source_attribution_check without explicit transaction control.
func TestValidateUsageSourceAttributionMigration(t *testing.T) {
	content, err := FS.ReadFile("322_validate_usage_source_attribution.sql")
	require.NoError(t, err)

	var statements []string
	for line := range strings.SplitSeq(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		statements = append(statements, trimmed)
	}
	sql := strings.Join(statements, " ")
	require.Equal(t, "ALTER TABLE usage_logs VALIDATE CONSTRAINT usage_logs_source_attribution_check;", sql)
	require.NotContains(t, strings.ToUpper(sql), "BEGIN")
	require.NotContains(t, strings.ToUpper(sql), "COMMIT")
}
