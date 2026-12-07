package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// pricing_ultrafast_replace_flex_migration_test.go verifies the SQL contract
// of migration 330 directly from the embedded migration filesystem without a
// live database connection.

// TestPricingUltrafastReplaceFlexMigration inspects 330_pricing_ultrafast_replace_flex.sql
// to verify that flex_multiplier is dropped idempotently and ultrafast_multiplier
// is added with its positive check constraint. This protects upgrades from
// both renamed and freshly created pricing tables.
func TestPricingUltrafastReplaceFlexMigration(t *testing.T) {
	content, err := FS.ReadFile("330_pricing_ultrafast_replace_flex.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, "DROP CONSTRAINT IF EXISTS channel_model_pricing_flex_multiplier_positive")
	require.Contains(t, sql, "DROP CONSTRAINT IF EXISTS pricing_config_model_pricing_flex_multiplier_positive")
	require.Contains(t, sql, "DROP COLUMN IF EXISTS flex_multiplier")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS ultrafast_multiplier NUMERIC(20,8)")
	require.Contains(t, sql, "pricing_config_model_pricing_ultrafast_multiplier_positive")
	require.Contains(t, sql, "CHECK (ultrafast_multiplier IS NULL OR ultrafast_multiplier > 0)")
}
