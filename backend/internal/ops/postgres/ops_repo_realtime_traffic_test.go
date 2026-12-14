package postgres

import (
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// ops_repo_realtime_traffic_test.go protects the shared traffic query plan and read count.

// TestQueryTrafficRatesUsesBareStatusAndRankingCoverPredicate executes the raw
// realtime query against sqlmock. It protects the covering-index predicate on
// usage_logs without non-indexed request_source references, bare status_code
// comparison on ops_error_logs, and one statement for all rates.
func TestQueryTrafficRatesUsesBareStatusAndRankingCoverPredicate(t *testing.T) {
	var capturedSQL string
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherFunc(func(expectedSQL, actualSQL string) error {
		capturedSQL = actualSQL
		return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
	})))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := &Store{db: db}
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	end := start.Add(5 * time.Minute)

	mock.ExpectQuery(`FROM usage_logs ul[\s\S]+WHERE ul\.created_at >= \$1 AND ul\.created_at < \$2\s+AND ul\.user_id IS NOT NULL[\s\S]+FROM ops_error_logs[\s\S]+AND status_code >= 400`).
		WithArgs(start, end, start, end).
		WillReturnRows(sqlmock.NewRows([]string{"requests", "tokens", "qps", "tps", "peak_qps", "peak_tps"}).AddRow(150, 3600, 0, 0, 2.5, 60))

	summary, err := repo.GetRealtimeTrafficSummary(t.Context(), &ops.OpsDashboardFilter{StartTime: start, EndTime: end})
	require.NoError(t, err)
	require.NotContains(t, capturedSQL, "request_source")
	require.Zero(t, summary.TPS.Current)
	require.Equal(t, 12.0, summary.TPS.Avg)
	require.InDelta(t, 2.5, *summary.QPS.Peak, 0.0001)
	require.InDelta(t, 60.0, *summary.TPS.Peak, 0.0001)
	require.NoError(t, mock.ExpectationsWereMet())
}
