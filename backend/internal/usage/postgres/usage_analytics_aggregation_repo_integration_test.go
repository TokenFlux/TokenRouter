//go:build integration

package postgres

import (
	"time"

	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
)

// TestRepairUsageAnalyticsDay combines a surviving hour with no remaining
// source and an unaggregated hour with raw records, then repeats repair.
func (s *UsageLogRepoSuite) TestRepairUsageAnalyticsDay() {
	first := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	next := first.Add(time.Hour)
	agg := s.seedUsageHours(first, next)
	s.Require().NoError(agg.AggregateUsageAnalyticsHourlyRange(s.ctx, first, next))
	_, err := s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE created_at=$1", first)
	s.Require().NoError(err)
	for _, tc := range []struct {
		raw    bool
		tokens int64
	}{{false, 12}, {true, 19}, {true, 19}} {
		s.Require().NoError(agg.RepairUsageAnalyticsDay(s.ctx, first, tc.raw))
		var tokens int64
		s.Require().NoError(infrapostgres.ScanSingleRow(s.ctx, s.tx, "SELECT SUM(input_tokens+output_tokens) FROM usage_analytics_daily WHERE bucket_date=$1", []any{first.Format(time.DateOnly)}, &tokens))
		s.Require().Equal(tc.tokens, tokens)
	}
}

// TestRepairUsageAnalyticsDayPreservesExpiredHistory simulates increasing
// retention after a cutoff inside an hour. The last request is recoverable,
// but its hour alone cannot reproduce the existing daily counters.
func (s *UsageLogRepoSuite) TestRepairUsageAnalyticsDayPreservesExpiredHistory() {
	day := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	cutoff := day.Add(12*time.Hour + 30*time.Minute)
	agg := s.seedUsageHours(day.Add(30*time.Minute), cutoff.Add(15*time.Minute))
	s.Require().NoError(agg.AggregateUsageAnalyticsRange(s.ctx, day, day.AddDate(0, 0, 1)))
	s.Require().NoError(agg.CleanupUsageAnalytics(s.ctx, cutoff, day.AddDate(0, 0, -30)))
	s.Require().NoError(agg.CleanupUsageLogs(s.ctx, cutoff))
	for range 2 {
		s.Require().NoError(agg.RepairUsageAnalyticsDay(s.ctx, day, true))
		var requests, tokens, hourlyTokens int64
		var cost float64
		s.Require().NoError(infrapostgres.ScanSingleRow(s.ctx, s.tx, `
			SELECT SUM(total_requests), SUM(input_tokens + output_tokens), SUM(actual_cost),
			       (SELECT SUM(input_tokens + output_tokens) FROM usage_analytics_hourly
			        WHERE bucket_start = $2)
			FROM usage_analytics_daily WHERE bucket_date = $1::date`,
			[]any{day.Format(time.DateOnly), cutoff.Truncate(time.Hour)}, &requests, &tokens, &cost, &hourlyTokens))
		s.Require().EqualValues(7, hourlyTokens)
		s.Require().EqualValues(19, tokens)
		s.Require().EqualValues(2, requests)
		s.Require().EqualValues(2, cost)
	}
}

// TestRepairUsageAnalyticsDayRequiresSameDimensions covers a partial restore
// where the surviving hour matches the day numerically, but belongs to a
// different model. A global token or request sum alone cannot prove coverage.
func (s *UsageLogRepoSuite) TestRepairUsageAnalyticsDayRequiresSameDimensions() {
	day := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	agg := s.seedUsageHours(day, day.Add(time.Hour))
	s.Require().NoError(agg.AggregateUsageAnalyticsRange(s.ctx, day, day.Add(time.Hour)))
	_, err := s.tx.ExecContext(s.ctx, `
		UPDATE usage_analytics_daily SET requested_model = 'original'
		WHERE bucket_date = $1::date`, day.Format(time.DateOnly))
	s.Require().NoError(err)
	s.Require().NoError(agg.RepairUsageAnalyticsDay(s.ctx, day, true))
	var model string
	var tokens, hourly int64
	s.Require().NoError(infrapostgres.ScanSingleRow(s.ctx, s.tx, `
		SELECT requested_model, input_tokens + output_tokens,
		       (SELECT SUM(input_tokens + output_tokens) FROM usage_analytics_hourly
		        WHERE bucket_start >= $1 AND bucket_start < $2)
		FROM usage_analytics_daily WHERE bucket_date = $3::date`,
		[]any{day, day.AddDate(0, 0, 1), day.Format(time.DateOnly)}, &model, &tokens, &hourly))
	s.Require().Equal("original", model)
	s.Require().EqualValues(12, tokens)
	s.Require().EqualValues(19, hourly)
}
