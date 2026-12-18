package failover

import (
	"context"
	"errors"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// request.go owns bounded selection and attempt slots for standalone requests.
// An endpoint supplies its typed exchange and completion decision. Caller data
// stays on that endpoint, including the original bytes used by each retry.

// Attempt carries a selected target and its optional same-provider allowance.
// A missing target is represented by Available=false, independently of errors.
type Attempt[T any] struct {
	Target     T
	ProviderID int64
	Available  bool
	// Nil selects switch-only recovery. Zero still enforces the pool
	// dispatch deadline on a degraded candidate.
	PoolRetryLimit *int
}

// Request is synchronous. FinishRequest runs only after the acquired slot is released.
// A nil failure policy ends the request with the supplied error. An adapter
// that already delivered a terminal response can return nil for both values.
type Request[T, R any] interface {
	SelectRequest(context.Context, map[int64]struct{}, int64) (Attempt[T], error)
	AcquireRequest(context.Context, T) (func(), bool)
	ExchangeRequest(context.Context, T) R
	FinishRequest(context.Context, T, R) (*FailureInfo, error)
}

// RetryObserver records provider transitions and delays only for operations
// with pool-mode retries. A missing pinned provider still consumes a switch.
type RetryObserver interface {
	RequestSwitch()
	RequestRetried(int64, int, int, RetryWindow)
	RequestSwitched(int64, int, int, int)
}

// RunRequest keeps the last recoverable failure across candidate exhaustion.
// The candidate owns its retry limit. Provider retries never consume a switch.
func RunRequest[T, R any](ctx context.Context, maxSwitches int, p Request[T, R]) error {
	excluded := make(map[int64]struct{})
	retries := make(ProviderRetries)
	observer, _ := p.(RetryObserver)
	var pin int64
	var lastErr error
	switches := 0
	advance := func(id int64) bool {
		if observer != nil {
			observer.RequestSwitch()
		}
		excluded[id] = struct{}{}
		if switches >= maxSwitches {
			return false
		}
		switches++
		return true
	}
	for {
		target, err := p.SelectRequest(ctx, excluded, pin)
		if pin != 0 && (errors.Is(err, scheduler.ErrNoAvailableProviders) || err == nil && !target.Available) {
			if switches >= maxSwitches {
				return lastErr
			}
			advance(pin)
			pin = 0
			continue
		}
		pin = 0
		if err != nil || !target.Available {
			if len(excluded) > 0 && lastErr != nil {
				return lastErr
			}
			return err
		}
		release, ok := p.AcquireRequest(ctx, target.Target)
		if !ok {
			return nil
		}
		id := target.ProviderID
		if target.PoolRetryLimit != nil && !retries.CanDispatch(ctx, id) {
			if release != nil {
				release()
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if switches >= maxSwitches {
				return lastErr
			}
			advance(id)
			continue
		}
		result := func() R {
			if release != nil {
				defer release()
			}
			return p.ExchangeRequest(ctx, target.Target)
		}()
		policy, err := p.FinishRequest(ctx, target.Target, result)
		if policy == nil || !policy.RetryNext {
			return err
		}
		lastErr = err
		if target.PoolRetryLimit != nil {
			if retry, ok := retries.Reserve(ctx, id, policy, *target.PoolRetryLimit); ok {
				pin = id
				if observer != nil {
					observer.RequestRetried(id, policy.StatusCode, *target.PoolRetryLimit, retry)
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(retry.Delay):
				}
				continue
			}
		}
		if !advance(id) {
			return lastErr
		}
		if observer != nil {
			observer.RequestSwitched(id, policy.StatusCode, switches, maxSwitches)
		}
	}
}
