package billing

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/TokenFlux/TokenRouter/internal/pkg/querycache"
)

// group_rate_resolver.go resolves user-group billing multipliers with override
// caching, active invalidation, and shared concurrent loads.
// Successful repository reads cache only the user-specific override pointer
// (*float64), storing nil when no override exists. On a nil cache hit or load,
// every caller evaluates its own supplied group default multiplier instead of
// reusing another caller's default, so group-default updates take effect
// immediately without flushing the override cache.
//
// Invalidation advances generation counters keyed by user, group, or pair so
// in-flight singleflight loads cannot publish stale overrides under the active
// key. When the repository supports OnRateInvalidated, the resolver subscribes
// during construction so persisted rate writes invalidate it automatically.

// Group rate TTL values determine how long the resolver retains successful
// override reads and caller defaults selected for missing overrides.
const (
	defaultUserGroupRateCacheTTL = 30 * time.Second
	DefaultGroupRateCacheTTL     = defaultUserGroupRateCacheTTL
)

// Shared resolver counters aggregate cache hits, misses and load outcomes
// across instances for gateway diagnostics; individual resolver caches remain
// separate by default.
var groupRateMetrics GroupRateMetrics

// GroupRateResolver reads and caches the effective multiplier for a user/group
// pair.
type GroupRateResolver struct {
	// repo may be nil. Cached float values remain readable, while a miss
	// immediately selects the supplied group default without a repository lookup.
	repo UserGroupRateRepository // user group rate reader
	// cache stores only the user-specific override pointer (*float64) by
	// versioned user/group key. A cached nil pointer means no override is stored
	// and each caller uses its own group default multiplier.
	cache    *querycache.TTLMap[*float64] // cached user group override pointers
	cacheTTL time.Duration                // cached multiplier entry lifetime
	// sf shares misses by versioned user/group key and uses the load winner's
	// context. Waiting callers receive that outcome before applying their own
	// group default or error fallback.
	sf           *singleflight.Group          // coalesced user group loads
	logComponent string                       // failed read log component
	observe      func(string, string, ...any) // failed read observation callback
	genMu        sync.RWMutex                 // guards invalidation generations
	userGen      map[int64]uint64             // per-user invalidation generations
	groupGen     map[int64]uint64             // per-group invalidation generations
	pairGen      map[[2]int64]uint64          // per-pair invalidation generations
}

// GroupRateMetrics holds concurrent counters for all resolvers. Hit counts
// usable cache reads, Miss counts repository-backed misses, Load counts begun
// repository reads, Shared counts shared results, and Fallback counts failed
// or unusable load results.
type GroupRateMetrics struct {
	// Hit, Miss, Load, Shared and Fallback accumulate across all resolver
	// instances. Atomic updates permit concurrent resolutions; snapshots load
	// each counter separately and may span simultaneous activity.
	// Hit: usable cache reads; Miss: repository-backed cache misses.
	// Load: repository read attempts; Shared: shared caller results.
	// Fallback: unusable load outcomes.
	Hit, Miss, Load, Shared, Fallback atomic.Int64
}

// WalletRateReader resolves user-specific pricing against a group default.
type WalletRateReader interface {
	Resolve(context.Context, int64, int64, float64) float64
}

// NewGroupRateResolver constructs a resolver with a thirty-second TTL when
// cacheTTL is nonpositive. Nil cache and singleflight inputs allocate local
// instances. When repo exposes OnRateInvalidated, the resolver subscribes so
// subsequent rate writes invalidate matching cached entries. Nil observation
// disables logging.
func NewGroupRateResolver(repo UserGroupRateRepository, cache *querycache.TTLMap[*float64], cacheTTL time.Duration, sf *singleflight.Group, logComponent string, observe func(string, string, ...any)) *GroupRateResolver {
	if observe == nil {
		observe = func(string, string, ...any) {}
	}
	if cacheTTL <= 0 {
		cacheTTL = defaultUserGroupRateCacheTTL
	}
	if cache == nil {
		cache = querycache.NewTTLMap[*float64](cacheTTL)
	}
	if logComponent == "" {
		logComponent = "service.gateway"
	}
	if sf == nil {
		sf = &singleflight.Group{}
	}

	resolver := &GroupRateResolver{
		repo:         repo,
		cache:        cache,
		cacheTTL:     cacheTTL,
		sf:           sf,
		logComponent: logComponent,
		observe:      observe,
	}
	if notifier, ok := repo.(interface {
		OnRateInvalidated(func(userID, groupID int64))
	}); ok {
		notifier.OnRateInvalidated(func(userID, groupID int64) {
			switch {
			case userID > 0 && groupID > 0:
				resolver.Invalidate(userID, groupID)
			case userID > 0:
				resolver.InvalidateUser(userID)
			case groupID > 0:
				resolver.InvalidateGroup(groupID)
			}
		})
	}
	return resolver
}

// Resolve returns the cached or stored user-group multiplier, falling back to
// the caller's supplied groupDefaultMultiplier when no override is stored, the
// resolver or repository is unavailable, or IDs are nonpositive. Only the
// override pointer (*float64) is cached so changes to groupDefaultMultiplier
// apply immediately to callers without an override.
//
// Concurrent misses share one read with the winning caller's context. A
// returned read error is observed and remains uncached, and each caller then
// returns its own supplied default.
func (r *GroupRateResolver) Resolve(ctx context.Context, userID, groupID int64, groupDefaultMultiplier float64) float64 {
	if r == nil || userID <= 0 || groupID <= 0 {
		return groupDefaultMultiplier
	}

	key := r.cacheKey(userID, groupID)
	if r.cache != nil {
		if override, ok := r.cache.Get(key); ok {
			groupRateMetrics.Hit.Add(1)
			if override != nil {
				return *override
			}
			return groupDefaultMultiplier
		}
	}
	if r.repo == nil {
		return groupDefaultMultiplier
	}
	groupRateMetrics.Miss.Add(1)

	// Recheck the cache inside the shared loader because another load may
	// populate this pair after the initial miss but before this loader runs.
	value, err, shared := r.sf.Do(key, func() (any, error) {
		if r.cache != nil {
			if override, ok := r.cache.Get(key); ok {
				groupRateMetrics.Hit.Add(1)
				return override, nil
			}
		}

		groupRateMetrics.Load.Add(1)
		userRate, repoErr := r.repo.GetByUserAndGroup(ctx, userID, groupID)
		if repoErr != nil {
			return nil, repoErr
		}

		var override *float64
		if userRate != nil {
			v := *userRate
			override = &v
		}
		// Cache only the override pointer (nil when absent) and only while this
		// load's generation key is still current.
		if r.cache != nil && r.cacheKey(userID, groupID) == key {
			r.cache.Set(key, override, r.cacheTTL)
		}
		return override, nil
	})
	if shared {
		groupRateMetrics.Shared.Add(1)
	}
	// A failed shared load cannot establish a reusable override; retain each
	// caller's own supplied group default and report the repository failure.
	if err != nil {
		groupRateMetrics.Fallback.Add(1)
		r.observe(r.logComponent, "get user group rate failed, fallback to group default: user=%d group=%d err=%v", userID, groupID, err)
		return groupDefaultMultiplier
	}

	override, ok := value.(*float64)
	if !ok {
		groupRateMetrics.Fallback.Add(1)
		return groupDefaultMultiplier
	}
	if override != nil {
		return *override
	}
	return groupDefaultMultiplier
}

// Invalidate evicts and supersedes the cached override for one user/group pair.
func (r *GroupRateResolver) Invalidate(userID, groupID int64) {
	if r == nil || userID <= 0 || groupID <= 0 {
		return
	}
	oldKey := r.cacheKey(userID, groupID)
	r.genMu.Lock()
	if r.pairGen == nil {
		r.pairGen = make(map[[2]int64]uint64)
	}
	r.pairGen[[2]int64{userID, groupID}]++
	r.genMu.Unlock()
	if r.cache != nil {
		r.cache.Delete(oldKey)
	}
}

// InvalidateGroup supersedes every cached override for the specified group.
func (r *GroupRateResolver) InvalidateGroup(groupID int64) {
	if r == nil || groupID <= 0 {
		return
	}
	r.genMu.Lock()
	if r.groupGen == nil {
		r.groupGen = make(map[int64]uint64)
	}
	r.groupGen[groupID]++
	r.genMu.Unlock()
}

// InvalidateUser supersedes every cached override for the specified user.
func (r *GroupRateResolver) InvalidateUser(userID int64) {
	if r == nil || userID <= 0 {
		return
	}
	r.genMu.Lock()
	if r.userGen == nil {
		r.userGen = make(map[int64]uint64)
	}
	r.userGen[userID]++
	r.genMu.Unlock()
}

func (r *GroupRateResolver) cacheKey(userID, groupID int64) string {
	r.genMu.RLock()
	ug := r.userGen[userID]
	gg := r.groupGen[groupID]
	pg := r.pairGen[[2]int64{userID, groupID}]
	r.genMu.RUnlock()
	if ug == 0 && gg == 0 && pg == 0 {
		return fmt.Sprintf("%d:%d", userID, groupID)
	}
	return fmt.Sprintf("%d:%d:%d:%d:%d", userID, groupID, ug, gg, pg)
}

// DeleteExpired removes expired entries from this resolver's cache when
// available. Nil receivers and absent caches produce no operation.
func (r *GroupRateResolver) DeleteExpired() {
	if r != nil && r.cache != nil {
		r.cache.DeleteExpired()
	}
}

// GatewayWalletRate keeps the subscription fallback at the group rate.
// Only wallet-funded requests use a payer-specific override.
func GatewayWalletRate(ctx context.Context, rates WalletRateReader, payer, group int64, groupRate float64, sub *UserSubscription) float64 {
	if sub != nil || rates == nil || payer <= 0 || group <= 0 {
		return groupRate
	}
	return rates.Resolve(ctx, payer, group, groupRate)
}
