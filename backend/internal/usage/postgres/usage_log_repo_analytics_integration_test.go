//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	infrapostgres "github.com/TokenFlux/TokenRouter/internal/infra/postgres"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/team"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// rangeAdvanceExecutor wraps sqlExecutor so an integration test can advance
// persisted analytics buckets and live_watermark immediately after the range
// query completes and before today's query executes.
type rangeAdvanceExecutor struct {
	base                  infrapostgres.Executor // underlying transaction SQL executor
	rangeQuerySubstring   string                 // SQL substring identifying the range query
	onAfterRangeCompleted func()                 // one-shot hook run after range rows close
	sawRange              bool                   // records whether the range query started
	advanced              bool                   // ensures onAfterRangeCompleted runs once
}

// stateReadAdvanceExecutor wraps sqlExecutor to advance persisted hourly
// buckets and live_watermark immediately after a target state-read count
// completes and right before the subsequent summary SQL executes.
type stateReadAdvanceExecutor struct {
	base               infrapostgres.Executor // underlying transaction SQL executor
	advanceAfterReads  int                    // 1-based state query count that arms the hook
	onBeforeNextQuery  func()                 // one-shot hook run right before the next query
	observedStateReads int                    // completed state queries observed so far
	advanced           bool                   // ensures onBeforeNextQuery runs once
}

// ExecContext delegates statement execution unchanged to the base executor.
func (e *rangeAdvanceExecutor) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return e.base.ExecContext(ctx, query, args...)
}

// QueryContext runs onAfterRangeCompleted on the first query after the matched
// range query finishes, then delegates the incoming query to base.
func (e *rangeAdvanceExecutor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if e.sawRange && !e.advanced {
		e.advanced = true
		e.onAfterRangeCompleted()
	}
	if !e.sawRange && strings.Contains(query, e.rangeQuerySubstring) {
		e.sawRange = true
	}
	return e.base.QueryContext(ctx, query, args...)
}

// ExecContext delegates statement execution unchanged to the base executor.
func (e *stateReadAdvanceExecutor) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return e.base.ExecContext(ctx, query, args...)
}

// QueryContext counts reads of usage_analytics_aggregation_state and invokes
// onBeforeNextQuery immediately before the query following advanceAfterReads.
func (e *stateReadAdvanceExecutor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if e.observedStateReads >= e.advanceAfterReads && !e.advanced {
		e.advanced = true
		e.onBeforeNextQuery()
	}
	if strings.Contains(query, "usage_analytics_aggregation_state") {
		e.observedStateReads++
	}
	return e.base.QueryContext(ctx, query, args...)
}

// TestTodayWindowWatermarkAdvanceDoesNotDoubleCount reproduces an aggregation
// advance from 12:01 to 12:02 with a 12:01:30 usage event of cost 1 right after
// each range query completes in PostgreSQL. User dashboard, batch API-key, and
// batch user readers must re-read live_watermark and report today's count and
// cost as 1 instead of double-counting the hourly bucket and old raw tail as 2.
func (s *UsageLogRepoSuite) TestTodayWindowWatermarkAdvanceDoesNotDoubleCount() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "today-race@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-today-race"})
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "today-race-provider"})

	now := time.Date(2026, 8, 6, 12, 3, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
	watermarkBefore := time.Date(2026, 8, 6, 12, 1, 0, 0, time.UTC)
	eventAt := time.Date(2026, 8, 6, 12, 1, 30, 0, time.UTC)
	watermarkAfter := time.Date(2026, 8, 6, 12, 2, 0, 0, time.UTC)

	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	s.createUsageLog(user, key, prov, 10, 5, 1.0, eventAt)

	aggregation := NewAggregationStoreWithSQL(s.tx, calendar)
	resetToWatermarkBefore := func() {
		_, err := s.tx.ExecContext(s.ctx, "DELETE FROM usage_analytics_hourly WHERE user_id = $1", user.ID)
		s.Require().NoError(err)
		_, err = s.tx.ExecContext(s.ctx, "DELETE FROM usage_analytics_daily WHERE user_id = $1", user.ID)
		s.Require().NoError(err)
		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkBefore))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  watermarkBefore,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))
	}
	advanceToWatermarkAfter := func() {
		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkAfter))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  watermarkAfter,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))
	}

	// 1. User dashboard: advance watermark right after the retained-range query.
	resetToWatermarkBefore()
	dashboardStore := &Store{
		sql: &rangeAdvanceExecutor{
			base:                  s.tx,
			rangeQuerySubstring:   "WHERE bucket_date >= $10::date AND bucket_date < $11::date",
			onAfterRangeCompleted: advanceToWatermarkAfter,
		},
		preAggregation: settings,
		calendar:       calendar,
	}
	dashboardStats, ok, err := dashboardStore.getUserDashboardStatsFromAnalytics(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().Equal(int64(1), dashboardStats.TotalRequests)
	s.Require().InDelta(1.0, dashboardStats.TotalActualCost, 0.0001)
	s.Require().Equal(int64(1), dashboardStats.TodayRequests)
	s.Require().InDelta(1.0, dashboardStats.TodayActualCost, 0.0001)

	// 2. Batch API-key stats: advance watermark right after the range query.
	resetToWatermarkBefore()
	keyStore := &Store{
		sql: &rangeAdvanceExecutor{
			base:                  s.tx,
			rangeQuerySubstring:   "SELECT api_key_id, COALESCE(SUM(actual_cost), 0)",
			onAfterRangeCompleted: advanceToWatermarkAfter,
		},
		preAggregation: settings,
		calendar:       calendar,
	}
	keyStats, ok, err := keyStore.getBatchAPIKeyUsageStatsFromAnalytics(s.ctx, []int64{key.ID}, coverage, now)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().InDelta(1.0, keyStats[key.ID].TotalActualCost, 0.0001)
	s.Require().InDelta(1.0, keyStats[key.ID].TodayActualCost, 0.0001)

	// 3. Batch user stats: advance watermark right after the range query.
	resetToWatermarkBefore()
	userStore := &Store{
		sql: &rangeAdvanceExecutor{
			base:                  s.tx,
			rangeQuerySubstring:   "SELECT user_id, platform, COALESCE(SUM(actual_cost), 0)",
			onAfterRangeCompleted: advanceToWatermarkAfter,
		},
		preAggregation: settings,
		calendar:       calendar,
	}
	userStats, ok, err := userStore.getBatchUserUsageStatsFromAnalytics(s.ctx, []int64{user.ID}, coverage, now)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().InDelta(1.0, userStats[user.ID].TotalActualCost, 0.0001)
	s.Require().InDelta(1.0, userStats[user.ID].TodayActualCost, 0.0001)
}

// TestTodayWindowWatermarkAdvanceAfterSecondStateReadDoesNotDoubleCount advances
// the active hourly bucket and live_watermark from 12:01 to 12:02 after the
// second watermark query returns 12:01 and before the today summary SQL runs.
// Excluding the active watermark hour from hourly rollup reads ensures all three
// readers report cost 1 rather than double-counting 2.
func (s *UsageLogRepoSuite) TestTodayWindowWatermarkAdvanceAfterSecondStateReadDoesNotDoubleCount() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "today-second-read@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-today-second-read"})
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "today-second-read-provider"})

	now := time.Date(2026, 8, 6, 12, 3, 0, 0, time.UTC)
	coverage := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
	watermarkBefore := time.Date(2026, 8, 6, 12, 1, 0, 0, time.UTC)
	eventAt := time.Date(2026, 8, 6, 12, 1, 30, 0, time.UTC)
	watermarkAfter := time.Date(2026, 8, 6, 12, 2, 0, 0, time.UTC)

	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	s.createUsageLog(user, key, prov, 10, 5, 1.0, eventAt)

	aggregation := NewAggregationStoreWithSQL(s.tx, calendar)
	resetToWatermarkBefore := func() {
		_, err := s.tx.ExecContext(s.ctx, "DELETE FROM usage_analytics_hourly WHERE user_id = $1", user.ID)
		s.Require().NoError(err)
		_, err = s.tx.ExecContext(s.ctx, "DELETE FROM usage_analytics_daily WHERE user_id = $1", user.ID)
		s.Require().NoError(err)
		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkBefore))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  watermarkBefore,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))
	}
	advanceToWatermarkAfter := func() {
		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkAfter))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  watermarkAfter,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))
	}

	// 1. User dashboard: advance hourly bucket + watermark right after state read #2.
	resetToWatermarkBefore()
	dashboardExec := &stateReadAdvanceExecutor{
		base:              s.tx,
		advanceAfterReads: 2,
		onBeforeNextQuery: advanceToWatermarkAfter,
	}
	dashboardStore := &Store{sql: dashboardExec, preAggregation: settings, calendar: calendar}
	dashboardStats, ok, err := dashboardStore.getUserDashboardStatsFromAnalytics(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().True(dashboardExec.advanced)
	s.Require().Equal(int64(1), dashboardStats.TotalRequests)
	s.Require().InDelta(1.0, dashboardStats.TotalActualCost, 0.0001)
	s.Require().Equal(int64(1), dashboardStats.TodayRequests)
	s.Require().InDelta(1.0, dashboardStats.TodayActualCost, 0.0001)

	// 2. Batch API-key stats: advance hourly bucket + watermark right after state read #2.
	resetToWatermarkBefore()
	keyExec := &stateReadAdvanceExecutor{
		base:              s.tx,
		advanceAfterReads: 2,
		onBeforeNextQuery: advanceToWatermarkAfter,
	}
	keyStore := &Store{sql: keyExec, preAggregation: settings, calendar: calendar}
	keyStats, ok, err := keyStore.getBatchAPIKeyUsageStatsFromAnalytics(s.ctx, []int64{key.ID}, coverage, now)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().True(keyExec.advanced)
	s.Require().InDelta(1.0, keyStats[key.ID].TotalActualCost, 0.0001)
	s.Require().InDelta(1.0, keyStats[key.ID].TodayActualCost, 0.0001)

	// 3. Batch user stats: advance hourly bucket + watermark right after state read #2.
	resetToWatermarkBefore()
	userExec := &stateReadAdvanceExecutor{
		base:              s.tx,
		advanceAfterReads: 2,
		onBeforeNextQuery: advanceToWatermarkAfter,
	}
	userStore := &Store{sql: userExec, preAggregation: settings, calendar: calendar}
	userStats, ok, err := userStore.getBatchUserUsageStatsFromAnalytics(s.ctx, []int64{user.ID}, coverage, now)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().True(userExec.advanced)
	s.Require().InDelta(1.0, userStats[user.ID].TotalActualCost, 0.0001)
	s.Require().InDelta(1.0, userStats[user.ID].TodayActualCost, 0.0001)
}

// TestUserDashboardCrossMidnightInSingaporeUsesCallbackTodayStart starts the
// dashboard pre-check at 23:59:59 Asia/Singapore (after a 23:59:58 event of
// cost 9) and advances the clock to 00:00:02 Asia/Singapore (after a 00:00:01
// event of cost 1) before the today callback executes, verifying today cost is
// 1 rather than summing both days as 10.
func (s *UsageLogRepoSuite) TestUserDashboardCrossMidnightInSingaporeUsesCallbackTodayStart() {
	sgLoc, err := time.LoadLocation("Asia/Singapore")
	s.Require().NoError(err)

	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "sg-midnight@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-sg-midnight"})
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "sg-midnight-provider"})

	coverage := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	precheckNow := time.Date(2026, 8, 6, 23, 59, 59, 0, sgLoc)
	yesterdayEvent := time.Date(2026, 8, 6, 23, 59, 58, 0, sgLoc)
	watermarkBefore := time.Date(2026, 8, 6, 23, 59, 0, 0, sgLoc).UTC()
	todayEvent := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc)
	callbackNow := time.Date(2026, 8, 7, 0, 0, 2, 0, sgLoc)
	watermarkAfterMidnight := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc).UTC()

	s.createUsageLog(user, key, prov, 10, 5, 9.0, yesterdayEvent.UTC())
	s.createUsageLog(user, key, prov, 10, 5, 1.0, todayEvent.UTC())

	currentNow := precheckNow
	calendar := timezone.NewCalendarWithClock(sgLoc, func() time.Time { return currentNow })
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	aggregation := NewAggregationStoreWithSQL(s.tx, calendar)
	s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkBefore))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermarkBefore,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))

	// Subcase 1: clock crosses Singapore midnight while watermark advances into the
	// new day, keeping getUserDashboardStatsFromAnalytics on the analytics path.
	execWithAdvance := &stateReadAdvanceExecutor{
		base:              s.tx,
		advanceAfterReads: 1,
		onBeforeNextQuery: func() {
			currentNow = callbackNow
			s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkAfterMidnight))
			s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
				SourceOldestAt: &coverage,
				LiveWatermark:  watermarkAfterMidnight,
				CoverageStart:  &coverage,
				Phase:          "idle",
			}))
		},
	}
	analyticsStore := &Store{sql: execWithAdvance, preAggregation: settings, calendar: calendar}
	stats, ok, err := analyticsStore.getUserDashboardStatsFromAnalytics(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().Equal(int64(2), stats.TotalRequests)
	s.Require().InDelta(10.0, stats.TotalActualCost, 0.0001)
	s.Require().Equal(int64(1), stats.TodayRequests)
	s.Require().InDelta(1.0, stats.TodayActualCost, 0.0001)

	// Subcase 2: clock crosses Singapore midnight while watermark stays at 23:59:00;
	// public GetUserDashboardStats falls back cleanly to raw and still reports 1.
	currentNow = precheckNow
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermarkBefore,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))
	execNoWatermarkAdvance := &stateReadAdvanceExecutor{
		base:              s.tx,
		advanceAfterReads: 1,
		onBeforeNextQuery: func() {
			currentNow = callbackNow
		},
	}
	fallbackStore := &Store{
		client:         s.client,
		sql:            execNoWatermarkAdvance,
		preAggregation: settings,
		calendar:       calendar,
	}
	publicStats, err := fallbackStore.GetUserDashboardStats(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().Equal(int64(2), publicStats.TotalRequests)
	s.Require().InDelta(10.0, publicStats.TotalActualCost, 0.0001)
	s.Require().Equal(int64(1), publicStats.TodayRequests)
	s.Require().InDelta(1.0, publicStats.TodayActualCost, 0.0001)
}

// TestGetAllGroupUsageSummaryUsesAnalyticsDuringFirstUTCHour evaluates
// GetAllGroupUsageSummary at 00:15 UTC with live_watermark at 00:14 UTC after
// deleting pre-midnight raw usage_logs rows. Preserving historical and
// yesterday group costs proves usage_analytics rollups answered prior days
// rather than falling back to an unbounded raw group join.
func (s *UsageLogRepoSuite) TestGetAllGroupUsageSummaryUsesAnalyticsDuringFirstUTCHour() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "group-first-hour@test.local"})
	group := mustCreateGroup(s.T(), s.client, &routing.Group{Name: "group-first-hour"})
	groupID := group.ID
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, GroupID: &groupID, Key: "sk-group-first-hour"})
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "group-first-hour-provider"})

	coverage := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	todayStart := time.Date(2026, 8, 6, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 8, 6, 0, 15, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 6, 0, 14, 0, 0, time.UTC)

	insertGroupLog := func(cost float64, createdAt time.Time) {
		_, createErr := s.repo.Create(s.ctx, &usage.UsageLog{
			UserID:         user.ID,
			APIKeyID:       key.ID,
			ProviderID:     prov.ID,
			GroupID:        &groupID,
			RequestID:      uuid.NewString(),
			Model:          "claude-3",
			RequestedModel: "claude-3",
			InputTokens:    10,
			OutputTokens:   5,
			TotalCost:      cost,
			ActualCost:     cost,
			CreatedAt:      createdAt,
		})
		s.Require().NoError(createErr)
	}
	insertGroupLog(8.0, time.Date(2026, 8, 3, 12, 0, 0, 0, time.UTC))
	insertGroupLog(5.0, time.Date(2026, 8, 5, 14, 0, 0, 0, time.UTC))
	insertGroupLog(2.0, time.Date(2026, 8, 6, 0, 5, 0, 0, time.UTC))

	calendar := timezone.NewCalendarWithClock(time.UTC, func() time.Time { return now })
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	aggregation := NewAggregationStoreWithSQL(s.tx, calendar)
	s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermark))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermark,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))

	// Delete pre-midnight raw usage_logs so any fallback to the unbounded raw
	// group join would drop historical (8) and yesterday (5) costs to zero.
	_, err := s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE user_id = $1 AND created_at < $2", user.ID, todayStart)
	s.Require().NoError(err)

	store := &Store{client: s.client, sql: s.tx, preAggregation: settings, calendar: calendar}
	summaries, err := store.GetAllGroupUsageSummary(s.ctx, todayStart)
	s.Require().NoError(err)

	var got *usage.GroupUsageSummary
	for i := range summaries {
		if summaries[i].GroupID == groupID {
			got = &summaries[i]
			break
		}
	}
	s.Require().NotNil(got)
	s.Require().InDelta(15.0, got.TotalCost, 0.0001)
	s.Require().InDelta(5.0, got.YesterdayCost, 0.0001)
	s.Require().InDelta(2.0, got.TodayCost, 0.0001)
}

// TestHalfHourAndFortyFiveMinuteTimezonesKeepAnalyticsInEarlyMorning evaluates
// Asia/Kolkata at 01:15 local (19:45 UTC, watermark 19:44 UTC) and
// Asia/Kathmandu at 01:30 local (19:45 UTC, watermark 19:44 UTC). Deleting
// pre-midnight raw rows proves user dashboards and group summaries retain
// usage_analytics rollups plus bounded today raw reads without double-counting.
func (s *UsageLogRepoSuite) TestHalfHourAndFortyFiveMinuteTimezonesKeepAnalyticsInEarlyMorning() {
	for _, tc := range []struct {
		zoneName string                         // IANA timezone under test
		localNow func(*time.Location) time.Time // local early-morning clock instant
	}{
		{
			zoneName: "Asia/Kolkata",
			localNow: func(loc *time.Location) time.Time { return time.Date(2026, 8, 7, 1, 15, 0, 0, loc) },
		},
		{
			zoneName: "Asia/Kathmandu",
			localNow: func(loc *time.Location) time.Time { return time.Date(2026, 8, 7, 1, 30, 0, 0, loc) },
		},
	} {
		loc, err := time.LoadLocation(tc.zoneName)
		s.Require().NoError(err)

		user := mustCreateUser(s.T(), s.client, &identity.User{Email: "offset-" + tc.zoneName + "@test.local"})
		group := mustCreateGroup(s.T(), s.client, &routing.Group{Name: "offset-" + tc.zoneName})
		groupID := group.ID
		key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, GroupID: &groupID, Key: "sk-offset-" + tc.zoneName})
		prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "offset-prov-" + tc.zoneName})

		now := tc.localNow(loc)
		watermark := now.Add(-time.Minute).UTC()
		calendar := timezone.NewCalendarWithClock(loc, func() time.Time { return now })
		todayStart := calendar.StartOfDay(now)
		coverage := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

		// Historical event before local midnight (cost 7), first sub-hour of local
		// today inside 18:00..19:00 UTC (cost 2), and active 19:00..20:00 UTC hour (cost 3).
		for _, sample := range []struct {
			cost      float64   // billed USD charge for seeded request
			createdAt time.Time // UTC occurrence timestamp
		}{
			{cost: 7.0, createdAt: todayStart.Add(-6 * time.Hour).UTC()},
			{cost: 2.0, createdAt: todayStart.Add(10 * time.Minute).UTC()},
			{cost: 3.0, createdAt: time.Date(2026, 8, 6, 19, 10, 0, 0, time.UTC)},
		} {
			_, createErr := s.repo.Create(s.ctx, &usage.UsageLog{
				UserID:         user.ID,
				APIKeyID:       key.ID,
				ProviderID:     prov.ID,
				GroupID:        &groupID,
				RequestID:      uuid.NewString(),
				Model:          "claude-3",
				RequestedModel: "claude-3",
				InputTokens:    10,
				OutputTokens:   5,
				TotalCost:      sample.cost,
				ActualCost:     sample.cost,
				CreatedAt:      sample.createdAt,
			})
			s.Require().NoError(createErr, tc.zoneName)
		}

		settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
			Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
		})
		aggregation := NewAggregationStoreWithSQL(s.tx, calendar)
		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermark))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  watermark,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))

		// Remove pre-midnight raw rows so raw fallback would report total 5 instead of 12.
		_, err = s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE user_id = $1 AND created_at < $2", user.ID, todayStart.UTC())
		s.Require().NoError(err)

		store := &Store{client: s.client, sql: s.tx, preAggregation: settings, calendar: calendar}
		stats, ok, err := store.getUserDashboardStatsFromAnalytics(s.ctx, user.ID)
		s.Require().NoError(err, tc.zoneName)
		s.Require().True(ok, tc.zoneName)
		s.Require().Equal(int64(3), stats.TotalRequests, tc.zoneName)
		s.Require().InDelta(12.0, stats.TotalActualCost, 0.0001, tc.zoneName)
		s.Require().Equal(int64(2), stats.TodayRequests, tc.zoneName)
		s.Require().InDelta(5.0, stats.TodayActualCost, 0.0001, tc.zoneName)

		summaries, err := store.GetAllGroupUsageSummary(s.ctx, todayStart)
		s.Require().NoError(err, tc.zoneName)
		var groupSummary *usage.GroupUsageSummary
		for i := range summaries {
			if summaries[i].GroupID == groupID {
				groupSummary = &summaries[i]
				break
			}
		}
		s.Require().NotNil(groupSummary, tc.zoneName)
		s.Require().InDelta(12.0, groupSummary.TotalCost, 0.0001, tc.zoneName)
		s.Require().InDelta(7.0, groupSummary.YesterdayCost, 0.0001, tc.zoneName)
		s.Require().InDelta(5.0, groupSummary.TodayCost, 0.0001, tc.zoneName)
	}
}

// TestFirstBucketBoundaryWatermarkLagAndStalledFallbackInPostgres seeds
// ten-second watermark lag across the UTC hour boundary at Asia/Kolkata
// 01:30:05, Asia/Kolkata 00:30:05, and UTC 01:00:05 alongside a stalled
// watermark at Asia/Kolkata 04:30:00. Active lag keeps user dashboards,
// all-group summaries, and open-ended API-key dashboards on pre-aggregated
// rollups plus bounded raw tails, while stalled lag falls back to raw
// usage_logs.
func (s *UsageLogRepoSuite) TestFirstBucketBoundaryWatermarkLagAndStalledFallbackInPostgres() {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	s.Require().NoError(err)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	coverage := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name      string    // timezone and boundary-lag subcase label
		now       time.Time // query clock instant in target timezone
		watermark time.Time // persisted live_watermark 10s before boundary
	}{
		{
			name:      "kolkata_01_30_05_with_19_59_55_utc_watermark",
			now:       time.Date(2026, 8, 7, 1, 30, 5, 0, kolkata),
			watermark: time.Date(2026, 8, 6, 19, 59, 55, 0, time.UTC),
		},
		{
			name:      "kolkata_00_30_05_with_18_59_55_utc_watermark",
			now:       time.Date(2026, 8, 7, 0, 30, 5, 0, kolkata),
			watermark: time.Date(2026, 8, 6, 18, 59, 55, 0, time.UTC),
		},
		{
			name:      "utc_01_00_05_with_00_59_55_utc_watermark",
			now:       time.Date(2026, 8, 6, 1, 0, 5, 0, time.UTC),
			watermark: time.Date(2026, 8, 6, 0, 59, 55, 0, time.UTC),
		},
	} {
		user := mustCreateUser(s.T(), s.client, &identity.User{Email: "lag-" + tc.name + "@test.local"})
		group := mustCreateGroup(s.T(), s.client, &routing.Group{Name: "lag-group-" + tc.name})
		groupID := group.ID
		key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, GroupID: &groupID, Key: "sk-lag-" + tc.name})
		prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "lag-prov-" + tc.name})

		calendar := timezone.NewCalendarWithClock(tc.now.Location(), func() time.Time { return tc.now })
		todayStart := calendar.StartOfDay(tc.now)
		activeHourStart := tc.watermark.UTC().Truncate(time.Hour)
		// Cutoff below which raw rows are deleted after rollup materialization:
		// keep both [todayStart, now) and [activeHourStart, now) intact in raw
		// usage_logs while removing prior days so raw fallback would drop yesterday's 7.0.
		rawRetentionFloor := todayStart.UTC()
		if activeHourStart.Before(rawRetentionFloor) {
			rawRetentionFloor = activeHourStart
		}

		for _, sample := range []struct {
			cost      float64   // billed USD charge for seeded request
			createdAt time.Time // UTC occurrence timestamp
		}{
			{cost: 1.0, createdAt: coverage},
			{cost: 7.0, createdAt: todayStart.Add(-6 * time.Hour).UTC()},
			{cost: 2.0, createdAt: todayStart.Add(10 * time.Minute).UTC()},
			{cost: 3.0, createdAt: tc.now.UTC().Add(-2 * time.Second)},
		} {
			_, createErr := s.repo.Create(s.ctx, &usage.UsageLog{
				UserID:         user.ID,
				APIKeyID:       key.ID,
				ProviderID:     prov.ID,
				GroupID:        &groupID,
				RequestID:      uuid.NewString(),
				Model:          "claude-3",
				RequestedModel: "claude-3",
				InputTokens:    10,
				OutputTokens:   5,
				TotalCost:      sample.cost,
				ActualCost:     sample.cost,
				CreatedAt:      sample.createdAt,
			})
			s.Require().NoError(createErr, tc.name)
		}

		aggregation := NewAggregationStoreWithSQL(s.tx, calendar)
		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, tc.watermark))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  tc.watermark,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))

		// Retain the oldest sentinel row at coverage so open-ended API-key
		// dashboards observe MIN(created_at) == coverage while deleting intermediate
		// raw rows (including yesterday's 7.0) so raw fallback would undercount.
		_, execErr := s.tx.ExecContext(
			s.ctx,
			"DELETE FROM usage_logs WHERE user_id = $1 AND created_at > $2 AND created_at < $3",
			user.ID,
			coverage,
			rawRetentionFloor,
		)
		s.Require().NoError(execErr, tc.name)

		store := &Store{client: s.client, sql: s.tx, preAggregation: settings, calendar: calendar}
		dashboard, ok, dashErr := store.getUserDashboardStatsFromAnalytics(s.ctx, user.ID)
		s.Require().NoError(dashErr, tc.name)
		s.Require().True(ok, tc.name)
		s.Require().Equal(int64(4), dashboard.TotalRequests, tc.name)
		s.Require().InDelta(13.0, dashboard.TotalActualCost, 0.0001, tc.name)
		s.Require().Equal(int64(2), dashboard.TodayRequests, tc.name)
		s.Require().InDelta(5.0, dashboard.TodayActualCost, 0.0001, tc.name)

		summaries, groupErr := store.GetAllGroupUsageSummary(s.ctx, todayStart)
		s.Require().NoError(groupErr, tc.name)
		var groupSummary *usage.GroupUsageSummary
		for i := range summaries {
			if summaries[i].GroupID == groupID {
				groupSummary = &summaries[i]
				break
			}
		}
		s.Require().NotNil(groupSummary, tc.name)
		s.Require().InDelta(13.0, groupSummary.TotalCost, 0.0001, tc.name)
		s.Require().InDelta(7.0, groupSummary.YesterdayCost, 0.0001, tc.name)
		s.Require().InDelta(5.0, groupSummary.TodayCost, 0.0001, tc.name)

		keyDashboard, keyOK, keyErr := store.getAPIKeyDashboardStatsFromAnalytics(s.ctx, key.ID)
		s.Require().NoError(keyErr, tc.name)
		s.Require().True(keyOK, tc.name)
		s.Require().Equal(int64(4), keyDashboard.TotalRequests, tc.name)
		s.Require().InDelta(13.0, keyDashboard.TotalActualCost, 0.0001, tc.name)
		s.Require().Equal(int64(2), keyDashboard.TodayRequests, tc.name)
		s.Require().InDelta(5.0, keyDashboard.TodayActualCost, 0.0001, tc.name)
	}

	// Genuinely stalled watermark: Asia/Kolkata 04:30:00 (23:00:00 UTC) with
	// watermark stuck at 19:59:55 UTC must reject analytics and fall back to raw.
	stalledNow := time.Date(2026, 8, 7, 4, 30, 0, 0, kolkata)
	stalledWatermark := time.Date(2026, 8, 6, 19, 59, 55, 0, time.UTC)
	stalledCalendar := timezone.NewCalendarWithClock(kolkata, func() time.Time { return stalledNow })
	stalledTodayStart := stalledCalendar.StartOfDay(stalledNow)

	stalledUser := mustCreateUser(s.T(), s.client, &identity.User{Email: "stalled-kolkata@test.local"})
	stalledGroup := mustCreateGroup(s.T(), s.client, &routing.Group{Name: "stalled-kolkata-group"})
	stalledGroupID := stalledGroup.ID
	stalledKey := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: stalledUser.ID, GroupID: &stalledGroupID, Key: "sk-stalled-kolkata"})
	stalledProv := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "stalled-kolkata-prov"})

	for _, sample := range []struct {
		cost      float64   // billed USD charge for seeded request
		createdAt time.Time // UTC occurrence timestamp
	}{
		{cost: 6.0, createdAt: stalledTodayStart.Add(-4 * time.Hour).UTC()},
		{cost: 4.0, createdAt: time.Date(2026, 8, 6, 22, 0, 0, 0, time.UTC)},
	} {
		_, createErr := s.repo.Create(s.ctx, &usage.UsageLog{
			UserID:         stalledUser.ID,
			APIKeyID:       stalledKey.ID,
			ProviderID:     stalledProv.ID,
			GroupID:        &stalledGroupID,
			RequestID:      uuid.NewString(),
			Model:          "claude-3",
			RequestedModel: "claude-3",
			InputTokens:    10,
			OutputTokens:   5,
			TotalCost:      sample.cost,
			ActualCost:     sample.cost,
			CreatedAt:      sample.createdAt,
		})
		s.Require().NoError(createErr)
	}

	aggregation := NewAggregationStoreWithSQL(s.tx, stalledCalendar)
	s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, stalledWatermark))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  stalledWatermark,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))

	stalledStore := &Store{client: s.client, sql: s.tx, preAggregation: settings, calendar: stalledCalendar}
	_, dashOK, dashErr := stalledStore.getUserDashboardStatsFromAnalytics(s.ctx, stalledUser.ID)
	s.Require().NoError(dashErr)
	s.Require().False(dashOK)
	_, groupOK, groupErr := stalledStore.getAllGroupUsageSummaryFromAnalytics(s.ctx, stalledTodayStart)
	s.Require().NoError(groupErr)
	s.Require().False(groupOK)

	fallbackDash, err := stalledStore.GetUserDashboardStats(s.ctx, stalledUser.ID)
	s.Require().NoError(err)
	s.Require().InDelta(10.0, fallbackDash.TotalActualCost, 0.0001)
	s.Require().InDelta(4.0, fallbackDash.TodayActualCost, 0.0001)

	fallbackGroups, err := stalledStore.GetAllGroupUsageSummary(s.ctx, stalledTodayStart)
	s.Require().NoError(err)
	var stalledSummary *usage.GroupUsageSummary
	for i := range fallbackGroups {
		if fallbackGroups[i].GroupID == stalledGroupID {
			stalledSummary = &fallbackGroups[i]
			break
		}
	}
	s.Require().NotNil(stalledSummary)
	s.Require().InDelta(10.0, stalledSummary.TotalCost, 0.0001)
	s.Require().InDelta(6.0, stalledSummary.YesterdayCost, 0.0001)
	s.Require().InDelta(4.0, stalledSummary.TodayCost, 0.0001)
}

// TestUserDashboardCrossMidnightRolloverRefreshesTeamOwnershipInPostgres
// transfers team ownership in PostgreSQL after attempt 1 reads team_memberships
// and before local midnight rolls over into attempt 2. Both becoming owner and
// relinquishing ownership must bind the refreshed team scope on the retry.
func (s *UsageLogRepoSuite) TestUserDashboardCrossMidnightRolloverRefreshesTeamOwnershipInPostgres() {
	sgLoc, err := time.LoadLocation("Asia/Singapore")
	s.Require().NoError(err)

	candidateOwner := mustCreateUser(s.T(), s.client, &identity.User{Email: "rollover-owner@test.local"})
	otherMember := mustCreateUser(s.T(), s.client, &identity.User{Email: "rollover-member@test.local"})
	entity, err := s.client.Team.Create().SetName("RolloverTeam").SetStatus("active").SetMemberLimit(10).Save(s.ctx)
	s.Require().NoError(err)
	_, err = s.client.TeamMembership.Create().SetTeamID(entity.ID).SetUserID(otherMember.ID).SetRole(team.TeamRoleOwner).Save(s.ctx)
	s.Require().NoError(err)
	_, err = s.client.TeamMembership.Create().SetTeamID(entity.ID).SetUserID(candidateOwner.ID).SetRole(team.TeamRoleMember).Save(s.ctx)
	s.Require().NoError(err)

	teamKey := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: otherMember.ID, TeamID: &entity.ID, Key: "sk-rollover-team"})
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "rollover-team-prov"})

	coverage := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	precheckNow := time.Date(2026, 8, 6, 23, 59, 59, 0, sgLoc)
	watermarkBefore := time.Date(2026, 8, 6, 23, 59, 0, 0, sgLoc).UTC()
	todayTeamEvent := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc)
	callbackNow := time.Date(2026, 8, 7, 0, 0, 2, 0, sgLoc)
	watermarkAfter := time.Date(2026, 8, 7, 0, 0, 1, 0, sgLoc).UTC()

	_, err = s.repo.Create(s.ctx, &usage.UsageLog{
		UserID:         otherMember.ID,
		BillingUserID:  otherMember.ID,
		TeamID:         &entity.ID,
		APIKeyID:       teamKey.ID,
		ProviderID:     prov.ID,
		RequestID:      uuid.NewString(),
		Model:          "claude-3",
		RequestedModel: "claude-3",
		InputTokens:    10,
		OutputTokens:   5,
		TotalCost:      1.0,
		ActualCost:     1.0,
		CreatedAt:      todayTeamEvent.UTC(),
	})
	s.Require().NoError(err)

	currentNow := precheckNow
	calendar := timezone.NewCalendarWithClock(sgLoc, func() time.Time { return currentNow })
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	aggregation := NewAggregationStoreWithSQL(s.tx, calendar)

	// Direction 1 (0 -> teamID): candidateOwner is only a member during attempt 1,
	// then becomes owner right before local midnight rolls over into attempt 2.
	s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkBefore))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermarkBefore,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))
	becomeOwnerExec := &rangeAdvanceExecutor{
		base:                s.tx,
		rangeQuerySubstring: "FROM team_memberships tm",
		onAfterRangeCompleted: func() {
			_, updateErr := s.tx.ExecContext(s.ctx, "UPDATE team_memberships SET role = 'member' WHERE team_id = $1 AND user_id = $2", entity.ID, otherMember.ID)
			s.Require().NoError(updateErr)
			_, updateErr = s.tx.ExecContext(s.ctx, "UPDATE team_memberships SET role = 'owner' WHERE team_id = $1 AND user_id = $2", entity.ID, candidateOwner.ID)
			s.Require().NoError(updateErr)
			currentNow = callbackNow
			s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermarkAfter))
			s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
				SourceOldestAt: &coverage,
				LiveWatermark:  watermarkAfter,
				CoverageStart:  &coverage,
				Phase:          "idle",
			}))
		},
	}
	becomeOwnerStore := &Store{sql: becomeOwnerExec, preAggregation: settings, calendar: calendar}
	statsAfterAcquire, ok, err := becomeOwnerStore.getUserDashboardStatsFromAnalytics(s.ctx, candidateOwner.ID)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().InDelta(1.0, statsAfterAcquire.TotalActualCost, 0.0001)
	s.Require().InDelta(1.0, statsAfterAcquire.TodayActualCost, 0.0001)

	// Direction 2 (teamID -> 0): candidateOwner starts attempt 1 as owner, then
	// transfers ownership back to otherMember before attempt 2 runs.
	currentNow = precheckNow
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermarkBefore,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))
	relinquishOwnerExec := &rangeAdvanceExecutor{
		base:                s.tx,
		rangeQuerySubstring: "FROM team_memberships tm",
		onAfterRangeCompleted: func() {
			_, updateErr := s.tx.ExecContext(s.ctx, "UPDATE team_memberships SET role = 'member' WHERE team_id = $1 AND user_id = $2", entity.ID, candidateOwner.ID)
			s.Require().NoError(updateErr)
			_, updateErr = s.tx.ExecContext(s.ctx, "UPDATE team_memberships SET role = 'owner' WHERE team_id = $1 AND user_id = $2", entity.ID, otherMember.ID)
			s.Require().NoError(updateErr)
			currentNow = callbackNow
			s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
				SourceOldestAt: &coverage,
				LiveWatermark:  watermarkAfter,
				CoverageStart:  &coverage,
				Phase:          "idle",
			}))
		},
	}
	relinquishOwnerStore := &Store{sql: relinquishOwnerExec, preAggregation: settings, calendar: calendar}
	statsAfterRelinquish, ok, err := relinquishOwnerStore.getUserDashboardStatsFromAnalytics(s.ctx, candidateOwner.ID)
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().Zero(statsAfterRelinquish.TotalActualCost)
	s.Require().Zero(statsAfterRelinquish.TodayActualCost)
}
