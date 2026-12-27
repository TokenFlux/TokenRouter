//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

type dashboardReads struct {
	infrapostgres.Executor
	reads int
}

// TestGlobalDashboardRetainedHistory exercises a partial first UTC date whose
// source and hours have expired. Local today spans two UTC dates and the
// active hour contains requests on both sides of the watermark.
func (s *UsageLogRepoSuite) TestGlobalDashboardRetainedHistory() {
	loc, err := time.LoadLocation("Asia/Shanghai")
	s.Require().NoError(err)
	now := time.Date(2026, 12, 20, 11, 45, 0, 0, loc)
	s.repo.calendar = timezone.NewCalendarWithClock(loc, func() time.Time { return now })
	s.repo.preAggregation = preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{Usage: preaggregation.UsageOptions{Enabled: true}})
	actor := mustCreateUser(s.T(), s.client, &identity.User{Email: "global-history@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: actor.ID, Key: "global-history"})
	up := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "global-history"})
	today := s.repo.calendar.Today()
	first := today.AddDate(0, 0, -210).Add(9 * time.Hour)
	oldest := first.Add(15 * time.Minute)
	watermark := now.Add(-20 * time.Minute)
	s.createUsageLog(actor, key, up, 50, 5, 5, oldest)
	for _, at := range []time.Time{today.Add(-time.Minute), today, today.Add(8 * time.Hour), watermark.Add(-time.Minute), watermark.Add(time.Minute)} {
		s.createUsageLog(actor, key, up, 10, 2, 1, at)
	}
	agg := NewAggregationStoreWithSQL(s.tx)
	s.Require().NoError(agg.AggregateUsageAnalyticsRange(s.ctx, first, first.Add(time.Hour)))
	s.Require().NoError(agg.AggregateUsageAnalyticsRange(s.ctx, today.Add(-24*time.Hour), watermark))
	s.Require().NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		LiveWatermark: watermark, CoverageStart: &first, SourceOldestAt: &oldest, BackfillCursor: &first, Phase: "idle",
	}))
	_, err = s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE created_at < $1", today.Add(-24*time.Hour))
	s.Require().NoError(err)
	s.Require().NoError(agg.CleanupUsageAnalytics(s.ctx, today.Add(-180*24*time.Hour), first.Add(-24*time.Hour)))
	stats, err := s.repo.GetDashboardStats(s.ctx, now.AddDate(0, 0, -90), now, true)
	s.Require().NoError(err)
	s.Require().EqualValues(6, stats.TotalRequests)
	s.Require().EqualValues(115, stats.TotalTokens)
	s.Require().EqualValues(10, stats.TotalActualCost)
	s.Require().EqualValues(4, stats.TodayRequests)
	s.Require().EqualValues(48, stats.TodayTokens)
	s.Require().EqualValues(1, stats.ActiveUsers)
	s.Require().EqualValues(1, stats.HourlyActiveUsers)
	public, err := s.repo.GetDashboardPublicStats(s.ctx, today.AddDate(0, 0, -90), now, true)
	s.Require().NoError(err)
	s.Require().Equal(stats.TotalTokens, public.TotalTokens)
	s.Require().Equal(stats.TodayTokens, public.TodayTokens)
}

// TestGlobalDashboardQueryVolume exercises a production-sized daily history.
// Both paths must issue a bounded number of SQL reads with no per-day lookups.
func (s *UsageLogRepoSuite) TestGlobalDashboardQueryVolume() {
	now := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	start := now.Truncate(24*time.Hour).AddDate(0, 0, -232)
	s.repo.calendar = timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	_, err := s.tx.ExecContext(s.ctx, `
        INSERT INTO usage_analytics_daily(bucket_date,user_id,billing_user_id,api_key_id,total_requests,input_tokens)
        SELECT $1::date+d,actor,actor,actor,10,100
        FROM generate_series(0,231) AS d CROSS JOIN generate_series(1,1230) AS actor`, start.Format(time.DateOnly))
	s.Require().NoError(err)
	_, err = s.tx.ExecContext(s.ctx, `
        INSERT INTO usage_analytics_hourly(bucket_start,user_id,billing_user_id,api_key_id,total_requests,input_tokens)
        SELECT $1::timestamptz + h*interval '1 hour',actor,actor,actor,1,10
        FROM generate_series(-120,14) AS h CROSS JOIN generate_series(1,200) AS actor`, now.Truncate(24*time.Hour))
	s.Require().NoError(err)
	agg := NewAggregationStoreWithSQL(s.tx)
	s.Require().NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		LiveWatermark: now, CoverageStart: &start, SourceOldestAt: &start, Phase: "idle",
	}))
	measured := &dashboardReads{Executor: s.tx}
	s.repo.sql = measured
	const requests = 232*1230*10 + 15*200
	for range 2 {
		measured.reads = 0
		began := time.Now()
		public, err := s.repo.GetDashboardPublicStats(s.ctx, start, now, true)
		s.Require().NoError(err)
		s.Require().EqualValues(requests*10, public.TotalTokens)
		s.Require().Equal(2, measured.reads)
		s.T().Logf("public totals: %d statements in %s", measured.reads, time.Since(began))
		measured.reads = 0
		began = time.Now()
		stats, err := s.repo.GetDashboardStats(s.ctx, now.AddDate(0, 0, -90), now, true)
		s.Require().NoError(err)
		s.Require().EqualValues(requests, stats.TotalRequests)
		s.Require().EqualValues(200, stats.ActiveUsers)
		s.Require().EqualValues(0, stats.HourlyActiveUsers)
		s.Require().Equal(6, measured.reads)
		s.T().Logf("admin totals: %d statements in %s", measured.reads, time.Since(began))
	}
}

func (r *dashboardReads) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	r.reads++
	return r.Executor.QueryContext(ctx, query, args...)
}

// TestGlobalDashboardBackfillBoundary verifies the first day's uncommitted
// coverage, a late watermark and today's activity against an independent
// reference. The first daily row is deliberately ahead of the saved cursor.
func (s *UsageLogRepoSuite) TestGlobalDashboardBackfillBoundary() {
	actor := mustCreateUser(s.T(), s.client, &identity.User{Email: "global-boundary@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: actor.ID, Key: "global-boundary"})
	up := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "global-boundary"})
	now := time.Date(2026, 11, 1, 7, 40, 0, 0, time.UTC)
	first := now.Truncate(24 * time.Hour).Add(-48 * time.Hour)
	oldest := first.Add(time.Hour)
	coverage := oldest.Add(2 * time.Hour)
	live := now.Add(-20 * time.Minute)
	// Kathmandu splits a UTC hour at 18:15. New York repeats the 01:00 hour.
	for i, at := range []time.Time{oldest, coverage, first.Add(42*time.Hour + 14*time.Minute), first.Add(42*time.Hour + 15*time.Minute), now.Add(-2 * time.Hour), live, now.Add(-time.Minute), now.Add(time.Minute)} {
		row := s.createUsageLog(actor, key, up, 10, 2, 1, at)
		if i == 0 {
			_, err := s.tx.ExecContext(s.ctx, `UPDATE usage_logs SET duration_ms=700, cache_read_tokens=20,
                cache_creation_tokens=1,provider_stats_cost=3,provider_rate_multiplier=2 WHERE id=$1`, row.ID)
			s.Require().NoError(err)
		}
	}
	agg := NewAggregationStoreWithSQL(s.tx)
	s.Require().NoError(agg.AggregateUsageAnalyticsRange(s.ctx, oldest, live))
	s.Require().NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{LiveWatermark: live, CoverageStart: &coverage, BackfillCursor: &coverage, SourceOldestAt: &oldest, Phase: "backfill"}))
	for _, name := range []string{"Asia/Kathmandu", "America/New_York", "UTC"} {
		loc, err := time.LoadLocation(name)
		s.Require().NoError(err)
		s.repo.calendar = timezone.NewCalendarWithClock(loc, func() time.Time { return now })
		stats, err := s.repo.GetDashboardStats(s.ctx, now.AddDate(0, 0, -90), now, true)
		s.Require().NoError(err)
		s.Require().EqualValues(7, stats.TotalRequests)
		s.Require().EqualValues(105, stats.TotalTokens)
		s.Require().EqualValues(12, stats.TotalProviderCost)
		s.Require().EqualValues(100, stats.AverageDurationMs)
		public, err := s.repo.GetDashboardPublicStats(s.ctx, first, now, true)
		s.Require().NoError(err)
		raw, err := s.repo.GetDashboardStats(s.ctx, first, now, false)
		s.Require().NoError(err)
		s.Require().Equal(raw.TodayTokens, stats.TodayTokens, name)
		s.Require().Equal(raw.TodayTokens, public.TodayTokens, name)
		s.Require().Equal(raw.TotalTokens, public.TotalTokens, name)
		s.Require().Equal(raw.HourlyActiveUsers, stats.HourlyActiveUsers, name)
	}
}

// TestGlobalDashboardExpiredHours covers a UTC date straddling local midnight.
// One request from yesterday loses its hour. Today's request shares the same
// UTC date and must still count for activity without inflating the total.
func (s *UsageLogRepoSuite) TestGlobalDashboardExpiredHours() {
	loc, err := time.LoadLocation("Asia/Shanghai")
	s.Require().NoError(err)
	now := time.Date(2026, 12, 20, 22, 0, 0, 0, loc)
	s.repo.calendar = timezone.NewCalendarWithClock(loc, func() time.Time { return now })
	first := time.Date(2026, 12, 19, 2, 15, 0, 0, time.UTC)
	coverage := first.Truncate(time.Hour)
	agg := s.seedUsageHours(first, s.repo.calendar.Today().Add(time.Hour))
	s.Require().NoError(agg.AggregateUsageAnalyticsRange(s.ctx, coverage, now))
	s.Require().NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		Phase: "idle", LiveWatermark: now, CoverageStart: &coverage, SourceOldestAt: &first, BackfillCursor: &coverage,
	}))
	check := func() {
		s.T().Helper()
		admin, err := s.repo.GetDashboardStats(s.ctx, now.AddDate(0, 0, -90), now, true)
		s.Require().NoError(err)
		public, err := s.repo.GetDashboardPublicStats(s.ctx, now.AddDate(0, 0, -90), now, true)
		s.Require().NoError(err)
		s.Require().EqualValues(19, admin.TotalTokens)
		s.Require().EqualValues(2, admin.TotalRequests)
		s.Require().EqualValues(2, admin.TotalActualCost)
		s.Require().EqualValues(7, admin.TodayTokens)
		s.Require().EqualValues(1, admin.TodayRequests)
		s.Require().EqualValues(1, admin.ActiveUsers)
		s.Require().Zero(admin.HourlyActiveUsers)
		s.Require().Equal(admin.TotalTokens, public.TotalTokens)
		s.Require().Equal(admin.TodayTokens, public.TodayTokens)
	}
	check()
	s.Require().NoError(agg.CleanupUsageAnalytics(s.ctx, now.AddDate(0, 0, -1), now.AddDate(0, 0, -730)))
	check()
	s.Require().NoError(agg.CleanupUsageLogs(s.ctx, now.AddDate(0, 0, -1)))
	check()
}

// TestGlobalDashboardRawRetention compares disabled and unavailable rollups.
// The extra record models the part of a monthly partition outside retention.
func (s *UsageLogRepoSuite) TestGlobalDashboardRawRetention() {
	now := time.Date(2026, 12, 20, 22, 0, 0, 0, time.UTC)
	s.repo.calendar = timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	agg := s.seedUsageHours(now.AddDate(0, 0, -95), now.Add(-3*time.Hour))
	s.Require().NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{Phase: "idle", LiveWatermark: time.Unix(0, 0)}))
	for _, tc := range []struct {
		enabled bool
		days    int
		want    int64
	}{{true, 90, 7}, {false, 90, 7}, {true, 100, 19}, {false, 100, 19}} {
		svc := usage.NewDashboardService(s.repo, agg, nil, &usage.Options{
			Calendar:     s.repo.calendar,
			DashboardAgg: usage.DashboardAggregationConfig{Enabled: tc.enabled, Retention: usage.DashboardAggregationRetentionConfig{UsageLogsDays: tc.days}},
		})
		admin, err := svc.GetDashboardStats(s.ctx)
		s.Require().NoError(err)
		public, err := svc.GetPublicDashboardStats(s.ctx)
		s.Require().NoError(err)
		s.Require().Equal(tc.want, admin.TotalTokens, "aggregation enabled=%t, retention=%d days", tc.enabled, tc.days)
		s.Require().Equal(admin.TotalTokens, public.TotalTokens)
		s.Require().EqualValues(7, admin.TodayTokens)
		s.Require().Equal(admin.TodayTokens, public.TodayTokens)
	}
}
