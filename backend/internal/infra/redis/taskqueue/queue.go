package taskqueue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// queue.go provides shared Redis Lua scripts, polling reservation helpers, and
// token-fenced lock operations for task queues.
// Creative Studio and batch-image queues both pair ready lists with delayed and
// active sorted sets, expiring inflight markers, and token-owned execution
// locks. Centralizing atomic enqueue, delayed-item promotion, stale-active
// recovery, polling waits, and lock renewal keeps their Lua semantics aligned
// while allowing each domain adapter to preserve its own lease rules.
//
// Stale-active recovery offers both untouched-inflight movement for queues with
// separate lock tokens and inflight-marker reset for queues that reuse the
// inflight key as a worker lease token, preventing recovered tasks from losing
// duplicate-enqueue protection before the next worker reserves them.

const (
	// pollGateWakeBuffer sizes the wakeup channel for concurrent worker pools, and
	// maxPollGatePendingProbes caps accumulated producer hints under bursty writes.
	pollGateWakeBuffer       = 128
	maxPollGatePendingProbes = 4096
)

var (
	// enqueueScript atomically sets an expiring inflight deduplication marker and
	// pushes the job identifier onto the ready list.
	enqueueScript = redis.NewScript(`
if redis.call("SET", KEYS[1], ARGV[1], "NX", "PX", ARGV[2]) then
  redis.call("LPUSH", KEYS[2], ARGV[1])
  return 1
end
return 0
`)

	// moveDueDelayedScript transfers delayed sorted-set members whose score is at
	// or before the cutoff into the ready list in one Redis execution.
	moveDueDelayedScript = redis.NewScript(`
local jobs = redis.call("ZRANGEBYSCORE", KEYS[1], "-inf", ARGV[1], "LIMIT", 0, ARGV[2])
for _, job in ipairs(jobs) do
  redis.call("ZREM", KEYS[1], job)
  redis.call("LPUSH", KEYS[2], job)
end
return #jobs
`)

	// recoverStaleActiveScript moves stale active sorted-set members back to the
	// ready list while leaving separate inflight and lock keys untouched.
	recoverStaleActiveScript = redis.NewScript(`
local jobs = redis.call("ZRANGEBYSCORE", KEYS[1], "-inf", ARGV[1], "LIMIT", 0, ARGV[2])
for _, job in ipairs(jobs) do
  redis.call("ZREM", KEYS[1], job)
  redis.call("LPUSH", KEYS[2], job)
end
return #jobs
`)

	// recoverStaleActiveResetInflightScript moves stale active sorted-set members
	// back to ready and resets each inflight key to the job ID with fresh TTL so
	// old worker lease tokens are fenced while duplicate Enqueue calls stay blocked.
	recoverStaleActiveResetInflightScript = redis.NewScript(`
local jobs = redis.call("ZRANGEBYSCORE", KEYS[1], "-inf", ARGV[1], "LIMIT", 0, ARGV[2])
for _, job in ipairs(jobs) do
  redis.call("ZREM", KEYS[1], job)
  redis.call("LPUSH", KEYS[2], job)
  redis.call("SET", KEYS[3] .. job, job, "PX", ARGV[3])
end
return #jobs
`)

	// releaseLockScript deletes a lock key only when its stored value still
	// matches the releasing holder's token.
	releaseLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0
`)

	// refreshLockScript extends a lock key's expiry in milliseconds only when its
	// stored value still matches the holder's token.
	refreshLockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0
`)
)

// PollGate converges empty-queue Redis polling across a worker pool onto one
// active leader while waking idle workers immediately when tasks are enqueued,
// promoted, recovered, or reserved. Zero-value PollGate instances initialize
// their wakeup channel lazily on first use.
type PollGate struct {
	// mu coordinates leader ownership, active waiter count, pending probe
	// permits, next-poll pacing, and state generation across concurrent queue
	// consumers and producers.
	mu            sync.Mutex    // guards leaderActive, waiters, pendingProbes, poll timestamps, and gen
	initOnce      sync.Once     // initializes wake once for zero-value PollGate structs
	wake          chan struct{} // buffered wakeup token channel shared by consumers
	leaderActive  bool          // whether one consumer currently owns empty-queue polling
	waiters       int           // active blocking PollReserveWithGate callers
	pendingProbes int           // unclaimed ready-work probe permits
	lastEmptyAt   time.Time     // completion timestamp of most recent empty Redis check
	nextPollAt    time.Time     // earliest next empty-queue fallback poll instant
	gen           uint64        // monotonic state counter detecting concurrent wakeups
}

// NewToken generates sixteen cryptographic random bytes and encodes them as a
// 32-character lowercase hexadecimal ownership token.
func NewToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Enqueue atomically creates an expiring inflight marker and pushes id onto
// readyKey, reporting false when the inflight marker already exists. Callers
// supply an inflightTTL of at least one millisecond so Redis accepts the PX
// expiration argument.
func Enqueue(ctx context.Context, rdb *redis.Client, inflightKey, readyKey, id string, inflightTTL time.Duration) (bool, error) {
	applied, err := enqueueScript.Run(ctx, rdb, []string{inflightKey, readyKey}, id, inflightTTL.Milliseconds()).Int()
	if err != nil {
		return false, err
	}
	return applied == 1, nil
}

// PollReserve repeatedly invokes reserveOnce until a value is returned, a
// non-empty error occurs, ctx is canceled, or blockTimeout elapses. It always
// executes one immediate attempt even when blockTimeout is nonpositive, and
// caps inter-attempt waits to min(remaining, pollInterval).
func PollReserve[T any](
	ctx context.Context,
	blockTimeout, pollInterval time.Duration,
	isEmpty func(error) bool,
	reserveOnce func(context.Context) (T, error),
) (T, error) {
	var zero T
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	deadline := time.Now().Add(blockTimeout)
	for {
		val, err := reserveOnce(ctx)
		if err == nil {
			return val, nil
		}
		if !isEmpty(err) {
			return zero, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return zero, err
		}
		// Bound idle polling by the remaining caller budget so a short timeout does
		// not sleep for a full pollInterval after an empty check.
		wait := min(remaining, pollInterval)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return zero, ctx.Err()
		case <-timer.C:
		}
	}
}

// ensureWake initializes g.wake once so zero-value PollGate instances can be
// embedded directly inside queue adapters.
func (g *PollGate) ensureWake() {
	g.initOnce.Do(func() {
		g.wake = make(chan struct{}, pollGateWakeBuffer)
	})
}

// signalLocked sends up to count nonblocking wakeup tokens into g.wake while
// the caller holds g.mu.
func (g *PollGate) signalLocked(count int) {
	for range count {
		select {
		case g.wake <- struct{}{}:
		default:
			return
		}
	}
}

// Notify records count newly available ready tasks and wakes up to count idle
// consumers to reserve them immediately without waiting for the fallback poll
// interval. Nil gates and nonpositive counts are ignored.
func (g *PollGate) Notify(count int) {
	if g == nil || count <= 0 {
		return
	}
	g.ensureWake()
	g.mu.Lock()
	g.gen++
	g.nextPollAt = time.Time{}
	g.pendingProbes = min(g.pendingProbes+count, maxPollGatePendingProbes)
	g.signalLocked(count)
	g.mu.Unlock()
}

// PollReserveWithGate coordinates concurrent PollReserve callers through gate
// so at most one leader queries Redis per pollInterval while the queue remains
// empty. A successful reservation or local Notify call wakes idle followers
// immediately so multi-worker bursts scale without polling delay.
//
// Probe permits and idle leadership are claimed only when an uncanceled caller
// within its positive wait budget commits to executing reserveOnce. If
// cancellation aborts reserveOnce before an item is reserved, the permit is
// restored for a waiting peer; exiting followers also relay wakeups when
// unclaimed permits remain or idle leadership is vacant. Nonpositive
// blockTimeout values perform one immediate reserveOnce call when ctx is
// active; nil gates delegate directly to PollReserve.
func PollReserveWithGate[T any](
	gate *PollGate,
	ctx context.Context,
	blockTimeout, pollInterval time.Duration,
	emptyErr error,
	isEmpty func(error) bool,
	reserveOnce func(context.Context) (T, error),
) (T, error) {
	if gate == nil {
		return PollReserve(ctx, blockTimeout, pollInterval, isEmpty, reserveOnce)
	}
	var zero T
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	gate.ensureWake()

	if blockTimeout <= 0 {
		gate.mu.Lock()
		if err := ctx.Err(); err != nil {
			gate.mu.Unlock()
			return zero, err
		}
		seenGen := gate.gen
		claimedPermit := false
		if gate.pendingProbes > 0 {
			gate.pendingProbes--
			claimedPermit = true
		}
		gate.mu.Unlock()

		val, err := reserveOnce(ctx)
		if err == nil {
			gate.mu.Lock()
			gate.gen++
			gate.nextPollAt = time.Time{}
			if gate.pendingProbes == 0 {
				gate.pendingProbes = 1
			}
			gate.signalLocked(1)
			gate.mu.Unlock()
			return val, nil
		}
		if isEmpty(err) {
			now := time.Now()
			gate.mu.Lock()
			if gate.gen == seenGen && gate.pendingProbes == 0 {
				gate.lastEmptyAt = now
				gate.nextPollAt = now.Add(pollInterval)
			}
			gate.mu.Unlock()
		} else if claimedPermit && ctx.Err() != nil {
			// Restore the claimed permit when cancellation aborts a nonblocking
			// probe before reserving an item so a waiting peer can claim ready work.
			gate.mu.Lock()
			gate.pendingProbes = min(gate.pendingProbes+1, maxPollGatePendingProbes)
			gate.nextPollAt = time.Time{}
			if gate.waiters > 0 {
				gate.signalLocked(1)
			}
			gate.mu.Unlock()
		}
		return zero, err
	}

	startedAt := time.Now()
	deadline := startedAt.Add(blockTimeout)
	ownsLeader := false
	gate.mu.Lock()
	gate.waiters++
	gate.mu.Unlock()
	defer func() {
		gate.mu.Lock()
		gate.waiters--
		if ownsLeader {
			gate.leaderActive = false
			if gate.waiters > 0 {
				// Hand idle-polling leadership to one waiting follower on exit so
				// cancellation or deadline rollover leaves no polling gap.
				gate.signalLocked(1)
			}
		} else if gate.waiters > 0 && (gate.pendingProbes > 0 || !gate.leaderActive) {
			// Relay a wakeup token when an exiting follower leaves unclaimed probe
			// permits or a vacant leader slot while peers remain parked.
			gate.signalLocked(1)
		}
		gate.mu.Unlock()
	}()

	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		if time.Until(deadline) <= 0 {
			return zero, emptyErr
		}

		gate.mu.Lock()
		// Recheck cancellation and wait-budget expiry under gate.mu, including on
		// the first iteration, so a caller whose positive budget elapsed before
		// acquiring the lock neither claims leadership nor consumes a probe permit.
		if err := ctx.Err(); err != nil {
			gate.mu.Unlock()
			return zero, err
		}
		if time.Until(deadline) <= 0 {
			gate.mu.Unlock()
			return zero, emptyErr
		}
		if !ownsLeader && !gate.leaderActive {
			gate.leaderActive = true
			ownsLeader = true
		}
		shouldProbe := false
		claimedPermit := false
		var leaderDelay time.Duration
		if ownsLeader {
			if gate.pendingProbes > 0 {
				gate.pendingProbes--
				claimedPermit = true
				shouldProbe = true
			} else if gate.nextPollAt.IsZero() {
				shouldProbe = true
			} else if delay := time.Until(gate.nextPollAt); delay <= 0 {
				shouldProbe = true
			} else if remaining := time.Until(deadline); delay >= remaining && gate.lastEmptyAt.Before(startedAt) {
				// Guarantee at least one live Redis check after startedAt for a
				// short-timeout caller without cascading across concurrent peers.
				shouldProbe = true
			} else {
				leaderDelay = delay
			}
		} else if gate.pendingProbes > 0 {
			gate.pendingProbes--
			claimedPermit = true
			shouldProbe = true
		}
		seenGen := gate.gen
		gate.mu.Unlock()

		if shouldProbe {
			val, err := reserveOnce(ctx)
			if err == nil {
				gate.mu.Lock()
				gate.gen++
				gate.nextPollAt = time.Time{}
				if ownsLeader {
					gate.leaderActive = false
					ownsLeader = false
				}
				if gate.pendingProbes == 0 {
					gate.pendingProbes = 1
				}
				// Wake both a replacement leader and an extra worker so unhinted
				// multi-task bursts ramp up exponentially across idle workers.
				gate.signalLocked(2)
				gate.mu.Unlock()
				return val, nil
			}
			if !isEmpty(err) {
				if claimedPermit && ctx.Err() != nil {
					// Restore the claimed permit before defer runs when cancellation
					// aborts reserveOnce so defer relays a wakeup to a live peer.
					gate.mu.Lock()
					gate.pendingProbes = min(gate.pendingProbes+1, maxPollGatePendingProbes)
					gate.nextPollAt = time.Time{}
					gate.mu.Unlock()
				}
				return zero, err
			}

			now := time.Now()
			gate.mu.Lock()
			retryImmediately := false
			if gate.gen != seenGen || gate.pendingProbes > 0 {
				// Concurrent producer or reservation activity arrived while
				// reserveOnce was in flight. Leave pendingProbes untouched here
				// so permits are consumed only when a caller commits to reserveOnce.
				if gate.pendingProbes > 0 || ownsLeader {
					retryImmediately = true
				}
			} else {
				gate.lastEmptyAt = now
				gate.nextPollAt = now.Add(pollInterval)
			}
			if !ownsLeader && !gate.leaderActive {
				gate.leaderActive = true
				ownsLeader = true
				if gate.gen != seenGen || gate.pendingProbes > 0 || gate.nextPollAt.IsZero() || !now.Before(gate.nextPollAt) {
					retryImmediately = true
				}
			}
			gate.mu.Unlock()
			if retryImmediately {
				continue
			}
		}

		if err := ctx.Err(); err != nil {
			return zero, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return zero, emptyErr
		}
		wait := remaining
		if ownsLeader {
			if leaderDelay > 0 {
				wait = min(remaining, leaderDelay)
			} else {
				wait = min(remaining, pollInterval)
			}
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return zero, ctx.Err()
		case <-gate.wake:
			timer.Stop()
		case <-timer.C:
			if !ownsLeader {
				return zero, emptyErr
			}
		}
	}
}

// MoveDueDelayedToReady moves up to limit delayed members scored at or below
// nowUnixMilli into readyKey, defaulting nonpositive limits to 100.
func MoveDueDelayedToReady(ctx context.Context, rdb *redis.Client, delayedKey, readyKey string, nowUnixMilli int64, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	return moveDueDelayedScript.Run(ctx, rdb, []string{delayedKey, readyKey}, nowUnixMilli, limit).Int()
}

// RecoverStaleActive moves up to limit active members scored at or below
// cutoffUnixMilli back to readyKey without modifying inflight or lock keys.
// Nonpositive limits default to 100.
func RecoverStaleActive(ctx context.Context, rdb *redis.Client, activeKey, readyKey string, cutoffUnixMilli int64, limit int) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	return recoverStaleActiveScript.Run(ctx, rdb, []string{activeKey, readyKey}, cutoffUnixMilli, limit).Int()
}

// RecoverStaleActiveResetInflight moves up to limit active members scored at or
// below cutoffUnixMilli back to readyKey and resets each member's inflight key
// under inflightPrefix to the job ID with inflightTTL. Resetting rather than
// deleting the inflight key fences stale worker lease tokens while keeping
// concurrent Enqueue calls deduplicated until acknowledgment or TTL expiry.
func RecoverStaleActiveResetInflight(ctx context.Context, rdb *redis.Client, activeKey, readyKey, inflightPrefix string, cutoffUnixMilli int64, limit int, inflightTTL time.Duration) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	return recoverStaleActiveResetInflightScript.Run(
		ctx, rdb,
		[]string{activeKey, readyKey, inflightPrefix},
		cutoffUnixMilli, limit, inflightTTL.Milliseconds(),
	).Int()
}

// AcquireLock generates a fresh random token and attempts SET NX on key with
// ttl, returning the token and true when acquired or empty and false on contention.
func AcquireLock(ctx context.Context, rdb *redis.Client, key string, ttl time.Duration) (string, bool, error) {
	token, err := NewToken()
	if err != nil {
		return "", false, err
	}
	ok, err := rdb.SetNX(ctx, key, token, ttl).Result()
	if err != nil || !ok {
		return "", false, err
	}
	return token, true, nil
}

// ReleaseLock deletes key only when its stored value matches token, returning
// nil when rdb, key, or token is empty or when another holder owns the key.
func ReleaseLock(ctx context.Context, rdb *redis.Client, key, token string) error {
	if rdb == nil || key == "" || token == "" {
		return nil
	}
	return releaseLockScript.Run(ctx, rdb, []string{key}, token).Err()
}

// RefreshLock extends key's expiration to ttl when its stored value matches
// token and reports whether ownership was confirmed. Empty inputs return false
// without contacting Redis.
func RefreshLock(ctx context.Context, rdb *redis.Client, key, token string, ttl time.Duration) (bool, error) {
	if rdb == nil || key == "" || token == "" {
		return false, nil
	}
	applied, err := refreshLockScript.Run(ctx, rdb, []string{key}, token, ttl.Milliseconds()).Int()
	if err != nil {
		return false, err
	}
	return applied == 1, nil
}
