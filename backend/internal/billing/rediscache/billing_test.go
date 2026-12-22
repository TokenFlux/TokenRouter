package rediscache

import (
	"context"
	"errors"
	"math"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// redisRoundTripHook counts single-command vs pipelined Redis executions.
type redisRoundTripHook struct {
	singleCalls   atomic.Int64 // non-pipeline command executions
	pipelineCalls atomic.Int64 // pipeline batch executions
}

// firstChunkFailPipelineHook fails the first pipelined batch while letting
// subsequent pipeline batches execute against Redis.
type firstChunkFailPipelineHook struct {
	err           error        // error returned for pipeline call 1
	pipelineCalls atomic.Int64 // observed pipeline batch invocations
}

// TestBillingBalanceKey formats positive, zero, negative and maximum int64
// user IDs. It checks each exact balance namespace/key spelling for the
// supplied identities.
func TestBillingBalanceKey(t *testing.T) {
	tests := []struct {
		name     string // test case display name
		userID   int64  // supplied user key identifier
		expected string // expected complete Redis key
	}{
		{
			name:     "normal_user_id",
			userID:   123,
			expected: "billing:balance:123",
		},
		{
			name:     "zero_user_id",
			userID:   0,
			expected: "billing:balance:0",
		},
		{
			name:     "negative_user_id",
			userID:   -1,
			expected: "billing:balance:-1",
		},
		{
			name:     "max_int64",
			userID:   math.MaxInt64,
			expected: "billing:balance:9223372036854775807",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := billingBalanceKey(tc.userID)
			require.Equal(t, tc.expected, got)
		})
	}
}

// TestJitteredTTL samples two hundred production lifetimes against a broad
// four-minute-thirty-second to five-minute-thirty-second interval. It checks
// those permissive bounds; the separate base-bound tests exercise the tighter
// upper limit.
func TestJitteredTTL(t *testing.T) {
	// These sample bounds tolerate lifetimes above the base; the later
	// expected-range and base-ceiling cases check the narrower subtractive
	// behavior.
	const (
		minTTL = 4*time.Minute + 30*time.Second // 270s = 5min - 30s
		maxTTL = 5*time.Minute + 30*time.Second // 330s = 5min + 30s
	)

	for range 200 {
		ttl := jitteredTTL()
		require.GreaterOrEqual(t, ttl, minTTL, "jitteredTTL() 返回值低于下限: %v", ttl)
		require.LessOrEqual(t, ttl, maxTTL, "jitteredTTL() 返回值超过上限: %v", ttl)
	}
}

// TestJitteredTTL_HasVariation samples fifty expiration lifetimes from the
// random helper. It checks more than one value appears in that sample to
// detect a constant-lifetime implementation.
func TestJitteredTTL_HasVariation(t *testing.T) {
	// Repeated calls exercise randomized expiration times.
	seen := make(map[time.Duration]struct{}, 50)
	for range 50 {
		seen[jitteredTTL()] = struct{}{}
	}
	// Require more than one TTL across 50 samples.
	require.Greater(t, len(seen), 1, "jitteredTTL() 应产生不同的 TTL 值")
}

// TestJitteredTTL_WithinExpectedRange samples two hundred lifetimes using
// base-minus-jitter and base bounds. It checks every sampled duration stays
// within that subtractive range.
func TestJitteredTTL_WithinExpectedRange(t *testing.T) {
	// jitteredTTL subtracts a duration in [0, billingCacheJitter).
	// The bounds below conservatively cover the resulting TTL range.
	lowerBound := billingCacheTTL - billingCacheJitter // 5min - 30s = 4min30s
	upperBound := billingCacheTTL                      // 5min

	for range 200 {
		ttl := jitteredTTL()
		assert.GreaterOrEqual(t, int64(ttl), int64(lowerBound),
			"TTL 不应低于 %v，实际得到 %v", lowerBound, ttl)
		assert.LessOrEqual(t, int64(ttl), int64(upperBound),
			"TTL 不应超过 %v（上界不变保证），实际得到 %v", upperBound, ttl)
	}
}

// TestJitteredTTL_NeverExceedsBase samples five hundred generated lifetimes.
// It checks every sampled value is at most the configured base expiry,
// protecting this observed subtractive upper bound.
func TestJitteredTTL_NeverExceedsBase(t *testing.T) {
	// Subtractive jitter cannot exceed billingCacheTTL.
	for range 500 {
		ttl := jitteredTTL()
		assert.LessOrEqual(t, int64(ttl), int64(billingCacheTTL),
			"jitteredTTL 不应超过基础 TTL（上界预期不被打破）")
	}
}

// TestJitteredTTL_HasVariance collects one hundred generated durations into a
// set. It checks that sample has multiple values, detecting a constant output
// for those calls.
func TestJitteredTTL_HasVariance(t *testing.T) {
	// Sample repeated calls to detect a constant TTL.
	results := make(map[time.Duration]bool)
	for range 100 {
		ttl := jitteredTTL()
		results[ttl] = true
	}

	require.Greater(t, len(results), 1,
		"jitteredTTL 应产生不同的值（抖动生效），但 100 次调用结果全部相同")
}

// TestJitteredTTL_AverageNearCenter averages one thousand sampled durations.
// It checks the sample mean is within five seconds of the subtractive range
// midpoint, allowing random sample variation.
func TestJitteredTTL_AverageNearCenter(t *testing.T) {
	// The sample mean should lie near the center of the jitter range.
	var sum time.Duration
	runs := 1000
	for range runs {
		sum += jitteredTTL()
	}

	// Integer duration division discards subnanosecond sample-mean remainder.
	avg := sum / time.Duration(runs)
	expectedCenter := billingCacheTTL - billingCacheJitter/2 // 4min45s

	// The five-second tolerance accommodates random sample means around the
	// midpoint; this check does not require a particular sequence of generated
	// durations.
	tolerance := 5 * time.Second
	assert.InDelta(t, float64(expectedCenter), float64(avg), float64(tolerance),
		"平均 TTL 应接近抖动范围中心 %v", expectedCenter)
}

// TestBillingKeyGeneration generates a balance key for one ordinary user ID.
// It checks the exact billing namespace and decimal identity in that example.
func TestBillingKeyGeneration(t *testing.T) {
	t.Run("balance_key", func(t *testing.T) {
		key := billingBalanceKey(12345)
		assert.Equal(t, "billing:balance:12345", key)
	})
}

// BenchmarkJitteredTTL repeatedly samples the production random lifetime
// helper. It measures generation work through the benchmark loop, with
// resulting lifetimes discarded after each call.
func BenchmarkJitteredTTL(b *testing.B) {
	for range b.N {
		_ = jitteredTTL()
	}
}

// DialHook forwards connection establishment unchanged.
func (h *redisRoundTripHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

// ProcessHook increments singleCalls for standalone Redis commands.
func (h *redisRoundTripHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.singleCalls.Add(1)
		return next(ctx, cmd)
	}
}

// ProcessPipelineHook increments pipelineCalls for pipelined command batches.
func (h *redisRoundTripHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.pipelineCalls.Add(1)
		return next(ctx, cmds)
	}
}

// TestWindowCostCacheSetWindowCostBatchPipelinesWithTTL verifies that batch
// window-cost writes execute in a single Redis pipeline round-trip with a
// thirty-second TTL on every provider key and round-trip cleanly via MGET.
func TestWindowCostCacheSetWindowCostBatchPipelinesWithTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	hook := &redisRoundTripHook{}
	ctx := context.Background()
	require.NoError(t, rdb.Ping(ctx).Err())
	rdb.AddHook(hook)
	cache := NewWindowCostCache(rdb)

	require.NoError(t, cache.SetWindowCostBatch(ctx, nil))
	require.Zero(t, hook.singleCalls.Load())
	require.Zero(t, hook.pipelineCalls.Load())

	input := map[int64]float64{1: 0, 2: 3.5, 3: 19.75, 4: 100.125}
	require.NoError(t, cache.SetWindowCostBatch(ctx, input))
	require.Zero(t, hook.singleCalls.Load())
	require.Equal(t, int64(1), hook.pipelineCalls.Load())

	for id := range input {
		ttl := mr.TTL(windowCostKey(id))
		require.Equal(t, windowCostCacheTTL, ttl)
	}

	got, err := cache.GetWindowCostBatch(ctx, []int64{1, 2, 3, 4, 5})
	require.NoError(t, err)
	require.Equal(t, input, got)
}

// DialHook forwards connection establishment unchanged.
func (h *firstChunkFailPipelineHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return next(ctx, network, addr)
	}
}

// ProcessHook forwards standalone Redis commands unchanged.
func (h *firstChunkFailPipelineHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		return next(ctx, cmd)
	}
}

// ProcessPipelineHook fails the initial batch and forwards remaining batches.
func (h *firstChunkFailPipelineHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if h.pipelineCalls.Add(1) == 1 {
			return h.err
		}
		return next(ctx, cmds)
	}
}

// TestWindowCostCacheSetWindowCostBatchContinuesAfterChunkError submits 257
// provider observations across two chunks when the first chunk fails, verifying
// the second chunk is still written with its 30s TTL while the first error returns.
func TestWindowCostCacheSetWindowCostBatchContinuesAfterChunkError(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	ctx := context.Background()
	require.NoError(t, rdb.Ping(ctx).Err())

	errFirstChunk := errors.New("first chunk pipeline failure")
	hook := &firstChunkFailPipelineHook{err: errFirstChunk}
	rdb.AddHook(hook)
	cache := NewWindowCostCache(rdb)

	costs := make(map[int64]float64, windowCostWriteChunkSize+1)
	ids := make([]int64, 0, windowCostWriteChunkSize+1)
	for i := int64(1); i <= windowCostWriteChunkSize+1; i++ {
		costs[i] = float64(i) + 0.25
		ids = append(ids, i)
	}

	err := cache.SetWindowCostBatch(ctx, costs)
	require.ErrorIs(t, err, errFirstChunk)
	require.Equal(t, int64(2), hook.pipelineCalls.Load())

	// Exactly the one provider placed into chunk 2 must have been written with TTL.
	got, getErr := cache.GetWindowCostBatch(ctx, ids)
	require.NoError(t, getErr)
	require.Len(t, got, 1)
	for id, val := range got {
		require.Equal(t, costs[id], val)
		require.Equal(t, windowCostCacheTTL, mr.TTL(windowCostKey(id)))
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, cache.SetWindowCostBatch(canceledCtx, costs), context.Canceled)
	require.Equal(t, int64(2), hook.pipelineCalls.Load())
}

// TestUpdateAPIKeyRateLimitUsageAt_AlignsDailyAndWeeklyAnchorsToMidnight verifies
// that hitting the daily limit at 14:00 yesterday anchors 1d/7d windows at
// yesterday's calendar midnight (while keeping 5h at 14:00), resets stale usage
// when a window start is zero, and resets 1d usage at 00:05 the next day while
// preserving the active 7d total.
func TestUpdateAPIKeyRateLimitUsageAt_AlignsDailyAndWeeklyAnchorsToMidnight(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	shanghai, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	cal := timezone.NewCalendar(shanghai)
	cache := NewBillingCache(rdb)
	ctx := context.Background()

	// Seed an existing hash with zero window starts and stale non-zero usage.
	require.NoError(t, cache.SetAPIKeyRateLimit(ctx, 42, &billing.APIKeyRateLimitCacheData{
		Usage5h: 99,
		Usage1d: 99,
		Usage7d: 99,
	}))

	yesterday1400 := time.Date(2026, 6, 1, 14, 0, 0, 0, shanghai)
	yesterdayMidnight := time.Date(2026, 6, 1, 0, 0, 0, 0, shanghai)
	require.NoError(t, cache.UpdateAPIKeyRateLimitUsageAt(ctx, 42, 10, billing.APIKeyRateLimitAnchors(yesterday1400, cal)))

	got, err := cache.GetAPIKeyRateLimit(ctx, 42)
	require.NoError(t, err)
	require.Equal(t, 10.0, got.Usage5h)
	require.Equal(t, 10.0, got.Usage1d)
	require.Equal(t, 10.0, got.Usage7d)
	require.Equal(t, yesterday1400.Unix(), got.Window5h)
	require.Equal(t, yesterdayMidnight.Unix(), got.Window1d)
	require.Equal(t, yesterdayMidnight.Unix(), got.Window7d)

	// Next day at 00:05: only 10h05m elapsed since 14:00, yet 24h05m elapsed
	// since yesterday midnight, so 5h and 1d reset while 7d accumulates.
	today0005 := time.Date(2026, 6, 2, 0, 5, 0, 0, shanghai)
	todayMidnight := time.Date(2026, 6, 2, 0, 0, 0, 0, shanghai)
	require.NoError(t, cache.UpdateAPIKeyRateLimitUsageAt(ctx, 42, 1.5, billing.APIKeyRateLimitAnchors(today0005, cal)))

	got, err = cache.GetAPIKeyRateLimit(ctx, 42)
	require.NoError(t, err)
	require.Equal(t, 1.5, got.Usage5h)
	require.Equal(t, 1.5, got.Usage1d)
	require.Equal(t, 11.5, got.Usage7d)
	require.Equal(t, today0005.Unix(), got.Window5h)
	require.Equal(t, todayMidnight.Unix(), got.Window1d)
	require.Equal(t, yesterdayMidnight.Unix(), got.Window7d)
}

// TestBalanceFillOwnership forces old publishers to finish after wallet mutations.
func TestBalanceFillOwnership(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	cache := NewBillingCache(client)
	ctx := t.Context()
	const user = 7
	for _, action := range []string{"debit", "invalidate", "newer", "prime", "expired"} {
		t.Run(action, func(t *testing.T) {
			require.NoError(t, cache.InvalidateUserBalance(ctx, user))
			old, err := cache.BeginBalanceFill(ctx, user)
			require.NoError(t, err)
			switch action {
			case "debit":
				require.NoError(t, cache.ReconcileUserBalance(ctx, user, 10, 2))
			case "invalidate":
				require.NoError(t, cache.InvalidateUserBalance(ctx, user))
			case "newer":
				latest, err := cache.BeginBalanceFill(ctx, user)
				require.NoError(t, err)
				require.NoError(t, old(ctx, 10))
				require.NoError(t, latest(ctx, 2))
			case "prime":
				require.NoError(t, cache.SetUserBalance(ctx, user, 10))
				require.NoError(t, cache.ReconcileUserBalance(ctx, user, 10, 2))
			case "expired":
				server.FastForward(time.Minute)
			}
			require.NoError(t, old(ctx, 10))
			balance, err := cache.GetUserBalance(ctx, user)
			if action == "newer" || action == "prime" {
				require.NoError(t, err)
				require.Equal(t, 2., balance)
			} else {
				require.ErrorIs(t, err, redis.Nil)
			}
		})
	}
}

// TestWalletCommitRecognizesFreshRefill covers a miss reading PostgreSQL
// after commit but publishing before the settlement callback arrives.
func TestWalletCommitRecognizesFreshRefill(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	cache := NewBillingCache(client)
	ctx := t.Context()
	fill, err := cache.BeginBalanceFill(ctx, 7)
	require.NoError(t, err)
	require.NoError(t, fill(ctx, 2))
	require.NoError(t, cache.ReconcileUserBalance(ctx, 7, 10, 2))
	balance, err := cache.GetUserBalance(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, 2., balance)
	require.NoError(t, cache.ReconcileUserBalance(ctx, 7, 16, 8))
	_, err = cache.GetUserBalance(ctx, 7)
	require.ErrorIs(t, err, redis.Nil)
}
