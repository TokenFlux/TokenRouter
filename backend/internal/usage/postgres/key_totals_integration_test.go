//go:build integration

package postgres

import (
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// TestPageAPIKeyIDsByUsageMidnightFallbackMatchesTotals verifies that
// readAPIKeyUsageTotalsAt and pageAPIKeyIDsByUsageAt share identical 30-day
// source selection and rankings both right before UTC midnight (23:59:59 with
// hourly rollups and no current-day daily bucket) and right after UTC midnight
// (00:02:00 when live_watermark remains at 23:55 of the previous day).
func (s *UsageLogRepoSuite) TestPageAPIKeyIDsByUsageMidnightFallbackMatchesTotals() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "key-midnight@test.local"})
	keyLowIDHighCost := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-midnight-high-cost"})
	keyHighIDLowCost := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-midnight-low-cost"})
	s.Require().Less(keyLowIDHighCost.ID, keyHighIDLowCost.ID)
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "key-midnight-provider"})

	beforeMidnight := time.Date(2026, 8, 5, 23, 59, 59, 0, time.UTC)
	afterMidnight := time.Date(2026, 8, 6, 0, 2, 0, 0, time.UTC)
	coverage := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	watermark := time.Date(2026, 8, 5, 23, 55, 0, 0, time.UTC)
	noonYesterday := time.Date(2026, 8, 5, 12, 0, 0, 0, time.UTC)

	s.createUsageLog(user, keyLowIDHighCost, prov, 10, 5, 9.0, noonYesterday)
	s.createUsageLog(user, keyHighIDLowCost, prov, 10, 5, 1.0, noonYesterday)

	// Populate hourly buckets through 23:55 without building 2026-08-05's daily
	// bucket, matching live aggregation before UTC midnight closes the day.
	aggregation := NewAggregationStoreWithSQL(s.tx, s.repo.calendar)
	s.Require().NoError(aggregation.AggregateUsageAnalyticsHourlyRange(s.ctx, coverage, watermark))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermark,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	candidateIDs := []int64{keyLowIDHighCost.ID, keyHighIDLowCost.ID}

	for _, instant := range []time.Time{beforeMidnight, afterMidnight} {
		totals, err := readAPIKeyUsageTotalsAt(s.ctx, s.tx, settings, candidateIDs, instant)
		s.Require().NoError(err)
		s.Require().InDelta(9.0, totals[keyLowIDHighCost.ID], 0.0001)
		s.Require().InDelta(1.0, totals[keyHighIDLowCost.ID], 0.0001)

		descOrder, err := pageAPIKeyIDsByUsageAt(s.ctx, s.tx, settings, candidateIDs, false, 2, 0, instant)
		s.Require().NoError(err)
		s.Require().Equal([]int64{keyLowIDHighCost.ID, keyHighIDLowCost.ID}, descOrder)

		ascOrder, err := pageAPIKeyIDsByUsageAt(s.ctx, s.tx, settings, candidateIDs, true, 2, 0, instant)
		s.Require().NoError(err)
		s.Require().Equal([]int64{keyHighIDLowCost.ID, keyLowIDHighCost.ID}, ascOrder)
	}

	// Clear hourly buckets while keeping state at 23:55 to verify both entry
	// points still choose the identical source at 23:59:59 (empty analytics -> 0
	// tie-break) and at 00:02:00 (raw fallback -> 9 ahead of 1).
	_, err := s.tx.ExecContext(s.ctx, "DELETE FROM usage_analytics_hourly WHERE user_id = $1", user.ID)
	s.Require().NoError(err)

	unbuiltBeforeTotals, err := readAPIKeyUsageTotalsAt(s.ctx, s.tx, settings, candidateIDs, beforeMidnight)
	s.Require().NoError(err)
	s.Require().Zero(unbuiltBeforeTotals[keyLowIDHighCost.ID])
	s.Require().Zero(unbuiltBeforeTotals[keyHighIDLowCost.ID])
	unbuiltBeforePage, err := pageAPIKeyIDsByUsageAt(s.ctx, s.tx, settings, candidateIDs, false, 2, 0, beforeMidnight)
	s.Require().NoError(err)
	s.Require().Equal([]int64{keyHighIDLowCost.ID, keyLowIDHighCost.ID}, unbuiltBeforePage)

	unbuiltAfterTotals, err := readAPIKeyUsageTotalsAt(s.ctx, s.tx, settings, candidateIDs, afterMidnight)
	s.Require().NoError(err)
	s.Require().InDelta(9.0, unbuiltAfterTotals[keyLowIDHighCost.ID], 0.0001)
	s.Require().InDelta(1.0, unbuiltAfterTotals[keyHighIDLowCost.ID], 0.0001)
	unbuiltAfterPage, err := pageAPIKeyIDsByUsageAt(s.ctx, s.tx, settings, candidateIDs, false, 2, 0, afterMidnight)
	s.Require().NoError(err)
	s.Require().Equal([]int64{keyLowIDHighCost.ID, keyHighIDLowCost.ID}, unbuiltAfterPage)
}

// TestAPIKeyThirtyDayTotalsAndPaginationKeepAnalyticsInKolkataEarlyMorning
// evaluates readAPIKeyUsageTotalsAt and pageAPIKeyIDsByUsageAt at 01:15
// Asia/Kolkata (19:45 UTC) with live_watermark at 01:14 local (19:44 UTC).
// Deleting pre-midnight raw usage_logs proves both entry points stay on
// pre-aggregated 30-day rollups rather than falling back to a 30-day raw scan.
func (s *UsageLogRepoSuite) TestAPIKeyThirtyDayTotalsAndPaginationKeepAnalyticsInKolkataEarlyMorning() {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	s.Require().NoError(err)

	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "key-kolkata@test.local"})
	keyHigh := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-kolkata-high"})
	keyLow := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-kolkata-low"})
	s.Require().Less(keyHigh.ID, keyLow.ID)
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "key-kolkata-provider"})

	now := time.Date(2026, 8, 7, 1, 15, 0, 0, kolkata)
	todayStart := time.Date(2026, 8, 7, 0, 0, 0, 0, kolkata)
	watermark := time.Date(2026, 8, 7, 1, 14, 0, 0, kolkata).UTC()
	coverage := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)

	s.createUsageLog(user, keyHigh, prov, 10, 5, 9.0, todayStart.Add(-24*time.Hour).UTC())
	s.createUsageLog(user, keyHigh, prov, 10, 5, 2.0, todayStart.Add(10*time.Minute).UTC())
	s.createUsageLog(user, keyLow, prov, 10, 5, 4.0, time.Date(2026, 8, 6, 19, 10, 0, 0, time.UTC))

	aggregation := NewAggregationStoreWithSQL(s.tx, s.repo.calendar)
	s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, watermark))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  watermark,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))

	// Delete pre-midnight raw rows so raw 30-day fallback would miss keyHigh's 9.0
	// historical charge and invert the descending ranking.
	_, err = s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE user_id = $1 AND created_at < $2", user.ID, todayStart.UTC())
	s.Require().NoError(err)

	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	candidateIDs := []int64{keyHigh.ID, keyLow.ID}

	plan := prepareAPIKeyThirtyDayTotalsPlan(s.ctx, s.tx, settings, candidateIDs, now)
	s.Require().True(plan.usedAnalytics)

	totals, err := readAPIKeyUsageTotalsAt(s.ctx, s.tx, settings, candidateIDs, now)
	s.Require().NoError(err)
	s.Require().InDelta(11.0, totals[keyHigh.ID], 0.0001)
	s.Require().InDelta(4.0, totals[keyLow.ID], 0.0001)

	descPage, err := pageAPIKeyIDsByUsageAt(s.ctx, s.tx, settings, candidateIDs, false, 2, 0, now)
	s.Require().NoError(err)
	s.Require().Equal([]int64{keyHigh.ID, keyLow.ID}, descPage)
}

// TestAPIKeyThirtyDayTotalsAcrossFirstBucketBoundaryLagAndStalledWatermark
// models ten-second watermark lag at Asia/Kolkata 00:30:05, Asia/Kolkata
// 01:30:05, and UTC 01:00:05 plus a stalled watermark at Asia/Kolkata 04:30:00.
// Active lag keeps thirty-day key totals and SQL pagination on
// usage_analytics_hourly plus a bounded raw tail, while stalled lag falls back
// to raw usage_logs.
func (s *UsageLogRepoSuite) TestAPIKeyThirtyDayTotalsAcrossFirstBucketBoundaryLagAndStalledWatermark() {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	s.Require().NoError(err)
	settings := preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true, IntervalSeconds: 60},
	})
	coverage := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	prov := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "key-lag-provider"})
	aggregation := NewAggregationStoreWithSQL(s.tx, s.repo.calendar)

	for _, tc := range []struct {
		name      string    // timezone and boundary-lag subcase label
		now       time.Time // captured 30-day query upper bound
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
		user := mustCreateUser(s.T(), s.client, &identity.User{Email: tc.name + "@test.local"})
		keyHigh := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-high-" + tc.name})
		keyLow := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "sk-low-" + tc.name})
		s.Require().Less(keyHigh.ID, keyLow.ID)

		activeHourStart := tc.watermark.UTC().Truncate(time.Hour)
		s.createUsageLog(user, keyHigh, prov, 10, 5, 9.0, activeHourStart.Add(-24*time.Hour))
		s.createUsageLog(user, keyHigh, prov, 10, 5, 2.0, activeHourStart.Add(10*time.Minute))
		s.createUsageLog(user, keyHigh, prov, 10, 5, 1.0, tc.now.UTC().Add(-2*time.Second))
		s.createUsageLog(user, keyLow, prov, 10, 5, 5.0, activeHourStart.Add(20*time.Minute))

		s.Require().NoError(aggregation.AggregateUsageAnalyticsRange(s.ctx, coverage, tc.watermark))
		s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
			SourceOldestAt: &coverage,
			LiveWatermark:  tc.watermark,
			CoverageStart:  &coverage,
			Phase:          "idle",
		}))

		// Remove raw rows strictly before activeHourStart so only pre-aggregated
		// rollups retain the 9.0 historical charge while raw retains [activeHourStart, now).
		_, execErr := s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE user_id = $1 AND created_at < $2", user.ID, activeHourStart)
		s.Require().NoError(execErr, tc.name)

		candidateIDs := []int64{keyHigh.ID, keyLow.ID}
		plan := prepareAPIKeyThirtyDayTotalsPlan(s.ctx, s.tx, settings, candidateIDs, tc.now)
		s.Require().True(plan.usedAnalytics, tc.name)

		totals, readErr := readAPIKeyUsageTotalsAt(s.ctx, s.tx, settings, candidateIDs, tc.now)
		s.Require().NoError(readErr, tc.name)
		s.Require().InDelta(12.0, totals[keyHigh.ID], 0.0001, tc.name)
		s.Require().InDelta(5.0, totals[keyLow.ID], 0.0001, tc.name)

		descPage, pageErr := pageAPIKeyIDsByUsageAt(s.ctx, s.tx, settings, candidateIDs, false, 2, 0, tc.now)
		s.Require().NoError(pageErr, tc.name)
		s.Require().Equal([]int64{keyHigh.ID, keyLow.ID}, descPage, tc.name)
	}

	// Stalled watermark at Asia/Kolkata 04:30:00 (23:00:00 UTC) with watermark
	// stuck at 19:59:55 UTC must reject analytics and fall back to raw usage_logs.
	stalledUser := mustCreateUser(s.T(), s.client, &identity.User{Email: "key-stalled-kolkata@test.local"})
	stalledHigh := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: stalledUser.ID, Key: "sk-stalled-high"})
	stalledLow := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: stalledUser.ID, Key: "sk-stalled-low"})
	stalledNow := time.Date(2026, 8, 7, 4, 30, 0, 0, kolkata)
	stalledWatermark := time.Date(2026, 8, 6, 19, 59, 55, 0, time.UTC)

	s.createUsageLog(stalledUser, stalledHigh, prov, 10, 5, 7.0, time.Date(2026, 8, 6, 21, 0, 0, 0, time.UTC))
	s.createUsageLog(stalledUser, stalledLow, prov, 10, 5, 3.0, time.Date(2026, 8, 6, 22, 0, 0, 0, time.UTC))
	s.Require().NoError(aggregation.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		SourceOldestAt: &coverage,
		LiveWatermark:  stalledWatermark,
		CoverageStart:  &coverage,
		Phase:          "idle",
	}))

	stalledIDs := []int64{stalledHigh.ID, stalledLow.ID}
	stalledPlan := prepareAPIKeyThirtyDayTotalsPlan(s.ctx, s.tx, settings, stalledIDs, stalledNow)
	s.Require().False(stalledPlan.usedAnalytics)

	stalledTotals, err := readAPIKeyUsageTotalsAt(s.ctx, s.tx, settings, stalledIDs, stalledNow)
	s.Require().NoError(err)
	s.Require().InDelta(7.0, stalledTotals[stalledHigh.ID], 0.0001)
	s.Require().InDelta(3.0, stalledTotals[stalledLow.ID], 0.0001)
}
