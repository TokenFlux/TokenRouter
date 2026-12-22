package rediscache

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

const (
	// cost_hold.go stores short-lived per-request cost holds in Redis hashes to
	// bound concurrent spending against user balances and subscription quotas.
	// Each bucket key maps active request IDs to encoded amount-and-expiry strings,
	// keeping concurrent entries bounded by user concurrency so one Lua script can
	// prune expired holds, replace a retried request's previous estimate, and check
	// the remaining ceiling atomically. One shared scheduler renews long-lived operations.
	//
	// Reserve supports both all-or-nothing holds for a single funding bucket and
	// partial holds for auto-mode subscription spillover into wallet balance. When
	// partial reservation cannot secure any positive amount, the script deletes any
	// stale hold for that request ID so failover retries leave no orphan estimate.

	// costHoldKeyPrefix isolates in-flight cost hold hashes from cached balances
	// and API Key rolling-window counters in Redis.
	costHoldKeyPrefix = "billing:cost_hold:"

	// costHoldMinTTLSeconds ensures every newly stored hold hash receives a
	// positive key expiration even if a caller passes a sub-second duration.
	costHoldMinTTLSeconds = 1

	// reserveCostHoldScript atomically prunes expired request entries, sums active
	// holds excluding the current request ID, and reserves either the full amount
	// or the available remainder when partial mode is enabled.
	//
	// KEYS[1]: bucket hash key.
	// ARGV[1]: request ID field name.
	// ARGV[2]: requested hold amount (positive decimal string).
	// ARGV[3]: available ceiling including any allowed tolerance.
	// ARGV[4]: current Unix timestamp in seconds.
	// ARGV[5]: hold TTL in whole seconds.
	// ARGV[6]: "1" for partial, "0" for all-or-nothing, "inspect" for a read-only sum.
	reserveCostHoldLua = `
		local entries = redis.call('HGETALL', KEYS[1])
		local req_id = ARGV[1]
		local req_amt = tonumber(ARGV[2])
		local limit = tonumber(ARGV[3])
		local now = tonumber(ARGV[4])
		local ttl = tonumber(ARGV[5])
		local inspect = ARGV[6] == 'inspect'
		local allow_partial = tonumber(ARGV[6])
		local eps = 1e-9

		local held = 0
		for i = 1, #entries, 2 do
			local id = entries[i]
			local raw = entries[i + 1]
			local sep = string.find(raw, ':', 1, true)
			local amt = tonumber(sep and string.sub(raw, 1, sep - 1) or '0') or 0
			local exp = tonumber(string.match(raw, '^[^:]+:(%d+)')) or 0
			if exp <= now then
				if not inspect then redis.call('HDEL', KEYS[1], id) end
			elseif id ~= req_id then
				held = held + amt
			end
		end

		if inspect then return string.format('%.8f', held) end
		local remaining = limit - held
		if remaining < 0 then
			remaining = 0
		end

		local reserved = req_amt
		if allow_partial == 1 then
			if remaining < req_amt then
				reserved = remaining
			end
			if reserved <= eps then
				redis.call('HDEL', KEYS[1], req_id)
				return {0, '0', string.format('%.8f', held)}
			end
		else
			if held + req_amt > limit + eps then
				return {0, '0', string.format('%.8f', held)}
			end
		end

		local encoded = string.format('%.8f:%d:%s', reserved, now + ttl, ARGV[7])
		redis.call('HSET', KEYS[1], req_id, encoded)
		if redis.call('TTL', KEYS[1]) < ttl then redis.call('EXPIRE', KEYS[1], ttl) end
		return {1, string.format('%.8f', reserved), string.format('%.8f', held)}
	`

	// updateOwnedHoldScript ignores obsolete attempts, including a late cleanup
	// for the same request ID. Renewal never creates a missing reservation.
	updateOwnedHoldScript = `
local raw = redis.call('HGET',KEYS[1],ARGV[1])
if not raw then return 0 end
local amount, expiry, owner = string.match(raw, '^([^:]+):(%d+):(.+)$')
if owner ~= ARGV[2] then return 0 end
if ARGV[3] == 'release' then return redis.call('HDEL',KEYS[1],ARGV[1]) end
local now = tonumber(ARGV[3])
if tonumber(expiry) <= now then return 0 end
local ttl = tonumber(ARGV[4])
redis.call('HSET',KEYS[1],ARGV[1],amount..':'..math.max(tonumber(expiry),now+ttl)..':'..owner)
if redis.call('TTL',KEYS[1]) < ttl then redis.call('EXPIRE',KEYS[1],ttl) end
return 1
`
)

var reserveCostHoldScript = redis.NewScript(reserveCostHoldLua)

// CostHoldStore stores and releases per-request soft holds in Redis hashes.
type CostHoldStore struct {
	rdb *redis.Client // Redis client executing hold scripts
	// now supplies Unix seconds for expiry checks and deadlines. Nil defaults to
	// wall-clock time.Now; tests override it for deterministic expiration checks.
	now func() time.Time
}

// NewCostHoldStore constructs a Redis-backed in-flight cost hold store using
// the supplied Redis client. A nil client causes Reserve and Release to return
// an error rather than panicking.
func NewCostHoldStore(rdb *redis.Client) *CostHoldStore {
	return &CostHoldStore{rdb: rdb, now: time.Now}
}

// Reserve atomically checks active holds in bucket and records amount for
// requestID up to limit. Existing holds for requestID are replaced rather than
// double-counted, supporting idempotent retries and failover re-estimation.
//
// When allowPartial is true, the script reserves min(amount, max(0, limit-held))
// and returns Allowed=false with Reserved=0 when no positive headroom remains,
// deleting any stale entry for requestID. Callers handle Redis errors by
// degrading to stateless checks or surfacing failures according to billing policy.
func (s *CostHoldStore) Reserve(ctx context.Context, bucket, requestID string, amount, limit float64, ttl time.Duration, allowPartial bool) (billing.CostHoldReserveResult, error) {
	if s == nil || s.rdb == nil {
		return billing.CostHoldReserveResult{}, fmt.Errorf("cost hold redis client is nil")
	}
	ttlSeconds := max(int(ttl/time.Second), costHoldMinTTLSeconds)
	partialFlag := 0
	if allowPartial {
		partialFlag = 1
	}

	owner := rand.Text()
	raw, err := reserveCostHoldScript.Run(ctx, s.rdb, []string{costHoldKey(bucket)},
		requestID,
		strconv.FormatFloat(amount, 'f', 8, 64),
		strconv.FormatFloat(limit, 'f', 8, 64),
		s.nowUnix(),
		ttlSeconds,
		partialFlag, owner,
	).Slice()
	if err != nil {
		return billing.CostHoldReserveResult{}, fmt.Errorf("reserve cost hold %s: %w", bucket, err)
	}
	if len(raw) < 3 {
		return billing.CostHoldReserveResult{}, fmt.Errorf("reserve cost hold %s: unexpected reply length %d", bucket, len(raw))
	}

	allowedVal, ok := raw[0].(int64)
	if !ok {
		return billing.CostHoldReserveResult{}, fmt.Errorf("reserve cost hold %s: unexpected allowed type %T", bucket, raw[0])
	}
	reserved, err := parseLuaFloat(raw[1])
	if err != nil {
		return billing.CostHoldReserveResult{}, fmt.Errorf("reserve cost hold %s: parse reserved: %w", bucket, err)
	}
	heldBefore, err := parseLuaFloat(raw[2])
	if err != nil {
		return billing.CostHoldReserveResult{}, fmt.Errorf("reserve cost hold %s: parse held: %w", bucket, err)
	}
	return billing.CostHoldReserveResult{
		Owner:      owner,
		Allowed:    allowedVal == 1,
		Reserved:   reserved,
		HeldBefore: heldBefore,
	}, nil
}

// HeldByOthers counts only active reservations from different request IDs.
// Inspection leaves all entries and the bucket TTL untouched.
func (s *CostHoldStore) HeldByOthers(ctx context.Context, bucket, requestID string) (float64, error) {
	if s == nil || s.rdb == nil {
		return 0, fmt.Errorf("cost hold redis client is nil")
	}
	return reserveCostHoldScript.Run(ctx, s.rdb, []string{costHoldKey(bucket)},
		requestID, 0, 0, s.nowUnix(), 0, "inspect").Float64()
}

// nowUnix uses the same expiry clock for reservations and inspection.
func (s *CostHoldStore) nowUnix() int64 {
	if s.now != nil {
		return s.now().Unix()
	}
	return time.Now().Unix()
}

// Release removes requestID from bucket's hold hash. Missing keys or fields
// succeed without error so callers can invoke release paths idempotently.
func (s *CostHoldStore) Release(ctx context.Context, bucket, requestID string) error {
	if s == nil || s.rdb == nil {
		return fmt.Errorf("cost hold redis client is nil")
	}
	return s.rdb.HDel(ctx, costHoldKey(bucket), requestID).Err()
}

// costHoldKey builds the Redis hash key for a logical cost-hold bucket.
func costHoldKey(bucket string) string {
	return costHoldKeyPrefix + bucket
}

// parseLuaFloat decodes a Lua string or integer return element into float64.
// Unexpected element types return an error so callers fail safely rather than
// treating malformed Redis replies as zero holds.
func parseLuaFloat(value any) (float64, error) {
	switch v := value.(type) {
	case string:
		return strconv.ParseFloat(v, 64)
	case int64:
		return float64(v), nil
	default:
		return 0, fmt.Errorf("unexpected numeric type %T", value)
	}
}

// ReleaseOwned pipelines independent owner checks in one round trip.
// A delayed callback can never remove another attempt's reservation.
func (s *CostHoldStore) ReleaseOwned(ctx context.Context, ids ...billing.HoldIdentity) error {
	release := func(client redis.Scripter, id billing.HoldIdentity) *redis.Cmd {
		return client.Eval(ctx, updateOwnedHoldScript, []string{costHoldKey(id.Bucket)}, id.RequestID, id.Owner, "release")
	}
	if len(ids) == 1 {
		return release(s.rdb, ids[0]).Err()
	}
	_, err := s.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, id := range ids {
			release(pipe, id)
		}
		return nil
	})
	return err
}

// Renew batches independent per-bucket compare-and-extend operations.
func (s *CostHoldStore) Renew(ctx context.Context, ids []billing.HoldIdentity, ttl time.Duration) ([]bool, error) {
	now := s.nowUnix()
	items := make([]*redis.Cmd, len(ids))
	_, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, id := range ids {
			items[i] = p.Eval(ctx, updateOwnedHoldScript, []string{costHoldKey(id.Bucket)}, id.RequestID, id.Owner, now, max(1, int(ttl/time.Second)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ok := make([]bool, len(items))
	for i, c := range items {
		v, err := c.Int()
		if err != nil {
			return nil, err
		}
		ok[i] = v == 1
	}
	return ok, nil
}

// HeldAmounts reads one payer's active Redis pressure outside the SQL transaction.
func (s *CostHoldStore) HeldAmounts(ctx context.Context, buckets []string) ([]float64, error) {
	if s == nil || s.rdb == nil {
		return nil, fmt.Errorf("cost hold Redis client unavailable")
	}
	now := s.nowUnix()
	items := make([]*redis.Cmd, len(buckets))
	_, err := s.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		for i, b := range buckets {
			items[i] = p.Eval(ctx, reserveCostHoldLua, []string{costHoldKey(b)}, "", 0, 0, now, 0, "inspect")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]float64, len(items))
	for i, c := range items {
		v, err := c.Float64()
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}
