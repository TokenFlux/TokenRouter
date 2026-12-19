package ops

import (
	"context"
	"sync"
)

// lifecycle.go coordinates single-start, permanent-stop, context cancellation,
// and bounded shutdown waits for periodic Ops background loops.
// Start derives a cancellable context from the caller's lifecycle context and
// invokes WaitGroup registration under mu so concurrent Stop cannot join before
// a worker is admitted. Stop seals future starts, cancels the lifecycle context,
// starts at most one background join goroutine, and waits until either the loop
// exits or the caller's stop context expires.

// opsLifecycle owns the shared start/stop state of a single-lifecycle background
// service. Its zero value is ready for use.
type opsLifecycle struct {
	mu       sync.Mutex
	started  bool
	stopped  bool
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	stopDone chan struct{}
}

// start initializes the cancellable lifecycle context once unless stop has
// already sealed admission. Nil parent selects context.Background. launch runs
// while mu is held so callers can register goroutines on wg before any stop
// wait starts.
func (l *opsLifecycle) start(parent context.Context, launch func(ctx context.Context, wg *sync.WaitGroup)) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started || l.stopped {
		return false
	}
	if parent == nil {
		parent = context.Background()
	}
	l.ctx, l.cancel = context.WithCancel(parent)
	l.started = true
	if launch != nil {
		launch(l.ctx, &l.wg)
	}
	return true
}

// stop permanently seals future starts, cancels the active lifecycle context,
// and waits for all registered goroutines to finish or for ctx to expire. Nil
// ctx waits without a caller deadline. Repeated calls share one join channel.
func (l *opsLifecycle) stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	l.mu.Lock()
	l.stopped = true
	if l.cancel != nil {
		l.cancel()
	}
	if l.stopDone == nil {
		done := make(chan struct{})
		l.stopDone = done
		if !l.started {
			close(done)
		} else {
			go func() {
				l.wg.Wait()
				close(done)
			}()
		}
	}
	done := l.stopDone
	l.mu.Unlock()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// context returns the active lifecycle context, or context.Background when the
// service has not been started (for example, in isolated direct-call tests).
func (l *opsLifecycle) context() context.Context {
	l.mu.Lock()
	ctx := l.ctx
	l.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
