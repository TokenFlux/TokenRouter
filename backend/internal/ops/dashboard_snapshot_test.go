package ops

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// dashboard_snapshot_test.go verifies the time bounds used for snapshot reuse.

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
