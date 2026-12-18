package failover

import (
	"context"
	"time"
)

const (
	Stop Action = iota
	RetrySameProvider
	SwitchProvider
	ReopenCandidates

	// MaxSameProviderRetries is the default same-provider retry limit.
	// Callers may override it with the provider pool retry count.
	MaxSameProviderRetries = 3
	// SameProviderRetryDelay is the default interval between attempts on one provider.
	SameProviderRetryDelay = 500 * time.Millisecond
	// MaxRequestScopedRetryDelay caps exponential backoff for request-scoped
	// transient failures.
	MaxRequestScopedRetryDelay = 8 * time.Second
	// SingleProviderBackoffDelay is the delay before retrying selection after a 503.
	// This outer delay is separate from retries within the upstream executor.
	SingleProviderBackoffDelay = 2 * time.Second
)

// state.go owns retry accounting for one request. Decisions do not sleep or
// hold resources. Callers release the completed attempt before waiting.
type Action uint8

// Decision binds a same-provider retry to its original identity. Only a
// switch can spend another position in the request's provider budget.
type Decision struct {
	Action     Action
	ProviderID int64
	Delay      time.Duration
	Reason     string
}

// FailureInfo contains the retry and switch decisions for a failed attempt.
type FailureInfo struct {
	StatusCode              int  // classified upstream HTTP status
	ProviderBlocked         bool // hard quota, credential or policy exclusion for this request
	RetryableOnSameProvider bool // same-provider retry permission flag
	RequestScopedTransient  bool // request-local transient backoff classification
	// SameProviderRetryDelay overrides computed backoff when positive. That supplied
	// duration above the wait cap disallows same-provider retry.
	SameProviderRetryDelay time.Duration // explicit retry wait duration
	// Both deadline and count apply when present.
	SameProviderRetryDeadline time.Time // optional retry admission deadline
	SameProviderRetryMax      int       // optional error-specific retry count cap
	RetryNext                 bool      // permission to continue outer recovery
}

// Failure represents comparable upstream errors with request-loop recovery
// decisions.
type Failure interface {
	comparable
	// RetryFailure returns this error's retry decision, with nil representing an
	// unusable failure. Implementations used as the state's zero error must allow
	// this method to be called before a failed attempt has been recorded.
	RetryFailure() *FailureInfo
}

// Observe receives synchronous recovery events and fields from the request
// loop.
type Observe func(context.Context, string, map[string]any)

// TempUnscheduler handles temporary exclusion after same-provider retries are
// exhausted.
// The execution adapter supplies the provider-specific policy implementation.
type TempUnscheduler[E Failure] interface {
	// TempUnscheduleRetryableError applies provider-specific cooldown after a retryable
	// failure exhausts its same-provider opportunity. Recover calls it
	// before adding that provider to the request's failed selection set.
	TempUnscheduleRetryableError(ctx context.Context, providerID int64, failoverErr E)
}

// FailoverState retains counts, exclusions, and the latest failure for one
// request. Its caller serializes access across selection and failure handling;
// the state supplies no synchronization for concurrent loops.
type FailoverState[E Failure] struct {
	observe Observe // optional synchronous recovery event observer
	retries ProviderRetries
	// SwitchCount and MaxSwitches count outer provider changes. Same-provider
	// retries keep this count unchanged; reaching the maximum ends a further switch.
	SwitchCount         int                // provider switches already consumed
	MaxSwitches         int                // configured provider switch allowance
	FailedProviderIDs   map[int64]struct{} // request-local failed provider exclusions
	LastFailoverErr     E                  // last classified upstream failure
	selectionReopened   bool
	temporary           map[int64]struct{} // only transient 503 failures can be reopened
	firstOutputSwitches int
}

// Recovery describes the actual selected credential and the failed exchange.
type Recovery struct {
	ProviderID  int64
	RetryLimit  int
	FirstOutput bool
}

// ProviderRetries belongs to one request. Each provider has an independent
// allowance and its earliest observed deadline remains binding.
type ProviderRetries map[int64]RetryWindow

type RetryWindow struct {
	Count     int
	Delay     time.Duration
	blocked   bool
	notBefore time.Time
	deadline  time.Time
}

// SameProviderRetryDelayFor returns the wait before the numbered same-provider
// retry. A positive error-supplied duration wins directly; otherwise the first
// retry and ordinary failures use the default half-second interval.
//
// Request-scoped transient retries double that interval for each later retry
// until eight seconds is reached. The explicit duration is outside that cap,
// so callers choosing it control their full wait. Admission checks and
// cancellation happen separately; calculating a delay does not grant another
// attempt.
func SameProviderRetryDelayFor(failoverErr *FailureInfo, retryCount int) time.Duration {
	if failoverErr != nil && failoverErr.SameProviderRetryDelay > 0 {
		return failoverErr.SameProviderRetryDelay
	}
	if failoverErr == nil || !failoverErr.RequestScopedTransient || retryCount <= 1 {
		return SameProviderRetryDelay
	}

	// Stop doubling before the next multiplication reaches the cap, keeping later
	// retry counts at eight seconds instead of allowing duration growth to overflow.
	delay := SameProviderRetryDelay
	for i := 1; i < retryCount; i++ {
		if delay >= MaxRequestScopedRetryDelay/2 {
			return MaxRequestScopedRetryDelay
		}
		delay *= 2
	}
	return delay
}

// SameProviderRetryAllowed enforces both limits. A deadline may shorten
// the configured count window, but cannot extend it or enable a disabled pool.
func SameProviderRetryAllowed(f *FailureInfo, count, limit int) bool {
	wait := SameProviderRetryDelayFor(f, count+1)
	return f.permitsRetry(count, limit, wait) && (RetryWindow{deadline: f.SameProviderRetryDeadline}).allows(time.Now().Add(wait))
}

func (f *FailureInfo) permitsRetry(count, limit int, wait time.Duration) bool {
	return f != nil && !f.ProviderBlocked && f.RetryableOnSameProvider && count < EffectiveSameProviderRetryLimit(f, limit) && wait <= MaxRequestScopedRetryDelay
}

// NewFailoverState creates empty request-local retry and exclusion maps with
// the supplied switch budget. It retains the first optional observer.
// Negative switch budgets are stored as supplied.
func NewFailoverState[E Failure](maxSwitches int, observers ...Observe) *FailoverState[E] {
	var observe Observe
	if len(observers) > 0 {
		observe = observers[0]
	}
	return &FailoverState[E]{
		retries: make(ProviderRetries), observe: observe,
		MaxSwitches:       maxSwitches,
		FailedProviderIDs: make(map[int64]struct{}),
		temporary:         make(map[int64]struct{}),
	}
}

// Exclude skips an unsuitable route without spending switch budget. A
// subsequent 503 may reopen transient failures but cannot admit this target.
func (s *FailoverState[E]) Exclude(id int64) {
	s.FailedProviderIDs[id] = struct{}{}
	delete(s.temporary, id)
}

// Recover classifies a completed exchange. Resource ownership and the
// cancellation-aware wait remain with the caller.
func (s *FailoverState[E]) Recover(ctx context.Context, service TempUnscheduler[E], attempt Recovery, err E) Decision {
	if ctx.Err() != nil {
		return Decision{Reason: "canceled"}
	}
	s.LastFailoverErr = err
	policy := err.RetryFailure()
	if policy == nil || !policy.RetryNext {
		return Decision{Reason: "terminal"}
	}
	if FirstOutputExhausted(attempt.FirstOutput, &s.firstOutputSwitches) {
		return Decision{Reason: "first_output_exhausted"}
	}
	id := attempt.ProviderID
	if retry, ok := s.retries.Reserve(ctx, id, policy, attempt.RetryLimit); ok {
		s.emit(ctx, "gateway.failover_same_provider_retry", map[string]any{"provider_id": id, "upstream_status": policy.StatusCode, "same_provider_retry_count": retry.Count, "same_provider_retry_max": EffectiveSameProviderRetryLimit(policy, attempt.RetryLimit), "retry_delay": retry.Delay})
		return Decision{Action: RetrySameProvider, ProviderID: id, Delay: retry.Delay}
	}
	if !policy.ProviderBlocked && policy.RetryableOnSameProvider && service != nil {
		service.TempUnscheduleRetryableError(ctx, id, err)
	}
	return s.Switch(ctx, id)
}

// Switch also handles an unavailable pinned target. It consumes the same
// switch allowance as an ordinary upstream failure without a second penalty.
func (s *FailoverState[E]) Switch(ctx context.Context, id int64) Decision {
	if ctx.Err() != nil {
		return Decision{Reason: "canceled"}
	}
	f := s.LastFailoverErr.RetryFailure()
	if f == nil || !f.RetryNext {
		return Decision{Reason: "terminal"}
	}
	if f.StatusCode == 503 && !f.ProviderBlocked {
		s.temporary[id] = struct{}{}
		s.FailedProviderIDs[id] = struct{}{}
	} else {
		s.Exclude(id)
	}
	if s.SwitchCount >= s.MaxSwitches {
		return Decision{Reason: "switch_limit"}
	}
	s.SwitchCount++
	s.emit(ctx, "gateway.failover_switch_provider", map[string]any{"provider_id": id, "upstream_status": f.StatusCode, "switch_count": s.SwitchCount, "max_switches": s.MaxSwitches})
	return Decision{Action: SwitchProvider}
}

// SelectionExhausted can reopen only temporary exclusions from an admitted
// 503 switch. It never recharges retry, switch or first-output budgets.
func (s *FailoverState[E]) SelectionExhausted(ctx context.Context) Decision {
	f := s.LastFailoverErr.RetryFailure()
	if ctx.Err() != nil || s.selectionReopened || f == nil || !f.RetryNext || f.StatusCode != 503 || s.SwitchCount == 0 {
		return Decision{Reason: "exhausted"}
	}
	// Only candidates admissible when the backoff ends can re-enter the pool.
	// Keep each provider's original clock even when a later provider failed.
	at := time.Now().Add(SingleProviderBackoffDelay)
	if limit, ok := ctx.Deadline(); ok && !at.Before(limit) {
		return Decision{Reason: "deadline"}
	}
	for id := range s.temporary {
		if s.retries[id].allows(at) {
			delete(s.FailedProviderIDs, id)
			delete(s.temporary, id)
			s.selectionReopened = true
		}
	}
	if !s.selectionReopened {
		return Decision{Reason: "no_eligible_provider"}
	}
	s.emit(ctx, "gateway.failover_single_provider_backoff", map[string]any{"backoff_delay": SingleProviderBackoffDelay, "switch_count": s.SwitchCount, "max_switches": s.MaxSwitches})
	return Decision{Action: ReopenCandidates, Delay: SingleProviderBackoffDelay}
}

// SleepWithContext waits for a positive duration and reports whether its timer
// wins over cancellation. Nonpositive durations return true immediately, even
// for canceled contexts; positive waits require a nonnil context.
func SleepWithContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	// Cancellation interrupts the caller's backoff so another upstream attempt
	// cannot start merely because its normal retry delay has yet to elapse.
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// emit synchronously forwards a recovery event when an observer is configured.
// The observer receives the supplied fields map and runs inside the caller's
// request loop.
func (s *FailoverState[E]) emit(ctx context.Context, event string, fields map[string]any) {
	if s.observe != nil {
		s.observe(ctx, event, fields)
	}
}

// EffectiveSameProviderRetryLimit narrows a positive provider limit to a
// smaller positive error cap. Missing caps, nil failures, and nonpositive
// provider limits retain the supplied limit unchanged.
func EffectiveSameProviderRetryLimit(failure *FailureInfo, limit int) int {
	if limit > 0 && failure != nil && failure.SameProviderRetryMax > 0 && failure.SameProviderRetryMax < limit {
		return failure.SameProviderRetryMax
	}
	return limit
}

// allows is the single time gate for retry reservation, candidate reopening
// and dispatch after waiting for capacity. The upper bound is exclusive.
func (w RetryWindow) allows(at time.Time) bool {
	return !w.blocked && !at.Before(w.notBefore) && (w.deadline.IsZero() || at.Before(w.deadline))
}

// CanDispatch rechecks the original window without spending another retry.
func (r ProviderRetries) CanDispatch(ctx context.Context, id int64) bool {
	return ctx.Err() == nil && r[id].allows(time.Now())
}

// CanDispatch also checks request-wide hard exclusions.
func (s *FailoverState[E]) CanDispatch(ctx context.Context, id int64) bool {
	_, excluded := s.FailedProviderIDs[id]
	return !excluded && s.retries.CanDispatch(ctx, id)
}

// Reserve records limits even when the pool forbids a direct retry. A 503
// selection miss can revisit this provider through a different recovery path.
func (r ProviderRetries) Reserve(ctx context.Context, id int64, failure *FailureInfo, limit int) (RetryWindow, bool) {
	if ctx.Err() != nil || failure == nil || !failure.RetryNext {
		return RetryWindow{}, false
	}
	window := r[id]
	window.blocked = window.blocked || failure.ProviderBlocked
	now := time.Now()
	if delay := failure.SameProviderRetryDelay; delay > 0 {
		if earliest := now.Add(delay); earliest.After(window.notBefore) {
			window.notBefore = earliest
		}
	}
	requestDeadline, _ := ctx.Deadline()
	for _, deadline := range []time.Time{failure.SameProviderRetryDeadline, requestDeadline} {
		if !deadline.IsZero() && (window.deadline.IsZero() || deadline.Before(window.deadline)) {
			window.deadline = deadline
		}
	}
	r[id] = window
	delay := SameProviderRetryDelayFor(failure, window.Count+1)
	if !failure.permitsRetry(window.Count, limit, delay) || !window.allows(now.Add(delay)) {
		return RetryWindow{}, false
	}
	window.Count++
	window.Delay = delay
	r[id] = window
	return window, true
}
