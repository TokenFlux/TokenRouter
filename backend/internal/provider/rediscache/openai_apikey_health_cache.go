package rediscache

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// openai_apikey_health_cache.go counts OpenAI API key failures in Redis.
// Failures use a rolling window measured by Redis time: each insertion carries
// a sequence suffix so failures in one millisecond remain distinct, and
// reaching the threshold removes both the window and its sequence key.

// openAIAPIKeyHealthFailurePrefix separates rolling OpenAI API Key failure
// counters from other provider Redis namespaces.
const openAIAPIKeyHealthFailurePrefix = "openai_apikey_health:"

// openAIAPIKeyHealthFailureScript counts unique failures at Redis server time,
// removes expired scores, and clears window and sequence when their
// threshold trips.
var openAIAPIKeyHealthFailureScript = redis.NewScript(`
	local key = KEYS[1]
	local sequence_key = key .. ':sequence'
	local now = redis.call('TIME')
	local now_ms = (tonumber(now[1]) * 1000) + math.floor(tonumber(now[2]) / 1000)
	local window_ms = tonumber(ARGV[1]) * 60 * 1000
	local threshold = tonumber(ARGV[2])
	local sequence = redis.call('INCR', sequence_key)

	redis.call('ZREMRANGEBYSCORE', key, '-inf', now_ms - window_ms)
	redis.call('ZADD', key, now_ms, tostring(now_ms) .. ':' .. tostring(sequence))
	local count = redis.call('ZCARD', key)
	local ttl = math.max(60, (tonumber(ARGV[1]) + 1) * 60)
	redis.call('EXPIRE', key, ttl)
	redis.call('EXPIRE', sequence_key, ttl)
	if count >= threshold then
		redis.call('DEL', key, sequence_key)
		return {count, 1}
	end
	return {count, 0}
`)

// openAIAPIKeyHealthCache holds the Redis client for rolling API Key health
// observations.
type openAIAPIKeyHealthCache struct {
	// rdb stays caller-owned and usable through all synchronous operations;
	// application lifecycle closes the connection after provider health work
	// has finished.
	rdb *redis.Client
}

// NewOpenAIAPIKeyHealthCache retains a caller-owned Redis client for rolling
// OpenAI API Key failure observations.
func NewOpenAIAPIKeyHealthCache(rdb *redis.Client) provider.OpenAIAPIKeyHealthCache {
	return &openAIAPIKeyHealthCache{rdb: rdb}
}

// openAIAPIKeyHealthKey returns the rolling-failure key with a provider-ID
// hash tag. The Lua script appends its sequence suffix to that key, keeping
// both names in the same Redis Cluster slot.
func (c *openAIAPIKeyHealthCache) openAIAPIKeyHealthKey(providerID int64) string {
	// Derive the sequence key under the same hash tag as the rolling window,
	// keeping the two-key Lua state eligible for one Redis Cluster slot.
	return fmt.Sprintf("%s{%d}:failures", openAIAPIKeyHealthFailurePrefix, providerID)
}

// RecordOpenAIAPIKeyHealthFailure records one event in a Redis-time rolling
// window and returns its count and threshold result. Window minutes and
// threshold are clamped to at least one before the script runs.
//
// The script removes scores through the window's lower cutoff, then adds a
// unique timestamp/sequence member so simultaneous failures remain countable.
// Both keys receive a lifetime beyond the configured window, and reaching
// threshold clears both before returning the trip flag. Unexpected result
// count or types are errors, leaving the caller to account for a script that
// may already have changed Redis.
func (c *openAIAPIKeyHealthCache) RecordOpenAIAPIKeyHealthFailure(ctx context.Context, providerID int64, windowMinutes, threshold int) (int64, bool, error) {
	if windowMinutes < 1 {
		windowMinutes = 1
	}
	if threshold < 1 {
		threshold = 1
	}
	// Use Redis time and sequence allocation in one invocation so simultaneous
	// callers share the same window cutoff and retain distinct failure members.
	result, err := openAIAPIKeyHealthFailureScript.Run(ctx, c.rdb, []string{c.openAIAPIKeyHealthKey(providerID)}, windowMinutes, threshold).Slice()
	if err != nil {
		return 0, false, fmt.Errorf("record OpenAI API key health failure: %w", err)
	}
	if len(result) != 2 {
		return 0, false, fmt.Errorf("record OpenAI API key health failure: unexpected result length %d", len(result))
	}
	count, countOK := result[0].(int64)
	tripped, trippedOK := result[1].(int64)
	if !countOK || !trippedOK {
		return 0, false, fmt.Errorf("record OpenAI API key health failure: unexpected result types %T/%T", result[0], result[1])
	}
	return count, tripped == 1, nil
}
