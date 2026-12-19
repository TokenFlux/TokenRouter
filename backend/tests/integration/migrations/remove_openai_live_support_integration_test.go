//go:build integration

package migrations_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// remove_openai_live_support_integration_test.go verifies migration 350 cleanup
// of persisted openai_live protocol identifiers, scheduler outbox events,
// retired MCP permissions, and removal of groups.allow_live.

// TestMigration350RemovesOpenAILiveSupport populates pre-350 groups, providers,
// and MCP grants, replays migration 350 twice, and checks idempotent protocol
// pruning, scheduler outbox events, permission removal, and dropped allow_live.
func TestMigration350RemovesOpenAILiveSupport(t *testing.T) {
	ctx := context.Background()
	const filename = "350_remove_openai_live_support.sql"

	var applied bool
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE filename=$1)", filename).Scan(&applied))
	require.True(t, applied)

	tx := historicalTx(t, "350_")
	_, err := tx.ExecContext(ctx, `
INSERT INTO users (id, email, password_hash, role)
VALUES (993501, 'live350@example.invalid', 'hash', 'admin');

INSERT INTO groups (id, name, allowed_protocols, protocol_fallbacks, allow_live)
VALUES
    (993501, 'live-and-responses', '["openai_responses","openai_live"]'::jsonb, '{"openai_live":[],"openai_responses":["openai_chat_completions"]}'::jsonb, true),
    (993502, 'live-only', '["openai_live"]'::jsonb, '{"openai_live":[]}'::jsonb, true),
    (993503, 'no-live', '["anthropic_messages"]'::jsonb, '{}'::jsonb, false);

INSERT INTO providers (id, name, platform, type, credentials)
VALUES
    (993501, 'openai-oauth-live', 'openai', 'oauth', '{"access_token":"t","upstream_protocols":["openai_responses","openai_live"]}'::jsonb),
    (993502, 'openai-oauth-live-only', 'openai', 'oauth', '{"access_token":"t","upstream_protocols":["openai_live"]}'::jsonb),
    (993503, 'openai-key', 'openai', 'apikey', '{"api_key":"k","upstream_protocols":["openai_responses"]}'::jsonb);

INSERT INTO mcp_access_tokens (user_id, name, token_hash, token_ciphertext, token_prefix, permissions, updated_at)
VALUES
    (993501, 'mixed', 'live350-one', 'sealed', 'one', '["groups.list","groups.live_capability.list"]'::jsonb, '2000-01-01'),
    (993501, 'only', 'live350-two', 'sealed', 'two', '["groups.live_capability.list"]'::jsonb, '2000-01-01'),
    (993501, 'other', 'live350-three', 'sealed', 'three', '["groups.list"]'::jsonb, '2000-01-01');

INSERT INTO mcp_oauth_grants (user_id, client_id, client_name, resource, name, permissions, updated_at)
SELECT user_id, name, name, 'https://example.invalid/mcp', name, permissions, updated_at
FROM mcp_access_tokens
WHERE user_id = 993501;
`)
	require.NoError(t, err)

	migrationSQL, err := migrations.FS.ReadFile(filename)
	require.NoError(t, err)

	for range 2 {
		_, err = tx.ExecContext(ctx, string(migrationSQL))
		require.NoError(t, err)
	}

	var allowedJSON, fallbacksJSON string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT allowed_protocols::text, protocol_fallbacks::text FROM groups WHERE id = 993501`).Scan(&allowedJSON, &fallbacksJSON))
	require.JSONEq(t, `["openai_responses"]`, allowedJSON)
	require.JSONEq(t, `{"openai_responses":["openai_chat_completions"]}`, fallbacksJSON)

	require.NoError(t, tx.QueryRowContext(ctx, `SELECT allowed_protocols::text, protocol_fallbacks::text FROM groups WHERE id = 993502`).Scan(&allowedJSON, &fallbacksJSON))
	require.JSONEq(t, `[]`, allowedJSON)
	require.JSONEq(t, `{}`, fallbacksJSON)

	var protocols string
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT (credentials->'upstream_protocols')::text FROM providers WHERE id = 993501`).Scan(&protocols))
	require.JSONEq(t, `["openai_responses"]`, protocols)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT (credentials->'upstream_protocols')::text FROM providers WHERE id = 993502`).Scan(&protocols))
	require.JSONEq(t, `[]`, protocols)

	var outboxCount int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'group_changed' AND group_id IN (993501, 993502)`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'group_changed' AND group_id = 993503`).Scan(&outboxCount))
	require.Zero(t, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'provider_changed' AND provider_id IN (993501, 993502)`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'provider_changed' AND provider_id = 993503`).Scan(&outboxCount))
	require.Zero(t, outboxCount)

	for _, table := range []string{"mcp_access_tokens", "mcp_oauth_grants"} {
		var perms string
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT permissions::text FROM `+table+` WHERE user_id = 993501 AND name = 'mixed'`).Scan(&perms))
		require.JSONEq(t, `["groups.list"]`, perms)
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT permissions::text FROM `+table+` WHERE user_id = 993501 AND name = 'only'`).Scan(&perms))
		require.JSONEq(t, `[]`, perms)
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT permissions::text FROM `+table+` WHERE user_id = 993501 AND name = 'other'`).Scan(&perms))
		require.JSONEq(t, `["groups.list"]`, perms)
	}

	requireNoColumn(t, tx, "groups", "allow_live")
}
