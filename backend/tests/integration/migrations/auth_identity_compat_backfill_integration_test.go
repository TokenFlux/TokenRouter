//go:build integration

package migrations_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// Synthetic OIDC emails require a recovery report whose type exceeds the
// foundation schema's earlier width. Rebuilding the identity tables and running
// 108a before 109 checks that this report fits during the historical sequence,
// while the transaction restores the shared schema at cleanup.

// TestAuthIdentityCompatBackfillMigration_AllowsLongReportTypes rebuilds the
// foundation tables and inserts a synthetic OIDC email. It requires one
// recovery report and a report_type width of at least 45 after the preflight
// migration.
func TestAuthIdentityCompatBackfillMigration_AllowsLongReportTypes(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()

	migration108SQL, err := migrations.FS.ReadFile("108_auth_identity_foundation_core.sql")
	require.NoError(t, err)

	migration108aSQL, err := migrations.FS.ReadFile("108a_widen_auth_identity_migration_report_type.sql")
	require.NoError(t, err)

	migration109SQL, err := migrations.FS.ReadFile("109_auth_identity_compat_backfill.sql")
	require.NoError(t, err)

	// The shared report_type column is already wider than the foundation
	// schema. Recreate the tables inside the rollback transaction before
	// replaying 108a and 109.
	_, err = tx.ExecContext(ctx, `
DROP TABLE IF EXISTS auth_identity_migration_reports CASCADE;
DROP TABLE IF EXISTS auth_identity_channels CASCADE;
DROP TABLE IF EXISTS identity_adoption_decisions CASCADE;
DROP TABLE IF EXISTS pending_auth_sessions CASCADE;
DROP TABLE IF EXISTS auth_identities CASCADE;

ALTER TABLE users
	DROP COLUMN IF EXISTS signup_source,
	DROP COLUMN IF EXISTS last_login_at,
	DROP COLUMN IF EXISTS last_active_at;
`)
	require.NoError(t, err)

	_, err = tx.ExecContext(ctx, string(migration108SQL))
	require.NoError(t, err)

	// Widen report_type before the backfill writes its long recovery label;
	// a later widening migration cannot prevent rejection of that earlier
	// narrow-column write.
	_, err = tx.ExecContext(ctx, string(migration108aSQL))
	require.NoError(t, err)

	var userID int64
	require.NoError(t, tx.QueryRowContext(ctx, `
INSERT INTO users (email, password_hash, status, balance, concurrency)
VALUES ('oidc-demo-subject@oidc-connect.invalid', 'hash', 'active', 0, 1)
RETURNING id`).Scan(&userID))

	_, err = tx.ExecContext(ctx, string(migration109SQL))
	require.NoError(t, err)

	var reportCount int
	require.NoError(t, tx.QueryRowContext(ctx, `
SELECT COUNT(*)
FROM auth_identity_migration_reports
WHERE report_type = 'oidc_synthetic_email_requires_manual_recovery'
  AND report_key = $1
`, strconv.FormatInt(userID, 10)).Scan(&reportCount))
	require.Equal(t, 1, reportCount)

	var reportTypeLimit int
	require.NoError(t, tx.QueryRowContext(ctx, `
SELECT character_maximum_length
FROM information_schema.columns
WHERE table_schema = 'public'
  AND table_name = 'auth_identity_migration_reports'
  AND column_name = 'report_type'
`).Scan(&reportTypeLimit))
	require.GreaterOrEqual(t, reportTypeLimit, 45)

	require.NotZero(t, userID)
}
