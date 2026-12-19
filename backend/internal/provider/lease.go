package provider

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/lease"
)

// lease.go selects a maintenance lease backend and returns its release action.
// Periodic maintenance skips a round when the leader backend reports a held
// lease. A missing or failing leader backend permits the advisory alternative,
// and an installation with neither backend still performs maintenance, so
// backend failure and contention have different admission outcomes.
//
// A successful leader acquisition returns cleanup using a separate two-second
// background context, allowing release after the maintenance context is
// cancelled. The advisory callback supplies its own release function and
// admission result. Without either backend, the returned release function is a
// no-op and maintenance proceeds.

// LeaderLocker acquires and releases named leases for singleton maintenance
// tasks.
type LeaderLocker interface {
	// TryAcquireLeaderLock leases key to owner for the supplied duration.
	// False
	// with nil error identifies contention, while errors allow
	// AcquireSingletonLease to try the configured advisory backend for this
	// round.
	TryAcquireLeaderLock(context.Context, string, string, time.Duration) (bool, error)
	// ReleaseLeaderLock releases key for the same owner used at
	// acquisition.
	// AcquireSingletonLease calls it with a separate cleanup budget after
	// admitted work finishes, and discards release errors.
	ReleaseLeaderLock(context.Context, string, string) error
}

// AcquireSingletonLease returns an admission flag and a release callback for
// singleton maintenance. Nil ctx uses Background; leader contention returns
// false immediately, while a leader error or absent leader selects advisory when
// configured.
//
// Call release after admitted work finishes. Leader release uses a separate
// two-second cleanup context and discards its error; advisory admission and
// release follow the supplied callback. With no advisory callback, a nil leader
// or a leader acquisition error permits work with a no-op release. The lease is
// acquired once, so its owner supplies a TTL appropriate for the work.
func AcquireSingletonLease(ctx context.Context, leader LeaderLocker, advisory func(context.Context, string) (func(), bool), key, owner string, ttl time.Duration) (func(), bool) {
	policy := lease.FailOpen
	if advisory != nil {
		policy = lease.FallbackAdvisory
	}
	return lease.AcquireSingletonLease(ctx, key, owner, ttl, lease.Options{
		Leader:   leader,
		Advisory: advisory,
		Policy:   policy,
	})
}
