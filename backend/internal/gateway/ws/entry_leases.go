package ws

import (
	"context"
	"errors"
	"sync"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/pkg/requestcontext"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// entry_leases.go keeps Key allowance across provider replacement. Serial
// turn callbacks own provider and user slots, while cancellation can also
// release their underlying scheduler leases.
type entryLeases struct {
	ports           EntryPorts
	abort           context.CancelFunc
	keyMu           sync.Mutex
	keyRelease      func()
	userRelease     func()
	providerRelease func()
}

// acquireKey links lease loss to the session abort so detached bridge work
// stops as well. A retry inherits the same reservation.
func (l *entryLeases) acquireKey(ctx context.Context) error {
	l.keyMu.Lock()
	defer l.keyMu.Unlock()
	if l.keyRelease != nil {
		return nil
	}
	admitted, release, err := l.ports.AcquireKey(ctx)
	if err != nil {
		return err
	}
	// Connect this Key lease's internal abort to session abort, so lost admission
	// also ends detached bridge work instead of leaving its generation running.
	stop := requestcontext.AfterAbort(admitted, l.abort)
	l.keyRelease = func() {
		// Stop a pending lease-abort callback before normal release signals that
		// lease; an already-started abort still represents the competing loss path.
		stop()
		release()
	}
	return nil
}

func (l *entryLeases) releaseKey() {
	// Remove the callback under the Key mutex and invoke it after unlocking,
	// allowing later admission or abort handling to inspect reservation state
	// without recursive locking.
	l.keyMu.Lock()
	release := l.keyRelease
	l.keyRelease = nil
	l.keyMu.Unlock()
	if release != nil {
		release()
	}
}

func (l *entryLeases) releaseProvider() {
	if l.providerRelease != nil {
		l.providerRelease()
		l.providerRelease = nil
	}
}

// releaseTurn always relinquishes provider capacity before user capacity.
func (l *entryLeases) releaseTurn() {
	l.releaseProvider()
	if l.userRelease != nil {
		l.userRelease()
		l.userRelease = nil
	}
}

func (l *entryLeases) user(ctx context.Context) (func(), *ClientCloseError) {
	release, ok, err := l.ports.AcquireUser(ctx)
	if err != nil {
		return nil, NewClientCloseError(1011, "failed to acquire user concurrency slot", err)
	}
	if !ok {
		return nil, NewClientCloseError(1013, "too many concurrent requests, please retry later", nil)
	}
	return release, nil
}

func (l *entryLeases) provider(ctx context.Context, id int64, limit int) (func(), *ClientCloseError) {
	release, ok, err := l.ports.AcquireProvider(ctx, id, limit)
	if err != nil {
		return nil, NewClientCloseError(1011, "failed to acquire provider concurrency slot", err)
	}
	if !ok {
		return nil, NewClientCloseError(1013, "provider is busy, please retry later", nil)
	}
	return release, nil
}

func (s *entrySession) ensureUser(ctx context.Context, failureEvent string) bool {
	if s.leases.userRelease != nil {
		return true
	}
	release, rejection := s.leases.user(ctx)
	if rejection != nil {
		if rejection.Cause != nil {
			s.log.Warn(failureEvent, zap.Error(rejection.Cause))
		}
		s.ports.Close(rejection.Status, rejection.Reason)
		return false
	}
	s.leases.userRelease = scheduler.WrapRelease(ctx, scheduler.ReleaseOnCancel, release)
	return true
}

// holdSelection adopts an existing reservation or tries the scheduler's
// wait-plan capacity once. Later turns reuse the resolved concurrency limit.
func (s *entrySession) holdSelection(ctx context.Context, selection *EntrySelection) (int, bool) {
	provider := selection.Provider
	limit := provider.Concurrency
	if selection.WaitPlan != nil && selection.WaitPlan.MaxConcurrency > 0 {
		limit = selection.WaitPlan.MaxConcurrency
	}
	release := selection.ReleaseFunc
	if !selection.Acquired {
		if selection.WaitPlan == nil {
			s.ports.Close(1013, "provider is busy, please retry later")
			return 0, false
		}
		var rejection *ClientCloseError
		release, rejection = s.leases.provider(ctx, provider.ID, selection.WaitPlan.MaxConcurrency)
		if rejection != nil {
			if rejection.Cause != nil {
				s.log.Warn("openai.websocket_provider_slot_acquire_failed", zap.Int64("provider_id", provider.ID), zap.Error(rejection.Cause))
			}
			s.ports.Close(rejection.Status, rejection.Reason)
			return 0, false
		}
	}
	s.leases.providerRelease = scheduler.WrapRelease(ctx, scheduler.ReleaseOnCancel, release)
	return limit, true
}

// beforeTurn checks current authorization after the user slot is acquired.
// Until both reservations are installed, a failed admission returns the user
// slot here. A retained Key is always returned by the outer session cleanup.
func (a *entryAttempt) beforeTurn(turn int) error {
	admissionCtx := a.contextForTurn(turn)
	if a.session.blocked.Load() {
		return NewClientCloseError(1008, a.session.ports.BlockedMessage(), nil)
	}
	if turn == 1 {
		return nil
	}
	slots := &a.session.leases
	slots.releaseTurn()
	user, denied := slots.user(a.ctx)
	if denied != nil {
		return denied
	}
	defer func() {
		if user != nil {
			user()
		}
	}()
	if err := slots.ports.AuthorizeTurn(admissionCtx); err != nil {
		if errors.Is(err, ErrPersistentReasoningDisabled) {
			slots.ports.PolicyDenied()
			return NewClientCloseError(1008, PersistentReasoningDisabledReason, err)
		}
		return NewClientCloseError(1008, "API key or billing eligibility changed; reconnect required", err)
	}
	if err := slots.acquireKey(a.ctx); err != nil {
		return err
	}
	provider, denied := slots.provider(a.ctx, a.selection.Provider.ID, a.providerLimit)
	if denied != nil {
		return denied
	}
	slots.userRelease = scheduler.WrapRelease(a.ctx, scheduler.ReleaseOnCancel, user)
	user = nil
	slots.providerRelease = scheduler.WrapRelease(a.ctx, scheduler.ReleaseOnCancel, provider)
	return nil
}
