//go:build integration

package migrations_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// remove_admin_api_key_integration_test.go checks the credential retirement on
// a fresh installation and replays the SQL against populated PostgreSQL tables.

// TestMigration347RemovesAdminAPIKey verifies exact permission removal and version
// changes for both credential sources, including grants left with no access.
func TestMigration347RemovesAdminAPIKey(t *testing.T) {
	ctx := t.Context()
	const filename = "347_remove_admin_api_key.sql"
	var applied bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE filename=$1)", filename).Scan(&applied))
	require.True(t, applied)
	tx := historicalTx(t, "347_")
	content, err := migrations.FS.ReadFile(filename)
	require.NoError(t, err)

	_, err = tx.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES ('admin_api_key','obsolete'), ('admin_api_key_other','preserved');
		INSERT INTO audit_logs (auth_method, action) VALUES ('admin_api_key','admin.admin_api_key.read');
		INSERT INTO users (id, email, password_hash, role) VALUES (701, 'retirement@example.invalid', 'fixture', 'admin');
		INSERT INTO mcp_access_tokens (user_id, name, token_hash, token_ciphertext, token_prefix, permissions, updated_at) VALUES
			(701, 'mixed', 'one', 'sealed', 'one', '["users.list","settings.admin_api_key.list","settings.admin_api_key.delete","groups.list"]', '2000-01-01'),
			(701, 'only', 'two', 'sealed', 'two', '["settings.admin_api_key.regenerate.create"]', '2000-01-01'),
			(701, 'other', 'three', 'sealed', 'three', '["settings.admin_api_key.list.extra"]', '2000-01-01');
		INSERT INTO mcp_oauth_grants (user_id, client_id, client_name, resource, name, permissions, updated_at)
		SELECT user_id, name, name, 'https://example.invalid/mcp', name, permissions, updated_at FROM mcp_access_tokens WHERE user_id=701;`)
	require.NoError(t, err)

	versions := map[string]time.Time{}
	for pass := range 2 {
		_, err = tx.ExecContext(ctx, string(content))
		require.NoError(t, err)
		var valid bool
		require.NoError(t, tx.QueryRowContext(ctx, `
			SELECT NOT EXISTS (SELECT 1 FROM settings WHERE key='admin_api_key')
				AND EXISTS (SELECT 1 FROM settings WHERE key='admin_api_key_other' AND value='preserved')
				AND EXISTS (SELECT 1 FROM audit_logs WHERE auth_method='admin_api_key' AND action='admin.admin_api_key.read')`).Scan(&valid))
		require.True(t, valid)
		for source, query := range map[string]string{
			"token": "SELECT permissions, updated_at FROM mcp_access_tokens WHERE user_id=701 AND name=$1",
			"grant": "SELECT permissions, updated_at FROM mcp_oauth_grants WHERE user_id=701 AND name=$1",
		} {
			for name, want := range map[string]string{
				"mixed": `["users.list","groups.list"]`,
				"only":  `[]`,
				"other": `["settings.admin_api_key.list.extra"]`,
			} {
				var permissions string
				var updated time.Time
				require.NoError(t, tx.QueryRowContext(ctx, query, name).Scan(&permissions, &updated))
				key := source + " " + name
				require.JSONEq(t, want, permissions, key)
				if pass == 0 {
					require.Equal(t, name == "other", updated.Equal(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)), key)
					versions[key] = updated
				} else {
					require.Equal(t, versions[key], updated, key)
				}
			}
		}
	}
}
