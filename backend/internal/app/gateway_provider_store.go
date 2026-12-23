package app

import (
	"context"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
)

// gateway_provider_store.go adapts stored provider records and candidate
// queries for gateway execution.
// Gateway execution reads provider configuration through the application's
// provider store and sends quota increments to billing storage. Read adapters
// create execution targets with provider-module copying and clock setup,
// retaining nil list results so selection sees the underlying query's absence
// convention.

// executionProviderStore adapts provider reads for gateway execution.
type executionProviderStore struct {
	data *providerpostgres.ProviderStore // provider configuration store
}

// GetByID converts the stored record into a copied execution target. Missing
// records remain nil through NewExecutionProvider, and the repository error is
// returned with the converted result.
func (r *executionProviderStore) GetByID(ctx context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.GetByID(ctx, id)
	return gatewayprovider.NewExecutionProvider(v), err
}

// ListSchedulableByPlatform converts eligible platform providers into gateway
// execution targets.
func (r *executionProviderStore) ListSchedulableByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListSchedulableByPlatform(ctx, platform)
	return gatewayprovider.ExecutionProviders(v), err
}

// ListSchedulableByGroupIDAndPlatform converts eligible group and platform
// provider records.
func (r *executionProviderStore) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListSchedulableByGroupIDAndPlatform(ctx, groupID, platform)
	return gatewayprovider.ExecutionProviders(v), err
}

// ListSchedulableByPlatforms converts providers eligible for the supplied
// platform list.
func (r *executionProviderStore) ListSchedulableByPlatforms(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListSchedulableByPlatforms(ctx, platforms)
	return gatewayprovider.ExecutionProviders(v), err
}

// ListSchedulableUngroupedByPlatform converts eligible ungrouped providers of
// one platform.
func (r *executionProviderStore) ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListSchedulableUngroupedByPlatform(ctx, platform)
	return gatewayprovider.ExecutionProviders(v), err
}

// ListSchedulableUngroupedByPlatforms converts eligible ungrouped providers of
// the requested platforms.
func (r *executionProviderStore) ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListSchedulableUngroupedByPlatforms(ctx, platforms)
	return gatewayprovider.ExecutionProviders(v), err
}

// ListSchedulableByGroupIDAndPlatforms converts eligible providers for one
// group and platform list.
func (r *executionProviderStore) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListSchedulableByGroupIDAndPlatforms(ctx, groupID, platforms)
	return gatewayprovider.ExecutionProviders(v), err
}

// ListModelAvailabilityCandidates converts persistent providers selected for
// model diagnostics. groupID, platforms, and includeGrouped are passed to
// storage, whose candidate rules include configured providers beyond
// immediately schedulable execution targets.
func (r *executionProviderStore) ListModelAvailabilityCandidates(
	ctx context.Context,
	groupID *int64,
	platforms []string,
	includeGrouped bool,
) ([]gatewayprovider.ExecutionProvider, error) {
	v, err := r.data.ListModelAvailabilityCandidates(ctx, groupID, platforms, includeGrouped)
	return gatewayprovider.ExecutionProviders(v), err
}
