//go:build integration

package migrations_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/migrations"
)

// remove_batch_image_support_integration_test.go verifies migration 338 cleanup
// of persisted batch-image protocol identifiers, scheduler outbox notifications,
// and removal of retired batch-image tables and columns.

// TestMigration338RemovesBatchImageSupport populates pre-338 groups, providers,
// and batch-image job rows, replays migration 338 twice, and checks protocol
// pruning, allow_image_generation recomputation, scheduler outbox notifications,
// and absence of dropped tables and columns.
func TestMigration338RemovesBatchImageSupport(t *testing.T) {
	ctx := context.Background()
	tx := historicalTx(t, "338_")

	_, err := tx.ExecContext(ctx, `
INSERT INTO users (id, email, password_hash)
VALUES (993381, 'batch338@example.com', 'hash');

INSERT INTO groups (id, name, allowed_protocols, protocol_fallbacks, allow_image_generation, allow_batch_image_generation)
VALUES
    (993381, 'batch-only-group', '["image_batches","anthropic_messages"]'::jsonb, '{"image_batches":[],"anthropic_messages":["openai_responses"]}'::jsonb, true, true),
    (993382, 'gemini-and-batch-group', '["gemini_generate_content","image_batches"]'::jsonb, '{"image_batches":[]}'::jsonb, true, true);

INSERT INTO providers (id, name, platform, type, credentials)
VALUES
    (993381, 'gemini-key', 'gemini', 'apikey', '{"api_key":"k","upstream_protocols":["gemini_generate_content","gemini_batch_generate_content"]}'::jsonb),
    (993382, 'vertex-sa', 'gemini', 'service_account', '{"upstream_protocols":["vertex_batch_prediction","gemini_generate_content"]}'::jsonb),
    (993383, 'gemini-oauth', 'gemini', 'oauth', '{"upstream_protocols":["gemini_generate_content"]}'::jsonb);

INSERT INTO batch_image_jobs (id, batch_id, user_id, billing_user_id, platform, model, status, item_count)
VALUES (993381, 'imgbatch_migration338_fixture', 993381, 993381, 'gemini_api', 'gemini-2.5-flash-image', 'completed', 1);

INSERT INTO batch_image_items (job_id, custom_id, status)
VALUES ('imgbatch_migration338_fixture', 'item-0', 'succeeded');

INSERT INTO batch_image_events (job_id, event_type)
VALUES ('imgbatch_migration338_fixture', 'completed');
`)
	require.NoError(t, err)

	migrationSQL, err := migrations.FS.ReadFile("338_remove_batch_image_support.sql")
	require.NoError(t, err)

	// Replay migration 338 twice to verify idempotent protocol pruning and IF EXISTS drops.
	for range 2 {
		_, err = tx.ExecContext(ctx, string(migrationSQL))
		require.NoError(t, err)
	}

	var allowedJSON, fallbacksJSON string
	var allowImage bool
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT allowed_protocols::text, protocol_fallbacks::text, allow_image_generation FROM groups WHERE id = 993381`).Scan(&allowedJSON, &fallbacksJSON, &allowImage))
	require.JSONEq(t, `["anthropic_messages"]`, allowedJSON)
	require.JSONEq(t, `{"anthropic_messages":["openai_responses"]}`, fallbacksJSON)
	require.False(t, allowImage)

	require.NoError(t, tx.QueryRowContext(ctx, `SELECT allowed_protocols::text, protocol_fallbacks::text, allow_image_generation FROM groups WHERE id = 993382`).Scan(&allowedJSON, &fallbacksJSON, &allowImage))
	require.JSONEq(t, `["gemini_generate_content"]`, allowedJSON)
	require.JSONEq(t, `{}`, fallbacksJSON)
	require.True(t, allowImage)

	for _, providerID := range []int64{993381, 993382, 993383} {
		var protocols string
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT (credentials->'upstream_protocols')::text FROM providers WHERE id = $1`, providerID).Scan(&protocols))
		require.JSONEq(t, `["gemini_generate_content"]`, protocols)
	}

	var outboxCount int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'group_changed' AND group_id IN (993381, 993382)`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'provider_changed' AND provider_id IN (993381, 993382)`).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount)
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM scheduler_outbox WHERE event_type = 'provider_changed' AND provider_id = 993383`).Scan(&outboxCount))
	require.Zero(t, outboxCount)

	for _, table := range []string{"batch_image_events", "batch_image_items", "batch_image_jobs"} {
		var regclass sql.NullString
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT to_regclass('public.' || $1)", table).Scan(&regclass))
		require.False(t, regclass.Valid, table)
	}
	requireNoColumn(t, tx, "groups", "allow_batch_image_generation")
	requireNoColumn(t, tx, "pricing_configs", "batch_image_discount_multiplier")
	requireNoColumn(t, tx, "pricing_configs", "batch_image_hold_multiplier")
}
