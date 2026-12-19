package postgres

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// Covered analytics queries must keep raw edges, hourly timestamps, and daily
// date parameters distinct. Mocked state and SQL shapes check source selection,
// current payer identity, owned-team parameter ordering, and named-zone binding;
// these tests inspect generated queries and decoded rows rather than executing
// PostgreSQL bucket calculations.

// TestResolveUsageAnalyticsWindowUsesCoveredMiddle places coverage after the
// requested start and a watermark before its end. It checks the raw-edge,
// aggregate, and daily split instants.
func TestResolveUsageAnalyticsWindowUsesCoveredMiddle(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 15, 0, 0, time.UTC)
	end := time.Date(2026, 8, 4, 4, 30, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 2, 3, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 4, 4, 25, 0, 0, time.UTC)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))

	window, ok, err := repo.resolveUsageAnalyticsWindow(context.Background(), start, end)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, start, window.start)
	require.Equal(t, coverage, window.aggregateStart)
	require.Equal(t, time.Date(2026, 8, 4, 4, 0, 0, 0, time.UTC), window.aggregateEnd)
	require.Equal(t, time.Date(2026, 8, 4, 4, 0, 0, 0, time.UTC), window.rawTailStart)
	require.Equal(t, time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC), window.dailyStart)
	require.Equal(t, time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC), window.dailyEnd)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBuildUsageAnalyticsQueryUsesHalfOpenRanges builds a daily-enabled window
// with raw head and tail. It checks half-open SQL fragments, requested-model
// normalization, and separate timestamp/date argument positions.
func TestBuildUsageAnalyticsQueryUsesHalfOpenRanges(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 15, 0, 0, time.UTC)
	end := time.Date(2026, 8, 3, 11, 45, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 1, 11, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 3, 11, 30, 0, 0, time.UTC)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))

	query, ok, err := repo.buildUsageAnalyticsQuery(context.Background(), usage.UsageLogFilters{}, start, end, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, query.cte, "ul.created_at >= $1 AND ul.created_at < $3")
	require.Contains(t, query.cte, "ul.created_at >= $5 AND ul.created_at < $2")
	require.Contains(t, query.cte, "bucket_date >= $8::date AND bucket_date < $9::date")
	require.Contains(t, query.cte, "bucket_start >= $3 AND bucket_start < $6")
	require.Contains(t, query.cte, "bucket_start >= $7 AND bucket_start < $4")
	require.Contains(t, query.cte, "COALESCE(NULLIF(TRIM(ul.model), ''), NULLIF(TRIM(ul.requested_model), ''), '')")
	require.Len(t, query.args, 9)
	require.Equal(t, time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC), query.args[5])
	require.Equal(t, time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC), query.args[6])
	require.Equal(t, "2026-08-02", query.args[7])
	require.Equal(t, "2026-08-03", query.args[8])
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBuildUsageAnalyticsQueryBeforeUTCMidnightKeepsTodayBoundary models Beijing
// midnight inside one UTC day. It checks an empty daily range and hourly split
// points at the requested start.
func TestBuildUsageAnalyticsQueryBeforeUTCMidnightKeepsTodayBoundary(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	// Beijing time 2026-08-06 00:00 to 03:30 is a partial window within one UTC
	// day.
	start := time.Date(2026, 8, 5, 16, 0, 0, 0, time.UTC)
	end := time.Date(2026, 8, 5, 19, 30, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 5, 19, 25, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))

	query, ok, err := repo.buildUsageAnalyticsQuery(context.Background(), usage.UsageLogFilters{}, start, end, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, query.args, 9)
	// Both hourly split points remain at the requested start when the date span is
	// empty, preventing the query from pulling prior UTC-hour buckets.
	require.Equal(t, start, query.args[5])
	require.Equal(t, start, query.args[6])
	require.Equal(t, "2026-08-05", query.args[7])
	require.Equal(t, "2026-08-05", query.args[8])
	require.Contains(t, query.cte, "bucket_date >= $8::date AND bucket_date < $9::date")
	require.Contains(t, query.cte, "bucket_start >= $3 AND bucket_start < $6")
	require.Contains(t, query.cte, "bucket_start >= $7 AND bucket_start < $4")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetAllGroupUsageSummaryFromAnalyticsIncludesYesterday supplies distinct
// retained, today, and yesterday group sums. It checks their merge into current
// groups, including a zero retained-total group.
func TestGetAllGroupUsageSummaryFromAnalyticsIncludesYesterday(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	now := time.Now().UTC()
	todayStart := now.AddDate(0, 0, -2).Truncate(24 * time.Hour)
	sourceOldest := todayStart.AddDate(0, 0, -7)
	watermark := now.Truncate(time.Hour)

	mock.ExpectQuery("(?s)SELECT source_oldest_at.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at"}).AddRow(sourceOldest))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, sourceOldest))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, sourceOldest))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, sourceOldest))
	mock.ExpectQuery("(?s)SELECT g.id, COALESCE\\(SUM\\(c.actual_cost\\), 0\\).*FROM groups g").
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "total_cost"}).
			AddRow(int64(1), 9.0).
			AddRow(int64(2), 0.0))
	mock.ExpectQuery("(?s)SELECT group_id, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "cost"}).
			AddRow(int64(1), 2.0).
			AddRow(int64(2), 1.0))
	mock.ExpectQuery("(?s)SELECT group_id, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "cost"}).
			AddRow(int64(1), 3.0))

	results, ok, err := repo.getAllGroupUsageSummaryFromAnalytics(context.Background(), todayStart)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []usage.GroupUsageSummary{
		{GroupID: 1, TodayCost: 2, YesterdayCost: 3, TotalCost: 9},
		{GroupID: 2, TodayCost: 1, YesterdayCost: 0, TotalCost: 0},
	}, results)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetAllGroupUsageSummaryFallbackIncludesYesterday supplies unavailable
// retained-source state around New York's spring date change. It checks
// raw-query parameters use the preceding calendar midnight and decodes yesterday
// charges.
func TestGetAllGroupUsageSummaryFallbackIncludesYesterday(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &Store{sql: db}
	location, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	todayStart := time.Date(2026, time.March, 9, 0, 0, 0, 0, location)
	yesterdayStart := time.Date(2026, time.March, 8, 0, 0, 0, 0, location)

	mock.ExpectQuery("(?s)SELECT source_oldest_at.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at"}).AddRow(nil))
	mock.ExpectQuery("(?s)SELECT.*AS total_cost.*AS today_cost.*AS yesterday_cost.*FROM groups g").
		WithArgs(todayStart, yesterdayStart).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "total_cost", "today_cost", "yesterday_cost"}).
			AddRow(int64(1), 9.0, 2.0, 3.0))

	results, err := repo.GetAllGroupUsageSummary(context.Background(), todayStart)
	require.NoError(t, err)
	require.Equal(t, []usage.GroupUsageSummary{
		{GroupID: 1, TodayCost: 2, YesterdayCost: 3, TotalCost: 9},
	}, results)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUsageAnalyticsFallbackWarningIsRateLimited resets one operation's shared
// warning timestamp. It checks eligibility initially and at one minute, with
// rejection just before the next permitted claim.
func TestUsageAnalyticsFallbackWarningIsRateLimited(t *testing.T) {
	operation := "test_rate_limit_analytics_fallback"
	started := time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC)
	// Isolate this operation from prior warning claims under the same shared lock
	// used by production, so the fixed timeline begins with no retained timestamp.
	usageAnalyticsFallbackLogState.Lock()
	delete(usageAnalyticsFallbackLogState.lastByOperation, operation)
	usageAnalyticsFallbackLogState.Unlock()
	t.Cleanup(func() {
		// Remove the test's warning claim under its owning mutex so later tests cannot
		// inherit state from this fixed-time eligibility scenario.
		usageAnalyticsFallbackLogState.Lock()
		delete(usageAnalyticsFallbackLogState.lastByOperation, operation)
		usageAnalyticsFallbackLogState.Unlock()
	})

	require.True(t, shouldLogUsageAnalyticsFallback(operation, started))
	require.False(t, shouldLogUsageAnalyticsFallback(operation, started.Add(59*time.Second)))
	require.True(t, shouldLogUsageAnalyticsFallback(operation, started.Add(time.Minute)))
}

// TestBuildUsageAnalyticsQueryWithoutDailyUsesContiguousArgs selects an
// hourly-only covered window. It checks that five time arguments suffice and the
// generated CTE contains no sixth parameter.
func TestBuildUsageAnalyticsQueryWithoutDailyUsesContiguousArgs(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(end, start))

	query, ok, err := repo.buildUsageAnalyticsQuery(context.Background(), usage.UsageLogFilters{}, start, end, false)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, query.args, 5)
	require.NotContains(t, query.cte, "$6")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBuildUsageAnalyticsQueryNumbersOwnedTeamFiltersContinuously combines
// ownership with all represented selectors. It checks sequential parameter
// positions for actor/team source branches and each post-combination filter.
func TestBuildUsageAnalyticsQueryNumbersOwnedTeamFiltersContinuously(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)
	requestType := int16(usage.RequestTypeStream)
	stream := true
	billingType := int8(1)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(end, start))
	mock.ExpectQuery("(?s)SELECT \\(.*SELECT tm.team_id.*team_memberships").
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(int64(9)))

	query, ok, err := repo.buildUsageAnalyticsQuery(context.Background(), usage.UsageLogFilters{
		UserID: 7, IncludeOwnedTeam: true, APIKeyID: 11, GroupID: 12, TeamID: 13,
		Model: "requested-model", ModelFilterSource: usage.ModelSourceRequested,
		RequestType: &requestType, Stream: &stream, BillingType: &billingType, BillingMode: "token",
	}, start, end, false)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, query.args, 15)
	require.Contains(t, query.cte, "user_id = $6")
	require.Contains(t, query.cte, "team_id = $7 AND user_id <> $6")
	require.Contains(t, query.where, "api_key_id = $8")
	require.Contains(t, query.where, "group_id = $9")
	require.Contains(t, query.where, "team_id = $10")
	require.Contains(t, query.where, "requested_model = $11")
	require.Contains(t, query.where, "request_type = $12")
	require.Contains(t, query.where, "stream = $13")
	require.Contains(t, query.where, "billing_type = $14")
	require.Contains(t, query.where, "billing_mode = $15")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBuildUsageAnalyticsQueryUsesIndexableOwnedTeamRawSource supplies a current
// owned team in a daily-enabled query. It checks separate actor/team raw
// branches and the matching combined-source predicate.
func TestBuildUsageAnalyticsQueryUsesIndexableOwnedTeamRawSource(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 15, 0, 0, time.UTC)
	end := time.Date(2026, 8, 2, 11, 45, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 1, 11, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 2, 11, 30, 0, 0, time.UTC)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery("(?s)SELECT \\(.*SELECT tm.team_id.*team_memberships").
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(int64(9)))

	query, ok, err := repo.buildUsageAnalyticsQuery(context.Background(), usage.UsageLogFilters{
		UserID: 7, IncludeOwnedTeam: true,
	}, start, end, true)
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, query.cte, "SELECT * FROM usage_logs WHERE user_id = $10")
	require.Contains(t, query.cte, "SELECT * FROM usage_logs WHERE team_id = $11 AND user_id <> $10")
	require.Contains(t, query.where, "user_id = $10 OR (team_id = $11 AND user_id <> $10)")
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBuildUsageAnalyticsQueryRejectsUnsupportedFilters requests provider,
// request-ID, raw-model, and upstream-model selectors. It checks that the
// builder declines aggregation with no error before needing a SQL executor.
func TestBuildUsageAnalyticsQueryRejectsUnsupportedFilters(t *testing.T) {
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{preAggregation: settings}
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	tests := []struct {
		name    string                // unsupported dimension case description
		filters usage.UsageLogFilters // supplied aggregation eligibility selectors
	}{
		{name: "提供商维度", filters: usage.UsageLogFilters{ProviderID: 1}},
		{name: "请求编号", filters: usage.UsageLogFilters{RequestID: "request-1"}},
		{name: "默认模型语义", filters: usage.UsageLogFilters{Model: "mapped-model"}},
		{name: "上游模型", filters: usage.UsageLogFilters{Model: "upstream-model", ModelFilterSource: usage.ModelSourceUpstream}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, ok, err := repo.buildUsageAnalyticsQuery(context.Background(), test.filters, start, end, true)
			require.NoError(t, err)
			require.False(t, ok)
		})
	}
}

// TestGetModelStatsFromAnalyticsRejectsUnsupportedGrouping requests upstream and
// mapping model dimensions on an unconfigured store. It checks aggregation
// declines both groupings with no execution error.
func TestGetModelStatsFromAnalyticsRejectsUnsupportedGrouping(t *testing.T) {
	repo := &Store{}
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	for _, source := range []string{usage.ModelSourceUpstream, usage.ModelSourceMapping} {
		_, ok, err := repo.getModelStatsFromAnalytics(context.Background(), start, end, usage.UsageLogFilters{
			ModelFilterSource: source,
		})
		require.NoError(t, err)
		require.False(t, ok)
	}
}

// TestGetUserSpendingRankingFromAnalyticsReturnsCurrentUsername supplies one
// grouped payer row with current identity values. It checks decoded ranking
// fields and total charges from the mocked joined query.
func TestGetUserSpendingRankingFromAnalyticsReturnsCurrentUsername(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)

	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(end, start))
	mock.ExpectQuery("(?s)user_spend AS \\(.*SELECT billing_user_id AS user_id.*GROUP BY billing_user_id.*COALESCE\\(u.username, ''\\)").
		WillReturnRows(sqlmock.NewRows([]string{
			"user_id", "email", "username", "actual_cost", "requests", "tokens",
			"total_actual_cost", "total_requests", "total_tokens",
		}).AddRow(int64(7), "rank@example.com", "rank-user", 12.5, int64(9), int64(900), 12.5, int64(9), int64(900)))

	got, ok, err := repo.getUserSpendingRankingFromAnalytics(context.Background(), start, end, 12)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []usage.UserSpendingRankingItem{
		{UserID: 7, Email: "rank@example.com", Username: "rank-user", ActualCost: 12.5, Requests: 9, Tokens: 900},
	}, got.Ranking)
	require.Equal(t, 12.5, got.TotalActualCost)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetUsageRankingFromAnalyticsGroupsByBillingUser supplies a combined
// team-owner ranking row. It checks payer-grouping SQL and decodes the owner ID,
// request count, and cache-inclusive token count.
func TestGetUsageRankingFromAnalyticsGroupsByBillingUser(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)

	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(end, start))
	mock.ExpectQuery("(?s)user_usage AS \\(.*SELECT billing_user_id AS user_id.*GROUP BY billing_user_id.*LEFT JOIN users u ON u.id = r.user_id").
		WillReturnRows(sqlmock.NewRows([]string{
			"rank", "user_id", "email", "username", "avatar_url", "requests",
			"input_tokens", "output_tokens", "cache_creation_tokens", "cache_read_tokens",
			"total_tokens", "actual_cost", "total_requests", "ranking_total_tokens", "total_actual_cost",
		}).AddRow(1, int64(9), "owner@example.com", "owner", "", int64(3), int64(100), int64(20), int64(0), int64(0), int64(120), 2.5, int64(3), int64(120), 2.5))

	got, ok, err := repo.getUsageRankingFromAnalytics(context.Background(), start, end, 20, usage.UsageRankingSortByTotalTokens)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, got.Ranking, 1)
	require.Equal(t, int64(9), got.Ranking[0].UserID)
	require.Equal(t, int64(3), got.Ranking[0].Requests)
	require.Equal(t, int64(120), got.Ranking[0].TotalTokens)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetUserUsageTrendFromAnalyticsGroupsByBillingUser supplies a current owner
// identity with grouped team usage. It checks payer-based query fragments and
// the decoded date/request/token/cost trend entry.
func TestGetUserUsageTrendFromAnalyticsGroupsByBillingUser(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	start := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(4 * time.Hour)

	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(end, start))
	mock.ExpectQuery("(?s)top_users AS \\(.*SELECT billing_user_id AS user_id.*GROUP BY billing_user_id.*c\\.billing_user_id AS user_id.*LEFT JOIN users u ON u\\.id = c\\.billing_user_id").
		WillReturnRows(sqlmock.NewRows([]string{
			"date", "user_id", "email", "username", "requests", "tokens", "cost", "actual_cost",
		}).AddRow("2026-08-01", int64(9), "owner@example.com", "owner", int64(3), int64(120), 2.5, 2.5))

	got, ok, err := repo.getUserUsageTrendFromAnalytics(context.Background(), start, end, "day", 12)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []usage.UserUsageTrendPoint{
		{Date: "2026-08-01", UserID: 9, Email: "owner@example.com", Username: "owner", Requests: 3, Tokens: 120, Cost: 2.5, ActualCost: 2.5},
	}, got)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestGetUsageTrendFromAnalyticsUsesNamedTimezoneForDST models a range across
// New York's autumn clock change. It checks the named timezone is bound to SQL,
// without executing timezone bucket calculations.
func TestGetUsageTrendFromAnalyticsUsesNamedTimezoneForDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)

	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings, calendar: timezone.NewCalendar(loc)}
	// This UTC range crosses New York's autumn 2026 clock change.
	start := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(end, start))
	mock.ExpectQuery("(?s)TO_CHAR\\(occurred_at AT TIME ZONE \\$6").
		WithArgs(start, end, start, end, end, "America/New_York").
		WillReturnRows(sqlmock.NewRows([]string{
			"date", "requests", "input_tokens", "output_tokens", "cache_creation_tokens",
			"cache_read_tokens", "total_tokens", "cost", "actual_cost",
		}))

	_, ok, err := repo.getUsageTrendFromAnalytics(context.Background(), start, end, "hour", usage.UsageLogFilters{})
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBatchAPIKeyUsageAnalyticsUsesDynamicTodayIDPosition combines daily range
// costs with an hourly-only today query. It checks the key array follows five
// time bounds in the second query.
func TestBatchAPIKeyUsageAnalyticsUsesDynamicTodayIDPosition(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	now := time.Now().UTC()
	start := now.Add(-4 * time.Hour).Truncate(time.Hour)
	end := now.Add(time.Hour).Truncate(time.Hour)
	todayStart := timezone.NewCalendar(time.Local).
		Today().UTC()
	coverage := todayStart.Add(-time.Hour).Truncate(time.Hour)
	// Put the watermark immediately before now so the tested today span has usable
	// covered hours near local/UTC midnight as well as a raw tail.
	watermark := now.Add(-time.Nanosecond)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))

	// The daily query takes ten arguments: the ID array and nine time bounds.
	mock.ExpectQuery("(?s)SELECT api_key_id, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "actual_cost"}))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery("(?s)WHERE api_key_id = ANY\\(\\$6\\)").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "actual_cost"}))

	_, ok, err := repo.getBatchAPIKeyUsageStatsFromAnalytics(context.Background(), []int64{3, 5}, start, end)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestBatchUserUsageAnalyticsUsesDynamicTodayIDPosition combines user/platform
// range sums with hourly-only today sums. It checks the user array follows five
// time bounds and today SQL retains positive-cost filtering.
func TestBatchUserUsageAnalyticsUsesDynamicTodayIDPosition(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	repo := &Store{sql: db, preAggregation: settings}
	now := time.Now().UTC()
	start := now.Add(-4 * time.Hour).Truncate(time.Hour)
	end := now.Add(time.Hour).Truncate(time.Hour)
	todayStart := timezone.NewCalendar(time.Local).
		Today().UTC()
	coverage := todayStart.Add(-time.Hour).Truncate(time.Hour)
	// Put the watermark immediately before now so the tested today span has usable
	// covered hours near local/UTC midnight as well as a raw tail.
	watermark := now.Add(-time.Nanosecond)
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery("(?s)SELECT user_id, platform, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "platform", "actual_cost"}))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	mock.ExpectQuery("(?s)WHERE user_id = ANY\\(\\$6\\) AND actual_cost > 0").
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "platform", "actual_cost"}))

	_, ok, err := repo.getBatchUserUsageStatsFromAnalytics(context.Background(), []int64{7, 9}, start, end)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestTodayCoveragePreCheckSkipsDiscardedAnalyticsQueries models local midnight
// when the live watermark has not yet covered a full today hour. It checks that
// user dashboard and batch usage readers return ok=false without executing
// ownership or combined rollup queries.
func TestTodayCoveragePreCheckSkipsDiscardedAnalyticsQueries(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	now := time.Date(2026, 8, 6, 0, 15, 0, 0, time.UTC)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	repo := &Store{sql: db, preAggregation: settings, calendar: calendar}

	sourceOldest := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	coverage := sourceOldest
	// Watermark sits before today's first hour boundary (2026-08-06 01:00 UTC) and
	// before todayStart (2026-08-06 00:00 UTC), so retained history is covered
	// while todayOK is false.
	watermark := time.Date(2026, 8, 5, 23, 55, 0, 0, time.UTC)

	mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).AddRow(sourceOldest, watermark, coverage))
	stats, ok, err := repo.getUserDashboardStatsFromAnalytics(context.Background(), 7)
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, stats)

	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	keyStats, ok, err := repo.getBatchAPIKeyUsageStatsFromAnalytics(context.Background(), []int64{3}, sourceOldest, now)
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, keyStats)

	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, coverage))
	userStats, ok, err := repo.getBatchUserUsageStatsFromAnalytics(context.Background(), []int64{7}, sourceOldest, now)
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, userStats)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestTodayWindowReReadsWatermarkBeforeTodayQuery models an aggregation advance
// from 12:01 to 12:02 while range queries run after a 12:01:30 usage event. It
// verifies today queries stop hourly selection at 12:00 and read [12:00, 12:03)
// from raw usage_logs so active-hour updates cannot double-count.
func TestTodayWindowReReadsWatermarkBeforeTodayQuery(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	now := time.Date(2026, 8, 6, 12, 3, 0, 0, time.UTC)
	todayStart := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	watermarkBefore := time.Date(2026, 8, 6, 12, 1, 0, 0, time.UTC)
	watermarkAfter := time.Date(2026, 8, 6, 12, 2, 0, 0, time.UTC)
	activeHourStart := time.Date(2026, 8, 6, 12, 0, 0, 0, time.UTC)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	repo := &Store{sql: db, preAggregation: settings, calendar: calendar}

	// User dashboard: pre-check sees 12:01, then today's callback re-reads 12:02.
	mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
			AddRow(coverage, watermarkBefore, coverage))
	mock.ExpectQuery("(?s)FROM team_memberships tm").
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
	mock.ExpectQuery("(?s)SELECT status FROM api_keys").
		WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
	mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
		WillReturnRows(sqlmock.NewRows([]string{
			"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
			"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
		}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), 1.0, 1.0, int64(100), int64(1)))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
			AddRow(watermarkAfter, coverage))
	mock.ExpectQuery("(?s)SELECT\\s+COALESCE\\(SUM\\(total_requests\\), 0\\).*FROM combined").
		WithArgs(
			todayStart, now, todayStart, activeHourStart, activeHourStart,
			todayStart, todayStart, "2026-08-06", "2026-08-06", int64(7),
		).
		WillReturnRows(sqlmock.NewRows([]string{
			"total_requests", "input_tokens", "output_tokens", "cache_tokens",
			"cache_creation_tokens", "cache_read_tokens", "total_cost", "actual_cost",
			"provider_cost", "total_duration_ms", "duration_count", "incomplete_cost_requests",
		}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), int64(0), 1.0, 1.0, 1.0, int64(100), int64(1), int64(0)))
	mock.ExpectQuery("(?s)FROM usage_logs.*created_at >= \\$3").
		WillReturnRows(sqlmock.NewRows([]string{"requests", "tokens"}).AddRow(int64(5), int64(75)))

	dashboard, ok, err := repo.getUserDashboardStatsFromAnalytics(context.Background(), 7)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, int64(1), dashboard.TodayRequests)
	require.InDelta(t, 1.0, dashboard.TodayActualCost, 0.0001)

	// Batch API-key stats: range query uses 12:01, then today re-reads 12:02.
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
			AddRow(watermarkBefore, coverage))
	mock.ExpectQuery("(?s)SELECT api_key_id, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "actual_cost"}).AddRow(int64(3), 1.0))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
			AddRow(watermarkAfter, coverage))
	mock.ExpectQuery("(?s)WHERE api_key_id = ANY\\(\\$6\\)").
		WithArgs(todayStart, now, todayStart, activeHourStart, activeHourStart, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"api_key_id", "actual_cost"}).AddRow(int64(3), 1.0))

	keyStats, ok, err := repo.getBatchAPIKeyUsageStatsFromAnalytics(context.Background(), []int64{3}, coverage, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.InDelta(t, 1.0, keyStats[3].TotalActualCost, 0.0001)
	require.InDelta(t, 1.0, keyStats[3].TodayActualCost, 0.0001)

	// Batch user stats: range query uses 12:01, then today re-reads 12:02.
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
			AddRow(watermarkBefore, coverage))
	mock.ExpectQuery("(?s)SELECT user_id, platform, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "platform", "actual_cost"}).AddRow(int64(7), "openai", 1.0))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
			AddRow(watermarkAfter, coverage))
	mock.ExpectQuery("(?s)WHERE user_id = ANY\\(\\$6\\) AND actual_cost > 0").
		WithArgs(todayStart, now, todayStart, activeHourStart, activeHourStart, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "platform", "actual_cost"}).AddRow(int64(7), "openai", 1.0))

	userStats, ok, err := repo.getBatchUserUsageStatsFromAnalytics(context.Background(), []int64{7}, coverage, now)
	require.NoError(t, err)
	require.True(t, ok)
	require.InDelta(t, 1.0, userStats[7].TotalActualCost, 0.0001)
	require.InDelta(t, 1.0, userStats[7].TodayActualCost, 0.0001)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestResolveTodayUsageAnalyticsWindowFirstHourUsesRawTail evaluates today
// window planning before live_watermark seals today's first complete UTC bucket
// across UTC, half-hour, and 45-minute offset zones. Eligible early-morning
// spans and brief post-hour watermark lag return an empty aggregate range
// backed by raw usage_logs, while watermarks trailing past
// maxTodayRawWatermarkLag return false.
func TestResolveTodayUsageAnalyticsWindowFirstHourUsesRawTail(t *testing.T) {
	coverage := sql.NullTime{Time: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Valid: true}

	t.Run("utc first hour and brief lag just past first hour boundary", func(t *testing.T) {
		todayStart := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name      string    // UTC boundary subcase label
			todayEnd  time.Time // evaluated UTC query upper bound
			watermark time.Time // persisted live_watermark instant
			wantOK    bool      // expected today-window eligibility
		}{
			{
				name:      "utc_00_15_within_first_hour",
				todayEnd:  time.Date(2026, 8, 6, 0, 15, 0, 0, time.UTC),
				watermark: time.Date(2026, 8, 6, 0, 10, 0, 0, time.UTC),
				wantOK:    true,
			},
			{
				name:      "utc_01_00_05_with_10s_lag_across_first_complete_bucket",
				todayEnd:  time.Date(2026, 8, 6, 1, 0, 5, 0, time.UTC),
				watermark: time.Date(2026, 8, 6, 0, 59, 55, 0, time.UTC),
				wantOK:    true,
			},
			{
				name:      "utc_03_00_00_with_stalled_first_hour_watermark",
				todayEnd:  time.Date(2026, 8, 6, 3, 0, 0, 0, time.UTC),
				watermark: time.Date(2026, 8, 6, 0, 59, 55, 0, time.UTC),
				wantOK:    false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				window, ok := resolveTodayUsageAnalyticsWindowFromState(todayStart, tc.todayEnd, tc.watermark, coverage)
				require.Equal(t, tc.wantOK, ok)
				if tc.wantOK {
					require.Equal(t, todayStart, window.aggregateStart)
					require.Equal(t, todayStart, window.aggregateEnd)
					require.Equal(t, todayStart, window.rawTailStart)
					require.Equal(t, tc.todayEnd, window.end)
				}
			})
		}
	})

	t.Run("kolkata, kathmandu, and st_johns early local morning", func(t *testing.T) {
		kolkata, err := time.LoadLocation("Asia/Kolkata")
		require.NoError(t, err)
		kathmandu, err := time.LoadLocation("Asia/Kathmandu")
		require.NoError(t, err)
		stJohns, err := time.LoadLocation("America/St_Johns")
		require.NoError(t, err)

		for _, tc := range []struct {
			name       string    // timezone and boundary subcase label
			todayStart time.Time // local midnight instant in target zone
			todayEnd   time.Time // evaluated query upper bound
			watermark  time.Time // persisted live_watermark instant
			wantOK     bool      // expected today-window eligibility
		}{
			{
				name:       "kolkata_01_15_local_75m_elapsed",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 1, 15, 0, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 1, 14, 0, 0, kolkata),
				wantOK:     true,
			},
			{
				name:       "kolkata_00_30_05_with_10s_lag_across_first_bucket_start",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 0, 30, 5, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 0, 29, 55, 0, kolkata),
				wantOK:     true,
			},
			{
				name:       "kolkata_00_30_30_with_45s_lag_across_half_hour",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 0, 30, 30, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 0, 29, 45, 0, kolkata),
				wantOK:     true,
			},
			{
				name:       "kolkata_01_30_05_with_10s_lag_across_first_complete_bucket_end",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 1, 30, 5, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 1, 29, 55, 0, kolkata),
				wantOK:     true,
			},
			{
				name:       "kathmandu_01_30_local_90m_elapsed",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kathmandu),
				todayEnd:   time.Date(2026, 8, 6, 1, 30, 0, 0, kathmandu),
				watermark:  time.Date(2026, 8, 6, 1, 29, 0, 0, kathmandu),
				wantOK:     true,
			},
			{
				name:       "st_johns_summer_ndt_01_15_local_75m_elapsed",
				todayStart: time.Date(2026, 8, 15, 0, 0, 0, 0, stJohns),
				todayEnd:   time.Date(2026, 8, 15, 1, 15, 0, 0, stJohns),
				watermark:  time.Date(2026, 8, 15, 1, 14, 0, 0, stJohns),
				wantOK:     true,
			},
			{
				name:       "st_johns_winter_nst_01_15_local_75m_elapsed",
				todayStart: time.Date(2026, 11, 15, 0, 0, 0, 0, stJohns),
				todayEnd:   time.Date(2026, 11, 15, 1, 15, 0, 0, stJohns),
				watermark:  time.Date(2026, 11, 15, 1, 14, 0, 0, stJohns),
				wantOK:     true,
			},
			{
				name:       "kolkata_past_first_complete_bucket_with_17m_lag_exceeding_window",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 1, 31, 0, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 1, 14, 0, 0, kolkata),
				wantOK:     false,
			},
			{
				name:       "kolkata_04_30_local_with_stalled_19_59_55_utc_watermark",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 4, 30, 0, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 1, 29, 55, 0, kolkata),
				wantOK:     false,
			},
			{
				name:       "kolkata_stalled_watermark_over_one_hour_behind",
				todayStart: time.Date(2026, 8, 6, 0, 0, 0, 0, kolkata),
				todayEnd:   time.Date(2026, 8, 6, 1, 15, 0, 0, kolkata),
				watermark:  time.Date(2026, 8, 6, 0, 5, 0, 0, kolkata),
				wantOK:     false,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				window, ok := resolveTodayUsageAnalyticsWindowFromState(tc.todayStart, tc.todayEnd, tc.watermark, coverage)
				require.Equal(t, tc.wantOK, ok)
				if tc.wantOK {
					require.Equal(t, tc.todayStart.UTC(), window.aggregateStart)
					require.Equal(t, tc.todayStart.UTC(), window.aggregateEnd)
					require.Equal(t, tc.todayStart.UTC(), window.rawTailStart)
					require.Equal(t, tc.todayEnd.UTC(), window.end)
				}
			})
		}
	})
}

// TestGetAllGroupUsageSummaryFromAnalyticsFirstUTCHourUsesRawTodayTail models
// 00:15 UTC with watermark 00:14 UTC and multi-day historical coverage. It
// verifies that group cost summary keeps retained and yesterday queries on
// usage_analytics tables while reading [00:00, 00:15) from raw usage_logs.
func TestGetAllGroupUsageSummaryFromAnalyticsFirstUTCHourUsesRawTodayTail(t *testing.T) {
	db, mock := newSQLMock(t)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	now := time.Date(2026, 8, 6, 0, 15, 0, 0, time.UTC)
	todayStart := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
	yesterdayStart := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	sourceOldest := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 6, 0, 14, 0, 0, time.UTC)
	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	repo := &Store{sql: db, preAggregation: settings, calendar: calendar}

	mock.ExpectQuery("(?s)SELECT source_oldest_at.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at"}).AddRow(sourceOldest))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, sourceOldest))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, sourceOldest))
	mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
		WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).AddRow(watermark, sourceOldest))

	mock.ExpectQuery("(?s)SELECT g.id, COALESCE\\(SUM\\(c.actual_cost\\), 0\\).*FROM groups g").
		WithArgs(
			sourceOldest, now, sourceOldest, todayStart, todayStart,
			sourceOldest, todayStart, "2026-08-01", "2026-08-06",
		).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "total_cost"}).AddRow(int64(1), 15.0))
	mock.ExpectQuery("(?s)SELECT group_id, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WithArgs(todayStart, now, todayStart, todayStart, todayStart).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "cost"}).AddRow(int64(1), 2.0))
	mock.ExpectQuery("(?s)SELECT group_id, COALESCE\\(SUM\\(actual_cost\\), 0\\).*FROM combined").
		WithArgs(yesterdayStart, todayStart, yesterdayStart, todayStart, todayStart).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "cost"}).AddRow(int64(1), 5.0))

	results, ok, err := repo.getAllGroupUsageSummaryFromAnalytics(context.Background(), todayStart)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []usage.GroupUsageSummary{
		{GroupID: 1, TodayCost: 2.0, YesterdayCost: 5.0, TotalCost: 15.0},
	}, results)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUserDashboardAnalyticsRetriesAcrossLocalMidnightRollover advances the
// calendar across local midnight between pre-check and the today callback. It
// verifies that a single rollover refreshes state, cutoffs, and team ownership
// while a second consecutive rollover returns ok=false without looping.
func TestUserDashboardAnalyticsRetriesAcrossLocalMidnightRollover(t *testing.T) {
	sgLoc, err := time.LoadLocation("Asia/Singapore")
	require.NoError(t, err)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	coverage := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)

	t.Run("retries once and aligns cumulative cutoff with new local day", func(t *testing.T) {
		db, mock := newSQLMock(t)
		precheckNow := time.Date(2026, 8, 6, 23, 59, 59, 0, sgLoc)
		afterMidnightNow := time.Date(2026, 8, 7, 0, 0, 2, 0, sgLoc)
		newTodayStart := time.Date(2026, 8, 7, 0, 0, 0, 0, sgLoc).UTC()
		watermarkBefore := time.Date(2026, 8, 6, 23, 59, 0, 0, sgLoc).UTC()
		watermarkAfter := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc).UTC()

		clockCalls := 0
		calendar := timezone.NewCalendarWithClock(sgLoc, func() time.Time {
			clockCalls++
			if clockCalls == 1 {
				return precheckNow
			}
			return afterMidnightNow
		})
		repo := &Store{sql: db, preAggregation: settings, calendar: calendar}

		// Attempt 1: pre-check at 23:59:59, ownership read, key count + cumulative
		// run, then today callback sees 00:00:02 and aborts serial runDashboardQueries
		// before getPerformanceStatsForScope executes, triggering a single retry.
		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, watermarkBefore, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WithArgs(int64(7), int64(0), identity.StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), 9.0, 9.0, int64(100), int64(1)))

		// Attempt 2: re-reads state and current team ownership at 00:00:02 and
		// queries both cumulative and today against afterMidnightNow.
		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, watermarkAfter, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WithArgs(int64(7), int64(0), identity.StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WithArgs(
				int64(7), int64(0), coverage, afterMidnightNow.UTC(), coverage,
				newTodayStart, newTodayStart, coverage, time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC), "2026-08-05", "2026-08-06",
			).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(2), int64(20), int64(10), int64(0), int64(0), 10.0, 10.0, int64(200), int64(2)))
		mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
				AddRow(watermarkAfter, coverage))
		mock.ExpectQuery("(?s)SELECT\\s+COALESCE\\(SUM\\(total_requests\\), 0\\).*FROM combined").
			WithArgs(
				newTodayStart, afterMidnightNow.UTC(), newTodayStart, newTodayStart, newTodayStart,
				newTodayStart, newTodayStart, "2026-08-06", "2026-08-06", int64(7),
			).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_tokens",
				"cache_creation_tokens", "cache_read_tokens", "total_cost", "actual_cost",
				"provider_cost", "total_duration_ms", "duration_count", "incomplete_cost_requests",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), int64(0), 1.0, 1.0, 1.0, int64(100), int64(1), int64(0)))
		mock.ExpectQuery("(?s)FROM usage_logs.*created_at >= \\$3").
			WithArgs(int64(7), int64(0), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"requests", "tokens"}).AddRow(int64(5), int64(75)))

		stats, ok, err := repo.getUserDashboardStatsFromAnalytics(context.Background(), 7)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, int64(2), stats.TotalRequests)
		require.InDelta(t, 10.0, stats.TotalActualCost, 0.0001)
		require.Equal(t, int64(1), stats.TodayRequests)
		require.InDelta(t, 1.0, stats.TodayActualCost, 0.0001)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("refreshes team ownership from none to owner on rollover retry", func(t *testing.T) {
		db, mock := newSQLMock(t)
		precheckNow := time.Date(2026, 8, 6, 23, 59, 59, 0, sgLoc)
		afterMidnightNow := time.Date(2026, 8, 7, 0, 0, 2, 0, sgLoc)
		newTodayStart := time.Date(2026, 8, 7, 0, 0, 0, 0, sgLoc).UTC()
		watermarkBefore := time.Date(2026, 8, 6, 23, 59, 0, 0, sgLoc).UTC()
		watermarkAfter := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc).UTC()

		clockCalls := 0
		calendar := timezone.NewCalendarWithClock(sgLoc, func() time.Time {
			clockCalls++
			if clockCalls == 1 {
				return precheckNow
			}
			return afterMidnightNow
		})
		repo := &Store{sql: db, preAggregation: settings, calendar: calendar}

		// Attempt 1 sees no owned team (teamID=0) before midnight rollover aborts.
		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, watermarkBefore, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WithArgs(int64(7), int64(0), identity.StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(0), int64(0), int64(0), int64(0), int64(0), 0.0, 0.0, int64(0), int64(0)))

		// Ownership transfers to user 7 (teamID=9) before attempt 2 runs.
		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, watermarkAfter, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(int64(9)))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WithArgs(int64(7), int64(9), identity.StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(2), int64(2)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WithArgs(
				int64(7), int64(9), coverage, afterMidnightNow.UTC(), coverage,
				newTodayStart, newTodayStart, coverage, time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC), "2026-08-05", "2026-08-06",
			).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), 1.0, 1.0, int64(100), int64(1)))
		mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
				AddRow(watermarkAfter, coverage))
		mock.ExpectQuery("(?s)SELECT \\* FROM usage_logs WHERE team_id = \\$11 AND user_id <> \\$10.*SELECT\\s+COALESCE\\(SUM\\(total_requests\\), 0\\).*FROM combined").
			WithArgs(
				newTodayStart, afterMidnightNow.UTC(), newTodayStart, newTodayStart, newTodayStart,
				newTodayStart, newTodayStart, "2026-08-06", "2026-08-06", int64(7), int64(9),
			).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_tokens",
				"cache_creation_tokens", "cache_read_tokens", "total_cost", "actual_cost",
				"provider_cost", "total_duration_ms", "duration_count", "incomplete_cost_requests",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), int64(0), 1.0, 1.0, 1.0, int64(100), int64(1), int64(0)))
		mock.ExpectQuery("(?s)FROM usage_logs.*created_at >= \\$3").
			WithArgs(int64(7), int64(9), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"requests", "tokens"}).AddRow(int64(5), int64(75)))

		stats, ok, err := repo.getUserDashboardStatsFromAnalytics(context.Background(), 7)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, int64(2), stats.TotalAPIKeys)
		require.Equal(t, int64(1), stats.TotalRequests)
		require.InDelta(t, 1.0, stats.TotalActualCost, 0.0001)
		require.Equal(t, int64(1), stats.TodayRequests)
		require.InDelta(t, 1.0, stats.TodayActualCost, 0.0001)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("refreshes team ownership from owner to none on rollover retry", func(t *testing.T) {
		db, mock := newSQLMock(t)
		precheckNow := time.Date(2026, 8, 6, 23, 59, 59, 0, sgLoc)
		afterMidnightNow := time.Date(2026, 8, 7, 0, 0, 2, 0, sgLoc)
		newTodayStart := time.Date(2026, 8, 7, 0, 0, 0, 0, sgLoc).UTC()
		watermarkBefore := time.Date(2026, 8, 6, 23, 59, 0, 0, sgLoc).UTC()
		watermarkAfter := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc).UTC()

		clockCalls := 0
		calendar := timezone.NewCalendarWithClock(sgLoc, func() time.Time {
			clockCalls++
			if clockCalls == 1 {
				return precheckNow
			}
			return afterMidnightNow
		})
		repo := &Store{sql: db, preAggregation: settings, calendar: calendar}

		// Attempt 1 sees owned team 9 before midnight rollover aborts.
		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, watermarkBefore, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(int64(9)))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WithArgs(int64(7), int64(9), identity.StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(2), int64(2)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(2), int64(20), int64(10), int64(0), int64(0), 5.0, 5.0, int64(200), int64(2)))

		// User 7 transfers ownership away before attempt 2 runs, binding teamID=0.
		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, watermarkAfter, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WithArgs(int64(7), int64(0), identity.StatusActive).
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WithArgs(
				int64(7), int64(0), coverage, afterMidnightNow.UTC(), coverage,
				newTodayStart, newTodayStart, coverage, time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC), "2026-08-05", "2026-08-06",
			).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(0), int64(0), int64(0), int64(0), int64(0), 0.0, 0.0, int64(0), int64(0)))
		mock.ExpectQuery("(?s)SELECT live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"live_watermark", "coverage_start"}).
				AddRow(watermarkAfter, coverage))
		mock.ExpectQuery("(?s)FROM usage_logs ul.*SELECT\\s+COALESCE\\(SUM\\(total_requests\\), 0\\).*FROM combined WHERE user_id = \\$10$").
			WithArgs(
				newTodayStart, afterMidnightNow.UTC(), newTodayStart, newTodayStart, newTodayStart,
				newTodayStart, newTodayStart, "2026-08-06", "2026-08-06", int64(7),
			).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_tokens",
				"cache_creation_tokens", "cache_read_tokens", "total_cost", "actual_cost",
				"provider_cost", "total_duration_ms", "duration_count", "incomplete_cost_requests",
			}).AddRow(int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), 0.0, 0.0, 0.0, int64(0), int64(0), int64(0)))
		mock.ExpectQuery("(?s)FROM usage_logs.*created_at >= \\$3").
			WithArgs(int64(7), int64(0), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"requests", "tokens"}).AddRow(int64(0), int64(0)))

		stats, ok, err := repo.getUserDashboardStatsFromAnalytics(context.Background(), 7)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, int64(1), stats.TotalAPIKeys)
		require.Zero(t, stats.TotalRequests)
		require.Zero(t, stats.TotalActualCost)
		require.Zero(t, stats.TodayRequests)
		require.Zero(t, stats.TodayActualCost)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("falls back cleanly when local date rolls over on both attempts", func(t *testing.T) {
		db, mock := newSQLMock(t)
		day := 0
		calendar := timezone.NewCalendarWithClock(sgLoc, func() time.Time {
			day++
			return time.Date(2026, 8, 5+day, 0, 1, 0, 0, sgLoc)
		})
		repo := &Store{sql: db, preAggregation: settings, calendar: calendar}
		w1 := time.Date(2026, 8, 6, 0, 0, 30, 0, sgLoc).UTC()
		w2 := time.Date(2026, 8, 8, 0, 0, 30, 0, sgLoc).UTC()

		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, w1, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), 1.0, 1.0, int64(100), int64(1)))

		mock.ExpectQuery("(?s)SELECT source_oldest_at, live_watermark, coverage_start.*usage_analytics_aggregation_state").
			WillReturnRows(sqlmock.NewRows([]string{"source_oldest_at", "live_watermark", "coverage_start"}).
				AddRow(coverage, w2, coverage))
		mock.ExpectQuery("(?s)FROM team_memberships tm").
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"team_id"}).AddRow(nil))
		mock.ExpectQuery("(?s)SELECT status FROM api_keys").
			WillReturnRows(sqlmock.NewRows([]string{"total", "active"}).AddRow(int64(1), int64(1)))
		mock.ExpectQuery("(?s)FROM usage_analytics_daily.*WHERE bucket_date >= \\$10::date").
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "input_tokens", "output_tokens", "cache_creation_tokens",
				"cache_read_tokens", "total_cost", "actual_cost", "total_duration_ms", "duration_count",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), 1.0, 1.0, int64(100), int64(1)))

		stats, ok, err := repo.getUserDashboardStatsFromAnalytics(context.Background(), 7)
		require.NoError(t, err)
		require.False(t, ok)
		require.Nil(t, stats)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
