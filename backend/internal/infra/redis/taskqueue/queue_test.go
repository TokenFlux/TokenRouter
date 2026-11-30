package taskqueue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// pollGateRoleKey identifies a deterministic worker role attached to a test
// context so barrier tests verify which consumer woke and probed.
type pollGateRoleKey struct{}

// loopTopCancelContext keeps Done nil so select waits exclusively on PollGate
// wakeups while Err reports context.Canceled once armed is set.
type loopTopCancelContext struct {
	context.Context             // parent context supplying values and deadlines
	armed           atomic.Bool // reports context.Canceled from Err once set
}

// pollGateStepContext counts PollReserveWithGate Err checks and optionally
// pauses at designated checks so multi-worker barrier tests serialize wakeup
// consumption and gate.mu acquisition without relying on scheduler timing.
type pollGateStepContext struct {
	context.Context                 // parent context supplying cancellation and values
	errCalls        atomic.Int32    // cumulative Err invocations observed on this context
	notifyAtCall    int32           // 1-based Err call index that closes notifyCh
	notifyCh        chan struct{}   // closed after Err evaluates notifyAtCall
	pauseAtCall     int32           // 1-based Err call index that blocks on releasePauseCh
	pausedCh        chan struct{}   // closed immediately before blocking at pauseAtCall
	releasePauseCh  <-chan struct{} // unblocks the paused Err call when closed
	pauseNext       atomic.Bool     // pauses the next Err call when armed dynamically
	nextPausedCh    chan struct{}   // closed immediately before blocking on releaseNextCh
	releaseNextCh   <-chan struct{} // unblocks a dynamically armed pauseNext call
}

// Done returns nil so a parked follower wakes through PollGate's wake channel
// rather than bypassing token consumption through ctx.Done.
func (c *loopTopCancelContext) Done() <-chan struct{} {
	return nil
}

// Err returns context.Canceled once armed is set, or delegates to the embedded
// parent context beforehand.
func (c *loopTopCancelContext) Err() error {
	if c.armed.Load() {
		return context.Canceled
	}
	return c.Context.Err()
}

// Err increments the observed check count and pauses when the current check
// matches pauseAtCall or an armed pauseNext. It captures the parent context
// error before closing notifyCh so notifyAtCall barriers observe the result
// that this check returns.
func (c *pollGateStepContext) Err() error {
	call := c.errCalls.Add(1)
	if c.pauseAtCall > 0 && call == c.pauseAtCall {
		if c.pausedCh != nil {
			close(c.pausedCh)
		}
		<-c.releasePauseCh
	}
	if c.pauseNext.CompareAndSwap(true, false) {
		if c.nextPausedCh != nil {
			close(c.nextPausedCh)
		}
		<-c.releaseNextCh
	}
	err := c.Context.Err()
	if c.notifyAtCall > 0 && call == c.notifyAtCall && c.notifyCh != nil {
		close(c.notifyCh)
	}
	return err
}

// waitPollGateSignal waits for ch to close within a bounded timeout and fails
// the test immediately on deadlock instead of hanging the suite.
func waitPollGateSignal(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

// waitPollGateWaiters polls gate state until wantWaiters blocking callers have
// registered, avoiding wall-clock sleep assumptions in barrier tests.
func waitPollGateWaiters(t *testing.T, gate *PollGate, wantWaiters int) {
	t.Helper()
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		got := gate.waiters
		gate.mu.Unlock()
		return got == wantWaiters
	}, time.Second, time.Millisecond)
}

// TestEnqueueAndRecoverStaleActiveResetInflightPreservesDeduplication enqueues
// a job, simulates an active lease, and recovers it as stale. It checks that
// the old lease token is overwritten with the job ID while duplicate Enqueue
// calls remain blocked.
func TestEnqueueAndRecoverStaleActiveResetInflightPreservesDeduplication(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	ctx := context.Background()
	ok, err := Enqueue(ctx, rdb, "q:inflight:job_1", "q:ready", "job_1", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)

	dup, err := Enqueue(ctx, rdb, "q:inflight:job_1", "q:ready", "job_1", time.Minute)
	require.NoError(t, err)
	require.False(t, dup)

	_, err = rdb.RPop(ctx, "q:ready").Result()
	require.NoError(t, err)
	require.NoError(t, rdb.ZAdd(ctx, "q:active", redis.Z{Score: 1000, Member: "job_1"}).Err())
	require.NoError(t, rdb.Set(ctx, "q:inflight:job_1", "old_lease_token", time.Minute).Err())

	moved, err := RecoverStaleActiveResetInflight(ctx, rdb, "q:active", "q:ready", "q:inflight:", 2000, 10, time.Minute)
	require.NoError(t, err)
	require.Equal(t, 1, moved)

	inflightVal, err := rdb.Get(ctx, "q:inflight:job_1").Result()
	require.NoError(t, err)
	require.Equal(t, "job_1", inflightVal)

	dupAfterRecover, err := Enqueue(ctx, rdb, "q:inflight:job_1", "q:ready", "job_1", time.Minute)
	require.NoError(t, err)
	require.False(t, dupAfterRecover)
}

// TestAcquireRefreshAndReleaseLockFencesStaleToken acquires a token-owned lock,
// refreshes its TTL, and verifies mismatched tokens cannot refresh or delete a
// replacement lock. It checks boolean ownership results and final key cleanup.
func TestAcquireRefreshAndReleaseLockFencesStaleToken(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	ctx := context.Background()
	token, ok, err := AcquireLock(ctx, rdb, "q:lock:job_1", time.Minute)
	require.NoError(t, err)
	require.True(t, ok)
	require.Len(t, token, 32)

	_, contended, err := AcquireLock(ctx, rdb, "q:lock:job_1", time.Minute)
	require.NoError(t, err)
	require.False(t, contended)

	refreshed, err := RefreshLock(ctx, rdb, "q:lock:job_1", "wrong", time.Minute)
	require.NoError(t, err)
	require.False(t, refreshed)

	refreshed, err = RefreshLock(ctx, rdb, "q:lock:job_1", token, 2*time.Minute)
	require.NoError(t, err)
	require.True(t, refreshed)

	require.NoError(t, ReleaseLock(ctx, rdb, "q:lock:job_1", "wrong"))
	require.True(t, mr.Exists("q:lock:job_1"))

	require.NoError(t, ReleaseLock(ctx, rdb, "q:lock:job_1", token))
	require.False(t, mr.Exists("q:lock:job_1"))
}

// TestPollReservePollsUntilAvailableAndHonorsEmptyTimeout exercises PollReserve
// across an initially empty callback that succeeds on retry and a persistently
// empty callback. It checks retry recovery and bounded timeout return.
func TestPollReservePollsUntilAvailableAndHonorsEmptyTimeout(t *testing.T) {
	errEmpty := errors.New("empty")
	attempts := 0
	got, err := PollReserve(context.Background(), 50*time.Millisecond, 5*time.Millisecond, func(err error) bool {
		return errors.Is(err, errEmpty)
	}, func(context.Context) (string, error) {
		attempts++
		if attempts < 2 {
			return "", errEmpty
		}
		return "job_ok", nil
	})
	require.NoError(t, err)
	require.Equal(t, "job_ok", got)
	require.Equal(t, 2, attempts)

	_, err = PollReserve(context.Background(), 10*time.Millisecond, 5*time.Millisecond, func(err error) bool {
		return errors.Is(err, errEmpty)
	}, func(context.Context) (string, error) {
		return "", errEmpty
	})
	require.ErrorIs(t, err, errEmpty)
}

// TestPollReserveWithGateConvergesIdlePollersAndWakesBursts runs 128 concurrent
// consumers against an empty gated queue to verify single-leader polling, then
// publishes a 32-item burst to verify immediate multi-worker wakeup.
func TestPollReserveWithGateConvergesIdlePollersAndWakesBursts(t *testing.T) {
	errEmpty := errors.New("empty")
	var gate PollGate
	var idleProbes atomic.Int64

	var idleWG sync.WaitGroup
	for range 128 {
		idleWG.Go(func() {
			_, err := PollReserveWithGate(
				&gate,
				context.Background(),
				180*time.Millisecond,
				60*time.Millisecond,
				errEmpty,
				func(err error) bool { return errors.Is(err, errEmpty) },
				func(context.Context) (string, error) {
					idleProbes.Add(1)
					return "", errEmpty
				},
			)
			require.ErrorIs(t, err, errEmpty)
		})
	}
	idleWG.Wait()
	// Ungated 128 workers would issue ~512 probes across 180ms/60ms; a single
	// leader keeps total empty probes bounded to a handful of ticks.
	require.LessOrEqual(t, idleProbes.Load(), int64(8))

	type workerClaim struct {
		workerID int
		item     string
	}
	var burstGate PollGate
	var mu sync.Mutex
	var queue []string
	reserved := make(chan workerClaim, 32)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var workersWG sync.WaitGroup
	for workerID := range 64 {
		workersWG.Go(func() {
			// Each worker performs at most one reservation so 32 reservations
			// require 32 distinct workers to wake up before the 5s pollInterval.
			item, err := PollReserveWithGate(
				&burstGate,
				ctx,
				5*time.Second,
				5*time.Second,
				errEmpty,
				func(err error) bool { return errors.Is(err, errEmpty) },
				func(context.Context) (string, error) {
					mu.Lock()
					defer mu.Unlock()
					if len(queue) == 0 {
						return "", errEmpty
					}
					next := queue[0]
					queue = queue[1:]
					return next, nil
				},
			)
			if errors.Is(err, context.Canceled) {
				return
			}
			if err == nil {
				reserved <- workerClaim{workerID: workerID, item: item}
			}
		})
	}

	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	for i := range 32 {
		queue = append(queue, fmt.Sprintf("job_%d", i))
	}
	mu.Unlock()
	startedAt := time.Now()
	burstGate.Notify(32)

	seenItems := make(map[string]struct{}, 32)
	seenWorkers := make(map[int]struct{}, 32)
	for range 32 {
		select {
		case claim := <-reserved:
			seenItems[claim.item] = struct{}{}
			seenWorkers[claim.workerID] = struct{}{}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for gated burst wakeup")
		}
	}
	require.Len(t, seenItems, 32)
	require.Len(t, seenWorkers, 32, "32 distinct workers must reserve the 32 burst items")
	require.Less(t, time.Since(startedAt), 500*time.Millisecond)
	cancel()
	workersWG.Wait()
}

// TestPollReserveWithGateFirstIterationHonorsExpiredPositiveBudget pauses a
// positive-budget caller at iteration 1's under-lock Err check inside a
// synctest bubble after passing the pre-lock deadline check, then advances
// virtual time past the budget to verify the under-lock recheck aborts before
// claiming leadership, consuming permits, or probing.
func TestPollReserveWithGateFirstIterationHonorsExpiredPositiveBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		errEmpty := errors.New("empty")
		var gate PollGate
		gate.Notify(1)

		// Pause at Err() call #2 (inside iteration 1's gate.mu.Lock, after passing
		// the pre-lock Err and pre-lock deadline checks) so virtual time advances
		// past the worker's own startedAt+budget deadline right before line 332.
		releaseUnderLockCheck := make(chan struct{})
		pausedUnderLockCheck := make(chan struct{})
		stepCtx := &pollGateStepContext{
			Context:        context.Background(),
			pauseAtCall:    2,
			pausedCh:       pausedUnderLockCheck,
			releasePauseCh: releaseUnderLockCheck,
		}

		var probeCalls atomic.Int32
		doneCh := make(chan error, 1)

		budget := 15 * time.Millisecond
		go func() {
			_, err := PollReserveWithGate(
				&gate,
				stepCtx,
				budget,
				time.Second,
				errEmpty,
				func(err error) bool { return errors.Is(err, errEmpty) },
				func(context.Context) (string, error) {
					probeCalls.Add(1)
					return "unexpected", nil
				},
			)
			doneCh <- err
		}()

		<-pausedUnderLockCheck
		time.Sleep(budget + time.Millisecond)
		close(releaseUnderLockCheck)

		err := <-doneCh
		require.ErrorIs(t, err, errEmpty)
		require.Equal(t, int32(2), stepCtx.errCalls.Load())
		require.Zero(t, probeCalls.Load(), "expired positive-budget caller must not run reserveOnce")
		gate.mu.Lock()
		remainingPermits := gate.pendingProbes
		leaderActive := gate.leaderActive
		waiters := gate.waiters
		gate.mu.Unlock()
		require.Equal(t, 1, remainingPermits, "expired first-iteration caller must preserve pendingProbes")
		require.False(t, leaderActive, "expired first-iteration caller must not leave leaderActive set")
		require.Zero(t, waiters)
	})
}

// TestPollReserveWithGateStaleEmptyFollowerPreservesNotifyPermit reproduces the
// three-worker interleaving where leader L is active, follower A alone claims a
// bootstrap permit and blocks in an empty check, Notify(1) wakes follower B,
// and follower A finishes its stale empty post-probe gate.mu update before B
// acquires gate.mu, verifying B still claims the preserved permit immediately.
func TestPollReserveWithGateStaleEmptyFollowerPreservesNotifyPermit(t *testing.T) {
	errEmpty := errors.New("empty")
	var gate PollGate
	var mu sync.Mutex
	var queue []string

	leaderEntered := make(chan struct{})
	releaseLeaderInit := make(chan struct{})
	followerAEntered := make(chan struct{})
	releaseFollowerA := make(chan struct{})
	aFinishedStalePostProbe := make(chan struct{})
	releaseAAfterPostProbe := make(chan struct{})
	bEnteringSelect := make(chan struct{})
	bConsumedWakeToken := make(chan struct{})
	releaseBBeforeLock := make(chan struct{})

	var leaderInitDone atomic.Bool
	var followerATrapped atomic.Bool
	delivered := make(chan string, 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leaderCtx := context.WithValue(ctx, pollGateRoleKey{}, "L")
	followerACtx := &pollGateStepContext{
		Context:       context.WithValue(ctx, pollGateRoleKey{}, "A"),
		nextPausedCh:  aFinishedStalePostProbe,
		releaseNextCh: releaseAAfterPostProbe,
	}
	followerBCtx := &pollGateStepContext{
		Context:        context.WithValue(ctx, pollGateRoleKey{}, "B"),
		notifyAtCall:   3,
		notifyCh:       bEnteringSelect,
		pauseAtCall:    4,
		pausedCh:       bConsumedWakeToken,
		releasePauseCh: releaseBBeforeLock,
	}

	var wg sync.WaitGroup
	var releaseCleanupOnce sync.Once
	cleanupBarriers := func() {
		releaseCleanupOnce.Do(func() {
			cancel()
			select {
			case <-releaseLeaderInit:
			default:
				close(releaseLeaderInit)
			}
			select {
			case <-releaseFollowerA:
			default:
				close(releaseFollowerA)
			}
			select {
			case <-releaseAAfterPostProbe:
			default:
				close(releaseAAfterPostProbe)
			}
			select {
			case <-releaseBBeforeLock:
			default:
				close(releaseBBeforeLock)
			}
		})
	}
	defer func() {
		cleanupBarriers()
		wg.Wait()
	}()

	reserveFn := func(callCtx context.Context) (string, error) {
		role, _ := callCtx.Value(pollGateRoleKey{}).(string)
		if role == "L" && leaderInitDone.CompareAndSwap(false, true) {
			close(leaderEntered)
			<-releaseLeaderInit
			return "", errEmpty
		}
		if role == "A" && followerATrapped.CompareAndSwap(false, true) {
			close(followerAEntered)
			<-releaseFollowerA
			return "", errEmpty
		}
		mu.Lock()
		defer mu.Unlock()
		if len(queue) == 0 {
			return "", errEmpty
		}
		item := queue[0]
		queue = queue[1:]
		return item, nil
	}

	// Step 1: Hold leader L inside reserveFn so gate.leaderActive stays true and
	// L cannot consume any wakeup tokens on gate.wake.
	wg.Go(func() {
		got, err := PollReserveWithGate(&gate, leaderCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		if err == nil {
			delivered <- got
		}
	})
	waitPollGateSignal(t, leaderEntered, "leader L entered initial empty probe")

	// Step 2: Start follower A alone and grant one bootstrap permit so A is the
	// sole possible consumer and deterministically blocks inside reserveFn.
	wg.Go(func() {
		got, err := PollReserveWithGate(&gate, followerACtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		if err == nil {
			delivered <- got
		}
	})
	gate.Notify(1)
	waitPollGateSignal(t, followerAEntered, "follower A entered bootstrap empty probe")

	// Step 3: Introduce follower B now that both L and A are inside reserveFn, so
	// B alone parks on gate.wake.
	wg.Go(func() {
		got, err := PollReserveWithGate(&gate, followerBCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		if err == nil {
			delivered <- got
		}
	})
	waitPollGateSignal(t, bEnteringSelect, "follower B completed initial check before parking")

	// Step 4: Enqueue a real job and Notify(1); B consumes the wake token and
	// pauses at Err() call #4 before locking gate.mu while pendingProbes == 1.
	startedAt := time.Now()
	mu.Lock()
	queue = append(queue, "job_after_stale_empty")
	mu.Unlock()
	gate.Notify(1)
	waitPollGateSignal(t, bConsumedWakeToken, "follower B woke from Notify(1) before gate.mu.Lock")

	// Step 5: Let follower A finish its stale empty probe and run its post-probe
	// gate.mu block first while pendingProbes == 1, pausing A before its retry lock.
	followerACtx.pauseNext.Store(true)
	close(releaseFollowerA)
	waitPollGateSignal(t, aFinishedStalePostProbe, "follower A completed stale-empty post-probe gate.mu update")

	// Step 6: Release follower B to acquire gate.mu and verify the preserved permit
	// lets B reserve the queued task immediately without waiting for the 2s timer.
	close(releaseBBeforeLock)
	select {
	case got := <-delivered:
		require.Equal(t, "job_after_stale_empty", got)
		require.Less(t, time.Since(startedAt), 500*time.Millisecond)
	case <-time.After(time.Second):
		t.Fatal("stale empty follower burned Notify(1) permit and delayed reservation until fallback timer")
	}
}

// TestPollReserveWithGateImmediateRetryHonorsBudgetAndPreservesPermit verifies
// that continuous concurrent Notify calls during empty reads cannot push a
// caller past its blockTimeout budget, and that an exiting follower relays any
// unclaimed probe permit to remaining waiting peers.
func TestPollReserveWithGateImmediateRetryHonorsBudgetAndPreservesPermit(t *testing.T) {
	errEmpty := errors.New("empty")
	var budgetGate PollGate

	startedAt := time.Now()
	_, err := PollReserveWithGate(
		&budgetGate,
		context.Background(),
		60*time.Millisecond,
		2*time.Second,
		errEmpty,
		func(err error) bool { return errors.Is(err, errEmpty) },
		func(context.Context) (string, error) {
			// Simulate continuous peer notifications arriving during every empty probe.
			budgetGate.Notify(1)
			time.Sleep(5 * time.Millisecond)
			return "", errEmpty
		},
	)
	require.ErrorIs(t, err, errEmpty)
	require.Less(t, time.Since(startedAt), 350*time.Millisecond)

	// Verify a canceled follower that woke from gate.wake relays the pending
	// permit so a healthy peer reserves the item well before the 2s pollInterval.
	var relayGate PollGate
	var mu sync.Mutex
	var queue []string
	leaderParked := make(chan struct{})
	var leaderChecks atomic.Int32
	delivered := make(chan string, 2)

	peerCtx, cancelPeers := context.WithCancel(context.Background())
	defer cancelPeers()
	canceledFollowerCtx, cancelFollower := context.WithCancel(context.Background())

	var wg sync.WaitGroup
	reserveFromQueue := func(context.Context) (string, error) {
		if leaderChecks.Add(1) == 1 {
			close(leaderParked)
			return "", errEmpty
		}
		mu.Lock()
		defer mu.Unlock()
		if len(queue) == 0 {
			return "", errEmpty
		}
		item := queue[0]
		queue = queue[1:]
		return item, nil
	}

	wg.Go(func() {
		got, reserveErr := PollReserveWithGate(&relayGate, peerCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFromQueue)
		if reserveErr == nil {
			delivered <- got
		}
	})
	waitPollGateSignal(t, leaderParked, "relayGate leader completed initial empty check")
	require.Eventually(t, func() bool {
		relayGate.mu.Lock()
		parked := !relayGate.nextPollAt.IsZero()
		relayGate.mu.Unlock()
		return parked
	}, time.Second, time.Millisecond)

	// Park a follower that will be canceled right before Notify(1) alongside a healthy peer.
	wg.Go(func() {
		_, _ = PollReserveWithGate(&relayGate, canceledFollowerCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFromQueue)
	})
	wg.Go(func() {
		got, reserveErr := PollReserveWithGate(&relayGate, peerCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFromQueue)
		if reserveErr == nil {
			delivered <- got
		}
	})
	waitPollGateWaiters(t, &relayGate, 3)

	cancelFollower()
	mu.Lock()
	queue = append(queue, "job_relayed")
	mu.Unlock()
	relayStarted := time.Now()
	relayGate.Notify(1)

	select {
	case got := <-delivered:
		require.Equal(t, "job_relayed", got)
		require.Less(t, time.Since(relayStarted), 300*time.Millisecond)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("expected healthy peer to claim preserved permit well before 2s pollInterval")
	}
	cancelPeers()
	wg.Wait()
}

// TestPollReserveWithGateRestoresPermitCanceledAfterClaiming lets follower A
// alone decrement the sole pendingProbes permit, brings follower B past its
// initial zero-permit check, and cancels A inside reserveOnce before Redis Lua
// runs, verifying A restores the permit and relays a wakeup so B reserves the
// ready item immediately instead of stalling for its 3s follower wait.
func TestPollReserveWithGateRestoresPermitCanceledAfterClaiming(t *testing.T) {
	errEmpty := errors.New("empty")
	var gate PollGate
	var mu sync.Mutex
	var queue []string

	leaderEntered := make(chan struct{})
	releaseLeaderInit := make(chan struct{})
	followerAClaimed := make(chan struct{})
	releaseACancel := make(chan struct{})
	bSawZeroPermits := make(chan struct{})
	followerADone := make(chan error, 1)
	var leaderInitDone atomic.Bool
	delivered := make(chan string, 2)

	peerCtx, cancelPeers := context.WithCancel(context.Background())
	leaderCtx := context.WithValue(peerCtx, pollGateRoleKey{}, "L")
	followerBCtx := &pollGateStepContext{
		Context:      context.WithValue(peerCtx, pollGateRoleKey{}, "B"),
		notifyAtCall: 3,
		notifyCh:     bSawZeroPermits,
	}
	rawFollowerACtx, cancelFollowerA := context.WithCancel(context.Background())
	followerACtx := context.WithValue(rawFollowerACtx, pollGateRoleKey{}, "A")

	var wg sync.WaitGroup
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			cancelFollowerA()
			cancelPeers()
			select {
			case <-releaseLeaderInit:
			default:
				close(releaseLeaderInit)
			}
			select {
			case <-releaseACancel:
			default:
				close(releaseACancel)
			}
		})
	}
	defer func() {
		cleanup()
		wg.Wait()
	}()

	reserveFn := func(callCtx context.Context) (string, error) {
		role, _ := callCtx.Value(pollGateRoleKey{}).(string)
		if role == "L" && leaderInitDone.CompareAndSwap(false, true) {
			close(leaderEntered)
			<-releaseLeaderInit
			return "", errEmpty
		}
		if role == "A" {
			// Verify follower A already consumed the sole pendingProbes permit,
			// then wait until follower B has observed pendingProbes == 0 before
			// canceling A ahead of executing Redis Lua.
			gate.mu.Lock()
			remainingPermits := gate.pendingProbes
			gate.mu.Unlock()
			require.Zero(t, remainingPermits)
			close(followerAClaimed)
			<-releaseACancel
			cancelFollowerA()
			return "", callCtx.Err()
		}
		mu.Lock()
		defer mu.Unlock()
		if len(queue) == 0 {
			return "", errEmpty
		}
		item := queue[0]
		queue = queue[1:]
		return item, nil
	}

	wg.Go(func() {
		got, err := PollReserveWithGate(&gate, leaderCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		if err == nil {
			delivered <- got
		}
	})
	waitPollGateSignal(t, leaderEntered, "leader L entered initial empty probe")

	// Start follower A alone before Notify(1) so A is guaranteed to be the sole
	// consumer claiming the pendingProbes permit.
	wg.Go(func() {
		_, err := PollReserveWithGate(&gate, followerACtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		followerADone <- err
	})
	mu.Lock()
	queue = append(queue, "job_after_claim_cancel")
	mu.Unlock()
	gate.Notify(1)
	waitPollGateSignal(t, followerAClaimed, "follower A claimed sole Notify(1) permit")

	// Introduce follower B while pendingProbes == 0 and L owns leadership so B
	// completes its first gate.mu check without probing and parks on gate.wake.
	wg.Go(func() {
		got, err := PollReserveWithGate(&gate, followerBCtx, 3*time.Second, 2*time.Second, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		if err == nil {
			delivered <- got
		}
	})
	waitPollGateSignal(t, bSawZeroPermits, "follower B observed zero permits before parking")

	startedAt := time.Now()
	close(releaseACancel)

	select {
	case err := <-followerADone:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for canceled follower A to return")
	}

	select {
	case got := <-delivered:
		require.Equal(t, "job_after_claim_cancel", got)
		require.Less(t, time.Since(startedAt), 300*time.Millisecond)
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled follower swallowed claimed permit and stalled ready work until fallback timer")
	}
}

// TestPollReserveWithGateRelaysVacantLeaderAcrossExitingFollower reproduces an
// idle leader handoff after confirming follower A passed its final pre-select
// Err check while follower B remains paused before select, verifying A consumes
// leader L's handoff wakeup token and relays a replacement token so B polls at
// 100ms instead of stalling for 3s.
func TestPollReserveWithGateRelaysVacantLeaderAcrossExitingFollower(t *testing.T) {
	errEmpty := errors.New("empty")
	var gate PollGate
	var mu sync.Mutex
	var queue []string

	leaderEntered := make(chan struct{})
	releaseLeaderInit := make(chan struct{})
	leaderEnteringSelect := make(chan struct{})
	aEnteringSelect := make(chan struct{})
	bPausedBeforeSelect := make(chan struct{})
	releaseBIntoSelect := make(chan struct{})
	var leaderInitDone atomic.Bool
	delivered := make(chan string, 1)

	rawLeaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderCtx := &pollGateStepContext{
		Context:      rawLeaderCtx,
		notifyAtCall: 3,
		notifyCh:     leaderEnteringSelect,
	}
	rawFollowerBCtx, cancelFollowerB := context.WithCancel(context.Background())
	followerBCtx := &pollGateStepContext{
		Context:        rawFollowerBCtx,
		pauseAtCall:    3,
		pausedCh:       bPausedBeforeSelect,
		releasePauseCh: releaseBIntoSelect,
	}
	armedACtx := &loopTopCancelContext{Context: context.Background()}
	followerACtx := &pollGateStepContext{
		Context:      armedACtx,
		notifyAtCall: 3,
		notifyCh:     aEnteringSelect,
	}

	var wg sync.WaitGroup
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			armedACtx.armed.Store(true)
			gate.Notify(1)
			cancelLeader()
			cancelFollowerB()
			select {
			case <-releaseLeaderInit:
			default:
				close(releaseLeaderInit)
			}
			select {
			case <-releaseBIntoSelect:
			default:
				close(releaseBIntoSelect)
			}
		})
	}
	defer func() {
		cleanup()
		wg.Wait()
	}()

	reserveFn := func(callCtx context.Context) (string, error) {
		if callCtx == leaderCtx && leaderInitDone.CompareAndSwap(false, true) {
			close(leaderEntered)
			<-releaseLeaderInit
			return "", errEmpty
		}
		mu.Lock()
		defer mu.Unlock()
		if len(queue) == 0 {
			return "", errEmpty
		}
		item := queue[0]
		queue = queue[1:]
		return item, nil
	}

	wg.Go(func() {
		_, _ = PollReserveWithGate(&gate, leaderCtx, 3*time.Second, 100*time.Millisecond, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
	})
	waitPollGateSignal(t, leaderEntered, "leader L entered initial empty probe")

	followerADone := make(chan error, 1)
	wg.Go(func() {
		_, err := PollReserveWithGate(&gate, followerACtx, 3*time.Second, 100*time.Millisecond, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		followerADone <- err
	})
	// Confirm follower A passed Err() call #3 (the final cancellation check right
	// before select) so A cannot exit before consuming L's wakeup token.
	waitPollGateSignal(t, aEnteringSelect, "follower A passed final pre-select Err check")
	waitPollGateWaiters(t, &gate, 2)

	// Start follower B and pause it at Err() call #3 (after incrementing waiters
	// and completing iteration 1's gate.mu check, before entering select) so B is
	// counted in gate.waiters while A is the sole follower parked on gate.wake.
	wg.Go(func() {
		got, err := PollReserveWithGate(&gate, followerBCtx, 3*time.Second, 100*time.Millisecond, errEmpty, func(err error) bool {
			return errors.Is(err, errEmpty)
		}, reserveFn)
		if err == nil {
			delivered <- got
		}
	})
	waitPollGateSignal(t, bPausedBeforeSelect, "follower B paused right before entering select")

	// Finish leader L's initial empty probe and wait until L reaches its pre-select
	// check with nextPollAt populated on its 100ms idle schedule.
	close(releaseLeaderInit)
	waitPollGateSignal(t, leaderEnteringSelect, "leader L passed final pre-select Err check")

	// Arm follower A to fail ctx.Err() at the top of its next loop iteration,
	// then cancel leader L so L's handoff token deterministically wakes A.
	armedACtx.armed.Store(true)
	cancelLeader()
	select {
	case err := <-followerADone:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for follower A to consume leader handoff token and exit")
	}
	require.Equal(t, int32(4), followerACtx.errCalls.Load(), "follower A must consume L's handoff token before exiting on iteration 2")
	require.Len(t, gate.wake, 1, "exiting follower A must relay a vacant-leader wakeup token for follower B")

	// Release follower B into select and enqueue an item without calling Notify:
	// A's relayed token in buffered gate.wake must wake B to claim leadership and
	// discover the item at the 100ms poll interval rather than sleeping 3s.
	close(releaseBIntoSelect)
	startedAt := time.Now()
	mu.Lock()
	queue = append(queue, "job_from_unhinted_poll")
	mu.Unlock()

	select {
	case got := <-delivered:
		require.Equal(t, "job_from_unhinted_poll", got)
		require.Less(t, time.Since(startedAt), 500*time.Millisecond)
	case <-time.After(800 * time.Millisecond):
		t.Fatal("exiting handoff follower dropped vacant-leader wakeup and stalled 100ms fallback polling")
	}
}
