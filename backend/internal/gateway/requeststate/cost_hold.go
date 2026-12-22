package requeststate

import (
	"context"
	"maps"
	"sync"
)

// cost_hold.go tracks a request-scoped map of active cost-hold release callbacks
// by logical bucket across provider failover attempts and completion handoff.
// API admission can acquire Redis soft holds across wallet balance and
// subscription buckets before forwarding and re-estimate on provider failover.
// CostHoldHandle tracks active holds per bucket so failover transitions that
// shrink or switch buckets release dropped buckets immediately without deleting
// freshly updated buckets, abnormal exits release all holds via defer, and
// accepted completion tasks take exclusive ownership via Handoff.

// costHoldHandleContextKey isolates CostHoldHandle values in request contexts.
type costHoldHandleContextKey struct{}

// CostHoldHandle owns a request's active per-bucket cost-hold release callbacks
// until either the request exits or completion takes ownership via Handoff.
type CostHoldHandle struct {
	checked bool // an earlier attempt may have reached the provider
	// mu guards holds and handedOff across concurrent failover updates,
	// completion handoff, and deferred request cleanup.
	mu        sync.Mutex                       // coordinates hold replacement and handoff
	holds     map[string]func(context.Context) // active cleanup callbacks keyed by bucket
	handedOff bool                             // true once completion owns release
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

// SetHolds installs the request's latest per-bucket release callbacks and
// immediately releases any previously held bucket absent from next. Overlapping
// buckets adopt the new callback without deleting the freshly updated Redis
// entry, while an empty or nil map releases all prior holds.
func (h *CostHoldHandle) SetHolds(ctx context.Context, next map[string]func(context.Context)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.handedOff {
		h.mu.Unlock()
		releaseHoldMap(ctx, next)
		return
	}
	var removed []func(context.Context)
	for bucket, fn := range h.holds {
		if fn == nil {
			continue
		}
		if _, keep := next[bucket]; !keep {
			removed = append(removed, fn)
		}
	}
	if len(next) == 0 {
		h.holds = nil
	} else {
		h.holds = maps.Clone(next)
	}
	h.mu.Unlock()

	for _, fn := range removed {
		fn(ctx)
	}
}

// Release invokes and clears all active bucket release callbacks unless
// ownership has already been transferred via Handoff. Repeated calls are no-ops.
func (h *CostHoldHandle) Release(ctx context.Context) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.handedOff || len(h.holds) == 0 {
		h.mu.Unlock()
		return
	}
	prev := h.holds
	h.holds = nil
	h.mu.Unlock()
	releaseHoldMap(ctx, prev)
}

// Handoff transfers exclusive ownership of all active bucket release callbacks
// to an asynchronous completion task. Subsequent Release or Handoff calls become
// no-ops, and the returned callback is guarded by sync.Once so callers can
// invoke it safely on both completion exit and queue-drop paths.
func (h *CostHoldHandle) Handoff() func(context.Context) {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.handedOff {
		h.mu.Unlock()
		return nil
	}
	h.handedOff = true
	prev := h.holds
	h.holds = nil
	h.mu.Unlock()
	if len(prev) == 0 {
		return nil
	}
	var once sync.Once
	return func(ctx context.Context) {
		once.Do(func() {
			releaseHoldMap(ctx, prev)
		})
	}
}

// releaseHoldMap invokes every non-nil bucket cleanup callback in holds.
func releaseHoldMap(ctx context.Context, holds map[string]func(context.Context)) {
	for _, fn := range holds {
		if fn != nil {
			fn(ctx)
		}
	}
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
