package querycache

import (
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// cache.go stores expiring query snapshots and coordinates reads with
// replacement and shared loads.
// A query snapshot has a fixed lifetime from insertion and can be read
// independently of the caller that supplied its payload. Cache reads sample
// time before checking storage, then remove expired entries under the write
// lock after checking that a newer insertion has not replaced the expired
// value. Supported payload references are copied on insertion and return.
//
// Same-key synchronous loads share singleflight results, while context-aware
// loads use a separate waiter registry described in context_load.go. The two
// entry points can load independently. Both paths store successful results
// using Set, while fire-and-forget writers use SetNoReturn to avoid a second
// return-value clone. Writes also sweep expired entries under the write lock
// with bounded amortized work; callers choose stable keys and payloads accepted
// by Clone, whose unsupported references remain shared.

// expiredSweepBudget bounds expired nodes unlinked per write, while
// mapCompactMinPeak sets the minimum historical peak before shrinking a sparse
// snapshot map in time proportional to remaining live entries.
const (
	expiredSweepBudget = 64
	mapCompactMinPeak  = 128
)

// Entry carries a query payload and the timestamp used by Cache expiration
// checks.
type Entry struct {
	// Payload follows Clone's copying restrictions. Cached values may retain
	// unexported fields or unsupported references, which callers treat as immutable.
	Payload   any
	ExpiresAt time.Time // snapshot expiration timestamp
}

// cacheNode links one stored query snapshot into Cache's monotonic expiration
// list under Cache.mu so overwrites reuse nodes without duplicating queue entries.
type cacheNode struct {
	key   string     // query lookup key
	entry Entry      // cloned snapshot and expiration timestamp
	prev  *cacheNode // earlier-expiring neighbor, or nil at head
	next  *cacheNode // later-expiring neighbor, or nil at tail
}

// Cache stores expiring query snapshots and coalesces loads within each loading
// entry point. Construct it with NewCache before writes, and supply payloads
// that satisfy Clone's copying restrictions.
type Cache struct {
	// mu protects items, head, tail, and peakItems while Get and Set read,
	// expire, compact, or publish entries. Payload copying occurs outside locks,
	// and callers keep unsupported shared references immutable while in use.
	mu        sync.RWMutex          // snapshot storage access lock
	ttl       time.Duration         // inserted snapshot lifetime
	now       func() time.Time      // clock source; nil defaults to time.Now
	items     map[string]*cacheNode // stored snapshot nodes by query key
	head      *cacheNode            // oldest snapshot in monotonic expiry order
	tail      *cacheNode            // newest snapshot in monotonic expiry order
	peakItems int                   // maximum items count since last compaction
	// sf merges synchronous GetOrLoad calls by key. Context-aware calls use loads
	// separately, so the two loading APIs can run concurrently for the same key.
	sf singleflight.Group
	// loadMu protects loads and each flight's waiter count and publication state.
	// A final departing waiter removes its unfinished flight before cancelling it,
	// allowing a later caller to register a replacement for the same key.
	loadMu sync.Mutex              // context-load registry access lock
	loads  map[string]*contextLoad // active context loads by key
}

// LoadResult transports a synchronous load result and its cache-hit observation
// through singleflight.
type LoadResult struct {
	Entry Entry // cached or newly loaded snapshot
	Hit   bool  // cache hit observed inside flight
}

// NewCache constructs empty snapshot storage using ttl as each insertion's
// lifetime. Nonpositive ttl selects thirty seconds, and expiration is checked
// by Get rather than a background eviction task.
func NewCache(ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &Cache{
		ttl:   ttl,
		now:   time.Now,
		items: make(map[string]*cacheNode),
	}
}

// currentTime samples the cache's configured clock source, falling back to
// time.Now when a Cache value was constructed without NewCache.
func (c *Cache) currentTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Get returns a cloned entry when key exists and is unexpired at its sampled
// time. Nil caches and empty keys miss, and unsupported references in the clone
// remain shared under Clone's rules.
//
// An expired read upgrades from a read lock to a write lock. Set may replace
// the entry during that interval, so deletion checks the currently stored
// expiration again before unlinking that single node in O(1) time. This call
// still reports a miss after observing its expired entry, leaving a replacement
// available to subsequent reads while write paths handle map compaction.
func (c *Cache) Get(key string) (Entry, bool) {
	if c == nil || key == "" {
		return Entry{}, false
	}
	now := c.currentTime()

	c.mu.RLock()
	node, ok := c.items[key]
	var entry Entry
	if ok {
		entry = node.entry
	}
	c.mu.RUnlock()
	if !ok {
		return Entry{}, false
	}
	if now.After(entry.ExpiresAt) {
		c.mu.Lock()
		// Set can publish a newer value between the read and write locks. Remove
		// the current entry only if the same sampled time also finds it expired;
		// skip map compaction here so read misses never rebuild c.items in O(n).
		if current, exists := c.items[key]; exists && now.After(current.entry.ExpiresAt) {
			c.unlinkNodeLocked(current)
			delete(c.items, key)
		}
		c.mu.Unlock()
		return Entry{}, false
	}
	return Clone(entry), true
}

// Set clones payload, assigns expiration after cloning completes, and returns a
// cloned entry. A nil cache returns an empty Entry; an empty key returns the
// prepared entry without storing it. Construct nonnil caches with NewCache
// before publishing values.
func (c *Cache) Set(key string, payload any) Entry {
	if c == nil {
		return Entry{}
	}
	clonedPayload := Clone(payload)
	if key == "" {
		now := c.currentTime()
		return Clone(Entry{
			Payload:   clonedPayload,
			ExpiresAt: now.Add(c.ttl),
		})
	}
	entry := c.storeClonedPayload(key, clonedPayload)
	return Clone(entry)
}

// SetNoReturn clones payload once, assigns expiration after cloning completes,
// and publishes the snapshot without allocating a second return-value clone.
// Nil caches and empty keys return without storing or cloning.
func (c *Cache) SetNoReturn(key string, payload any) {
	if c == nil || key == "" {
		return
	}
	clonedPayload := Clone(payload)
	_ = c.storeClonedPayload(key, clonedPayload)
}

// storeClonedPayload samples insertion time after cloning, publishes
// clonedPayload at the tail of the expiration list, and sweeps expired head
// nodes under c.mu. Active singleflight and context-load registries remain
// untouched while sparse map storage is compacted when needed.
func (c *Cache) storeClonedPayload(key string, clonedPayload any) Entry {
	c.mu.Lock()
	// Sample insertion time after Clone completes and under c.mu so deep-copy
	// work never shortens TTL and list tail timestamps stay monotonic.
	now := c.currentTime()
	entry := Entry{
		Payload:   clonedPayload,
		ExpiresAt: now.Add(c.ttl),
	}
	if existing, ok := c.items[key]; ok {
		existing.entry = entry
		c.unlinkNodeLocked(existing)
		c.appendTailLocked(existing)
	} else {
		node := &cacheNode{key: key, entry: entry}
		c.items[key] = node
		c.appendTailLocked(node)
		if len(c.items) > c.peakItems {
			c.peakItems = len(c.items)
		}
	}
	c.sweepExpiredLocked(now)
	c.compactItemsLocked()
	c.mu.Unlock()
	return entry
}

// sweepExpiredLocked unlinks at most expiredSweepBudget strictly expired nodes
// from the head of the monotonic expiration list in worst-case O(1) time.
// Callers must hold the storage write lock c.mu across the sweep.
func (c *Cache) sweepExpiredLocked(now time.Time) {
	for range expiredSweepBudget {
		if c.head == nil || !now.After(c.head.entry.ExpiresAt) {
			return
		}
		expired := c.head
		c.unlinkNodeLocked(expired)
		delete(c.items, expired.key)
	}
}

// unlinkNodeLocked detaches node from the doubly-linked expiration list and
// clears its neighbor pointers so removed nodes retain no list references.
// Callers must hold the storage write lock c.mu before unlinking node.
func (c *Cache) unlinkNodeLocked(node *cacheNode) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		c.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		c.tail = node.prev
	}
	node.prev = nil
	node.next = nil
}

// appendTailLocked links an unlinked node as the newest entry at c.tail in
// monotonic expiration order. Callers must hold c.mu and unlink existing nodes
// before appending them again.
func (c *Cache) appendTailLocked(node *cacheNode) {
	node.prev = c.tail
	node.next = nil
	if c.tail != nil {
		c.tail.next = node
	} else {
		c.head = node
	}
	c.tail = node
}

// compactItemsLocked replaces c.items from live linked-list nodes when size
// drops to at most one quarter of a historical peak. Callers must hold c.mu;
// walking c.head avoids scanning retained empty SwissTable slot groups.
func (c *Cache) compactItemsLocked() {
	if c.peakItems < mapCompactMinPeak || len(c.items)*4 > c.peakItems {
		return
	}
	rebuilt := make(map[string]*cacheNode, max(len(c.items)*2, 8))
	for node := c.head; node != nil; node = node.next {
		rebuilt[node.key] = node
	}
	c.items = rebuilt
	c.peakItems = len(rebuilt)
}

// GetOrLoad returns a cached or synchronously loaded snapshot, with the bool
// identifying a cache observation. A nil loader returns an empty success result
// before checking the cache; loader errors remain uncached.
//
// Same-key calls share singleflight work and receive clones of its result. The
// flight checks the cache again before loading, so a value published during
// initial lookup can produce a hit. Nil caches or empty keys run load directly;
// the nil-cache Set path returns an empty entry. Loaders and Clone execute in
// the caller's synchronous path, and their panics can propagate.
func (c *Cache) GetOrLoad(key string, load func() (any, error)) (Entry, bool, error) {
	if load == nil {
		return Entry{}, false, nil
	}
	if entry, ok := c.Get(key); ok {
		return entry, true, nil
	}
	if c == nil || key == "" {
		payload, err := load()
		if err != nil {
			return Entry{}, false, err
		}
		return c.Set(key, payload), false, nil
	}

	// A peer can finish loading after the initial miss. Recheck inside singleflight
	// before querying so this shared flight can return that newly published snapshot.
	value, err, _ := c.sf.Do(key, func() (any, error) {
		if entry, ok := c.Get(key); ok {
			return LoadResult{Entry: entry, Hit: true}, nil
		}
		payload, err := load()
		if err != nil {
			return nil, err
		}
		return LoadResult{Entry: c.Set(key, payload), Hit: false}, nil
	})
	if err != nil {
		return Entry{}, false, err
	}
	result, ok := value.(LoadResult)
	if !ok {
		// An unexpected flight result cannot supply snapshot metadata. Return an
		// empty success value rather than asserting a payload type for the caller.
		return Entry{}, false, nil
	}
	return Clone(result.Entry), result.Hit, nil
}
