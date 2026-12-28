package plugin

import (
	"context"
	"time"
)

// kv_maintenance.go owns expiration cleanup for the shared plugin KV capability.
// Storage counters are updated by the database in each writer's transaction.
// Each ten-minute sweep commits bounded batches within a thirty-second budget,
// allowing cancellation without undoing completed deletions.

// Start launches one worker without delaying HTTP startup. It publishes the
// cancellation and completion handles together before launching the goroutine.
func (s *KV) Start(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done, s.started = cancel, make(chan struct{}), true
	// Publish lifetime ownership before launching so concurrent Stop can cancel and await the same worker without missing late activity.
	go func() {
		defer close(s.done)
		s.run(ctx)
	}()
	return nil
}

// Stop seals maintenance startup and waits for the owned worker to return.
// Cancellation does not undo completed cleanup batches. If the caller's deadline
// expires, later Stop calls can continue waiting for the same worker completion.
//
// The terminal flag and cancellation signal are published under the lifecycle
// lock before waiting. A concurrent Start cannot create another worker after
// that point. Database operations remain owned by the original worker until
// they actually return, even when this caller has exhausted its wait budget.
func (s *KV) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	if s.cancel != nil {
		s.cancel()
	}
	done := s.done
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run stops scheduling work as soon as the shared lifetime ends. Each sweep
// has its own deadline so a busy database does not stall shutdown.
func (s *KV) run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			budget, cancel := context.WithTimeout(ctx, 30*time.Second)
			err := s.expire(budget)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.logger.Warn("Plugin KV expiration failed", "error", err)
			}
		}
	}
}

// expire removes expired rows in bounded committed batches until none remain.
// The caller supplies the run deadline. Earlier deletions remain committed when
// cancellation or a later batch failure prevents the remainder from being removed.
func (s *KV) expire(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Small committed batches release row locks between calls and bound each statement's effect during normal host shutdown.
		count, err := s.store.KVExpire(ctx, 1000)
		if err != nil {
			return err
		}
		if count < 1000 {
			return nil
		}
	}
}
