package requeststate

import (
	"context"
	"sync"
)

// cost_hold.go transfers one logical reservation between admission and
// completion. Billing owns its funding shares, including any later moves.

// costHoldHandleContextKey isolates CostHoldHandle values in request contexts.
type costHoldHandleContextKey struct{}

// CostHoldHandle has a single release owner, independent of bucket count.
type CostHoldHandle struct {
	mu                 sync.Mutex
	checked, handedOff bool
	release            func(context.Context)
}

// WithCostHoldHandle attaches a fresh CostHoldHandle to ctx and returns both
// the derived context and handle. Nil ctx defaults to context.Background.
func WithCostHoldHandle(ctx context.Context) (context.Context, *CostHoldHandle) {
	if ctx == nil {
		ctx = context.Background()
	}
	handle := &CostHoldHandle{}
	return context.WithValue(ctx, costHoldHandleContextKey{}, handle), handle
}

// CostHoldHandleFromContext retrieves the request-scoped CostHoldHandle from
// ctx, returning nil and false when absent.
func CostHoldHandleFromContext(ctx context.Context) (*CostHoldHandle, bool) {
	if ctx == nil {
		return nil, false
	}
	handle, ok := ctx.Value(costHoldHandleContextKey{}).(*CostHoldHandle)
	return handle, ok && handle != nil
}

// CopyCostHoldHandle propagates an existing CostHoldHandle from src onto dst.
// When src carries no handle, dst is returned unchanged.
func CopyCostHoldHandle(dst, src context.Context) context.Context {
	handle, ok := CostHoldHandleFromContext(src)
	if !ok {
		return dst
	}
	if dst == nil {
		dst = context.Background()
	}
	return context.WithValue(dst, costHoldHandleContextKey{}, handle)
}

// Replace installs the current attempt and releases the previous one. The
// billing lease checks ownership so that late cleanup cannot undo a retry.
func (h *CostHoldHandle) Replace(ctx context.Context, next func(context.Context)) {
	if h == nil {
		if next != nil {
			next(ctx)
		}
		return
	}
	h.mu.Lock()
	prev := h.release
	if h.handedOff {
		prev = next
	} else {
		h.release = next
	}
	h.mu.Unlock()
	if prev != nil {
		prev(ctx)
	}
}

// Release drops the current attempt unless completion already owns it.
func (h *CostHoldHandle) Release(ctx context.Context) { h.Replace(ctx, nil) }

// Handoff transfers cleanup to the completion task, exactly once even
// when a queue rejection and a synchronous fallback race.
func (h *CostHoldHandle) Handoff() func(context.Context) {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.handedOff = true
	release := h.release
	h.release = nil
	if release == nil {
		return nil
	}
	var once sync.Once
	return func(ctx context.Context) { once.Do(func() { release(ctx) }) }
}

// BeginCostCheck returns true only for the first preflight of a request or
// WebSocket turn. A later denial cannot promise that no work was performed.
func (h *CostHoldHandle) BeginCostCheck() bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	first := !h.checked
	h.checked = true
	return first
}
