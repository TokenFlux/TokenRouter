package postgres

import (
	"context"
	"errors"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
)

// provider_usage_store_test.go verifies transactional atomicity for
// ProviderUsageStore.ResetQuotaUsedAndClearRateLimitCooldown across store-owned
// *sql.DB transactions and caller-owned *sql.Tx or *ent.Tx executors.

// TestProviderUsageStoreReset_CommitsResetAndOutboxInOneTx verifies that a
// *sql.DB-backed store runs the quota reset and Changed callback inside one
// transaction and invokes Sync only after commit succeeds.
func TestProviderUsageStoreReset_CommitsResetAndOutboxInOneTx(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE providers SET extra =`).WithArgs(int64(9)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectClose()

	var events []string
	store := NewProviderUsageStore(db, ProviderUsageOptions{
		Changed: func(_ context.Context, tx postgresinfra.Executor, id int64) error {
			require.NotNil(t, tx)
			require.Equal(t, int64(9), id)
			events = append(events, "changed")
			return nil
		},
		Sync: func(_ context.Context, id int64) {
			require.Equal(t, int64(9), id)
			events = append(events, "sync")
		},
	})

	require.NoError(t, store.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 9))
	require.Equal(t, []string{"changed", "sync"}, events)
	require.NoError(t, db.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProviderUsageStoreReset_RollsBackWhenOutboxFails confirms a Changed error
// rolls back the quota reset and suppresses post-commit Sync.
func TestProviderUsageStoreReset_RollsBackWhenOutboxFails(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE providers SET extra =`).WithArgs(int64(10)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	mock.ExpectClose()

	boom := errors.New("outbox insert failed")
	synced := false
	store := NewProviderUsageStore(db, ProviderUsageOptions{
		Changed: func(context.Context, postgresinfra.Executor, int64) error { return boom },
		Sync:    func(context.Context, int64) { synced = true },
	})

	require.ErrorIs(t, store.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 10), boom)
	require.False(t, synced)
	require.NoError(t, db.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProviderUsageStoreReset_ReusesCallerTx confirms a *sql.Tx executor runs
// reset and Changed in that transaction without beginning or committing it.
func TestProviderUsageStoreReset_ReusesCallerTx(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	mock.ExpectExec(`UPDATE providers SET extra =`).WithArgs(int64(11)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	mock.ExpectClose()

	var gotTx postgresinfra.Executor
	store := NewProviderUsageStore(tx, ProviderUsageOptions{
		Changed: func(_ context.Context, inner postgresinfra.Executor, _ int64) error {
			gotTx = inner
			return nil
		},
	})

	require.NoError(t, store.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 11))
	require.Same(t, tx, gotTx)
	require.NoError(t, tx.Rollback())
	require.NoError(t, db.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProviderUsageStoreReset_ReusesCallerEntTx confirms an *ent.Tx executor
// runs reset and Changed inside that transaction without opening a nested one.
func TestProviderUsageStoreReset_ReusesCallerEntTx(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	mock.ExpectBegin()
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	mock.ExpectExec(`UPDATE providers SET extra =`).WithArgs(int64(12)).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	mock.ExpectClose()

	var gotTx postgresinfra.Executor
	store := NewProviderUsageStore(tx, ProviderUsageOptions{
		Changed: func(_ context.Context, inner postgresinfra.Executor, _ int64) error {
			gotTx = inner
			return nil
		},
	})

	require.NoError(t, store.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 12))
	require.Same(t, tx, gotTx)
	require.NoError(t, tx.Rollback())
	require.NoError(t, db.Close())
	require.NoError(t, mock.ExpectationsWereMet())
}
