package ops

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// dashboard_snapshot_test.go verifies snapshot cache-key boundaries, policy
// differentiation, and singleflight coalescing.

type countingSnapshotRepo struct {
	*opsRepoMock
	overviewCalls atomic.Int32
	started       chan struct{}
	release       chan struct{}
	lastFilter    atomic.Pointer[OpsDashboardFilter]
}

func (r *countingSnapshotRepo) GetDashboardOverview(ctx context.Context, filter *OpsDashboardFilter) (*OpsDashboardOverview, error) {
	r.overviewCalls.Add(1)
	copied := *filter
	r.lastFilter.Store(&copied)
	if r.started != nil {
		select {
		case r.started <- struct{}{}:
		default:
		}
	}
	if r.release != nil {
		select {
		case <-r.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &OpsDashboardOverview{}, nil
}

// TestDashboardSnapshotSubsecondRanges changes each bound without crossing a second.
func TestDashboardSnapshotSubsecondRanges(t *testing.T) {
	s := &OpsService{opsRepo: &opsRepoMock{}}
	start := time.Date(2026, 12, 14, 21, 56, 32, 100000000, time.UTC)
	f := OpsDashboardFilter{StartTime: start, EndTime: start.Add(10 * time.Second)}
	_, hit, err := s.CachedDashboardSnapshot(t.Context(), &f, 60)
	require.NoError(t, err)
	require.False(t, hit)

	// Equivalent instants expressed in another zone still share a snapshot.
	zone := time.FixedZone("UTC+8", 8*3600)
	f.StartTime = f.StartTime.In(zone)
	f.EndTime = f.EndTime.In(zone)
	_, hit, err = s.CachedDashboardSnapshot(t.Context(), &f, 60)
	require.NoError(t, err)
	require.True(t, hit)

	for _, bound := range []*time.Time{&f.StartTime, &f.EndTime} {
		*bound = bound.Add(800 * time.Millisecond)
		_, hit, err = s.CachedDashboardSnapshot(t.Context(), &f, 60)
		require.NoError(t, err)
		require.False(t, hit)
	}
}

// TestDashboardSnapshotPresetBucketAlignment verifies rolling preset windows
// share cache entries within a bucket and roll over at bucket boundaries, while
// explicit ranges of the same duration keep subsecond precision.
func TestDashboardSnapshotPresetBucketAlignment(t *testing.T) {
	repo := &countingSnapshotRepo{opsRepoMock: &opsRepoMock{}}
	s := &OpsService{opsRepo: repo}

	end1 := time.Date(2026, 12, 14, 21, 56, 12, 100000000, time.UTC)
	end2 := time.Date(2026, 12, 14, 21, 56, 48, 900000000, time.UTC)
	endNextBucket := time.Date(2026, 12, 14, 21, 57, 1, 0, time.UTC)

	_, hit, err := s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime: end1.Add(-time.Hour),
		EndTime:   end1,
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)
	// Query execution keeps the caller's exact window rather than the aligned key.
	require.Equal(t, end1, repo.lastFilter.Load().EndTime)

	_, hit, err = s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime: end2.Add(-time.Hour),
		EndTime:   end2,
	}, 60)
	require.NoError(t, err)
	require.True(t, hit)
	require.Equal(t, int32(1), repo.overviewCalls.Load())

	_, hit, err = s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime: endNextBucket.Add(-time.Hour),
		EndTime:   endNextBucket,
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)
	require.Equal(t, int32(2), repo.overviewCalls.Load())

	explicitCtx := WithExplicitDashboardSnapshotRange(t.Context())
	_, hit, err = s.CachedDashboardSnapshot(explicitCtx, &OpsDashboardFilter{
		StartTime: end1.Add(-time.Hour),
		EndTime:   end1,
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)

	_, hit, err = s.CachedDashboardSnapshot(explicitCtx, &OpsDashboardFilter{
		StartTime: end2.Add(-time.Hour),
		EndTime:   end2,
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)
}

// TestDashboardSnapshotPolicyKeys verifies resolved QueryMode and normalized
// IgnoredStatusCodes isolate distinct policies while sharing equivalent ones.
func TestDashboardSnapshotPolicyKeys(t *testing.T) {
	s := &OpsService{opsRepo: &opsRepoMock{}}
	end := time.Date(2026, 12, 14, 21, 56, 10, 0, time.UTC)
	start := end.Add(-time.Hour)

	_, hit, err := s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime:          start,
		EndTime:            end,
		QueryMode:          OpsQueryModeAuto,
		IgnoredStatusCodes: nil, // defaults to [401, 403]
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)

	// Reordered duplicates matching the default policy hit the same cache entry.
	_, hit, err = s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime:          start,
		EndTime:            end,
		QueryMode:          OpsQueryModeAuto,
		IgnoredStatusCodes: []int{403, 401, 403},
	}, 60)
	require.NoError(t, err)
	require.True(t, hit)

	// Explicit raw mode must miss.
	_, hit, err = s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime:          start,
		EndTime:            end,
		QueryMode:          OpsQueryModeRaw,
		IgnoredStatusCodes: []int{401, 403},
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)

	// Custom empty ignored-status slice must miss.
	_, hit, err = s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
		StartTime:          start,
		EndTime:            end,
		QueryMode:          OpsQueryModeAuto,
		IgnoredStatusCodes: []int{},
	}, 60)
	require.NoError(t, err)
	require.False(t, hit)
}

// TestDashboardSnapshotSingleflightCoalesces verifies concurrent cold misses
// for the same aligned key share one underlying load.
func TestDashboardSnapshotSingleflightCoalesces(t *testing.T) {
	repo := &countingSnapshotRepo{
		opsRepoMock: &opsRepoMock{},
		started:     make(chan struct{}, 1),
		release:     make(chan struct{}),
	}
	s := &OpsService{opsRepo: repo}
	end := time.Date(2026, 12, 14, 21, 56, 10, 0, time.UTC)

	const callers = 4
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := range callers {
		wg.Add(1)
		go func(offset time.Duration) {
			defer wg.Done()
			reqEnd := end.Add(offset)
			_, _, err := s.CachedDashboardSnapshot(t.Context(), &OpsDashboardFilter{
				StartTime: reqEnd.Add(-time.Hour),
				EndTime:   reqEnd,
			}, 60)
			errs <- err
		}(time.Duration(i) * 100 * time.Millisecond)
	}

	<-repo.started
	time.Sleep(10 * time.Millisecond)
	close(repo.release)
	wg.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int32(1), repo.overviewCalls.Load())
}
