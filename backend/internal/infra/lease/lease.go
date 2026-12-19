package lease

import (
	"context"
	"time"
)

// lease.go coordinates singleton maintenance leases across a primary leader
// backend and an optional advisory fallback with explicit failure policies.
// Contention on the primary backend always denies admission without falling
// back, while a missing or failing primary backend follows the configured
// FallbackPolicy.
//
// Successful primary acquisitions return a release callback backed by a
// detached timeout context derived via context.WithoutCancel so cancellation or
// deadline expiry of the caller's work context does not prevent owner-checked
// lease release. Release errors are discarded, leaving lease TTL as the final
// recovery boundary.

// FallbackPolicy values select admission behavior when the primary leader is
// absent or errors, alongside DefaultReleaseTimeout for detached cleanup.
const (
	fallbackUnset FallbackPolicy = iota
	// FailOpen permits execution with a no-op release callback when the primary
	// leader backend is unavailable.
	FailOpen
	// FailClosed denies execution when the primary leader backend is unavailable.
	FailClosed
	// FallbackAdvisory delegates admission to the configured advisory callback
	// when the primary leader backend is unavailable, failing closed when no
	// advisory callback is configured.
	FallbackAdvisory

	// DefaultReleaseTimeout bounds owner-checked primary lease release when a
	// caller does not specify a positive ReleaseTimeout.
	DefaultReleaseTimeout = 2 * time.Second
)

// FallbackPolicy determines admission when the primary leader backend is absent
// or returns an error.
type FallbackPolicy uint8

// LeaderLocker acquires and releases named leases for singleton maintenance
// tasks.
type LeaderLocker interface {
	// TryAcquireLeaderLock leases key to owner for the supplied duration. False
	// with nil error identifies contention, while errors leave admission to the
	// configured fallback policy.
	TryAcquireLeaderLock(context.Context, string, string, time.Duration) (bool, error)
	// ReleaseLeaderLock releases key when its stored owner matches owner.
	// AcquireSingletonLease calls it with a detached cleanup budget after
	// admitted work finishes and discards release errors.
	ReleaseLeaderLock(context.Context, string, string) error
}

// AdvisoryFunc attempts a secondary lock when the primary leader backend is
// unavailable and returns a release callback alongside the admission flag.
type AdvisoryFunc func(ctx context.Context, key string) (func(), bool)

// Options configures primary/advisory backends, fallback policies, release
// timeout, and optional diagnostic hooks for AcquireSingletonLease.
type Options struct {
	// Leader is the preferred distributed lease backend.
	Leader LeaderLocker
	// Advisory is invoked when the effective fallback policy is FallbackAdvisory.
	Advisory AdvisoryFunc
	// Policy sets the default fallback behavior for both missing and failing
	// primary backends when MissingPolicy or ErrorPolicy is omitted. Unset
	// defaults to FailClosed.
	Policy FallbackPolicy
	// MissingPolicy optionally overrides Policy when Leader is nil.
	MissingPolicy FallbackPolicy
	// ErrorPolicy optionally overrides Policy when Leader.TryAcquireLeaderLock
	// returns a nonnil error.
	ErrorPolicy FallbackPolicy
	// ReleaseTimeout bounds the detached release context for primary leases.
	// Nonpositive values select DefaultReleaseTimeout.
	ReleaseTimeout time.Duration
	// OnLeaderMissing runs when Leader is nil before evaluating MissingPolicy.
	OnLeaderMissing func()
	// OnLeaderError runs when Leader.TryAcquireLeaderLock fails before
	// evaluating ErrorPolicy.
	OnLeaderError func(error)
	// OnContended runs when the primary backend reports that another owner holds
	// the lease.
	OnContended func()
}

// AcquireSingletonLease attempts to acquire a singleton lease for key on behalf
// of owner for ttl and returns a release callback with the admission result.
// Nil ctx uses context.Background.
//
// Primary contention returns (nil, false) immediately. Primary absence or error
// invokes its optional hook and then applies the resolved FallbackPolicy. Every
// admitted call returns a nonnil release callback; callers invoke it once after
// protected work finishes.
func AcquireSingletonLease(ctx context.Context, key, owner string, ttl time.Duration, opts Options) (func(), bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Leader == nil {
		if opts.OnLeaderMissing != nil {
			opts.OnLeaderMissing()
		}
		return applyFallback(ctx, key, resolvePolicy(opts.MissingPolicy, opts.Policy), opts.Advisory)
	}

	ok, err := opts.Leader.TryAcquireLeaderLock(ctx, key, owner, ttl)
	if err != nil {
		if opts.OnLeaderError != nil {
			opts.OnLeaderError(err)
		}
		return applyFallback(ctx, key, resolvePolicy(opts.ErrorPolicy, opts.Policy), opts.Advisory)
	}
	if !ok {
		if opts.OnContended != nil {
			opts.OnContended()
		}
		return nil, false
	}

	releaseTimeout := opts.ReleaseTimeout
	if releaseTimeout <= 0 {
		releaseTimeout = DefaultReleaseTimeout
	}
	leader := opts.Leader
	// Detach caller cancellation and deadline while preserving context values so
	// owner-checked cleanup still executes after a timed-out or canceled round.
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
		defer cancel()
		_ = leader.ReleaseLeaderLock(releaseCtx, key, owner)
	}, true
}

func resolvePolicy(override, fallback FallbackPolicy) FallbackPolicy {
	if override != fallbackUnset {
		return override
	}
	if fallback != fallbackUnset {
		return fallback
	}
	return FailClosed
}

func applyFallback(ctx context.Context, key string, policy FallbackPolicy, advisory AdvisoryFunc) (func(), bool) {
	switch policy {
	case FailOpen:
		return func() {}, true
	case FallbackAdvisory:
		if advisory == nil {
			return nil, false
		}
		release, ok := advisory(ctx, key)
		if !ok {
			return nil, false
		}
		if release == nil {
			release = func() {}
		}
		return release, true
	default:
		return nil, false
	}
}
