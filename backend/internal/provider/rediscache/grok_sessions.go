package rediscache

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// grok_sessions.go stores Grok OAuth session JSON in Redis and coordinates
// cross-process one-time consumption markers for NewGrokSessionStore. Grok
// browser authorization keeps serialized session proof readable in the
// oauth:session:xai namespace after one caller claims its separate consumption
// marker. Data and markers share provider.GrokSessionTTL, session IDs are
// trimmed before key assembly, and Delete removes both keys together so a
// recreated ID can be consumed again.
//
// Consumption claims the marker with SET NX before checking the data key so
// concurrent completions contend on the marker while leaving session JSON
// available to readers. A positive second-resolution TTL sample from the data
// key bounds the marker lifetime, and unavailable or nonpositive TTL reads use
// provider.GrokSessionTTL instead. Missing data triggers best-effort marker
// deletion so an expired flow does not stay permanently marked, whereas an
// existence-check failure leaves the claimed marker in Redis and returns an
// error to prevent duplicate exchange.

// Redis key prefixes separate Grok OAuth session JSON payloads from their
// one-time consumption markers within the xAI authorization namespace.
const (
	grokSessionDataKeyPrefix = "oauth:session:xai:"      // JSON session payload key prefix
	grokSessionUsedKeyPrefix = "oauth:session:xai:used:" // SET NX consumption marker key prefix
)

// errGrokSessionStoreNotConfigured identifies an absent backend or Redis
// client before session data and consumption operations can issue commands.
var errGrokSessionStoreNotConfigured = errors.New("redis session store not configured")

// grokSessionBackend implements provider.GrokSessionBackend over a borrowed
// Redis client in the Grok OAuth namespace.
type grokSessionBackend struct {
	// rdb remains caller-owned; session operations require it to stay open
	// while authorization flows read proof or claim consumption markers.
	rdb *redis.Client
}

// NewGrokSessionStore constructs a provider Grok session store backed by the
// xAI OAuth Redis namespace and provider.GrokSessionTTL. A nil client selects
// the provider core's process-local memory store; a nonnil client is borrowed,
// leaving cleanup Start/Stop and client shutdown to application assembly.
func NewGrokSessionStore(rdb *redis.Client) *provider.GrokSessionStore {
	if rdb == nil {
		return provider.NewGrokSessionStore(nil)
	}
	return provider.NewGrokSessionStore(&grokSessionBackend{rdb: rdb})
}

// Set serializes value as JSON and writes the trimmed ID's Grok session key
// with provider.GrokSessionTTL. Blank IDs return an error, an absent backend
// or Redis client returns errGrokSessionStoreNotConfigured, nil ctx selects
// context.Background, and JSON or Redis failures are returned.
func (b *grokSessionBackend) Set(ctx context.Context, id string, value any) error {
	if b == nil || b.rdb == nil {
		return errGrokSessionStoreNotConfigured
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("session id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return b.rdb.Set(ctx, grokSessionDataKeyPrefix+id, raw, provider.GrokSessionTTL).Err()
}

// Get decodes the trimmed ID's stored JSON session into caller-supplied dest.
// An absent backend or client returns errGrokSessionStoreNotConfigured before
// ID handling; blank or missing IDs return false without error, nil ctx
// selects context.Background, and decode failures may leave dest partially modified.
func (b *grokSessionBackend) Get(ctx context.Context, id string, dest any) (bool, error) {
	if b == nil || b.rdb == nil {
		return false, errGrokSessionStoreNotConfigured
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := b.rdb.Get(ctx, grokSessionDataKeyPrefix+id).Bytes()
	// Redis reports a missing data key through redis.Nil; convert that sentinel
	// to an ordinary miss while propagating transport and server errors to callers.
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return false, err
	}
	return true, nil
}

// Delete removes both the trimmed ID's session data key and its consumption
// marker in a single Redis DEL command. An absent backend or client returns
// errGrokSessionStoreNotConfigured before ID checks; blank IDs return nil, nil
// ctx selects context.Background, and Redis errors are returned.
func (b *grokSessionBackend) Delete(ctx context.Context, id string) error {
	if b == nil || b.rdb == nil {
		return errGrokSessionStoreNotConfigured
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return b.rdb.Del(ctx, grokSessionDataKeyPrefix+id, grokSessionUsedKeyPrefix+id).Err()
}

// TryConsume claims the trimmed ID's consumption marker with SET NX and
// reports whether matching session data still exists in Redis. Blank IDs
// return false without error, nil ctx selects context.Background, and an
// absent backend or client returns errGrokSessionStoreNotConfigured.
//
// A positive second-resolution TTL read from the data key sets the marker
// lifetime, falling back to provider.GrokSessionTTL when the TTL query fails
// or reports no remaining positive expiry. Marker contention returns false
// while leaving session JSON readable until deletion or expiry.
//
// If the subsequent existence check fails, TryConsume leaves the claimed
// marker in Redis and returns the error so callers reject exchange. When the
// data key is already absent, TryConsume attempts best-effort marker removal
// and returns false without error.
func (b *grokSessionBackend) TryConsume(ctx context.Context, id string) (bool, error) {
	if b == nil || b.rdb == nil {
		return false, errGrokSessionStoreNotConfigured
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dataKey := grokSessionDataKeyPrefix + id
	usedKey := grokSessionUsedKeyPrefix + id
	// Fall back to provider.GrokSessionTTL when the data-key TTL read fails or
	// returns a nonpositive value so the consumption marker always expires.
	ttl := provider.GrokSessionTTL
	if remaining, err := b.rdb.TTL(ctx, dataKey).Result(); err == nil && remaining > 0 {
		ttl = remaining
	}
	// Claim the marker before checking data existence so concurrent callers
	// serialize on SET NX while readers can still fetch the session payload.
	ok, err := b.rdb.SetNX(ctx, usedKey, "1", ttl).Result()
	if err != nil || !ok {
		return ok, err
	}
	exists, err := b.rdb.Exists(ctx, dataKey).Result()
	if err != nil {
		return false, err
	}
	if exists == 0 {
		// Session data expired or was deleted before verification; discard
		// cleanup errors because the marker still expires after the bounded TTL.
		_ = b.rdb.Del(ctx, usedKey).Err()
		return false, nil
	}
	return true, nil
}
