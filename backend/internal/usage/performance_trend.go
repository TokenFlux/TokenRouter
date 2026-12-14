package usage

import (
	"context"
	"time"
)

// performance_trend.go defines administrator latency and output-speed series.
// Each metric has its own population. A nil mean distinguishes missing timing
// observations from a measured zero even when other metrics have data.

// PerformanceTrendQuery combines a bounded administrator usage scope with
// the calendar used for grouping. StartTime and EndTime are required.
type PerformanceTrendQuery struct {
	Filters     UsageLogFilters // same selectors as usage statistics
	Granularity string          // hourly or daily grouping
	Timezone    string          // resolved IANA reporting zone
}

// PerformanceTrendPoint contains one populated local calendar bucket.
type PerformanceTrendPoint struct {
	Bucket              string   `json:"bucket"`                // local day or hour
	AvgTTFTMs           *float64 `json:"avg_ttft_ms"`           // captured first-event or first-output delay
	TTFTSampleCount     int64    `json:"ttft_sample_count"`     // eligible streaming observations
	AvgDurationMs       *float64 `json:"avg_duration_ms"`       // upstream attempt duration
	DurationSampleCount int64    `json:"duration_sample_count"` // observed durations including non-streaming
	AvgTPS              *float64 `json:"avg_tps"`               // mean of individual stream output speeds
	TPSSampleCount      int64    `json:"tps_sample_count"`      // complete streams with valid output
}

// PerformanceTrend groups the two administrator charts into one response.
type PerformanceTrend struct {
	Points []PerformanceTrendPoint `json:"points"` // ascending populated buckets
}

// PerformanceAggregationRepository fills new timing columns without replacing
// previously retained usage totals.
type PerformanceAggregationRepository interface {
	BackfillUsagePerformanceHour(ctx context.Context, start, end time.Time) error
}

// GetPerformanceTrend shares concurrent reads for identical scopes and local
// grouping choices. A forced refresh bypasses both lookup and insertion.
// @project-doc docs/operations/observability_and_data_lifecycle.md#usage_query_contracts
func (s *UsageService) GetPerformanceTrend(ctx context.Context, query PerformanceTrendQuery, bypass bool) (*PerformanceTrend, error) {
	if bypass {
		return s.usageRepo.GetPerformanceTrend(ctx, query)
	}
	key := mustMarshalDashboardCacheKey([]string{
		usageStatsCacheKey(query.Filters), query.Granularity, query.Timezone,
	})
	entry, _, err := s.performanceQueryCache.GetOrLoadContext(ctx, key, func(shared context.Context) (any, error) {
		return s.usageRepo.GetPerformanceTrend(shared, query)
	})
	if err != nil {
		return nil, err
	}
	return snapshotPayloadAs[*PerformanceTrend](entry.Payload)
}
