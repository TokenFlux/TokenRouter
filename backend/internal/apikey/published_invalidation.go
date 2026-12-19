package apikey

import (
	"context"
)

// published_invalidation.go adapts local and shared authentication-cache
// invalidation for application callers outside APIKeyService operations. The
// hashed credential is evicted synchronously from the optional local L1 cache
// before shared deletion and publication, and each attempted cache call returns
// no error through this invalidator interface.

// LocalAuthCacheInvalidator removes a single hashed credential identity from
// the calling instance's in-process L1 authentication caches.
type LocalAuthCacheInvalidator interface {
	// KeyInvalidateLocalAuthCache deletes cacheKey from local positive and
	// negative authentication caches without waiting on shared pub/sub delivery.
	KeyInvalidateLocalAuthCache(cacheKey string)
}

// PublishedAuthCacheInvalidator deletes local and shared authentication entries
// and publishes their invalidation identities.
type PublishedAuthCacheInvalidator struct {
	// Cache supplies an optional shared cache. The invalidator retains this
	// dependency, and its caller coordinates use with cache resource shutdown.
	Cache APIKeyCache
	// Local supplies an optional in-process L1 invalidator (such as
	// *APIKeyService). When configured, it is cleared synchronously before
	// shared cache operations so this node never waits on async pub/sub loopback.
	Local LocalAuthCacheInvalidator
}

// InvalidateAuthCacheByKey hashes key, synchronously evicts its local L1 entry
// when Local is configured, deletes its shared entry, and publishes that cache
// identity. Empty keys are ignored; a missing Cache still clears Local, shared
// deletion failure still permits a publication attempt, and both shared errors
// are suppressed.
func (p PublishedAuthCacheInvalidator) InvalidateAuthCacheByKey(ctx context.Context, key string) {
	if key == "" {
		return
	}
	cacheKey := AuthCacheKey(key)
	// Evict local L1 synchronously so this instance drops stale snapshots even
	// when Redis or its pub/sub loopback is disconnected or delayed.
	if p.Local != nil {
		p.Local.KeyInvalidateLocalAuthCache(cacheKey)
	}
	if p.Cache == nil {
		return
	}
	// Attempt both operations independently because remote subscribers can clear
	// L1 even when this shared deletion fails; durable delivery retries separate work.
	_ = p.Cache.DeleteAuthCache(ctx, cacheKey)
	_ = p.Cache.PublishAuthCacheInvalidation(ctx, cacheKey)
}
