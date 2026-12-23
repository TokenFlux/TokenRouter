package app

import (
	"context"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
)

// gateway_provider_mutations.go adapts gateway provider mutations and copies
// updated records back into their execution targets.
// Execution targets contain a provider record plus request-specific route and
// capability data. Full-record updates send a provider-module copy to storage,
// then copy the returned record back into the existing execution target so
// callbacks bound to that target see its resulting state. That transfer runs
// even when persistence returns an error.
//
// The remaining writes cover credential fields, model cooldowns and Codex
// usage observations. Other provider health writes bypass this adapter.

// Update copies the execution record for the provider store's full update and
// transfers the resulting fields back afterward. Callers synchronize the
// mutable target while its request-specific callbacks may read it.
//
// The transfer is performed whether the store succeeds or returns an error.
// ApplyExecutionRecord updates the existing Record address and leaves Route and
// Capabilities available, so a persisted-record round trip does not discard the
// attempt's resolved routing data.
func (r *executionProviderStore) Update(ctx context.Context, provider *gatewayprovider.ExecutionProvider) error {
	v := gatewayprovider.ExecutionRecord(provider)
	err := r.data.Update(ctx, v)
	// Copy back after the full update even when persistence fails, so the
	// request target retains the store-returned fields alongside its current route and capabilities.
	gatewayprovider.ApplyExecutionRecord(provider, v)
	return err
}

// UpdateCredentials delegates replacement of the provider credential object to
// storage. The supplied map is passed unchanged to the store, whose shared
// mutation path owns persistence and scheduler propagation.
func (r *executionProviderStore) UpdateCredentials(ctx context.Context, id int64, credentials map[string]any) error {
	return r.data.UpdateCredentials(ctx, id, credentials)
}

// SetModelRateLimit delegates one scope deadline and optional reason to
// storage. An empty scope succeeds without a write, and the store considers
// only the first supplied reason.
func (r *executionProviderStore) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	return r.data.SetModelRateLimit(ctx, id, scope, resetAt, reason...)
}

// UpdateExtra delegates merging Extra values through the provider patch path.
// Storage can remove deprecated keys from updates before serialization, so
// callers account for that map mutation when reusing their input.
func (r *executionProviderStore) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	return r.data.UpdateExtra(ctx, id, updates)
}
