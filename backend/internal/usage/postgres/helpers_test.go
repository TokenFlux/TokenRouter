package postgres

import (
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

// SQL-mock repository tests choose regular-expression matching so query
// fragments and bound values can be asserted separately.

// newSQLMock returns a regex-matching database mock and registers database-close
// cleanup. Creation failures stop the test; cleanup ignores close errors, while
// each test remains responsible for checking its expected queries.
func newSQLMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, m, e := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, e)
	// Register cleanup before returning the mock so an assertion failure cannot
	// retain its database handle; cleanup ignores any later Close error.
	t.Cleanup(func() { _ = db.Close() })
	return db, m
}
