package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// lockTrackingConnector opens stub driver connections that track open/close
// counts and optionally fail pg_advisory_unlock queries.
type lockTrackingConnector struct {
	unlockErr error
	opened    atomic.Int64
	closed    atomic.Int64
}

type lockTrackingDriver struct{}

type lockTrackingConn struct {
	connector *lockTrackingConnector
}

type singleBoolRows struct {
	val  bool
	done bool
}

// Pending-event queries distinguish a missing row from a database failure,
// and cleanup combines a watermark with an age-limited batch. SQL mocks check
// those inputs and lease statements, while the nil-payload case checks the
// bytes that participate in persisted deduplication.

// TestSchedulerOutboxRepositoryFirstCreatedAtAfter supplies one timestamp
// above the watermark. It checks the query arguments, found result and
// returned time used by pending-event lag checks.
func TestSchedulerOutboxRepositoryFirstCreatedAtAfter(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// Close this isolated mock database after its expectations are checked;
	// teardown errors do not replace the assertions made by the test.
	defer func() { _ = db.Close() }()

	repo := &schedulerOutboxRepository{db: db}
	createdAt := time.Now().UTC().Truncate(time.Microsecond)
	const expectedSQL = `
		SELECT created_at
		FROM scheduler_outbox
		WHERE id > $1
		ORDER BY id ASC
		LIMIT 1
	`
	mock.ExpectQuery(regexp.QuoteMeta(expectedSQL)).
		WithArgs(int64(42)).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}).AddRow(createdAt))

	got, ok, err := repo.FirstCreatedAtAfter(context.Background(), 42)

	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, createdAt, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestSchedulerOutboxRepositoryFirstCreatedAtAfterReturnsNotFound supplies an
// empty pending-event query. It checks found=false with a zero time and no
// error, so absence is a valid lag observation.
func TestSchedulerOutboxRepositoryFirstCreatedAtAfterReturnsNotFound(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// Close this isolated mock database after its expectations are checked;
	// teardown errors do not replace the assertions made by the test.
	defer func() { _ = db.Close() }()

	repo := &schedulerOutboxRepository{db: db}
	const expectedSQL = `
		SELECT created_at
		FROM scheduler_outbox
		WHERE id > $1
		ORDER BY id ASC
		LIMIT 1
	`
	mock.ExpectQuery(regexp.QuoteMeta(expectedSQL)).
		WithArgs(int64(42)).
		WillReturnRows(sqlmock.NewRows([]string{"created_at"}))

	got, ok, err := repo.FirstCreatedAtAfter(context.Background(), 42)

	require.NoError(t, err)
	require.False(t, ok)
	require.True(t, got.IsZero())
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestSchedulerOutboxRepositoryDeleteConsumedUpToUsesBoundedCTE expects the
// age-limited deletion statement with watermark and batch arguments. It
// checks that the repository returns the database's affected-row count.
func TestSchedulerOutboxRepositoryDeleteConsumedUpToUsesBoundedCTE(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// Close this isolated mock database after its expectations are checked;
	// teardown errors do not replace the assertions made by the test.
	defer func() { _ = db.Close() }()

	repo := &schedulerOutboxRepository{db: db}
	const expectedSQL = `
		WITH doomed AS (
			SELECT id
			FROM scheduler_outbox
			WHERE id <= $1
				AND created_at < NOW() - INTERVAL '10 seconds'
			ORDER BY id ASC
			LIMIT $2
		)
		DELETE FROM scheduler_outbox o
		USING doomed d
		WHERE o.id = d.id
	`
	mock.ExpectExec(regexp.QuoteMeta(expectedSQL)).
		WithArgs(int64(42), 5000).
		WillReturnResult(sqlmock.NewResult(0, 17))

	deleted, err := repo.DeleteConsumedUpTo(context.Background(), 42, 5000)

	require.NoError(t, err)
	require.EqualValues(t, 17, deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestSchedulerOutboxRepositoryDeleteConsumedUpToSkipsNonPositiveWatermark
// calls cleanup before any positive watermark exists. It checks zero
// deletions and expects no database statement for that input.
func TestSchedulerOutboxRepositoryDeleteConsumedUpToSkipsNonPositiveWatermark(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// Close this isolated mock database after its expectations are checked;
	// teardown errors do not replace the assertions made by the test.
	defer func() { _ = db.Close() }()

	repo := &schedulerOutboxRepository{db: db}

	deleted, err := repo.DeleteConsumedUpTo(context.Background(), 0, 5000)

	require.NoError(t, err)
	require.EqualValues(t, 0, deleted)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestSchedulerOutboxRepositoryTryAcquireCleanupLock makes the advisory-lock
// query succeed. It checks that an acquired lease is returned and that
// releasing it issues the matching unlock statement.
func TestSchedulerOutboxRepositoryTryAcquireCleanupLock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// Close this isolated mock database after its expectations are checked;
	// teardown errors do not replace the assertions made by the test.
	defer func() { _ = db.Close() }()

	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock(hashtext('scheduler_outbox_cleanup'))")).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock(hashtext('scheduler_outbox_cleanup'))")).
		WillReturnResult(sqlmock.NewResult(0, 1))

	lease, acquired, err := repo.TryAcquireCleanupLock(context.Background())
	require.NoError(t, err)
	require.True(t, acquired)
	require.NotNil(t, lease)

	lease.Release()

	require.NoError(t, mock.ExpectationsWereMet())
}

// TestSchedulerOutboxRepositoryTryAcquireCleanupLockUnavailable simulates
// advisory-lock contention. It checks that acquired=false and a nil lease
// return successfully after the database reports an existing lock holder.
func TestSchedulerOutboxRepositoryTryAcquireCleanupLockUnavailable(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// Close this isolated mock database after its expectations are checked;
	// teardown errors do not replace the assertions made by the test.
	defer func() { _ = db.Close() }()

	repo := &schedulerOutboxRepository{db: db}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock(hashtext('scheduler_outbox_cleanup'))")).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))

	lease, acquired, err := repo.TryAcquireCleanupLock(context.Background())
	require.NoError(t, err)
	require.False(t, acquired)
	require.Nil(t, lease)

	require.NoError(t, mock.ExpectationsWereMet())
}

// TestEnqueueSchedulerOutbox_UngroupedProviderDedupesWithLiteralNilPayload
// compares GroupPayload's empty-group result with a literal nil payload. It
// checks equal deduplication hashes, protecting the interface-nil
// representation used by ungrouped provider events.
func TestEnqueueSchedulerOutbox_UngroupedProviderDedupesWithLiteralNilPayload(t *testing.T) {
	providerID := int64(42)

	// Status and error updates pass a literal nil payload.
	keyLiteralNil := schedulerOutboxDedupKey("provider_changed", &providerID, nil, nil)

	// An ungrouped provider produces the same nil payload through GroupPayload.
	emptyGroupsPayload := scheduler.GroupPayload(nil)
	require.Nil(t, emptyGroupsPayload,
		"scheduler.GroupPayload(empty) must return untyped-nil any to avoid typed-nil marshal")

	// Exercise the same interface-nil check as enqueueSchedulerOutbox; a typed
	// nil would pass that check, marshal as null and change the persisted hash.
	var payloadJSON []byte
	if emptyGroupsPayload != nil {
		t.Fatalf("typed-nil regression: scheduler.GroupPayload(empty) interface should be nil")
	}
	keyEmptyGroups := schedulerOutboxDedupKey("provider_changed", &providerID, nil, payloadJSON)

	require.Equal(t, keyLiteralNil, keyEmptyGroups,
		"ungrouped-provider provider_changed must share dedup_key with other nil-payload variants")
}

func (c *lockTrackingConnector) Connect(context.Context) (driver.Conn, error) {
	c.opened.Add(1)
	return &lockTrackingConn{connector: c}, nil
}

func (c *lockTrackingConnector) Driver() driver.Driver { return lockTrackingDriver{} }

func (lockTrackingDriver) Open(string) (driver.Conn, error) { return nil, errors.New("unused") }

func (c *lockTrackingConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *lockTrackingConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *lockTrackingConn) Close() error {
	c.connector.closed.Add(1)
	return nil
}

func (c *lockTrackingConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "pg_try_advisory_lock") {
		return &singleBoolRows{val: true}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func (c *lockTrackingConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "pg_advisory_unlock") {
		if c.connector.unlockErr != nil {
			return nil, c.connector.unlockErr
		}
		return driver.RowsAffected(1), nil
	}
	return nil, errors.New("unexpected exec: " + query)
}

func (r *singleBoolRows) Columns() []string { return []string{"ok"} }
func (r *singleBoolRows) Close() error      { return nil }
func (r *singleBoolRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

// TestSchedulerOutboxCleanupLeaseReleaseDiscardsConnOnUnlockFailure verifies
// that a failed pg_advisory_unlock discards the underlying driver connection
// instead of returning a potentially lock-holding session to the pool.
func TestSchedulerOutboxCleanupLeaseReleaseDiscardsConnOnUnlockFailure(t *testing.T) {
	t.Parallel()

	t.Run("unlock error discards connection", func(t *testing.T) {
		t.Parallel()
		connector := &lockTrackingConnector{unlockErr: errors.New("unlock timed out")}
		db := sql.OpenDB(connector)
		db.SetMaxIdleConns(2)
		defer func() { _ = db.Close() }()

		repo := &schedulerOutboxRepository{db: db}
		lease, acquired, err := repo.TryAcquireCleanupLock(context.Background())
		require.NoError(t, err)
		require.True(t, acquired)
		require.EqualValues(t, 1, connector.opened.Load())

		lease.Release()
		require.EqualValues(t, 1, connector.closed.Load(), "failed unlock must close and discard the underlying connection")

		// A second acquire must open a brand-new connection rather than reusing the discarded one.
		lease2, acquired2, err := repo.TryAcquireCleanupLock(context.Background())
		require.NoError(t, err)
		require.True(t, acquired2)
		require.EqualValues(t, 2, connector.opened.Load())
		connector.unlockErr = nil
		lease2.Release()
	})

	t.Run("unlock success returns connection to pool", func(t *testing.T) {
		t.Parallel()
		connector := &lockTrackingConnector{}
		db := sql.OpenDB(connector)
		db.SetMaxIdleConns(2)
		defer func() { _ = db.Close() }()

		repo := &schedulerOutboxRepository{db: db}
		lease, acquired, err := repo.TryAcquireCleanupLock(context.Background())
		require.NoError(t, err)
		require.True(t, acquired)
		lease.Release()
		require.EqualValues(t, 0, connector.closed.Load(), "successful unlock must return the connection to the idle pool")

		lease2, acquired2, err := repo.TryAcquireCleanupLock(context.Background())
		require.NoError(t, err)
		require.True(t, acquired2)
		require.EqualValues(t, 1, connector.opened.Load(), "subsequent acquire should reuse the unlocked pooled connection")
		lease2.Release()
	})
}
