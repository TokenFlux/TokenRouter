//go:build integration

package postgres

import (
	"fmt"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// TestPerformanceTrend compares raw and hybrid reads across both partial
// edges, an upgrade gap, and a sealed hour with unequal sample counts.
func (s *UsageLogRepoSuite) TestPerformanceTrend() {
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "performance-trend@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "performance-trend"})
	upstream := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "performance-trend"})
	base := time.Date(2026, 9, 2, 2, 0, 0, 0, time.UTC)
	start, end := base.Add(30*time.Minute), base.Add(210*time.Minute)
	coverage, watermark := base.Add(time.Hour), base.Add(3*time.Hour)
	r := s.Require()
	for i, row := range []struct {
		minute, duration, output int
		mode                     string
		complete                 bool
	}{
		{29, 4000, 999, timing.FirstEvent, true},
		{30, 2000, 10, timing.FirstEvent, true},
		{65, 3000, 20, timing.FirstOutput, true},
		{66, 4000, 60, timing.FirstOutput, true},
		{67, 5000, 120, timing.FirstOutput, false},
		{140, 6000, 0, "", false},
		{189, 0, 0, "", false},
		{210, 8000, 999, timing.FirstOutput, true},
	} {
		log := &usage.UsageLog{
			UserID: user.ID, APIKeyID: key.ID, ProviderID: upstream.ID, Model: "timing-model",
			RequestID: fmt.Sprintf("timing-%d", i), CreatedAt: base.Add(time.Duration(row.minute) * time.Minute),
			DurationMs: &row.duration, OutputTokens: row.output, Stream: row.mode != "",
		}
		if log.Stream {
			p := timing.NewPerformance(row.mode, 100)
			p.Stream, p.Complete, p.UsageComplete = true, row.complete, row.complete
			p.Values["upstream_first_event_ms"] = 100
			p.Values["upstream_first_output_ms"] = 300
			p.Values["upstream_last_output_ms"] = 1100
			log.Timings = p
		}
		_, err := s.repo.Create(s.ctx, log)
		r.NoError(err)
	}
	q := usage.PerformanceTrendQuery{
		Filters: usage.UsageLogFilters{
			StartTime: &start, EndTime: &end, UserID: user.ID, APIKeyID: key.ID,
			Model: "timing-model", ModelFilterSource: usage.ModelSourceRequested, BillingMode: "token", RequestSource: "all",
		},
		Timezone: "Asia/Singapore", Granularity: "hour",
	}
	raw, err := s.repo.GetPerformanceTrend(s.ctx, q)
	r.NoError(err)
	r.Len(raw.Points, 4)
	r.Equal("2026-09-02 10:00", raw.Points[0].Bucket)
	r.Equal(0.0, *raw.Points[0].AvgTTFTMs)
	r.Equal(200.0, *raw.Points[1].AvgTTFTMs)
	r.Equal(int64(3), raw.Points[1].TTFTSampleCount)
	r.Equal(40.0, *raw.Points[1].AvgTPS)
	r.Equal(int64(2), raw.Points[1].TPSSampleCount)
	r.Nil(raw.Points[2].AvgTPS)
	r.Nil(raw.Points[2].AvgTTFTMs)
	r.Equal(0.0, *raw.Points[3].AvgDurationMs)

	agg := NewAggregationStoreWithSQL(s.tx, s.repo.calendar)
	r.NoError(agg.AggregateUsageAnalyticsRange(s.ctx, coverage, watermark))
	gapEnd := coverage.Add(time.Hour)
	state := &usage.UsageAnalyticsAggregationState{
		LiveWatermark: watermark, CoverageStart: &coverage, PerformanceCoverageStart: &gapEnd, Phase: "idle",
	}
	r.NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, state))
	_, err = s.tx.ExecContext(s.ctx, `UPDATE usage_analytics_hourly SET ttft_sum_ms=0,ttft_sample_count=0,tps_sum=0,tps_sample_count=0 WHERE bucket_start=$1`, coverage)
	r.NoError(err)
	s.repo.preAggregation = preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true},
	})
	query, ok, err := s.repo.performanceAnalyticsQuery(s.ctx, q)
	r.NoError(err)
	r.True(ok)
	hybrid, err := s.repo.readPerformanceTrend(s.ctx, q, query)
	r.NoError(err)
	r.Equal(raw, hybrid)
	r.NoError(agg.BackfillUsagePerformanceHour(s.ctx, coverage, gapEnd))
	state.PerformanceCoverageStart = &coverage
	r.NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, state))
	backfilled, err := s.repo.GetPerformanceTrend(s.ctx, q)
	r.NoError(err)
	r.Equal(raw, backfilled)

	q.Granularity = "day"
	day, err := s.repo.GetPerformanceTrend(s.ctx, q)
	r.NoError(err)
	r.Len(day.Points, 1)
	point := day.Points[0]
	r.Equal(150.0, *point.AvgTTFTMs)
	r.Equal(30.0, *point.AvgTPS)
	r.Equal(int64(6), point.DurationSampleCount)
	r.Equal(3333.3, *point.AvgDurationMs)
	q.Filters.ProviderID = upstream.ID
	filtered, err := s.repo.GetPerformanceTrend(s.ctx, q)
	r.NoError(err)
	r.Equal(day, filtered)
	q.Filters.ProviderID = 0
	q.Timezone = "Asia/Kathmandu"
	_, ok, err = s.repo.performanceAnalyticsQuery(s.ctx, q)
	r.NoError(err)
	r.False(ok)
	q.Timezone = "Asia/Singapore"
	// Hourly retention can be shorter than raw retention. Older raw requests
	// must remain visible even when the main coverage cursor predates cleanup.
	r.NoError(agg.CleanupUsageAnalytics(s.ctx, gapEnd, base.AddDate(0, 0, -1)))
	retained, err := s.repo.GetPerformanceTrend(s.ctx, q)
	r.NoError(err)
	r.Equal(day, retained)
	_, err = s.tx.ExecContext(s.ctx, "DELETE FROM usage_logs WHERE request_id='timing-3'")
	r.NoError(err)
	r.NoError(agg.RecomputeUsageAnalyticsRange(s.ctx, coverage, gapEnd))
	repaired, err := s.repo.GetPerformanceTrend(s.ctx, q)
	r.NoError(err)
	r.Equal(15.0, *repaired.Points[0].AvgTPS)
	r.Equal(int64(5), repaired.Points[0].DurationSampleCount)
}
