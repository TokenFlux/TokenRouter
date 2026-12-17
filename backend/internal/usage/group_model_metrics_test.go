package usage

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// group_model_metrics_test.go verifies shared caching, model-name normalization,
// and independent snapshot cloning for DashboardService.GetGroupModelMetricsCached.

// stubGroupModelMetricsRepo implements UsageLogRepository and
// GroupModelMetricsReader for cache key and clone isolation tests.
type stubGroupModelMetricsRepo struct {
	UsageLogRepository // embedded unused methods
	calls              atomic.Int64
	result             *GroupModelMetricsResult
}

// GetGroupModelMetrics increments the load counter and returns the configured
// fixture result.
func (s *stubGroupModelMetricsRepo) GetGroupModelMetrics(_ context.Context, _ GroupModelMetricsQuery) (*GroupModelMetricsResult, error) {
	s.calls.Add(1)
	return s.result, nil
}

// TestGetGroupModelMetricsCachedNormalizesKeyAndClonesResult invokes the cached
// reader twice with equivalent unsorted model lists and fractional-minute times.
// It checks that querycache coalesces both lookups to one repository call and
// returns independent mutable copies.
func TestGetGroupModelMetricsCachedNormalizesKeyAndClonesResult(t *testing.T) {
	avgTTFT := 420.5
	repo := &stubGroupModelMetricsRepo{
		result: &GroupModelMetricsResult{
			Summary: GroupModelMetricsSummary{
				SampleCount: 15,
				AvgTTFTMs:   &avgTTFT,
			},
			Points: []GroupModelMetricsPoint{
				{Bucket: "2026-12-07 10:00", GroupModelMetricsSummary: GroupModelMetricsSummary{AvgTTFTMs: &avgTTFT, TTFTSampleCount: 8}},
			},
		},
	}
	svc := NewDashboardService(repo, nil, nil, &Options{Calendar: timezone.NewCalendar(time.UTC)})
	start := time.Date(2026, 12, 7, 10, 0, 12, 0, time.UTC)
	end := time.Date(2026, 12, 7, 12, 0, 18, 0, time.UTC)

	first, hit1, err := svc.GetGroupModelMetricsCached(context.Background(), GroupModelMetricsQuery{
		GroupID:     7,
		Models:      []string{"claude-b", " claude-a ", "claude-b"},
		StartTime:   start,
		EndTime:     end,
		Granularity: "hour",
		Timezone:    "UTC",
	})
	require.NoError(t, err)
	require.False(t, hit1)
	require.Equal(t, int64(1), repo.calls.Load())
	require.NotNil(t, first.Summary.AvgTTFTMs)
	require.InDelta(t, 420.5, *first.Summary.AvgTTFTMs, 0.001)

	// Mutate the returned snapshot to verify querycache clones pointers and slices.
	*first.Summary.AvgTTFTMs = 999.0
	first.Points[0].AvgTTFTMs = nil

	second, hit2, err := svc.GetGroupModelMetricsCached(context.Background(), GroupModelMetricsQuery{
		GroupID:     7,
		Models:      []string{"claude-a", "claude-b"},
		StartTime:   start.Add(30 * time.Second),
		EndTime:     end.Add(20 * time.Second),
		Granularity: "hour",
		Timezone:    "UTC",
	})
	require.NoError(t, err)
	require.True(t, hit2)
	require.Equal(t, int64(1), repo.calls.Load())
	require.NotNil(t, second.Summary.AvgTTFTMs)
	require.InDelta(t, 420.5, *second.Summary.AvgTTFTMs, 0.001)
	require.NotNil(t, second.Points[0].AvgTTFTMs)
	require.EqualValues(t, 8, second.Points[0].TTFTSampleCount)
}
