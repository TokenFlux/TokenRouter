package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// usage_dedup_retention_test.go verifies bounded-batch purging of archived
// usage-billing deduplication rows.

func TestPurgeUsageDedupArchive_StopsOnPartialBatch(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cutoff := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectExec("DELETE FROM usage_billing_dedup_archive").
		WithArgs(cutoff, usageBillingDedupCleanupBatchSize).
		WillReturnResult(sqlmock.NewResult(0, usageBillingDedupCleanupBatchSize))
	mock.ExpectExec("DELETE FROM usage_billing_dedup_archive").
		WithArgs(cutoff, usageBillingDedupCleanupBatchSize).
		WillReturnResult(sqlmock.NewResult(0, 42))

	deleted, err := PurgeUsageDedupArchive(context.Background(), db, cutoff)
	require.NoError(t, err)
	require.Equal(t, int64(usageBillingDedupCleanupBatchSize+42), deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}
