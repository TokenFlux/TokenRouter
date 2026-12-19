//go:build wireinject

package app

import (
	"github.com/google/wire"

	"github.com/TokenFlux/TokenRouter/internal/infra/lease"
	redisinfra "github.com/TokenFlux/TokenRouter/internal/infra/redis"
	"github.com/TokenFlux/TokenRouter/internal/provider/rediscache"
)

// cache_providers.go registers provider error counters and the shared Redis
// leader lock with Wire.
// Provider internal-error counters and leader election use Redis resources
// from the application graph. The upstream usage monitor receives the shared leader
// lock through its own interface, while provider consumers receive the counter
// cache constructor from this set.

// cacheProviders supplies provider error counters and binds the shared Redis
// leader lock for upstream usage monitoring.
var cacheProviders = wire.NewSet(
	rediscache.NewInternal500CounterCache,
	redisinfra.NewLeaderLockCache,
	wire.Bind(new(lease.LeaderLocker), new(*redisinfra.LeaderLock)),
)
