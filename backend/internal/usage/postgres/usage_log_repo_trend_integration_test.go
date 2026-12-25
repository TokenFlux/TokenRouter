//go:build integration

package postgres

import (
	"fmt"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/settings/preaggregation"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// usage_log_repo_trend_integration_test.go checks model splits against
// PostgreSQL bucket totals on raw and combined analytics sources.

func (s *UsageLogRepoSuite) TestTrendModelBreakdown() {
	r := s.Require()
	user := mustCreateUser(s.T(), s.client, &identity.User{Email: "model-trend@test.local"})
	key := mustCreateApiKey(s.T(), s.client, &apikey.APIKey{UserID: user.ID, Key: "model-trend"})
	upstream := mustCreateProvider(s.T(), s.client, &provider.Record{Name: "model-trend"})
	start := time.Date(2026, 9, 2, 2, 0, 0, 0, time.UTC)
	watermark, end := start.Add(time.Hour), start.Add(90*time.Minute)
	_, err := s.tx.ExecContext(s.ctx, `SET LOCAL TIME ZONE 'UTC'`)
	r.NoError(err)
	s.repo = NewUsageLogRepositoryWithSQL(s.client, s.tx, timezone.NewCalendar(time.UTC))
	for i, model := range []string{"a", "b", "a", "b"} {
		_, err = s.repo.Create(s.ctx, &usage.UsageLog{
			UserID: user.ID, APIKeyID: key.ID, ProviderID: upstream.ID,
			RequestID: fmt.Sprintf("model-trend-%d", i), CreatedAt: start.Add(time.Duration(i) * 20 * time.Minute),
			Model: model, RequestedModel: "prefix/" + model,
			InputTokens: 5, OutputTokens: i + 1, CacheCreationTokens: 3, CacheReadTokens: 2,
			TotalCost: 10, ActualCost: float64(i+1) / 10,
		})
		r.NoError(err)
	}
	filters := usage.UsageLogFilters{UserID: user.ID, IncludeModelBreakdown: true}
	raw, err := s.repo.GetUsageTrendWithUsageFilters(s.ctx, start, end, "hour", filters)
	r.NoError(err)
	r.Len(raw, 2)
	r.Equal(int64(3), raw[0].Requests)
	r.Equal(int64(36), raw[0].TotalTokens)
	r.Equal(0.6, raw[0].ActualCost)
	r.Equal([]usage.TrendModelUsage{
		{Model: "a", Requests: 2, TotalTokens: 24, ActualCost: 0.4},
		{Model: "b", Requests: 1, TotalTokens: 12, ActualCost: 0.2},
	}, raw[0].ByModel)
	r.Equal([]usage.TrendModelUsage{{Model: "b", Requests: 1, TotalTokens: 14, ActualCost: 0.4}}, raw[1].ByModel)

	agg := NewAggregationStoreWithSQL(s.tx, s.repo.calendar)
	r.NoError(agg.AggregateUsageAnalyticsRange(s.ctx, start, watermark))
	r.NoError(agg.SaveUsageAnalyticsAggregationState(s.ctx, &usage.UsageAnalyticsAggregationState{
		LiveWatermark: watermark, CoverageStart: &start, Phase: "idle",
	}))
	s.repo.preAggregation = preaggregation.NewPreAggregationSettingsService(nil, &preaggregation.Options{
		Usage: preaggregation.UsageOptions{Enabled: true},
	})
	hybrid, ok, err := s.repo.getUsageTrendFromAnalytics(s.ctx, start, end, "hour", filters)
	r.NoError(err)
	r.True(ok)
	r.Equal(raw, hybrid)
	daily, ok, err := s.repo.getUsageTrendFromAnalytics(s.ctx, start, end, "day", filters)
	r.NoError(err)
	r.True(ok)
	r.Len(daily, 1)
	r.Equal([]usage.TrendModelUsage{
		{Model: "a", Requests: 2, TotalTokens: 24, ActualCost: 0.4},
		{Model: "b", Requests: 2, TotalTokens: 26, ActualCost: 0.6},
	}, daily[0].ByModel)
	filters.IncludeModelBreakdown = false
	plain, err := s.repo.GetUsageTrendWithUsageFilters(s.ctx, start, end, "day", filters)
	r.NoError(err)
	daily[0].ByModel = nil
	r.Equal(daily, plain)
}
