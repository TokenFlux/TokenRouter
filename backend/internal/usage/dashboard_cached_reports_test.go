package usage

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// rankingCoalesceRepo blocks spending-ranking queries until released so tests
// can observe singleflight sharing and waiter cancellation.
type rankingCoalesceRepo struct {
	UsageLogRepository               // unused repository method slots
	started            chan struct{} // closed on first repository entry
	release            chan struct{} // closed to finish repository loading
	calls              atomic.Int32  // atomic repository invocation count
}

// GetUserSpendingRanking announces the first repository call and waits for
// release or shared-context cancellation.
func (r *rankingCoalesceRepo) GetUserSpendingRanking(ctx context.Context, _, _ time.Time, _ int) (*UserSpendingRankingResponse, error) {
	if r.calls.Add(1) == 1 {
		close(r.started)
	}
	select {
	case <-r.release:
		return &UserSpendingRankingResponse{
			Ranking:         []UserSpendingRankingItem{{UserID: 7, Username: "alice", ActualCost: 42.5}},
			TotalActualCost: 42.5,
			TotalRequests:   10,
			TotalTokens:     500,
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TestGetUserSpendingRankingCachedCoalescesConcurrentMisses joins a live waiter
// onto an in-flight ranking load, cancels the leader, and mutates the returned
// slice. It protects singleflight query sharing, independent waiter
// cancellation, and defensive slice cloning across cache hits.
func TestGetUserSpendingRankingCachedCoalescesConcurrentMisses(t *testing.T) {
	repo := &rankingCoalesceRepo{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	svc := NewDashboardService(repo, nil, nil, nil)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC)

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	firstErr := make(chan error, 1)
	go func() {
		_, _, err := svc.GetUserSpendingRankingCached(firstCtx, start, end, 12)
		firstErr <- err
	}()
	<-repo.started

	liveCtx := &joinedStatsContext{Context: context.Background(), joined: make(chan struct{})}
	secondReport := make(chan RankingReport, 1)
	secondHit := make(chan bool, 1)
	secondErr := make(chan error, 1)
	go func() {
		report, hit, err := svc.GetUserSpendingRankingCached(liveCtx, start, end, 12)
		secondReport <- report
		secondHit <- hit
		secondErr <- err
	}()
	<-liveCtx.joined
	cancelFirst()
	require.ErrorIs(t, <-firstErr, context.Canceled)

	close(repo.release)
	require.NoError(t, <-secondErr)
	require.False(t, <-secondHit)
	got := <-secondReport
	require.Equal(t, start, got.Start)
	require.Equal(t, end, got.End)
	require.Len(t, got.Data.Ranking, 1)
	require.Equal(t, "alice", got.Data.Ranking[0].Username)
	require.EqualValues(t, 1, repo.calls.Load())

	// Mutate the caller's slice and confirm a subsequent cache hit receives an
	// uncorrupted copy without calling the repository again.
	got.Data.Ranking[0].Username = "mutated"
	cached, hit, err := svc.GetUserSpendingRankingCached(context.Background(), start, end, 12)
	require.NoError(t, err)
	require.True(t, hit)
	require.Equal(t, "alice", cached.Data.Ranking[0].Username)
	require.EqualValues(t, 1, repo.calls.Load())
}
