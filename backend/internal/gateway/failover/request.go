package failover

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// request.go owns bounded selection and attempt slots for standalone requests.
// An endpoint supplies its typed exchange and completion decision. Caller data
// stays on that endpoint, including the original bytes used by each retry.

// DefaultMaxSwitches is the standard provider transition budget for standalone
// request pipelines when callers omit a positive switch limit.
const DefaultMaxSwitches = 3

// Attempt carries a selected target and its optional same-provider allowance.
// A missing target is represented by Available=false, independently of errors.
type Attempt[T any] struct {
	Target     T
	ProviderID int64
	Available  bool
	// Ineligible excludes ProviderID and consumes a switch slot without
	// invoking RequestSwitch or acquiring a provider slot.
	Ineligible bool
	// Nil selects switch-only recovery. Zero still enforces the pool
	// dispatch deadline on a degraded candidate.
	PoolRetryLimit *int
}

// RequestOptions configures slot lifetime and cancellation reporting for
// RunRequestWithOptions.
type RequestOptions struct {
	// HoldSlotAcrossRetry keeps one acquired provider slot open across
	// same-provider retry waits and exchanges, releasing it immediately before
	// FinishRequest, provider switching, or cancellation exit.
	HoldSlotAcrossRetry bool
	// CheckContextBeforeSelect returns early when ctx is already canceled before
	// invoking SelectRequest.
	CheckContextBeforeSelect bool
	// ReturnCanceledError returns ctx.Err() instead of nil when early
	// cancellation or a retry wait is interrupted by ctx.
	ReturnCanceledError bool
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

// OutcomeClassifier inspects an exchange outcome while a slot is still held
// under HoldSlotAcrossRetry. It returns the failure classification (nil when
// terminal or no same-provider retry is permitted), the same-provider retry
// limit, and the exchange error. Side-effecting completion and reporting remain
// in FinishRequest after slot release.
type OutcomeClassifier[T, R any] interface {
	ClassifyRequest(T, R) (*FailureInfo, int, error)
}

// RetryObserver records provider transitions and delays only for operations
// with pool-mode retries. A missing pinned provider still consumes a switch.
type RetryObserver interface {
	RequestSwitch()
	RequestRetried(int64, int, int, RetryWindow)
	RequestSwitched(int64, int, int, int)
}

// IneligibleObserver receives notification when an Ineligible attempt exhausts
// the request's switch budget.
type IneligibleObserver interface {
	RequestIneligibleExhausted()
}

// requestFailure adapts FailureInfo to FailoverState's generic constraint.
type requestFailure struct {
	info *FailureInfo
}

// RunRequest keeps the last recoverable failure across candidate exhaustion.
// The candidate owns its retry limit. Provider retries never consume a switch.
func RunRequest[T, R any](ctx context.Context, maxSwitches int, p Request[T, R]) error {
	return RunRequestWithOptions(ctx, maxSwitches, RequestOptions{}, p)
}

// RunRequestWithOptions runs bounded provider selection and same-provider
// retries using the supplied RequestOptions. When HoldSlotAcrossRetry is false,
// every acquired slot is released as soon as ExchangeRequest returns, strictly
// before FinishRequest. When HoldSlotAcrossRetry is true, one slot stays open
// across same-provider retry waits and exchanges, and is always released before
// FinishRequest, switching, or exit.
func RunRequestWithOptions[T, R any](ctx context.Context, maxSwitches int, opts RequestOptions, p Request[T, R]) error {
	if maxSwitches < 0 {
		maxSwitches = 0
	}
	state := NewFailoverState[*requestFailure](maxSwitches)
	observer, _ := p.(RetryObserver)
	classifier, _ := p.(OutcomeClassifier[T, R])
	var pin int64
	var lastErr error
	var lastStatus int
	canceledResult := func() error {
		if opts.ReturnCanceledError {
			return ctx.Err()
		}
		return nil
	}
	advance := func(id int64, status int, notifySwitch bool) bool {
		if observer != nil {
			observer.RequestSwitch()
		}
		state.Exclude(id)
		if state.SwitchCount >= state.MaxSwitches {
			return false
		}
		state.SwitchCount++
		if notifySwitch && observer != nil {
			observer.RequestSwitched(id, status, state.SwitchCount, state.MaxSwitches)
		}
		return true
	}
	for {
		if opts.CheckContextBeforeSelect && ctx.Err() != nil {
			return canceledResult()
		}
		target, err := p.SelectRequest(ctx, state.FailedProviderIDs, pin)
		if pin != 0 && (errors.Is(err, scheduler.ErrNoAvailableProviders) || (err == nil && !target.Available && !target.Ineligible)) {
			if state.SwitchCount >= state.MaxSwitches {
				return lastErr
			}
			advance(pin, lastStatus, true)
			pin = 0
			continue
		}
		pin = 0
		if target.Ineligible {
			state.Exclude(target.ProviderID)
			if state.SwitchCount >= state.MaxSwitches {
				if inelig, ok := p.(IneligibleObserver); ok {
					inelig.RequestIneligibleExhausted()
				}
				return lastErr
			}
			state.SwitchCount++
			continue
		}
		if err != nil || !target.Available {
			if len(state.FailedProviderIDs) > 0 && lastErr != nil {
				return lastErr
			}
			return err
		}
		release, ok := p.AcquireRequest(ctx, target.Target)
		if !ok {
			if opts.ReturnCanceledError {
				return ctx.Err()
			}
			return nil
		}
		id := target.ProviderID
		if target.PoolRetryLimit != nil && !state.retries.CanDispatch(ctx, id) {
			if release != nil {
				release()
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if state.SwitchCount >= state.MaxSwitches {
				return lastErr
			}
			advance(id, lastStatus, false)
			continue
		}
		if opts.HoldSlotAcrossRetry {
			done, status, exitErr := runHeldLease(ctx, opts, state, observer, classifier, p, target, release, &lastErr)
			lastStatus = status
			if done {
				return exitErr
			}
			if !advance(id, status, true) {
				return lastErr
			}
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
		lastStatus = policy.StatusCode
		if target.PoolRetryLimit != nil {
			if retry, ok := state.retries.Reserve(ctx, id, policy, *target.PoolRetryLimit); ok {
				pin = id
				if observer != nil {
					observer.RequestRetried(id, policy.StatusCode, EffectiveSameProviderRetryLimit(policy, *target.PoolRetryLimit), retry)
				}
				if !SleepWithContext(ctx, retry.Delay) {
					return canceledResult()
				}
				continue
			}
		}
		if !advance(id, policy.StatusCode, true) {
			return lastErr
		}
	}
}

func (f *requestFailure) RetryFailure() *FailureInfo {
	if f == nil {
		return nil
	}
	return f.info
}

// runHeldLease executes ExchangeRequest and eligible same-provider retries
// while keeping release active, ensuring release runs once before FinishRequest
// or exit (including on panic).
func runHeldLease[T, R any](
	ctx context.Context,
	opts RequestOptions,
	state *FailoverState[*requestFailure],
	observer RetryObserver,
	classifier OutcomeClassifier[T, R],
	p Request[T, R],
	target Attempt[T],
	release func(),
	lastErr *error,
) (done bool, status int, exitErr error) {
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			if release != nil {
				release()
			}
		}
	}
	defer releaseOnce()

	id := target.ProviderID
	for {
		result := p.ExchangeRequest(ctx, target.Target)
		var policy *FailureInfo
		var limit int
		var err error
		if classifier != nil {
			policy, limit, err = classifier.ClassifyRequest(target.Target, result)
		} else {
			releaseOnce()
			policy, err = p.FinishRequest(ctx, target.Target, result)
			if policy == nil || !policy.RetryNext {
				return true, 0, err
			}
			*lastErr = err
			if opts.ReturnCanceledError && ctx.Err() != nil {
				return true, policy.StatusCode, ctx.Err()
			}
			return false, policy.StatusCode, nil
		}
		if policy == nil || !policy.RetryNext {
			releaseOnce()
			_, finishErr := p.FinishRequest(ctx, target.Target, result)
			if finishErr != nil {
				return true, 0, finishErr
			}
			return true, 0, err
		}
		*lastErr = err
		status = policy.StatusCode
		if retry, ok := state.retries.Reserve(ctx, id, policy, limit); ok {
			if observer != nil {
				observer.RequestRetried(id, policy.StatusCode, EffectiveSameProviderRetryLimit(policy, limit), retry)
			}
			if !SleepWithContext(ctx, retry.Delay) {
				releaseOnce()
				_, _ = p.FinishRequest(ctx, target.Target, result)
				if opts.ReturnCanceledError {
					return true, status, ctx.Err()
				}
				return true, status, nil
			}
			if state.retries.CanDispatch(ctx, id) {
				continue
			}
		}
		releaseOnce()
		finalPolicy, finishErr := p.FinishRequest(ctx, target.Target, result)
		if finalPolicy == nil || !finalPolicy.RetryNext {
			return true, status, finishErr
		}
		*lastErr = finishErr
		if opts.ReturnCanceledError && ctx.Err() != nil {
			return true, status, ctx.Err()
		}
		return false, finalPolicy.StatusCode, nil
	}
}
