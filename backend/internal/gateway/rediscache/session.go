package rediscache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
)

// session.go stores gateway session state in Redis and arbitrates
// response-window ownership.
// Gateway session keys coordinate response-window owners, deferred video
// billing, and transcript blocks through one Redis client. Atomic scripts
// replace or compare an owner before changing its window.
//
// Transcript blocking publishes bounded exact-key batches before a coarse
// scope marker, so a fresh marker does not advertise work that has not
// completed. Earlier successful batches survive a later error. Billing claim
// deletion uses its key alone, leaving persistent settlement deduplication to
// the billing layer.

const (
	// Response-window prefix partitions stored controller state; callers supply
	// the group/session identity used inside that namespace.
	openAIResponsesSessionWindowPrefix = "openai_responses_session_window:" // response-window owner key namespace

	// Video snapshot and claim prefixes keep creation-time billing evidence
	// separate from a temporary claimant marker, which guards polling while
	// persistent settlement remains independently deduplicated.
	grokVideoPendingBillingPrefix = "grok_video_pending:" // video billing snapshot key namespace
	grokVideoBilledPrefix         = "grok_video_billed:"  // video temporary claimant key namespace

	// Transcript blocks separate exact content keys from a coarse scope marker,
	// and command width bounds each write transaction or lookup batch over those
	// exact keys.
	cyberSessionBlockPrefix         = "cyber_session_block:" // exact transcript block key namespace
	cyberSessionScopePrefix         = "cyber_session_scope:" // coarse transcript scope key namespace
	cyberSessionRedisCommandMaxKeys = 128                    // maximum exact keys per Redis batch
)

var (
	// These response-window scripts replace an owner and return its predecessor,
	// or compare the stored owner before changing expiry or removing that same
	// session window.
	claimOpenAIResponsesSessionWindowScript = redis.NewScript(`
local previous = redis.call('GET', KEYS[1])
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
return previous
`)

	compareAndRefreshOpenAIResponsesSessionWindowScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if current == false or current ~= ARGV[1] then
  return 0
end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1
`)

	compareAndDeleteOpenAIResponsesSessionWindowScript = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if current == false or current ~= ARGV[1] then
  return 0
end
redis.call('DEL', KEYS[1])
return 1
`)

	// These assertions keep the combined adapter discoverable through
	// response-window, video, and transcript-block interfaces consumed by the
	// gateway's independent session components.
	_ session.OpenAIWSSessionPreemptionCache = (*gatewayCache)(nil)
	_ session.GrokVideoBillingCache          = (*gatewayCache)(nil)
	_ session.CyberSessionBlockStore         = (*gatewayCache)(nil)
)

// gatewayCache combines scheduler sticky bindings with gateway protocol state
// on Redis.
type gatewayCache struct {
	*schedulerredis.StickyCache               // inherited scheduler sticky binding operations
	rdb                         *redis.Client // shared application Redis command client
}

// NewGatewayCache binds the supplied client to sticky and protocol session
// operations. Callers provide a usable client for direct transcript methods;
// guarded response-window and video methods report unavailable when the client
// is nil.
func NewGatewayCache(rdb *redis.Client) session.GatewayCache {
	return &gatewayCache{rdb: rdb, StickyCache: schedulerredis.NewStickyCache(rdb)}
}

// buildOpenAIResponsesSessionWindowKey combines the raw session hash with its
// numeric group namespace.
func buildOpenAIResponsesSessionWindowKey(groupID int64, sessionHash string) string {
	return fmt.Sprintf("%s%d:%s", openAIResponsesSessionWindowPrefix, groupID, sessionHash)
}

// ClaimOpenAIResponsesSessionWindow replaces the opaque owner and returns its
// predecessor from one atomic script. It rejects blank hashes, empty owner
// bytes, unavailable cache and nonpositive TTL; the key retains the supplied
// hash spelling.
//
// The previous value can arrive as Redis nil, string, or bytes, which are
// normalized into an independent byte result before callers decode ownership.
// Unknown result types are errors. TTL is truncated to whole milliseconds, so
// a positive duration below one millisecond gives Redis an invalid zero PX
// lifetime; callers choose at least one millisecond when establishing a
// window.
func (c *gatewayCache) ClaimOpenAIResponsesSessionWindow(ctx context.Context, groupID int64, sessionHash string, owner []byte, ttl time.Duration) ([]byte, error) {
	if c == nil || c.rdb == nil {
		return nil, errors.New("gateway cache unavailable")
	}
	if len(owner) == 0 || strings.TrimSpace(sessionHash) == "" || ttl <= 0 {
		return nil, errors.New("invalid OpenAI Responses session-window claim")
	}
	// Replace ownership and capture the predecessor in the same script, so
	// competing preemption callers do not read another owner between separate GET
	// and SET commands.
	result, err := claimOpenAIResponsesSessionWindowScript.Run(
		ctx,
		c.rdb,
		[]string{buildOpenAIResponsesSessionWindowKey(groupID, sessionHash)},
		owner,
		// Redis PX requires integral positive milliseconds for a new window.
		ttl.Milliseconds(),
	).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	switch value := result.(type) {
	case nil:
		return nil, nil
	case string:
		return []byte(value), nil
	case []byte:
		return append([]byte(nil), value...), nil
	default:
		return nil, fmt.Errorf("unexpected OpenAI Responses session-window claim result %T", result)
	}
}

// CompareAndRefreshOpenAIResponsesSessionWindow refreshes expiry only when the
// stored opaque owner equals expected. Inputs require nonblank hash, nonempty
// owner and positive TTL; whole-millisecond truncation means a submillisecond
// duration expires the matching key immediately.
func (c *gatewayCache) CompareAndRefreshOpenAIResponsesSessionWindow(ctx context.Context, groupID int64, sessionHash string, expected []byte, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("gateway cache unavailable")
	}
	if len(expected) == 0 || strings.TrimSpace(sessionHash) == "" || ttl <= 0 {
		return false, errors.New("invalid OpenAI Responses session-window refresh")
	}
	// Compare the expected owner inside Redis before changing expiry; a stale
	// controller refresh must not extend a window already replaced by another
	// opaque owner.
	n, err := compareAndRefreshOpenAIResponsesSessionWindowScript.Run(
		ctx,
		c.rdb,
		[]string{buildOpenAIResponsesSessionWindowKey(groupID, sessionHash)},
		expected,
		// Zero whole milliseconds expires the matched owner window immediately.
		ttl.Milliseconds(),
	).Int()
	return n == 1, err
}

// CompareAndDeleteOpenAIResponsesSessionWindow removes the raw group/session
// key only when its stored owner equals expected. Empty owner bytes or blank
// hash are rejected; a missing or replaced owner returns false without
// deleting another claim.
func (c *gatewayCache) CompareAndDeleteOpenAIResponsesSessionWindow(ctx context.Context, groupID int64, sessionHash string, expected []byte) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("gateway cache unavailable")
	}
	if len(expected) == 0 || strings.TrimSpace(sessionHash) == "" {
		return false, errors.New("invalid OpenAI Responses session-window delete")
	}
	// Compare ownership before deletion inside the same script, keeping a stale
	// cleanup call from deleting the session window now held by a replacement
	// owner.
	n, err := compareAndDeleteOpenAIResponsesSessionWindowScript.Run(
		ctx,
		c.rdb,
		[]string{buildOpenAIResponsesSessionWindowKey(groupID, sessionHash)},
		expected,
	).Int()
	return n == 1, err
}

// SetGrokVideoPendingBilling stores nonempty serialized creation evidence
// under a trimmed video key. Blank keys or payloads are rejected, and
// nonpositive TTL selects twenty-four hours for later status polling.
func (c *gatewayCache) SetGrokVideoPendingBilling(ctx context.Context, key string, payload []byte, ttl time.Duration) error {
	if c == nil || c.rdb == nil {
		return errors.New("gateway cache unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" || len(payload) == 0 {
		return errors.New("invalid grok video pending billing payload")
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return c.rdb.Set(ctx, grokVideoPendingBillingPrefix+key, payload, ttl).Err()
}

// GetGrokVideoPendingBilling returns bytes from the trimmed video snapshot key
// or nil on a Redis miss. Unavailable cache and blank keys are errors, and
// other command errors remain available to the caller.
func (c *gatewayCache) GetGrokVideoPendingBilling(ctx context.Context, key string) ([]byte, error) {
	if c == nil || c.rdb == nil {
		return nil, errors.New("gateway cache unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("invalid grok video pending billing key")
	}
	payload, err := c.rdb.Get(ctx, grokVideoPendingBillingPrefix+key).Bytes()
	// Return a missing creation snapshot as nil for the polling caller to
	// interpret; other Redis failures remain errors rather than being treated as
	// absent billing evidence.
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return payload, err
}

// ClaimGrokVideoBilled uses SET NX to insert a claim under a trimmed video key
// when absent. Nonpositive TTL selects forty-eight hours; false denotes an
// existing claim, while expiry or release permits another claimant later.
func (c *gatewayCache) ClaimGrokVideoBilled(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil {
		return false, errors.New("gateway cache unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return false, errors.New("invalid grok video billed key")
	}
	if ttl <= 0 {
		ttl = 48 * time.Hour
	}
	// Use an expiring absence claim to choose the current poller; this temporary
	// key can be reclaimed later and does not replace persistent settlement
	// idempotency.
	return c.rdb.SetNX(ctx, grokVideoBilledPrefix+key, "1", ttl).Result()
}

// ReleaseGrokVideoBilled deletes the trimmed video claim key after a failed
// settlement attempt. It compares no claimant token, so callers keep
// failed-claim release associated with their own polling operation and retain
// persistent billing deduplication separately.
func (c *gatewayCache) ReleaseGrokVideoBilled(ctx context.Context, key string) error {
	if c == nil || c.rdb == nil {
		return errors.New("gateway cache unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("invalid grok video billed key")
	}
	// Remove the failed billing marker by key alone so a later poll can retry;
	// this operation has no stored claimant token to distinguish another owner.
	return c.rdb.Del(ctx, grokVideoBilledPrefix+key).Err()
}

// SetCyberSessionBlocked writes nonempty exact keys in bounded transactions
// before publishing a nonempty coarse scope. It requires a usable Redis
// adapter; an empty input list returns successfully without publishing scope.
//
// Each batch completes before another begins, and an error stops later work
// while retaining any earlier writes. The new scope marker is attempted after
// all accepted exact keys succeed; a nonempty list containing only empty
// entries can still publish it. Existing scope markers are not cleared on
// failure, and these separate transactions supply no rollback across the
// complete input list.
func (c *gatewayCache) SetCyberSessionBlocked(ctx context.Context, scopeKey string, keys []string, ttl time.Duration) error {
	if len(keys) == 0 {
		return nil
	}
	exactKeys := make([]string, 0, cyberSessionRedisCommandMaxKeys)
	flush := func() error {
		if len(exactKeys) == 0 {
			return nil
		}
		// Commit a bounded exact-key batch before publishing coarse scope. Later
		// batch failure leaves this successful batch stored, with no cross-batch
		// rollback or fresh scope publication.
		pipe := c.rdb.TxPipeline()
		for _, key := range exactKeys {
			pipe.Set(ctx, cyberSessionBlockPrefix+key, "1", ttl)
		}
		_, err := pipe.Exec(ctx)
		exactKeys = exactKeys[:0]
		return err
	}
	for _, key := range keys {
		if key != "" {
			exactKeys = append(exactKeys, key)
			if len(exactKeys) == cyberSessionRedisCommandMaxKeys {
				if err := flush(); err != nil {
					return err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	// Publish coarse activity after every accepted exact batch completes, because
	// session lookup consults that marker before deriving and checking its
	// transcript-specific block keys.
	if scopeKey != "" {
		return c.rdb.Set(ctx, cyberSessionScopePrefix+scopeKey, "1", ttl).Err()
	}
	return nil
}

// IsCyberSessionScopeActive reports whether the exact supplied coarse-scope
// key exists in Redis. It requires a usable adapter and returns command errors
// directly; stored value content does not affect the existence result.
func (c *gatewayCache) IsCyberSessionScopeActive(ctx context.Context, scopeKey string) (bool, error) {
	n, err := c.rdb.Exists(ctx, cyberSessionScopePrefix+scopeKey).Result()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// FindCyberSessionBlocked reads bounded key batches in caller order and
// returns the first entry with a nonnil stored value. Empty input or no match
// returns an empty string; keys are used as supplied and read errors
// propagate.
func (c *gatewayCache) FindCyberSessionBlocked(ctx context.Context, keys []string) (string, error) {
	if len(keys) == 0 {
		return "", nil
	}
	// Bound each Redis lookup while retaining caller ordering; stop at the first
	// matched batch so later candidate hashes need no command once a block is
	// found.
	for start := 0; start < len(keys); start += cyberSessionRedisCommandMaxKeys {
		end := min(start+cyberSessionRedisCommandMaxKeys, len(keys))
		redisKeys := make([]string, end-start)
		for i, key := range keys[start:end] {
			redisKeys[i] = cyberSessionBlockPrefix + key
		}
		values, err := c.rdb.MGet(ctx, redisKeys...).Result()
		if err != nil {
			return "", err
		}
		for i, value := range values {
			if value != nil {
				return keys[start+i], nil
			}
		}
	}
	return "", nil
}
