package rediscache

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
)

// billing.go caches user balances and API-key spending windows in Redis.
// Balance and API Key spending caches receive post-settlement amount updates
// while PostgreSQL remains the fund record. Missing keys stay absent during
// Lua updates, allowing later reads to rebuild their snapshots. Balance
// entries use subtractive expiry jitter, and every successful reconciliation
// uses the same expiration policy.
//
// The spending hash stores amounts and Unix-second starts for three windows.
// Lua receives caller-supplied calendar anchors from billing so missing or
// expired starts reset to the same cost and aligned timestamps used by
// PostgreSQL (now for five-hour, calendar midnight for one-day and seven-day).
// These cache updates are calculated and written in one Lua execution, while
// initial hash writes pipeline the value and expiry commands separately.

const (
	// Billing key prefixes separate user balance strings from API Key spending
	// hashes so each snapshot can expire or invalidate by its own identity.
	billingBalanceKeyPrefix   = "billing:balance:"
	billingRateLimitKeyPrefix = "apikey:rate:"
	// billingCacheTTL and billingCacheJitter define subtractive balance
	// expiration spreading for both direct writes and Lua updates.
	billingCacheTTL    = 5 * time.Minute
	billingCacheJitter = 30 * time.Second
	// rateLimitCacheTTL retains spending hashes for the longest cached window,
	// seven days. Each hash snapshot or successful usage update refreshes that
	// lease.
	rateLimitCacheTTL = billing.RateLimitWindow7d // 7 days matches the longest window

	// Hash field names pair usage amounts with Unix-second starts for the three
	// spending windows, shared by snapshot encoding and Lua mutation.
	rateLimitFieldUsage5h  = "usage_5h"
	rateLimitFieldUsage1d  = "usage_1d"
	rateLimitFieldUsage7d  = "usage_7d"
	rateLimitFieldWindow5h = "window_5h"
	rateLimitFieldWindow1d = "window_1d"
	rateLimitFieldWindow7d = "window_7d"
)

var (
	// Publishing consumes the reservation and never overwrites another fill.
	publishBalanceScript = redis.NewScript(`
		if redis.call('GET', KEYS[2]) ~= ARGV[1] then return 0 end
		redis.call('DEL', KEYS[2])
		redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3], 'NX')
		return 1
	`)

	// A database reader can have observed the committed balance before
	// this callback. Never subtract a charge twice or replay a stale value.
	reconcileBalanceScript = redis.NewScript(`
		redis.call('DEL', KEYS[2])
		local current = redis.call('GET', KEYS[1])
		if not current then return 0 end
		if tonumber(current) == tonumber(ARGV[2]) then return 0 end
		if tonumber(current) ~= tonumber(ARGV[1]) then
			return redis.call('DEL', KEYS[1])
		end
		redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
		return 1
	`)

	// updateRateLimitUsageScript updates existing hash windows from cost, TTL,
	// observation Unix seconds, window durations, and aligned replacement anchor
	// timestamps. Zero or expired starts reset to cost and the supplied anchor;
	// active windows add cost, and the hash expiry is refreshed.
	//
	// Its eight arguments are cost, TTL seconds, now Unix seconds, the three
	// window durations in seconds, dayStart Unix seconds, and weekStart Unix
	// seconds. Missing hashes stay absent.
	updateRateLimitUsageScript = redis.NewScript(`
		local exists = redis.call('EXISTS', KEYS[1])
		if exists == 0 then
			return 0
		end
		local cost = tonumber(ARGV[1])
		local now = tonumber(ARGV[3])
		local win5h = tonumber(ARGV[4])
		local win1d = tonumber(ARGV[5])
		local win7d = tonumber(ARGV[6])
		local day_start = tonumber(ARGV[7])
		local week_start = tonumber(ARGV[8])

		-- Helper: check if window is expired and update usage + window accordingly.
		-- Returns nothing, modifies the hash in-place.
		local function update_window(usage_field, window_field, window_duration, new_start)
			local w = tonumber(redis.call('HGET', KEYS[1], window_field) or 0)
			if w == 0 or (now - w) >= window_duration then
				-- Window expired or never started: reset usage to cost, start new window
				redis.call('HSET', KEYS[1], usage_field, tostring(cost))
				redis.call('HSET', KEYS[1], window_field, tostring(new_start))
			else
				-- Window still valid: accumulate
				redis.call('HINCRBYFLOAT', KEYS[1], usage_field, cost)
			end
		end

		update_window('usage_5h', 'window_5h', win5h, now)
		update_window('usage_1d', 'window_1d', win1d, day_start)
		update_window('usage_7d', 'window_7d', win7d, week_start)
		redis.call('EXPIRE', KEYS[1], ARGV[2])
		return 1
	`)
)

// Cache stores billing balance and API Key spending snapshots in a
// caller-owned Redis client.
type Cache struct {
	// rdb is retained from the caller and supplies every cache command. The
	// owning application keeps it open and closes it after cache consumers stop.
	rdb *redis.Client // shared billing Redis client
}

// jitteredTTL returns five minutes minus a random duration in [0, thirty
// seconds). Nonpositive configured jitter would return the base lifetime;
// normal values therefore stay above four minutes thirty seconds and at most
// five minutes.
func jitteredTTL() time.Duration {
	// Subtract the sampled duration to spread reloads while keeping every
	// returned lifetime at or below the configured balance-cache base.
	if billingCacheJitter <= 0 {
		return billingCacheTTL
	}
	jitter := time.Duration(mathrand.IntN(int(billingCacheJitter)))
	return billingCacheTTL - jitter
}

// billingBalanceKey returns the balance namespace plus the supplied decimal
// user ID.
func billingBalanceKey(userID int64) string {
	return fmt.Sprintf("%s%d", billingBalanceKeyPrefix, userID)
}

// billingRateLimitKey returns the spending namespace plus the supplied decimal
// API Key ID.
func billingRateLimitKey(keyID int64) string {
	return fmt.Sprintf("%s%d", billingRateLimitKeyPrefix, keyID)
}

// NewBillingCache binds a caller-owned Redis client without reading or warming
// snapshots. Methods require a usable client and operation context; missing
// keys are handled by each balance or spending method's own result rule.
func NewBillingCache(rdb *redis.Client) *Cache {
	return &Cache{rdb: rdb}
}

// GetUserBalance returns the decoded numeric balance or its Redis/parse error.
// A missing entry returns redis.Nil, allowing eligibility to reload persisted
// funds; this read does not refresh the stored expiry.
func (c *Cache) GetUserBalance(ctx context.Context, userID int64) (float64, error) {
	key := billingBalanceKey(userID)
	val, err := c.rdb.Get(ctx, key).Result()
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(val, 64)
}

// BeginBalanceFill reserves a short-lived publication token for a coalesced
// miss. Only a miss pays for this extra command. Expired tokens fail closed.
func (c *Cache) BeginBalanceFill(ctx context.Context, userID int64) (billing.BalanceFill, error) {
	key := billingBalanceKey(userID)
	token := rand.Text()
	if err := c.rdb.Set(ctx, key+":fill", token, 10*time.Second).Err(); err != nil {
		return nil, err
	}
	return func(ctx context.Context, amount float64) error {
		return publishBalanceScript.Run(ctx, c.rdb, []string{key, key + ":fill"}, token, amount, jitteredTTL().Milliseconds()).Err()
	}, nil
}

// SetUserBalance primes the cache and revokes older pending fills.
func (c *Cache) SetUserBalance(ctx context.Context, userID int64, balance float64) error {
	key := billingBalanceKey(userID)
	_, err := c.rdb.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Del(ctx, key+":fill")
		pipe.Set(ctx, key, balance, jitteredTTL())
		return nil
	})
	return err
}

// ReconcileUserBalance publishes a committed wallet change and revokes
// any outstanding fill in one Redis operation. Missing keys stay absent.
func (c *Cache) ReconcileUserBalance(ctx context.Context, userID int64, before, after float64) error {
	key := billingBalanceKey(userID)
	return reconcileBalanceScript.Run(ctx, c.rdb, []string{key, key + ":fill"}, before, after, jitteredTTL().Milliseconds()).Err()
}

// InvalidateUserBalance deletes the user balance snapshot through the supplied
// context. Missing keys succeed, while Redis errors return; the next
// eligibility lookup can then rebuild the amount from persistence.
func (c *Cache) InvalidateUserBalance(ctx context.Context, userID int64) error {
	key := billingBalanceKey(userID)
	// Delete the cached amount so a later Redis miss can drive eligibility back
	// to persistent user fund data for its next balance observation.
	return c.rdb.Del(ctx, key, key+":fill").Err()
}

// GetAPIKeyRateLimit reads USD usage and Unix-second window starts from the
// key hash. An empty hash yields redis.Nil; missing fields retain zero, and
// parsed values are kept even when decoding reports an error. Eligibility
// converts positive starts to times and evaluates window expiry and usage
// ceilings; that path adds no check that usage is finite or nonnegative.
func (c *Cache) GetAPIKeyRateLimit(ctx context.Context, keyID int64) (*billing.APIKeyRateLimitCacheData, error) {
	key := billingRateLimitKey(keyID)
	result, err := c.rdb.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, redis.Nil
	}
	data := &billing.APIKeyRateLimitCacheData{}
	// Syntax errors supply zero. Range errors retain signed integer limits or
	// float infinities, and accepted NaN/Inf usage text also reaches eligibility
	// unchanged.
	if v, ok := result[rateLimitFieldUsage5h]; ok {
		data.Usage5h, _ = strconv.ParseFloat(v, 64)
	}
	if v, ok := result[rateLimitFieldUsage1d]; ok {
		data.Usage1d, _ = strconv.ParseFloat(v, 64)
	}
	if v, ok := result[rateLimitFieldUsage7d]; ok {
		data.Usage7d, _ = strconv.ParseFloat(v, 64)
	}
	if v, ok := result[rateLimitFieldWindow5h]; ok {
		data.Window5h, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := result[rateLimitFieldWindow1d]; ok {
		data.Window1d, _ = strconv.ParseInt(v, 10, 64)
	}
	if v, ok := result[rateLimitFieldWindow7d]; ok {
		data.Window7d, _ = strconv.ParseInt(v, 10, 64)
	}
	return data, nil
}

// SetAPIKeyRateLimit writes a non-nil spending snapshot and its seven-day
// expiry through a pipeline. Nil input leaves the stored key unchanged and
// succeeds. HSET and EXPIRE are separate commands, so an error does not
// establish that neither operation occurred.
func (c *Cache) SetAPIKeyRateLimit(ctx context.Context, keyID int64, data *billing.APIKeyRateLimitCacheData) error {
	if data == nil {
		return nil
	}
	key := billingRateLimitKey(keyID)
	fields := map[string]any{
		rateLimitFieldUsage5h:  data.Usage5h,
		rateLimitFieldUsage1d:  data.Usage1d,
		rateLimitFieldUsage7d:  data.Usage7d,
		rateLimitFieldWindow5h: data.Window5h,
		rateLimitFieldWindow1d: data.Window1d,
		rateLimitFieldWindow7d: data.Window7d,
	}
	// Queue snapshot fields before expiry for one pipeline send; the commands are
	// not a Redis transaction and may leave partial effects after failure.
	pipe := c.rdb.Pipeline()
	pipe.HSet(ctx, key, fields)
	pipe.Expire(ctx, key, rateLimitCacheTTL)
	_, err := pipe.Exec(ctx)
	return err
}

// UpdateAPIKeyRateLimitUsage updates three spending windows using the current
// time and process-local calendar anchors in one Lua execution. A missing hash
// remains absent, redis.Nil is suppressed, and other errors are logged and
// returned.
func (c *Cache) UpdateAPIKeyRateLimitUsage(ctx context.Context, keyID int64, cost float64) error {
	return c.UpdateAPIKeyRateLimitUsageAt(ctx, keyID, cost, billing.APIKeyRateLimitAnchors(time.Now(), timezone.NewCalendar(time.Local)))
}

// UpdateAPIKeyRateLimitUsageAt updates three spending windows using the
// supplied billing window anchors in one Lua execution. Zero or elapsed starts
// reset that window to cost and record the corresponding anchor (Now for 5h,
// DayStart for 1d, WeekStart for 7d); active windows add to previous usage.
func (c *Cache) UpdateAPIKeyRateLimitUsageAt(ctx context.Context, keyID int64, cost float64, anchors billing.APIKeyRateLimitWindowAnchors) error {
	key := billingRateLimitKey(keyID)
	// The script stores seconds so observation, durations, and aligned anchors
	// all share the same unit for missing/elapsed start decisions.
	_, err := updateRateLimitUsageScript.Run(ctx, c.rdb, []string{key},
		cost,
		int(rateLimitCacheTTL.Seconds()),
		anchors.Now.Unix(),
		int(billing.RateLimitWindow5h.Seconds()),
		int(billing.RateLimitWindow1d.Seconds()),
		int(billing.RateLimitWindow7d.Seconds()),
		anchors.DayStart.Unix(),
		anchors.WeekStart.Unix(),
	).Result()
	// Missing-hash results leave refill responsibility with eligibility; report
	// other command failures because this spending-cache update may not have completed.
	if err != nil && !errors.Is(err, redis.Nil) {
		logging.LegacyPrintf("cache.billing", "Warning: update rate limit usage cache failed for api key %d: %v", keyID, err)
		return err
	}
	return nil
}

// InvalidateAPIKeyRateLimit deletes the key spending snapshot through the
// supplied context. Missing hashes succeed, while Redis errors return; a later
// eligibility lookup can refill amounts and window starts from persistence.
func (c *Cache) InvalidateAPIKeyRateLimit(ctx context.Context, keyID int64) error {
	key := billingRateLimitKey(keyID)
	// Delete cached spending fields so a later Redis miss lets eligibility refill
	// usage and window starts from its database source.
	return c.rdb.Del(ctx, key).Err()
}
