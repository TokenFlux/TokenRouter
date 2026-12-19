package postgres

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	dbprovider "github.com/TokenFlux/TokenRouter/ent/provider"
	_ "github.com/TokenFlux/TokenRouter/ent/runtime"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

type recordedMembershipEvent struct {
	event      ProviderEvent
	providerID *int64
	groupID    *int64
	payload    any
	exec       postgresinfra.Executor
}

type membershipEventsStub struct {
	writes    []recordedMembershipEvent
	syncedIDs []int64
	writeErr  error
	onWrite   func(context.Context, postgresinfra.Executor, ProviderEvent, *int64, any) error
	onSync    func(context.Context, int64)
}

func (s *membershipEventsStub) Name(event ProviderEvent) string {
	switch event {
	case ProviderChanged:
		return "provider_changed"
	case ProviderGroupsChanged:
		return "provider_groups_changed"
	default:
		return "other"
	}
}

func (s *membershipEventsStub) Write(ctx context.Context, exec postgresinfra.Executor, event ProviderEvent, providerID, groupID *int64, payload any) error {
	s.writes = append(s.writes, recordedMembershipEvent{
		event:      event,
		providerID: providerID,
		groupID:    groupID,
		payload:    payload,
		exec:       exec,
	})
	if s.onWrite != nil {
		return s.onWrite(ctx, exec, event, providerID, payload)
	}
	return s.writeErr
}

func (s *membershipEventsStub) GroupPayload(ids []int64) any {
	return append([]int64(nil), ids...)
}

func (s *membershipEventsStub) SyncOne(ctx context.Context, id int64) {
	s.syncedIDs = append(s.syncedIDs, id)
	if s.onSync != nil {
		s.onSync(ctx, id)
	}
}

func (s *membershipEventsStub) SyncMany(context.Context, []int64) {}

func (s *membershipEventsStub) Drop(context.Context, int64) {}

func newMembershipTestStore(t *testing.T, events *membershipEventsStub) (*ProviderStore, *dbent.Client, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	store := NewProviderStore(client, nil, ProviderStoreOptions{
		Events:         events,
		OllamaIdentity: func(*acctcore.Record) bool { return false },
	})
	return store, client, mock
}

func providerGroupRows(providerID int64, groupIDs ...int64) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"created_at", "provider_id", "group_id"})
	now := time.Now()
	for _, gid := range groupIDs {
		rows.AddRow(now, providerID, gid)
	}
	return rows
}

// TestBindGroupsClearsNonEmptyMembershipsWithTransactionalOutbox verifies that
// clearing a provider's memberships to empty deletes old rows, enqueues
// ProviderGroupsChanged with all removed group IDs inside the transaction
// before commit, and invokes afterChange only after commit.
func TestBindGroupsClearsNonEmptyMembershipsWithTransactionalOutbox(t *testing.T) {
	var order []string
	events := &membershipEventsStub{
		onWrite: func(ctx context.Context, exec postgresinfra.Executor, _ ProviderEvent, _ *int64, _ any) error {
			order = append(order, "outbox")
			require.NotNil(t, dbent.TxFromContext(ctx), "outbox write must run inside transaction context")
			_, err := exec.ExecContext(ctx, "INSERT INTO scheduler_outbox VALUES ($1)", "ok")
			return err
		},
		onSync: func(ctx context.Context, _ int64) {
			order = append(order, "afterChange")
			require.Nil(t, dbent.TxFromContext(ctx), "afterChange must use caller base context")
		},
	}
	store, _, mock := newMembershipTestStore(t, events)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(7)).
		WillReturnRows(providerGroupRows(7, 10, 20))
	mock.ExpectExec(`DELETE FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`INSERT INTO scheduler_outbox VALUES \(\$1\)`).
		WithArgs("ok").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	err := store.BindGroups(context.Background(), 7, []int64{})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, events.writes, 1)
	require.Equal(t, ProviderGroupsChanged, events.writes[0].event)
	require.Equal(t, int64(7), *events.writes[0].providerID)
	require.Equal(t, []int64{10, 20}, events.writes[0].payload)
	require.Equal(t, []int64{7}, events.syncedIDs)
	require.Equal(t, []string{"outbox", "afterChange"}, order)
}

// TestBindGroupsEmptyToEmptySkipsOutboxAndAfterChange ensures clearing an
// already ungrouped provider performs no delete, outbox write, or callback.
func TestBindGroupsEmptyToEmptySkipsOutboxAndAfterChange(t *testing.T) {
	events := &membershipEventsStub{}
	store, _, mock := newMembershipTestStore(t, events)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(7)).
		WillReturnRows(providerGroupRows(7))
	mock.ExpectCommit()

	err := store.BindGroups(context.Background(), 7, []int64{})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Empty(t, events.writes)
	require.Empty(t, events.syncedIDs)
}

// TestBindGroupsRollsBackWhenOutboxWriteFails verifies that an outbox enqueue
// error aborts the locally opened transaction and suppresses afterChange.
func TestBindGroupsRollsBackWhenOutboxWriteFails(t *testing.T) {
	enqueueErr := errors.New("outbox insert failed")
	events := &membershipEventsStub{writeErr: enqueueErr}
	store, _, mock := newMembershipTestStore(t, events)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(9)).
		WillReturnRows(providerGroupRows(9, 10))
	mock.ExpectExec(`DELETE FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(9)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()

	err := store.BindGroups(context.Background(), 9, []int64{})
	require.ErrorIs(t, err, enqueueErr)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Empty(t, events.syncedIDs)
}

// TestBindGroupsJoinsContextTransactionAndDefersAfterChange checks that
// BindGroups participates in an enclosing context transaction without
// committing it or invoking afterChange prematurely.
func TestBindGroupsJoinsContextTransactionAndDefersAfterChange(t *testing.T) {
	events := &membershipEventsStub{
		onWrite: func(ctx context.Context, exec postgresinfra.Executor, _ ProviderEvent, _ *int64, _ any) error {
			_, err := exec.ExecContext(ctx, "INSERT INTO scheduler_outbox VALUES ($1)", "outer")
			return err
		},
	}
	store, client, mock := newMembershipTestStore(t, events)

	mock.ExpectBegin()
	tx, err := client.Tx(context.Background())
	require.NoError(t, err)
	txCtx := dbent.NewTxContext(context.Background(), tx)

	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(11)).
		WillReturnRows(providerGroupRows(11, 30))
	mock.ExpectExec(`DELETE FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(11)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO scheduler_outbox VALUES \(\$1\)`).
		WithArgs("outer").
		WillReturnResult(sqlmock.NewResult(1, 1))

	err = store.BindGroups(txCtx, 11, []int64{})
	require.NoError(t, err)
	require.Empty(t, events.syncedIDs)
	require.Len(t, events.writes, 1)
	require.Equal(t, []int64{30}, events.writes[0].payload)

	mock.ExpectCommit()
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func providerEntityRows(id int64, name string, now time.Time) *sqlmock.Rows {
	values := make([]driver.Value, len(dbprovider.Columns))
	for i, col := range dbprovider.Columns {
		switch col {
		case dbprovider.FieldID:
			values[i] = id
		case dbprovider.FieldCreatedAt, dbprovider.FieldUpdatedAt:
			values[i] = now
		case dbprovider.FieldName:
			values[i] = name
		case dbprovider.FieldPlatform:
			values[i] = capability.PlatformOpenAI
		case dbprovider.FieldType:
			values[i] = capability.ProviderTypeAPIKey
		case dbprovider.FieldCredentials, dbprovider.FieldExtra:
			values[i] = []byte(`{}`)
		case dbprovider.FieldConcurrency, dbprovider.FieldPriority:
			values[i] = 1
		case dbprovider.FieldRateMultiplier:
			values[i] = 1.0
		case dbprovider.FieldStatus:
			values[i] = acctcore.StatusActive
		case dbprovider.FieldErrorMessage, dbprovider.FieldTempUnschedulableReason, dbprovider.FieldSessionWindowStatus:
			values[i] = ""
		case dbprovider.FieldAutoPauseOnExpired:
			values[i] = false
		case dbprovider.FieldSchedulable:
			values[i] = true
		default:
			values[i] = nil
		}
	}
	return sqlmock.NewRows(dbprovider.Columns).AddRow(values...)
}

func expectConfigurationUpdateQueries(mock sqlmock.Sqlmock, id int64, now time.Time) {
	mock.ExpectQuery(`SELECT id FROM providers WHERE id=\$1 AND deleted_at IS NULL FOR NO KEY UPDATE`).
		WithArgs(id).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(id))
	mock.ExpectQuery(`SELECT .* FROM "providers" WHERE "providers"\."id" = \$1 AND "providers"\."deleted_at" IS NULL`).
		WithArgs(id).
		WillReturnRows(providerEntityRows(id, "before", now))
	mock.ExpectQuery(`(?s)SELECT.*FROM providers.*WHERE id = \$1 AND deleted_at IS NULL.*FOR NO KEY UPDATE`).
		WithArgs(id, sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"a", "b", "c", "d", "e"}).AddRow(false, true, nil, nil, nil))
	mock.ExpectExec(`UPDATE "providers" SET .* WHERE "id" = \$`).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT .* FROM "providers" WHERE "id" = \$1`).
		WithArgs(id).
		WillReturnRows(providerEntityRows(id, "after", now))
}

// TestBindGroupsReplacesMembershipsWithUnionPayload verifies that replacing
// existing memberships emits ProviderGroupsChanged for the union of former and
// selected group IDs inside the transaction before commit, then runs
// afterChange after commit.
func TestBindGroupsReplacesMembershipsWithUnionPayload(t *testing.T) {
	events := &membershipEventsStub{
		onWrite: func(ctx context.Context, exec postgresinfra.Executor, _ ProviderEvent, _ *int64, _ any) error {
			require.NotNil(t, dbent.TxFromContext(ctx))
			_, err := exec.ExecContext(ctx, "INSERT INTO scheduler_outbox VALUES ($1)", "replace")
			return err
		},
	}
	store, _, mock := newMembershipTestStore(t, events)

	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(8)).
		WillReturnRows(providerGroupRows(8, 10))
	mock.ExpectExec(`DELETE FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(8)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO "provider_groups"`).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`INSERT INTO scheduler_outbox VALUES \(\$1\)`).
		WithArgs("replace").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	err := store.BindGroups(context.Background(), 8, []int64{20, 30})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, events.writes, 1)
	require.Equal(t, []int64{10, 20, 30}, events.writes[0].payload)
	require.Equal(t, []int64{8}, events.syncedIDs)
}

// TestUpdateConfigurationWithGroupsCommitsAtomically verifies that updating
// configuration and clearing memberships share a single transaction, enqueue
// both outbox events before commit, and call afterChange once after commit.
func TestUpdateConfigurationWithGroupsCommitsAtomically(t *testing.T) {
	var order []string
	events := &membershipEventsStub{
		onWrite: func(ctx context.Context, exec postgresinfra.Executor, event ProviderEvent, _ *int64, _ any) error {
			require.NotNil(t, dbent.TxFromContext(ctx))
			label := "changed"
			if event == ProviderGroupsChanged {
				label = "groups"
			}
			order = append(order, label)
			_, err := exec.ExecContext(ctx, "INSERT INTO scheduler_outbox VALUES ($1)", label)
			return err
		},
		onSync: func(ctx context.Context, _ int64) {
			require.Nil(t, dbent.TxFromContext(ctx))
			order = append(order, "afterChange")
		},
	}
	store, _, mock := newMembershipTestStore(t, events)
	now := time.Now().UTC().Truncate(time.Second)

	mock.ExpectBegin()
	expectConfigurationUpdateQueries(mock, 15, now)
	mock.ExpectExec(`INSERT INTO scheduler_outbox VALUES \(\$1\)`).
		WithArgs("changed").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(15)).
		WillReturnRows(providerGroupRows(15, 10, 20))
	mock.ExpectExec(`DELETE FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(15)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectExec(`INSERT INTO scheduler_outbox VALUES \(\$1\)`).
		WithArgs("groups").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()

	record := &acctcore.Record{
		ID:       15,
		Name:     "after",
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
		Status:   acctcore.StatusActive,
	}
	err := store.UpdateConfigurationWithGroups(context.Background(), record, acctcore.ConfigurationChange{Fields: acctcore.ConfigName}, []int64{})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, []string{"changed", "groups", "afterChange"}, order)
	require.Equal(t, []int64{15}, events.syncedIDs)
	require.Equal(t, []int64{10, 20}, events.writes[1].payload)
}

// TestUpdateConfigurationWithGroupsRollsBackOnBindFailure confirms that a
// failure during BindGroups after UpdateConfiguration succeeds rolls back the
// entire shared transaction without invoking afterChange.
func TestUpdateConfigurationWithGroupsRollsBackOnBindFailure(t *testing.T) {
	bindErr := errors.New("delete provider_groups failed")
	events := &membershipEventsStub{}
	store, _, mock := newMembershipTestStore(t, events)
	now := time.Now().UTC().Truncate(time.Second)

	mock.ExpectBegin()
	expectConfigurationUpdateQueries(mock, 16, now)
	mock.ExpectQuery(`SELECT .* FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(16)).
		WillReturnRows(providerGroupRows(16, 10))
	mock.ExpectExec(`DELETE FROM "provider_groups" WHERE "provider_groups"\."provider_id" = \$1`).
		WithArgs(int64(16)).
		WillReturnError(bindErr)
	mock.ExpectRollback()

	record := &acctcore.Record{
		ID:       16,
		Name:     "after",
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
		Status:   acctcore.StatusActive,
	}
	err := store.UpdateConfigurationWithGroups(context.Background(), record, acctcore.ConfigurationChange{Fields: acctcore.ConfigName}, []int64{})
	require.ErrorIs(t, err, bindErr)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Empty(t, events.syncedIDs)
}
