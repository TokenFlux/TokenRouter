package postgres

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	postgresinfra "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	acctcore "github.com/TokenFlux/TokenRouter/internal/provider"
)

const (
	// stateSyncNone relies on the transactional scheduler_outbox row alone.
	stateSyncNone stateSyncMode = iota
	// stateSyncAfterCommit synchronizes the snapshot only when the row changed.
	stateSyncAfterCommit
	// stateSyncAfterCommitEvenIfUnchanged synchronizes the snapshot even when a
	// conditional write matched zero rows (for example, a later reset won).
	stateSyncAfterCommitEvenIfUnchanged
	// stateSyncDetachedAfterCommit synchronizes with a short context detached
	// from caller cancellation when the row changed.
	stateSyncDetachedAfterCommit
)

// legacyResponsesWSExtraKeys lists superseded OpenAI WebSocket Extra flags
// retired during bulk protocol updates and Extra normalization.
var legacyResponsesWSExtraKeys = []string{
	"openai_oauth_responses_websockets_v2_mode",
	"openai_apikey_responses_websockets_v2_mode",
	"openai_oauth_responses_websockets_v2_enabled",
	"openai_apikey_responses_websockets_v2_enabled",
	"responses_websockets_v2_enabled",
	"openai_ws_enabled",
	"openai_ws_force_http",
}

// provider_state_tx.go centralizes transactional provider mutations, atomic
// scheduler_outbox writes (preserving dedup_key through ProviderEvents.Write),
// expected-version predicates, and shared SQL helpers for stripping deprecated
// and proxy-scoped Extra keys.

// stateSyncMode selects post-commit immediate snapshot synchronization for a
// single-provider state mutation executed outside a caller-owned context tx.
type stateSyncMode uint8

// sqlTxBeginner matches *sql.DB so unit tests without an Ent client still wrap
// state updates and outbox inserts in a single SQL transaction.
type sqlTxBeginner interface {
	BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error)
}

// runInProviderTx runs fn inside an existing Ent context transaction, a newly
// opened Ent transaction, a transaction-bound Ent client (ErrTxStarted), or a
// newly opened *sql.Tx when no Ent client is configured. Plain non-transactional
// executors (used in SQL-recording unit tests) run directly. It reports whether
// an outer Ent context transaction owned commit and publication.
func (r *ProviderStore) runInProviderTx(
	ctx context.Context,
	fn func(txCtx context.Context, client *dbent.Client, exec postgresinfra.Executor) error,
) (bool, error) {
	if r == nil || (r.client == nil && r.sql == nil) {
		return false, errors.New("provider repository SQL executor is not configured")
	}
	if contextTx := dbent.TxFromContext(ctx); contextTx != nil {
		txClient := contextTx.Client()
		return true, fn(ctx, txClient, txClient)
	}
	if r.client != nil {
		tx, err := r.client.Tx(ctx)
		if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
			return false, err
		}
		if tx != nil {
			defer func() { _ = tx.Rollback() }()
			txCtx := dbent.NewTxContext(ctx, tx)
			txClient := tx.Client()
			if err := fn(txCtx, txClient, txClient); err != nil {
				return false, err
			}
			return false, tx.Commit()
		}
		return false, fn(ctx, r.client, r.client)
	}
	if beginner, ok := r.sql.(sqlTxBeginner); ok {
		sqlTx, err := beginner.BeginTx(ctx, nil)
		if err != nil {
			return false, err
		}
		defer func() { _ = sqlTx.Rollback() }()
		if err := fn(ctx, nil, sqlTx); err != nil {
			return false, err
		}
		return false, sqlTx.Commit()
	}
	return false, fn(ctx, nil, r.sql)
}

// runStateUpdateWithOutbox runs update and, when update reports changed=true,
// enqueues a deduplicated ProviderChanged outbox row in the same transaction.
// When no outer context transaction owns commit, the requested snapshot sync
// runs after the local transaction commits.
func (r *ProviderStore) runStateUpdateWithOutbox(
	ctx context.Context,
	providerID int64,
	syncMode stateSyncMode,
	update func(txCtx context.Context, client *dbent.Client, exec postgresinfra.Executor) (bool, error),
) (bool, error) {
	var changed bool
	inContextTx, err := r.runInProviderTx(ctx, func(txCtx context.Context, client *dbent.Client, exec postgresinfra.Executor) error {
		var updateErr error
		changed, updateErr = update(txCtx, client, exec)
		if updateErr != nil {
			return updateErr
		}
		if !changed {
			return nil
		}
		return r.enqueue(txCtx, exec, ProviderChanged, &providerID, nil, nil)
	})
	if err != nil {
		return false, err
	}
	if !inContextTx {
		switch syncMode {
		case stateSyncAfterCommit:
			if changed {
				r.afterChange(ctx, providerID)
			}
		case stateSyncAfterCommitEvenIfUnchanged:
			r.afterChange(ctx, providerID)
		case stateSyncDetachedAfterCommit:
			if changed {
				r.afterChangeDetached(ctx, providerID)
			}
		}
	}
	return changed, nil
}

// execAffectsRow runs query through exec and reports whether at least one row
// was affected.
func execAffectsRow(ctx context.Context, exec postgresinfra.Executor, query string, args ...any) (bool, error) {
	result, err := exec.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return affected > 0, nil
}

// appendExpectedVersionClause appends "<column> = $N" and expectedVersion to
// args when expectedVersion is positive. Zero skips the version predicate so
// callers carrying unversioned snapshots (for example, legacy stubs or Redis
// records without Version populated) keep their identity predicates intact.
func appendExpectedVersionClause(where string, args []any, column string, expectedVersion int64) (string, []any) {
	if expectedVersion <= 0 {
		return where, args
	}
	args = append(args, expectedVersion)
	clause := column + " = $" + strconv.Itoa(len(args))
	if where == "" {
		return clause, args
	}
	return where + " AND " + clause, args
}

// stripJSONBKeysSQL appends PostgreSQL jsonb `-` removal clauses for each key.
func stripJSONBKeysSQL(expr string, keys []string) string {
	var b strings.Builder
	_, _ = b.WriteString(expr)
	for _, key := range keys {
		_, _ = b.WriteString(" - '")
		_, _ = b.WriteString(strings.ReplaceAll(key, "'", "''"))
		_ = b.WriteByte('\'')
	}
	return b.String()
}

// stripDeprecatedExtraKeysSQL returns expr with every retired key declared in
// acctcore.DeprecatedExtraKeys removed via PostgreSQL's jsonb `-` operator.
func stripDeprecatedExtraKeysSQL(expr string) string {
	return stripJSONBKeysSQL(expr, acctcore.DeprecatedExtraKeys)
}

// stripLegacyResponsesWSExtraKeysSQL returns expr with every retired OpenAI
// WebSocket compatibility key removed via PostgreSQL's jsonb `-` operator.
func stripLegacyResponsesWSExtraKeysSQL(expr string) string {
	return stripJSONBKeysSQL(expr, legacyResponsesWSExtraKeys)
}

// stripProxyScopedSnapshotExtraKeysSQL removes proxy-dependent usage snapshots
// for the platform/type of each updated provider row.
func stripProxyScopedSnapshotExtraKeysSQL(expr string) string {
	return "CASE" +
		" WHEN platform IN ('openai', 'anthropic') AND type = 'apikey'" +
		" THEN (" + expr + ") - '" + acctcore.OllamaCloudUsageSnapshotExtraKey + "'" +
		" WHEN " + usageMonitorPlatformsSQLPredicate() + " AND type = 'apikey'" +
		" THEN (" + expr + ") - '" + acctcore.UsageMonitorSnapshotExtraKey + "'" +
		" ELSE " + expr +
		" END"
}

// stripDeprecatedAndProxyScopedExtraKeysSQL removes both proxy-scoped usage
// snapshots and retired Extra keys using the canonical key lists.
func stripDeprecatedAndProxyScopedExtraKeysSQL(expr string) string {
	return stripDeprecatedExtraKeysSQL("(" + stripProxyScopedSnapshotExtraKeysSQL(expr) + ")")
}
