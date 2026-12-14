package usage

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// GetPerformanceTrend delegates to the blocking statistics fixture to observe
// how many concurrent performance reads enter the repository.
func (r *statsCancellationRepo) GetPerformanceTrend(ctx context.Context, q PerformanceTrendQuery) (*PerformanceTrend, error) {
	if _, err := r.GetStatsWithFilters(ctx, q.Filters); err != nil {
		return nil, err
	}
	return &PerformanceTrend{Points: []PerformanceTrendPoint{{Bucket: "2026-03-04"}}}, nil
}

// TestPerformanceTrendSharedRead retains an active waiter after the first
// request is canceled. The caller also receives a private snapshot.
func TestPerformanceTrendSharedRead(t *testing.T) {
	repo := &statsCancellationRepo{started: make(chan struct{}), release: make(chan struct{})}
	service := NewUsageService(repo)
	start := time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	query := PerformanceTrendQuery{Filters: UsageLogFilters{StartTime: &start, EndTime: &end}, Granularity: "day", Timezone: "UTC"}
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	read := func(ctx context.Context) {
		result, err := service.GetPerformanceTrend(ctx, query, false)
		if err == nil {
			result.Points[0].Bucket = "changed"
		}
		done <- err
	}
	go read(first)
	<-repo.started
	second := &joinedStatsContext{Context: t.Context(), joined: make(chan struct{})}
	go read(second)
	<-second.joined
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	close(repo.release)
	require.NoError(t, <-done)
	cached, err := service.GetPerformanceTrend(t.Context(), query, false)
	require.NoError(t, err)
	require.Equal(t, "2026-03-04", cached.Points[0].Bucket)
	require.EqualValues(t, 1, repo.calls.Load())
}
