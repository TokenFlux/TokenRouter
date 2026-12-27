package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"

	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
)

// dashboard_aggregation_repo.go binds the UTC rollup store and manages usage
// retention, partition creation and billing deduplication archival. Partition
// drops recompute affected user activity in the same transaction.

// usageLogsCleanupBatchSize limits each nonpartitioned retention delete;
// smaller affected counts end the current cleanup pass.
const usageLogsCleanupBatchSize = 10000

// AggregationStore maintains multidimensional rollups through a
// caller-selected SQL executor.
type AggregationStore struct {
	// archiveDedup is bound by app to billing archival; a nil binding makes
	// CleanupUsageBillingDedup fail before any archival call is attempted.
	archiveDedup func(context.Context, time.Time) error // billing archive callback
	// sql selects transaction ownership. Range methods begin and finish a
	// transaction for *sql.DB; other executors remain controlled by their caller.
	sql infrapostgres.Executor // aggregation SQL execution source
}

// NewDashboardAggregationRepository binds maintenance and aggregation to
// PostgreSQL. Other drivers cannot execute the rollup or partition SQL.
func NewDashboardAggregationRepository(db *sql.DB, archive func(context.Context, time.Time) error) *AggregationStore {
	if db == nil {
		return nil
	}
	if !isPostgresDriver(db) {
		logging.LegacyPrintf("repository.dashboard_aggregation", "[DashboardAggregation] Non-PostgreSQL driver detected, pre-aggregation disabled")
		return nil
	}
	return &AggregationStore{sql: db, archiveDedup: archive}
}

// NewAggregationStoreWithSQL uses the caller's executor for rollup work.
// Maintenance with billing archival requires the application constructor.
func NewAggregationStoreWithSQL(q infrapostgres.Executor) *AggregationStore {
	return &AggregationStore{sql: q}
}

// isPostgresDriver reports whether db exposes the concrete *pq.Driver used by
// this aggregation adapter. Nil returns false, and wrapped drivers need their
// own support even when they ultimately connect to PostgreSQL.
func isPostgresDriver(db *sql.DB) bool {
	if db == nil {
		return false
	}
	_, ok := db.Driver().(*pq.Driver)
	return ok
}

// CleanupUsageLogs removes retained raw usage by the table's storage layout.
// Ordinary tables delete records before cutoff in batches of
// usageLogsCleanupBatchSize until a batch is short. Partitioned tables delegate
// whole-month removal, retaining the cutoff month. SQL errors stop the pass,
// and the supplied executor determines whether earlier deletions remain
// committed.
func (r *AggregationStore) CleanupUsageLogs(ctx context.Context, cutoff time.Time) error {
	isPartitioned, err := r.isUsageLogsPartitioned(ctx)
	if err != nil {
		return err
	}
	if isPartitioned {
		return r.dropUsageLogsPartitions(ctx, cutoff)
	}
	for {
		res, err := r.sql.ExecContext(ctx, `
			WITH victims AS (
				SELECT ctid
				FROM usage_logs
				WHERE created_at < $1
				LIMIT $2
			)
			DELETE FROM usage_logs
			WHERE ctid IN (SELECT ctid FROM victims)
		`, cutoff.UTC(), usageLogsCleanupBatchSize)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		// A full batch can leave more victims for the next pass.
		if affected < usageLogsCleanupBatchSize {
			return nil
		}
	}
}

// CleanupUsageBillingDedup calls the billing archive callback bound by app with
// cutoff unchanged. An absent callback returns a binding error; the callback
// owns archival ordering and any database transaction.
func (r *AggregationStore) CleanupUsageBillingDedup(ctx context.Context, cutoff time.Time) error {
	if r.archiveDedup == nil {
		return fmt.Errorf("billing dedup archive is not bound")
	}
	return r.archiveDedup(ctx, cutoff)
}

// EnsureUsageLogsPartitions creates the previous, current, and next UTC month
// partitions around now. A nonpartitioned usage_logs table needs no work;
// creation proceeds in that order and returns the first failure.
func (r *AggregationStore) EnsureUsageLogsPartitions(ctx context.Context, now time.Time) error {
	isPartitioned, err := r.isUsageLogsPartitioned(ctx)
	if err != nil || !isPartitioned {
		return err
	}
	// Align partition names to UTC months even when now uses a local zone.
	monthStart := truncateToMonthUTC(now)
	prevMonth := monthStart.AddDate(0, -1, 0)
	nextMonth := monthStart.AddDate(0, 1, 0)

	for _, m := range []time.Time{prevMonth, monthStart, nextMonth} {
		if err := r.createUsageLogsPartition(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

// isUsageLogsPartitioned queries PostgreSQL's catalogs for a partitioned table
// named usage_logs. Query failures propagate so retention does not choose a
// deletion strategy from an unavailable catalog result.
func (r *AggregationStore) isUsageLogsPartitioned(ctx context.Context) (bool, error) {
	query := `
		SELECT EXISTS(
			SELECT 1
			FROM pg_partitioned_table pt
			JOIN pg_class c ON c.oid = pt.partrelid
			WHERE c.relname = 'usage_logs'
		)
	`
	var partitioned bool
	if err := infrapostgres.ScanSingleRow(ctx, r.sql, query, nil, &partitioned); err != nil {
		return false, err
	}
	return partitioned, nil
}

// dropUsageLogsPartitions removes direct usage_logs children whose
// usage_logs_YYYYMM names precede cutoff's UTC month. Unknown prefixes and
// unparsable months remain untouched. The cutoff month is retained as a whole,
// including records older than a midmonth cutoff.
//
// Discovery rows are exhausted and closed before mutation so a transaction can
// reuse its connection. Discovery matches parent names across schemas; each
// quoted child name resolves under the active search_path. The drop function
// validates that resolved table and rebuilds activity during removal, so
// callers need catalog discovery and name lookup to refer to the same parent.
// Their transaction scope determines whether several removals commit together.
func (r *AggregationStore) dropUsageLogsPartitions(ctx context.Context, cutoff time.Time) error {
	rows, err := r.sql.QueryContext(ctx, `
		SELECT c.relname
		FROM pg_inherits
		JOIN pg_class c ON c.oid = pg_inherits.inhrelid
		JOIN pg_class p ON p.oid = pg_inherits.inhparent
		WHERE p.relname = 'usage_logs'
	`)
	if err != nil {
		return err
	}
	// Close discovery rows on scan or iteration failure before returning that
	// primary error; successful discovery also checks an explicit Close before
	// dropping partitions.
	defer func() {
		_ = rows.Close()
	}()

	cutoffMonth := truncateToMonthUTC(cutoff)
	var obsolete []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		// Child partitions may use names outside the monthly convention. Retain those
		// targets because their deletion age cannot be inferred from this name.
		if !strings.HasPrefix(name, "usage_logs_") {
			continue
		}
		suffix := strings.TrimPrefix(name, "usage_logs_")
		month, err := time.Parse("200601", suffix)
		// A nonmonthly suffix does not establish a retention interval. Keep that
		// partition and continue discovering targets with parseable UTC month names.
		if err != nil {
			continue
		}
		month = month.UTC()
		// Retain the cutoff month because partition deletion removes every contained
		// record.
		if month.Before(cutoffMonth) {
			obsolete = append(obsolete, name)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Finish the discovery result before executing on its transaction connection;
	// closing failure stops partition mutation while no drop has been attempted.
	if err := rows.Close(); err != nil {
		return err
	}
	for _, name := range obsolete {
		// Quoting retains the child's identifier spelling for search_path lookup.
		// The database function then validates the resolved table and rebuilds
		// activity because a drop bypasses row-deletion triggers.
		if _, err := r.sql.ExecContext(ctx, "SELECT usage_drop_partition_with_activity($1)", pq.QuoteIdentifier(name)); err != nil {
			return err
		}
	}
	return nil
}

// createUsageLogsPartition requests a usage_logs_YYYYMM partition for month's
// UTC calendar month. IF NOT EXISTS skips creation when the table name already
// exists; the upper date is next month's start, and identifiers and date
// literals are quoted before execution.
func (r *AggregationStore) createUsageLogsPartition(ctx context.Context, month time.Time) error {
	monthStart := truncateToMonthUTC(month)
	nextMonth := monthStart.AddDate(0, 1, 0)
	name := fmt.Sprintf("usage_logs_%s", monthStart.Format("200601"))
	query := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s PARTITION OF usage_logs FOR VALUES FROM (%s) TO (%s)",
		pq.QuoteIdentifier(name),
		pq.QuoteLiteral(monthStart.Format("2006-01-02")),
		pq.QuoteLiteral(nextMonth.Format("2006-01-02")),
	)
	_, err := r.sql.ExecContext(ctx, query)
	return err
}

// truncateToMonthUTC returns UTC midnight on the first day of t's UTC month.
// Converting t before extracting its date makes partition naming and retention
// compare the same UTC month.
func truncateToMonthUTC(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}
