package postgres_test

import (
	"context"
	"errors"
	"testing"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/internal/payment/postgres"
)

// TestOrderStoreHasAuditPropagatesErrors verifies that HasAudit distinguishes
// present rows, absent rows, and database query failures instead of returning
// false on error.
func TestOrderStoreHasAuditPropagatesErrors(t *testing.T) {
	t.Parallel()

	queryErr := errors.New("connection reset by peer")
	tests := []struct {
		name    string // scenario label
		rows    int    // count returned when err is nil
		err     error  // injected query error
		wantOK  bool   // expected presence result
		wantErr error  // expected wrapped error
	}{
		{name: "present", rows: 1, wantOK: true},
		{name: "absent", rows: 0, wantOK: false},
		{name: "query_error", err: queryErr, wantOK: false, wantErr: queryErr},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			client := ent.NewClient(ent.Driver(sql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })

			expect := mock.ExpectQuery(`SELECT COUNT`).WithArgs("42", "SUBSCRIPTION_ASSIGNED")
			if tt.err != nil {
				expect.WillReturnError(tt.err)
			} else {
				expect.WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tt.rows))
			}

			store := postgres.NewOrderStore(client, postgres.OrderStoreRuntime{})
			got, err := store.HasAudit(context.Background(), 42, "SUBSCRIPTION_ASSIGNED")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.wantOK, got)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
