package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// admin.go queries provider records and performs administrative deletion,
// recovery, scheduling, and quota-reset operations.
// Manual recovery can leave completed steps in place after a later error.
// List queries pass filtering and sorting to storage.
//
// Recovery completes storage cleanup calls before removing the process
// scheduling block. The supplied store or its outer transaction owner controls
// when those writes become durable.

var (
	// Administration reuses billing's missing-provider error and defines distinct
	// input and proxy-state errors so callers can classify management failures.
	ErrProviderNotFound      = billing.ErrProviderNotFound
	ErrProviderNilInput      = apperror.BadRequest("PROVIDER_NIL_INPUT", "provider input cannot be nil")
	ErrProviderNotInFallback = apperror.BadRequest("PROVIDER_NOT_IN_FALLBACK", "provider is not in proxy fallback state")
)

// ListProviders returns the requested filtered page and its matching total from
// storage.
func (s *Admin) ListProviders(ctx context.Context, page, pageSize int, platform, providerType, status, search string, groupID int64, privacyMode string, sortBy, sortOrder string) ([]Record, int64, error) {
	params := pagination.PaginationParams{Page: page, PageSize: pageSize, SortBy: sortBy, SortOrder: sortOrder}
	providers, result, err := s.providerRepo.ListWithFilters(ctx, params, platform, providerType, status, search, groupID, privacyMode)
	if err != nil {
		return nil, 0, err
	}
	return providers, result.Total, nil
}

// ListProvidersForSchedulerScoreFilter reads every matching provider for
// administrator score diagnostics. A nil Admin or missing store returns nil
// records successfully, allowing optional diagnostics to skip unavailable
// administration.
func (s *Admin) ListProvidersForSchedulerScoreFilter(ctx context.Context, platform, providerType, status, search string, groupID int64, privacyMode string) ([]Record, error) {
	if s == nil || s.providerRepo == nil {
		return nil, nil
	}
	return s.providerRepo.ListAllWithFilters(ctx, platform, providerType, status, search, groupID, privacyMode)
}

// ListSchedulableProvidersForAdvancedSchedulerScore reads schedulable members
// of a positive group ID. Missing administration or a nil/nonpositive group
// skips the query; a blank trimmed platform selects the supported platform
// list.
func (s *Admin) ListSchedulableProvidersForAdvancedSchedulerScore(ctx context.Context, groupID *int64, platform string) ([]Record, error) {
	if s == nil || s.providerRepo == nil || groupID == nil || *groupID <= 0 {
		return nil, nil
	}
	platform = strings.TrimSpace(platform)
	if platform != "" {
		return s.providerRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, platform)
	}
	return s.providerRepo.ListSchedulableByGroupIDAndPlatforms(ctx, *groupID, capability.ProviderPlatforms())
}

// GetProvider reads one provider record through the administrative store.
func (s *Admin) GetProvider(ctx context.Context, id int64) (*Record, error) {
	return s.providerRepo.GetByID(ctx, id)
}

// GetProvidersByIDs reads the requested provider IDs through one storage call.
// Empty input returns an allocated empty slice; lookup failures are wrapped
// with context while retaining the underlying error.
func (s *Admin) GetProvidersByIDs(ctx context.Context, ids []int64) ([]*Record, error) {
	if len(ids) == 0 {
		return []*Record{}, nil
	}

	providers, err := s.providerRepo.GetByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to get providers by IDs: %w", err)
	}

	return providers, nil
}

// DeleteProvider removes the provider through the administrative store.
func (s *Admin) DeleteProvider(ctx context.Context, id int64) error {
	return s.providerRepo.Delete(ctx, id)
}

// ClearProviderError delegates recovery to RecoveryService so error cleanup
// requires StatusError (never reactivating disabled providers), clears observed
// runtime health windows, resets failure counters when configured, and removes
// the process scheduling block once before reloading the record.
//
// Earlier storage steps remain applied if a later step fails. The final lookup
// can also fail after cleanup has completed.
func (s *Admin) ClearProviderError(ctx context.Context, id int64) (*Record, error) {
	if _, err := s.recoveryService().RecoverProviderState(ctx, id, ProviderRecoveryOptions{}); err != nil {
		return nil, err
	}
	return s.providerRepo.GetByID(ctx, id)
}

// recoveryService returns the configured shared RecoveryService or builds a
// store-backed instance carrying the optional RuntimeBlocker.
func (s *Admin) recoveryService() *RecoveryService {
	if s.options.Recovery != nil {
		return s.options.Recovery
	}
	options := RecoveryOptions{}
	if s.options.RuntimeBlocker != nil {
		options.ClearSchedulingBlock = s.options.RuntimeBlocker.ClearProviderSchedulingBlock
		if fenced, ok := s.options.RuntimeBlocker.(ManagedRecoveryUnblocker); ok {
			options.ManagedUnblocker = fenced
		}
	}
	return NewRecoveryService(s.providerRepo, nil, options)
}

// SetProviderSchedulable writes the administrator's scheduling switch and
// reloads the provider. A read failure follows a successful write call, whose
// transaction completion belongs to storage; callers can retry the lookup to
// display its result.
func (s *Admin) SetProviderSchedulable(ctx context.Context, id int64, schedulable bool) (*Record, error) {
	if err := s.providerRepo.SetSchedulable(ctx, id, schedulable); err != nil {
		return nil, err
	}
	updated, err := s.providerRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// ResetProviderQuota delegates quota and cooldown reset to the injected billing
// writer.
func (s *Admin) ResetProviderQuota(ctx context.Context, id int64) error {
	if _, err := s.providerRepo.GetByID(ctx, id); err != nil {
		return err
	}
	return s.options.Quotas.ResetQuotaUsedAndClearRateLimitCooldown(ctx, id)
}

// RevertProviderProxyFallback restores the proxy saved before automatic fallback.
func (s *Admin) RevertProviderProxyFallback(ctx context.Context, id int64) error {
	return s.providerRepo.RevertProxyFallback(ctx, id)
}
