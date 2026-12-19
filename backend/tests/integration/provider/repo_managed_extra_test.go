package provider_test

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// Managed provider Extra values are selected from stored observations and
// cleaned according to identity changes. SQL mocks check usage snapshot version
// predicates, Ollama state carry-forward, retired-key removal, and transaction
// rollback when an outbox operation returns an error.

// deprecatedOpenAILongContextBillingExtraKey names the retired billing field used
// to check removal from both submitted Extra and emitted repository SQL.
const deprecatedOpenAILongContextBillingExtraKey = "openai_long_context_billing_enabled"

// TestUpdateUsageMonitorSnapshotCASWritesSnapshotAndOutboxAtomically mocks one
// affected row for a timestamp-qualified usage observation. The expected
// statement contains the snapshot update and event insertion, then commits and
// reports true.
func TestUpdateUsageMonitorSnapshotCASWritesSnapshotAndOutboxAtomically(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	expectedUpdatedAt := time.Date(2026, 8, 23, 2, 0, 0, 0, time.UTC)
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers.*version = version \+ 1.*updated_at = \$5`).
		WithArgs("", providercore.UsageMonitorSnapshotExtraKey, sqlmock.AnyArg(), int64(27), expectedUpdatedAt).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox (event_type, provider_id, group_id, payload, dedup_key)")).
		WithArgs(scheduler.SchedulerOutboxEventProviderChanged, int64(27), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	repo := newProviderStoreContract(client, db, nil)
	written, err := repo.UpdateUsageMonitorSnapshotCAS(context.Background(), 27, expectedUpdatedAt, &providercore.UsageMonitorSnapshot{
		Version:       1,
		Adapter:       usageview.UpstreamUsageAdapterKimiBalance,
		IdentityHash:  "identity",
		LastAttemptAt: expectedUpdatedAt,
	}, "")
	require.NoError(t, err)
	require.True(t, written)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUpdateUsageMonitorSnapshotCASRejectsStaleUpdatedAt returns zero affected
// rows from the timestamp-qualified snapshot statement. The repository reports
// false with no error and requests rollback in the configured mock sequence.
func TestUpdateUsageMonitorSnapshotCASRejectsStaleUpdatedAt(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	expectedUpdatedAt := time.Date(2026, 8, 23, 2, 0, 0, 0, time.UTC)
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers.*version = version \+ 1.*updated_at = \$5`).
		WithArgs("", providercore.UsageMonitorSnapshotExtraKey, sqlmock.AnyArg(), int64(27), expectedUpdatedAt).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	repo := newProviderStoreContract(client, db, nil)
	written, err := repo.UpdateUsageMonitorSnapshotCAS(context.Background(), 27, expectedUpdatedAt, &providercore.UsageMonitorSnapshot{
		Version:       1,
		Adapter:       usageview.UpstreamUsageAdapterKimiBalance,
		IdentityHash:  "stale",
		LastAttemptAt: expectedUpdatedAt,
	}, "")
	require.NoError(t, err)
	require.False(t, written)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestLockAndMergeProviderManagedExtraProtectsOllamaFields supplies stored
// managed values and group/proxy identity comparisons through a lock-query
// mock. The merge chooses stored session and refresh values, conditionally
// keeps the snapshot, and discards retired keys.
func TestLockAndMergeProviderManagedExtraProtectsOllamaFields(t *testing.T) {
	tests := []struct {
		name                 string // managed-state scenario label
		groupIdentityMatches bool   // configured API-key group match
		proxyIdentityMatches bool   // configured proxy identity match
		wantSession          bool   // expected stored session retention
		wantSnapshot         bool   // expected stored snapshot retention
	}{
		{name: "身份与代理未变时保留全部状态", groupIdentityMatches: true, proxyIdentityMatches: true, wantSession: true, wantSnapshot: true},
		{name: "代理变化时保留会话并清理快照", groupIdentityMatches: true, proxyIdentityMatches: false, wantSession: true, wantSnapshot: false},
		{name: "凭据变化时清理全部状态", groupIdentityMatches: false, proxyIdentityMatches: true, wantSession: false, wantSnapshot: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })

			mock.ExpectQuery(`(?s)`+regexp.QuoteMeta("SELECT")+`.*`+regexp.QuoteMeta("FOR NO KEY UPDATE")).
				WithArgs(int64(29), capability.PlatformAnthropic, capability.ProviderTypeAPIKey, `{"api_key":"key","base_url":"https://ollama.com"}`, nil).
				WillReturnRows(sqlmock.NewRows([]string{"ollama_group_unchanged", "ollama_proxy_unchanged", "ollama_session", "ollama_auto", "ollama_snapshot"}).
					AddRow(tt.groupIdentityMatches, tt.proxyIdentityMatches, []byte(`"local-ciphertext"`), []byte(`true`), []byte(`{"status":"ok"}`)))

			provider := &providercore.Record{
				ID: 29, Platform: capability.PlatformAnthropic, Type: capability.ProviderTypeAPIKey,
				Credentials: map[string]any{"api_key": "key", "base_url": "https://ollama.com"},
				Extra: map[string]any{
					providercore.OllamaCloudUsageSessionExtraKey:     "forged-ciphertext",
					providercore.OllamaCloudUsageAutoRefreshExtraKey: false,
					providercore.OllamaCloudUsageSnapshotExtraKey:    map[string]any{"status": "forged"},
					deprecatedUpstreamBillingProbeExtraKey:           map[string]any{"status": "stale"},
				},
			}
			got, err := newProviderStoreContract(client, nil, nil).LockAndMergeProviderManagedExtra(context.Background(), client, provider)
			require.NoError(t, err)
			require.NotContains(t, got, deprecatedUpstreamBillingProbeExtraKey)
			if tt.wantSession {
				require.Equal(t, "local-ciphertext", got[providercore.OllamaCloudUsageSessionExtraKey])
				require.Equal(t, true, got[providercore.OllamaCloudUsageAutoRefreshExtraKey])
			} else {
				require.NotContains(t, got, providercore.OllamaCloudUsageSessionExtraKey)
				require.NotContains(t, got, providercore.OllamaCloudUsageAutoRefreshExtraKey)
			}
			if tt.wantSnapshot {
				require.Equal(t, map[string]any{"status": "ok"}, got[providercore.OllamaCloudUsageSnapshotExtraKey])
			} else {
				require.NotContains(t, got, providercore.OllamaCloudUsageSnapshotExtraKey)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

// TestUpdateExtraDiscardsDeprecatedProviderExtraKeys submits forged retired
// values alongside a custom field to Extra merging. Mock expectations require
// retired-key removal in SQL and pass only the custom value as its payload.
func TestUpdateExtraDiscardsDeprecatedProviderExtraKeys(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers SET extra = .* - 'upstream_billing_probe' - 'upstream_billing_probe_enabled' - 'openai_long_context_billing_enabled'.*`).
		WithArgs(`{"custom":"value"}`, int64(27)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).
		WithArgs(scheduler.SchedulerOutboxEventProviderChanged, int64(27), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	repo := newProviderStoreContract(client, db, nil)

	err = repo.UpdateExtra(context.Background(), 27, map[string]any{
		deprecatedUpstreamBillingProbeExtraKey:        map[string]any{"status": "forged"},
		deprecatedUpstreamBillingProbeEnabledExtraKey: true,
		deprecatedOpenAILongContextBillingExtraKey:    []bool{true},
		"custom": "value",
	})

	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBulkUpdateDiscardsDeprecatedLongContextBillingExtra supplies malformed
// retired billing configuration in a bulk patch. The repository removes that
// input key and emits the expected cleanup SQL, event, and commit sequence.
func TestBulkUpdateDiscardsDeprecatedLongContextBillingExtra(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers SET extra = .* - 'openai_long_context_billing_enabled'.*`).
		WithArgs([]byte(`{"custom":"value"}`), `{27}`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	repo := newProviderStoreContract(client, db, nil)
	extra := map[string]any{
		deprecatedOpenAILongContextBillingExtraKey: map[string]any{"malformed": true},
		"custom": "value",
	}

	rows, err := repo.BulkUpdate(context.Background(), []int64{27}, providercore.ProviderBulkUpdate{Extra: extra})

	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
	require.NotContains(t, extra, deprecatedOpenAILongContextBillingExtraKey)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUpdateExtraRollsBackWhenOutboxFails mocks a successful Extra update
// followed by a failed event insert. The repository returns the event error and
// rolls back according to the SQL expectations.
func TestUpdateExtraRollsBackWhenOutboxFails(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers SET extra = .*`).
		WithArgs(`{"custom":"value"}`, int64(27)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).WillReturnError(errors.New("outbox failed"))
	mock.ExpectRollback()

	repo := newProviderStoreContract(client, db, nil)
	err = repo.UpdateExtra(context.Background(), 27, map[string]any{"custom": "value"})

	require.EqualError(t, err, "outbox failed")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUpdateCredentialsRollsBackWhenOutboxFails mocks a credential replacement
// and managed-key cleanup followed by an event error. The repository returns
// the error and requests rollback after the failed scheduling write.
func TestUpdateCredentialsRollsBackWhenOutboxFails(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers.*credentials IS DISTINCT FROM \$1::jsonb.*- 'upstream_billing_probe'.*- 'ollama_cloud_usage_snapshot'.*platform IN \('kimi', 'zhipu', 'deepseek', 'minimax'\).*- 'cn_usage_monitor_snapshot'`).
		WithArgs(`{"api_key":"sk-new"}`, int64(27)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).WillReturnError(errors.New("outbox failed"))
	mock.ExpectRollback()

	repo := newProviderStoreContract(client, db, nil)
	err = repo.UpdateCredentials(context.Background(), 27, map[string]any{"api_key": "sk-new"})

	require.EqualError(t, err, "outbox failed")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBulkUpdateRollsBackWhenOutboxFails mocks a two-provider name update
// followed by an event-insert error. The repository returns that error, reports
// zero successful rows, and rolls back the transaction.
func TestBulkUpdateRollsBackWhenOutboxFails(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	name := "renamed"
	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers SET name = \$1.*WHERE id = ANY\(\$2\)`).
		WithArgs(name, `{27,28}`).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).WillReturnError(errors.New("outbox failed"))
	mock.ExpectRollback()

	repo := newProviderStoreContract(client, db, nil)
	rows, err := repo.BulkUpdate(context.Background(), []int64{27, 28}, providercore.ProviderBulkUpdate{Name: &name})

	require.EqualError(t, err, "outbox failed")
	require.Zero(t, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBulkUpdateInvalidatesMinimaxUsageMonitorSnapshotOnCredentialChange
// supplies a bulk credential patch and checks the generated Extra cleanup SQL.
// Monitored API-key platforms, including MiniMax, must clear stored monitor
// snapshots before committing the update and outbox event.
func TestBulkUpdateInvalidatesMinimaxUsageMonitorSnapshotOnCredentialChange(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`(?s)UPDATE providers SET credentials = .*CASE WHEN platform IN \('kimi', 'zhipu', 'deepseek', 'minimax'\) AND type = 'apikey' THEN .* - 'cn_usage_monitor_snapshot'`).
		WithArgs([]byte(`{"api_key":"sk-rotated"}`), `{27}`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox")).
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	repo := newProviderStoreContract(client, db, nil)
	rows, err := repo.BulkUpdate(context.Background(), []int64{27}, providercore.ProviderBulkUpdate{
		Credentials: map[string]any{"api_key": "sk-rotated"},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)
	require.NoError(t, mock.ExpectationsWereMet())
}
