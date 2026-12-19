package provider

import (
	"context"
	"maps"

	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// create.go validates and persists new providers, binds their groups, and
// registers OAuth privacy setup.
// Provider creation validates configuration before saving a record and binding
// requested groups. When storage implements DuplicateStore, record creation,
// initial memberships, and the scheduler outbox row commit in one transaction;
// plain compatibility stores fall back to sequential Create and BindGroups.
// Platform credential hooks run before that write.
//
// OpenAI and Antigravity OAuth creation also registers privacy work through the
// application's background task tracker. That task receives a record copy so
// privacy's Extra updates stay separate from the value returned to the caller.
// Proxy lookup supports credential validation on a best-effort basis; absent or
// failed proxy reads leave validation to continue with the record's existing
// association.

// CreateProvider validates and saves provider configuration, then binds its
// requested groups. Callers supply a nonnil input. Extra begins with a shallow
// copy, while credential normalization can modify or replace input.Credentials
// before storage is called.
//
// When groupIDs is nonempty and the store implements DuplicateStore, record
// creation and group binding execute in a single transaction via
// CreateWithProviderGroups; otherwise Create and BindGroups run sequentially.
// Successful OpenAI or Antigravity OAuth creation submits a copied record to
// the required background callback after those calls return.
func (s *Admin) CreateProvider(ctx context.Context, input *CreateProviderInput) (*Record, error) {
	providerExtra := maps.Clone(input.Extra)
	prepared, err := prepareProviderWrite(providerWriteInput{
		mode:         providerWriteCreate,
		platform:     input.Platform,
		credentials:  input.Credentials,
		extra:        providerExtra,
		loadLocation: s.options.Creation.LoadLocation,
	})
	if err != nil {
		return nil, err
	}
	input.Credentials = prepared.credentials
	providerExtra, err = NormalizeGrokMediaEligibilityExtra(input.Platform, prepared.extra)
	if err != nil {
		return nil, err
	}

	groupIDs := input.GroupIDs
	if len(groupIDs) > 0 && s.options.Groups != nil {
		if err := s.ValidateGroupIDs(ctx, groupIDs); err != nil {
			return nil, err
		}
	}

	provider, err := BuildProviderForCreate(input, providerExtra, s.options.Creation)
	if err != nil {
		return nil, err
	}
	// Prepare Qoder machine credentials before validating the PAT so its exchange
	// uses the machine identity that this provider will retain after creation.
	if provider.IsQoderCosy() {
		s.options.Credentials.Prepare(provider)
	}
	s.attachProxyForValidation(ctx, provider)
	if err := s.options.Credentials.Validate(ctx, provider); err != nil {
		return nil, err
	}
	if len(groupIDs) > 0 {
		if err := createProviderWithGroups(ctx, s.providerRepo, provider, groupIDs); err != nil {
			return nil, err
		}
	} else if err := s.providerRepo.Create(ctx, provider); err != nil {
		return nil, err
	}

	// Privacy writes may run after the HTTP response. Copy supported mutable record
	// values so the privacy service's updates do not race with returned Extra maps.
	if provider.Type == capability.ProviderTypeOAuth && (provider.Platform == capability.PlatformOpenAI || provider.Platform == capability.PlatformAntigravity) {
		value := CloneRecord(provider)
		s.options.Background("service/admin_provider.go:CreateProvider", func() {
			defer func() {
				// Creation calls have returned before privacy starts. Log a panic and
				// finish this background task while leaving those completed storage
				// operations to their existing transaction owner.
				if r := recover(); r != nil {
					event := "create_provider_openai_privacy_panic"
					if value.Platform == capability.PlatformAntigravity {
						event = "create_provider_antigravity_privacy_panic"
					}
					s.options.Error(event, "provider_id", value.ID, "recover", r)
				}
			}()
			if value.Platform == capability.PlatformOpenAI {
				s.options.Privacy.EnsureOpenAIPrivacy(context.Background(), value)
			} else {
				s.options.Privacy.EnsureAntigravityPrivacy(context.Background(), value)
			}
		})
	}

	return provider, nil
}

// attachProxyForValidation loads a positive proxy selection when the record
// lacks its association. Missing dependencies, existing associations, and
// lookup errors leave the record unchanged so credential validation can
// continue.
func (s *Admin) attachProxyForValidation(ctx context.Context, value *Record) {
	if s.options.Proxies == nil || value == nil || value.Proxy != nil || value.ProxyID == nil || *value.ProxyID <= 0 {
		return
	}
	// Proxy loading supplements credential checks. Ignore lookup failure here
	// so this preparation step does not substitute a proxy read error for
	// platform validation.
	if proxy, err := s.options.Proxies.GetByID(ctx, *value.ProxyID); err == nil && proxy != nil {
		value.Proxy = proxy
	}
}

// createProviderWithGroups persists a new provider and its initial group
// memberships in one transaction when store implements DuplicateStore, falling
// back to sequential Create and BindGroups for compatibility test stores.
func createProviderWithGroups(ctx context.Context, store AdminStore, value *Record, groupIDs []int64) error {
	if creator, ok := store.(DuplicateStore); ok {
		memberships := make([]GroupMembership, len(groupIDs))
		for i, groupID := range groupIDs {
			memberships[i] = GroupMembership{GroupID: groupID}
		}
		return creator.CreateWithProviderGroups(ctx, value, memberships)
	}
	if err := store.Create(ctx, value); err != nil {
		return err
	}
	return store.BindGroups(ctx, value.ID, groupIDs)
}
