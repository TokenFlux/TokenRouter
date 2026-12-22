package rediscache

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
)

// creativeScriptCountHook counts Redis script evaluations issued by queue pollers.
type creativeScriptCountHook struct {
	evals atomic.Int64 // EVAL and EVALSHA command count
}

// TestRecoverStaleActiveFencesOldLeaseAndBlocksDuplicateEnqueue reserves one
// creative run, backdates its active heartbeat, and runs RecoverStaleActive.
// It checks that the stale worker's lease token is rejected by Heartbeat and
// Ack while a concurrent Enqueue for the same run still returns
// ErrCreativeAlreadyQueued until the next reservation acknowledges it.
func TestRecoverStaleActiveFencesOldLeaseAndBlocksDuplicateEnqueue(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	q := NewCreativeQueue(rdb, nil)
	ctx := context.Background()
	runID := "crun_0123456789abcdef0123456789abcdef"

	require.NoError(t, q.Enqueue(ctx, runID))
	first, err := q.Reserve(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, runID, first.RunID)

	require.NoError(t, rdb.ZAdd(ctx, defaultCreativeActiveKey, redis.Z{
		Score:  float64(time.Now().Add(-10 * time.Minute).UnixMilli()),
		Member: runID,
	}).Err())

	recovered, err := q.RecoverStaleActive(ctx, time.Minute, 10)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)

	require.ErrorIs(t, q.Enqueue(ctx, runID), creative.ErrCreativeAlreadyQueued)

	alive, err := q.Heartbeat(ctx, runID, first.LeaseToken)
	require.NoError(t, err)
	require.False(t, alive)
	require.ErrorIs(t, q.Ack(ctx, runID, first.LeaseToken), creative.ErrCreativeLeaseLost)

	second, err := q.Reserve(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, runID, second.RunID)
	require.NotEqual(t, first.LeaseToken, second.LeaseToken)
	require.NoError(t, q.Ack(ctx, runID, second.LeaseToken))
	require.NoError(t, q.Enqueue(ctx, runID))
}

// DialHook forwards connection establishment unchanged.
func (h *creativeScriptCountHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

// ProcessHook counts standalone EVAL and EVALSHA commands.
func (h *creativeScriptCountHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		name := strings.ToLower(cmd.Name())
		if name == "eval" || name == "evalsha" {
			h.evals.Add(1)
		}
		return next(ctx, cmd)
	}
}

// ProcessPipelineHook forwards pipelines unchanged.
func (h *creativeScriptCountHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		return next(ctx, cmds)
	}
}

// TestCreativeQueueIdlePollingConvergenceAndImmediateWakeups runs 32 idle
// Reserve workers against miniredis, checks that empty-queue EVALSHA polling
// stays converged on a single leader, and verifies sub-poll-interval wakeups
// across Enqueue, immediate RequeueAfter, MoveDueDelayedToReady, and
// RecoverStaleActive.
func TestCreativeQueueIdlePollingConvergenceAndImmediateWakeups(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hook := &creativeScriptCountHook{}
	rdb.AddHook(hook)
	q := NewCreativeQueue(rdb, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	delivered := make(chan creative.ReservedCreativeRun, 8)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for {
				res, err := q.Reserve(ctx, 2*time.Second)
				if errors.Is(err, context.Canceled) {
					return
				}
				if errors.Is(err, creative.ErrCreativeQueueEmpty) {
					continue
				}
				require.NoError(t, err)
				delivered <- res
			}
		})
	}

	// Let all 32 workers settle into idle Reserve waits; ungated polling would
	// issue >=32 script calls immediately and another 32 every second.
	time.Sleep(250 * time.Millisecond)
	require.LessOrEqual(t, hook.evals.Load(), int64(4))

	awaitDelivery := func() creative.ReservedCreativeRun {
		select {
		case got := <-delivered:
			return got
		case <-time.After(500 * time.Millisecond):
			t.Fatal("expected immediate worker wakeup well before 1s poll interval")
			return creative.ReservedCreativeRun{}
		}
	}

	run1 := "crun_11111111111111111111111111111111"
	require.NoError(t, q.Enqueue(context.Background(), run1))
	res1 := awaitDelivery()
	require.Equal(t, run1, res1.RunID)

	// Immediate RequeueAfter(delay=0) must wake a waiting worker without waiting 1s.
	require.NoError(t, q.RequeueAfter(context.Background(), res1.RunID, res1.LeaseToken, 0))
	res1Again := awaitDelivery()
	require.Equal(t, run1, res1Again.RunID)

	// Delayed requeue followed by MoveDueDelayedToReady must wake a worker on promotion.
	require.NoError(t, q.RequeueAfter(context.Background(), res1Again.RunID, res1Again.LeaseToken, 10*time.Millisecond))
	time.Sleep(20 * time.Millisecond)
	moved, err := q.MoveDueDelayedToReady(context.Background(), 10)
	require.NoError(t, err)
	require.Equal(t, 1, moved)
	resPromoted := awaitDelivery()
	require.Equal(t, run1, resPromoted.RunID)

	// Stale active recovery must also wake an idle worker immediately.
	require.NoError(t, rdb.ZAdd(context.Background(), defaultCreativeActiveKey, redis.Z{
		Score:  float64(time.Now().Add(-10 * time.Minute).UnixMilli()),
		Member: run1,
	}).Err())
	recovered, err := q.RecoverStaleActive(context.Background(), time.Minute, 10)
	require.NoError(t, err)
	require.Equal(t, 1, recovered)
	resRecovered := awaitDelivery()
	require.Equal(t, run1, resRecovered.RunID)
	require.NoError(t, q.Ack(context.Background(), resRecovered.RunID, resRecovered.LeaseToken))

	cancel()
	wg.Wait()
}

// TestQueueRecoveryRestoresLostMessage leaves the inflight marker intact,
// then verifies that repair does not duplicate ready, active or delayed work.
func TestQueueRecoveryRestoresLostMessage(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	const id = "crun_0123456789abcdef0123456789abcdef"
	q := NewCreativeQueue(rdb, nil)
	recovery, ok := q.(creative.CreativeQueueRecovery)
	require.True(t, ok)
	require.NoError(t, q.Enqueue(ctx, id))
	require.NoError(t, rdb.Del(ctx, defaultCreativeReadyKey).Err())
	require.ErrorIs(t, q.Enqueue(ctx, id), creative.ErrCreativeAlreadyQueued)
	require.NoError(t, recovery.EnsureEnqueued(ctx, id))
	require.NoError(t, recovery.EnsureEnqueued(ctx, id))
	job, err := q.Reserve(ctx, 0)
	require.NoError(t, err)
	require.Equal(t, id, job.RunID)
	require.NoError(t, recovery.EnsureEnqueued(ctx, id))
	require.NoError(t, q.RequeueAfter(ctx, id, job.LeaseToken, time.Minute))
	require.NoError(t, recovery.EnsureEnqueued(ctx, id))
	count, err := rdb.LLen(ctx, defaultCreativeReadyKey).Result()
	require.NoError(t, err)
	require.Zero(t, count)
}
