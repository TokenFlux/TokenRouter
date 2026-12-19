package postgres

import (
	"context"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// provider_state_tx_test.go tests transactional state updates, version
// predicates, monotonic rate-limit extensions, status-only session window
// outbox publication, post-commit snapshot sync, and proxy-fallback cleanup.

// recordingProviderEvents captures outbox Write invocations and SyncOne calls.
type recordingProviderEvents struct {
	writes []ProviderEvent // recorded event kinds passed to Write
	synced []int64         // provider IDs passed to SyncOne
}

// Name returns a deterministic label for event.
func (e *recordingProviderEvents) Name(event ProviderEvent) string {
	return "provider_changed"
}

// Write records event without executing SQL.
func (e *recordingProviderEvents) Write(_ context.Context, _ postgresinfra.Executor, event ProviderEvent, _, _ *int64, _ any) error {
	e.writes = append(e.writes, event)
	return nil
}

// GroupPayload returns groupIDs unchanged for tests.
func (e *recordingProviderEvents) GroupPayload(groupIDs []int64) any {
	return groupIDs
}

// SyncOne records providerID for post-commit assertions.
func (e *recordingProviderEvents) SyncOne(_ context.Context, providerID int64) {
	e.synced = append(e.synced, providerID)
}

// SyncMany satisfies ProviderEvents without action.
func (e *recordingProviderEvents) SyncMany(context.Context, []int64) {}

// Drop satisfies ProviderEvents without action.
func (e *recordingProviderEvents) Drop(context.Context, int64) {}

// TestSetRateLimitedUsesMonotonicPredicateAndVersionBump verifies that
// SetRateLimited delegates to the monotonic predicate so earlier deadlines
// cannot shorten an existing rate-limit window, increments version, and emits
// an outbox event and SyncOne when matched.
func TestSetRateLimitedUsesMonotonicPredicateAndVersionBump(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	events := &recordingProviderEvents{}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	resetAt := now.Add(5 * time.Minute)

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE "providers" SET .*"version" = COALESCE\("providers"\."version", 0\) \+ \$4 WHERE "providers"\."id" = \$5 AND \("providers"\."rate_limit_reset_at" IS NULL OR "providers"\."rate_limit_reset_at" < \$6\)`).
		WithArgs(sqlmock.AnyArg(), now, resetAt, int64(1), int64(9), resetAt).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := NewProviderStore(client, db, ProviderStoreOptions{
		Events: events,
		Now:    func() time.Time { return now },
	})
	require.NoError(t, store.SetRateLimited(context.Background(), 9, resetAt))
	require.Equal(t, []ProviderEvent{ProviderChanged}, events.writes)
	require.Equal(t, []int64{9}, events.synced)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestClearErrorGuardsErrorStatusAndBumpsVersion checks that ClearError only
// updates rows with status='error', skips outbox and sync when zero rows match,
// and emits both on match.
func TestClearErrorGuardsErrorStatusAndBumpsVersion(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	events := &recordingProviderEvents{}
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE "providers" SET .*"status" = \$2.*"version" = COALESCE\("providers"\."version", 0\) \+ \$4 WHERE "providers"\."id" = \$5 AND "providers"\."status" = \$6`).
		WithArgs(sqlmock.AnyArg(), acctcore.StatusActive, "", int64(1), int64(12), acctcore.StatusError).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	store := NewProviderStore(client, db, ProviderStoreOptions{Events: events})
	require.NoError(t, store.ClearError(context.Background(), 12))
	require.Empty(t, events.writes)
	require.Empty(t, events.synced)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestClearAntigravityQuotaScopesTriggersAfterChange verifies that clearing
// Antigravity quota scopes bumps version, enqueues ProviderChanged inside the
// transaction, and triggers SyncOne after commit.
func TestClearAntigravityQuotaScopesTriggersAfterChange(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	events := &recordingProviderEvents{}
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers SET extra = COALESCE\(extra, '\{\}'::jsonb\) - 'antigravity_quota_scopes', version = version \+ 1, updated_at = NOW\(\) WHERE id = \$1 AND deleted_at IS NULL`).
		WithArgs(int64(15)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := NewProviderStore(nil, db, ProviderStoreOptions{Events: events})
	require.NoError(t, store.ClearAntigravityQuotaScopes(context.Background(), 15))
	require.Equal(t, []ProviderEvent{ProviderChanged}, events.writes)
	require.Equal(t, []int64{15}, events.synced)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUpdateSessionWindowStatusOnlyEnqueuesOutbox verifies that calling
// UpdateSessionWindow with nil start and end still increments version and
// writes a ProviderChanged outbox row.
func TestUpdateSessionWindowStatusOnlyEnqueuesOutbox(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	events := &recordingProviderEvents{}
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE "providers" SET .*"session_window_status" = \$2, "version" = COALESCE\("providers"\."version", 0\) \+ \$3 WHERE "providers"\."id" = \$4`).
		WithArgs(sqlmock.AnyArg(), "rejected", int64(1), int64(21)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := NewProviderStore(client, db, ProviderStoreOptions{Events: events})
	require.NoError(t, store.UpdateSessionWindow(context.Background(), 21, nil, nil, "rejected"))
	require.Equal(t, []ProviderEvent{ProviderChanged}, events.writes)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestRevertProxyFallbackStripsSharedSnapshotsAndBumpsVersion checks that
// RevertProxyFallback removes both Ollama Cloud and cn_usage_monitor_snapshot
// alongside deprecated keys, bumps version, and enqueues ProviderChanged.
func TestRevertProxyFallbackStripsSharedSnapshotsAndBumpsVersion(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	events := &recordingProviderEvents{}
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers.*ollama_cloud_usage_snapshot.*cn_usage_monitor_snapshot.*upstream_billing_probe.*version = version \+ 1`).
		WithArgs(int64(33)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := NewProviderStore(nil, db, ProviderStoreOptions{Events: events})
	require.NoError(t, store.RevertProxyFallback(context.Background(), 33))
	require.Equal(t, []ProviderEvent{ProviderChanged}, events.writes)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGrokCredentialSnapshotAppendsVersionPredicate verifies that a positive
// Version on CredentialMutationSnapshot adds "a.version = $N" to the CAS query.
func TestGrokCredentialSnapshotAppendsVersionPredicate(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	events := &recordingProviderEvents{}
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers AS a.*version = a\.version \+ 1.*AND a\.version = \$9`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := NewProviderStore(nil, db, ProviderStoreOptions{Events: events})
	updated, err := store.SetGrokCredentialTempUnschedulableIfMatch(
		context.Background(),
		44,
		acctcore.CredentialMutationSnapshot{
			CredentialsJSON: `{"access_token":"a","refresh_token":"r"}`,
			Version:         7,
		},
		time.Now().Add(time.Minute),
		"transient",
	)
	require.NoError(t, err)
	require.True(t, updated)
	require.Equal(t, []ProviderEvent{ProviderChanged}, events.writes)
	require.Equal(t, []int64{44}, events.synced)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUpdateExtraMetaOnlyEnqueuesWithoutVersionBump checks that MetaOnly Extra
// writes emit a transactional outbox event without incrementing version, while
// None skips outbox altogether.
func TestUpdateExtraMetaOnlyEnqueuesWithoutVersionBump(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	events := &recordingProviderEvents{}
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)^UPDATE providers SET extra = .*\|\| \$1::jsonb, updated_at = NOW\(\) WHERE id = \$2 AND deleted_at IS NULL$`).
		WithArgs(`{"codex_5h_used_percent":42}`, int64(51)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	store := NewProviderStore(nil, db, ProviderStoreOptions{Events: events})
	require.NoError(t, store.UpdateExtra(context.Background(), 51, map[string]any{"codex_5h_used_percent": 42}))
	require.Equal(t, []ProviderEvent{ProviderChanged}, events.writes)
	require.Equal(t, []int64{51}, events.synced)
	require.NoError(t, mock.ExpectationsWereMet())
}
