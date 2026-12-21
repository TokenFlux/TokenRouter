package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// admin_edit.go validates and applies single-provider and bulk configuration
// edits, including proxy and group updates.
// Provider edits combine user-selected configuration with credentials and
// observations that may change after the initial read. UpdateProvider validates
// a prospective record, then describes the selected fields in
// ConfigurationChange so configuration-aware storage can merge them into the
// latest locked record. Internal credential and Extra patches retain their raw
// key sets for that merge.
//
// When the store implements ConfigurationGroupWriter, UpdateProvider writes
// configuration and replacement group memberships inside one transaction;
// plain AdminStore adapters execute those two writes separately, so a later
// error can leave earlier changes committed. Bulk editing validates protocol
// changes for each target before submitting shared scalar and JSON updates,
// then reports membership failures per requested ID. Service-managed snapshots
// and quota counters remain controlled by their dedicated writers during
// configuration replacement.

// ConfigurationGroupWriter merges declared configuration fields and replaces a
// provider's group memberships within a single transaction.
type ConfigurationGroupWriter interface {
	// UpdateConfigurationWithGroups applies change against the locked provider
	// record and replaces its group memberships together with their scheduler
	// outbox events in one transaction.
	UpdateConfigurationWithGroups(context.Context, *Record, ConfigurationChange, []int64) error
}

// UpdateProvider validates an edit and saves its selected configuration fields.
// Callers supply a nonnil input. In ordinary edits, empty credential maps skip
// replacement.
// Extra distinguishes omission, explicit empty replacement, and deprecated-only
// input.
//
// Configuration-aware stores merge selected fields and omitted secrets against
// their latest locked record. ExpectedCredentials and nonnil raw maintenance
// patches require that writer capability. A plain Update adapter receives the
// prospective configuration record. When GroupIDs is nonnil, stores
// implementing ConfigurationGroupWriter persist configuration and group
// replacement in one transaction; other stores run WriteConfiguration followed
// by BindGroups, where a later error can leave prior writes applied.
func (s *Admin) UpdateProvider(ctx context.Context, id int64, input *UpdateProviderInput) (*Record, error) {
	provider, err := s.providerRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	var expected *CredentialVersion
	// Freeze the refresh identity before further normalization. The initial check
	// rejects stale input, and the writer repeats it against the locked row.
	if input.ExpectedCredentials != nil {
		frozen := CloneCredentialVersion(*input.ExpectedCredentials)
		expected = &frozen
		if !MatchesCredentialVersion(provider, frozen) {
			return nil, ErrRefreshProviderStateChanged
		}
	}
	credentialInput := input.Credentials
	// Retain submitted credentials separately from the merged validation view.
	// A nonnil raw map lets storage merge selected keys with values changed
	// after this read.
	if input.PatchCredentials {
		credentialInput = CloneValues(input.Credentials)
		// Normalize effort-scoped mappings on the raw patch itself so locked
		// storage merges canonical keys rather than raw submitted spellings.
		if err := NormalizeEffortModelMappingCredentials(credentialInput); err != nil {
			return nil, err
		}
		copy := *input
		copy.Credentials = MergeCredentials(provider.Credentials, CloneValues(credentialInput))
		input = &copy
	}
	var extraPatch map[string]any
	// Validate the merged Extra view separately from raw maintenance input.
	// A nonnil raw map carries key-merge intent into the latest locked record;
	// nil carries no raw patch.
	if input.PatchExtra {
		extraPatch = CloneValues(input.Extra)
		DiscardManagedConfigurationExtra(extraPatch)
		if err := NormalizeClaudeCodeClientRestrictionExtra(extraPatch); err != nil {
			return nil, err
		}
		copy := *input
		copy.Extra = CloneValues(provider.Extra)
		if copy.Extra == nil {
			copy.Extra = map[string]any{}
		}
		maps.Copy(copy.Extra, extraPatch)
		input = &copy
	}
	var computeResetAt, normalizeWindowAt *time.Time
	previousUsageMonitorIdentity := UsageMonitorIdentityFingerprint(provider)
	originalQoderSite, originalQoderSiteErr := s.options.Credentials.Site(provider)
	originalQoderPAT := strings.TrimSpace(provider.GetCredential("pat"))
	normalizedExtra, shouldReplaceExtra := NormalizeDeprecatedProviderExtraUpdate(input.Extra)
	if shouldReplaceExtra {
		if IsOpenAIAPIKeyProvider(provider) && HasOpenAIConfigurationPatch(nil, normalizedExtra) {
			if err := NormalizeOpenAIAPIKeyConfigurationPatch(nil, normalizedExtra); err != nil {
				return nil, err
			}
		}
		normalizedExtra, err = NormalizeGrokMediaEligibilityUpdateExtra(provider, input, normalizedExtra)
		if err != nil {
			return nil, err
		}
		preparedExtra, prepErr := prepareProviderWrite(providerWriteInput{
			mode:         providerWriteUpdate,
			platform:     provider.Platform,
			extra:        normalizedExtra,
			loadLocation: s.options.Creation.LoadLocation,
		})
		if prepErr != nil {
			return nil, prepErr
		}
		normalizedExtra = preparedExtra.extra
	}
	previousOllamaUsageIdentity := OllamaCloudUsageIdentity(provider)
	wasOveragesEnabled := provider.IsOveragesEnabled()
	var change ConfigurationChange

	if input.Name != "" {
		provider.Name = input.Name
		change.Fields |= ConfigName
	}
	if input.Type != "" {
		provider.Type = input.Type
		change.Fields |= ConfigType
	}
	if input.Notes != nil {
		provider.Notes = NormalizeProviderNotes(input.Notes)
		change.Fields |= ConfigNotes
	}
	if len(input.Credentials) > 0 {
		incomingCredentials := PreserveProtocolCredentials(provider.Credentials, input.Credentials)
		if IsOpenAIAPIKeyProvider(provider) {
			// Normalize submitted compatibility aliases before merging saved
			// credentials. Otherwise an echoed modern value could override the
			// administrator's legacy selection.
			if err := NormalizeOpenAIAPIKeyConfigurationPatch(incomingCredentials, nil); err != nil {
				return nil, err
			}
		}
		// The UI receives redacted credentials and omits secrets when
		// submitting the object. Fill those omitted fields from the current
		// record.
		provider.Credentials = MergePreservingSensitiveCreds(provider.Credentials, incomingCredentials)
		preparedCreds, prepErr := prepareProviderWrite(providerWriteInput{
			mode:        providerWriteUpdate,
			platform:    provider.Platform,
			credentials: provider.Credentials,
		})
		if prepErr != nil {
			return nil, prepErr
		}
		provider.Credentials = preparedCreds.credentials
		if err := ValidateGeminiThirdPartyBaseURL(provider); err != nil {
			return nil, err
		}
	}
	// Nil Extra preserves the current value; an empty map clears configurable
	// fields. Persist extra:{} when quota keys are removed. A patch containing
	// only deprecated keys is ignored.
	if shouldReplaceExtra {
		DiscardDeprecatedProviderExtra(normalizedExtra)
		if err := NormalizeUpstreamUsageExtra(normalizedExtra); err != nil {
			return nil, err
		}
		// Usage-query configuration is edited independently. Retain a valid
		// saved value when a full replacement omits its key, then request
		// locked-value retention.
		if _, provided := input.Extra[UpstreamUsageQueryExtraKey]; !provided {
			if value, exists := provider.Extra[UpstreamUsageQueryExtraKey]; exists {
				if normalized, ok := NormalizedUpstreamUsageConfigValue(value); ok {
					normalizedExtra[UpstreamUsageQueryExtraKey] = normalized
				}
			}
		}
		// An omitted reminder object retains the saved policy; disabling reminders
		// requires an explicit enabled=false value so unrelated edits cannot erase it.
		if _, provided := input.Extra[UpstreamBalanceAlertExtraKey]; !provided {
			if value, exists := provider.Extra[UpstreamBalanceAlertExtraKey]; exists {
				normalizedExtra[UpstreamBalanceAlertExtraKey] = value
			}
		}
		// Retain cloned managed observations for prospective validation and
		// plain-update stores. ConfigurationWriter later substitutes the latest
		// billing and maintenance values under lock.
		RestoreManagedConfigurationExtra(normalizedExtra, provider.Extra)
		if IsOpenAIAPIKeyProvider(provider) {
			// Continuation capability has an independent control. Carry its
			// saved value through validation when omitted, and ask storage to
			// retain the latest value.
			_, continuationProvided := input.Extra[ExtraKeyResponsesContinuationSupported]
			if !continuationProvided {
				if value, ok := provider.Extra[ExtraKeyResponsesContinuationSupported]; ok {
					normalizedExtra[ExtraKeyResponsesContinuationSupported] = value
				}
			}
		}
		// Preserve the prospective view as well as the value storage will read under lock.
		for _, setting := range protocolSettings {
			if _, supplied := input.Extra[setting.key]; supplied || !setting.applies(provider) {
				continue
			}
			if value, exists := provider.Extra[setting.key]; exists {
				normalizedExtra[setting.key] = value
			}
			change.PreserveExtraKeys = append(change.PreserveExtraKeys, setting.key)
		}
		normalizedExtra = PrepareCodexFingerprintExtraForUpdate(provider, normalizedExtra, s.options.Creation.NewSeed)
		provider.Extra = normalizedExtra
		if provider.Platform == capability.PlatformAntigravity && wasOveragesEnabled && !provider.IsOveragesEnabled() {
			delete(provider.Extra, "antigravity_credits_overages")
			// Disabling overages drops the credit-specific cooldown while
			// retaining ordinary model limits, whose constraints still apply to
			// the selected provider.
			if rawLimits, ok := provider.Extra["model_rate_limits"].(map[string]any); ok {
				delete(rawLimits, "AICredits")
			}
		}
		// Enabling credit overages changes how existing model cooldowns apply.
		// Clear the old model-limit view before validating and saving that
		// configuration change.
		if provider.Platform == capability.PlatformAntigravity && !wasOveragesEnabled && provider.IsOveragesEnabled() {
			delete(provider.Extra, "model_rate_limits")
			delete(provider.Extra, "antigravity_credits_overages")
		}
		// Reject invalid reset configuration before deriving windows. Capture
		// both observation times so the writer can recompute using current
		// locked usage counters.
		if err := ValidateQuotaResetConfig(provider.Extra, s.options.Creation.LoadLocation); err != nil {
			return nil, err
		}
		resetNow := s.options.Creation.Now()
		computeResetAt = &resetNow
		ComputeQuotaResetAt(provider.Extra, resetNow, s.options.Creation.LoadLocation)
		windowNow := s.options.Creation.Now()
		normalizeWindowAt = &windowNow
		NormalizeFixedQuotaWindows(provider.Extra, windowNow, s.options.Creation.LoadLocation)
	}
	if input.Extra == nil {
		provider.Extra = PrepareCodexFingerprintExtraForUpdate(provider, provider.Extra, s.options.Creation.NewSeed)
	}
	if input.ProxyID != nil {
		if *input.ProxyID == 0 {
			provider.ProxyID = nil
		} else {
			provider.ProxyID = input.ProxyID
		}
		// A changed proxy ID makes the hydrated association stale. Clear it
		// before credential validation loads the association selected by the
		// prospective configuration.
		provider.Proxy = nil
	}
	DiscardDeprecatedProviderExtra(provider.Extra)
	// Interpret supplied legacy protocol selections before normalizing the
	// unified set, so saved modern fields cannot override an older client's
	// requested protocol change.
	ApplyLegacyProtocolPatch(provider, input.Credentials, input.Extra)
	if err := NormalizeTextEndpointCredentials(provider, false); err != nil {
		return nil, err
	}
	if err := NormalizeOpenAIAPIKeyConfiguration(provider); err != nil {
		return nil, err
	}
	if err := NormalizeProviderProtocols(provider); err != nil {
		return nil, err
	}
	// Stored Ollama observations belong to the credentials and proxy that
	// produced them. Remove them when the prospective identity changes or
	// leaves that provider kind.
	if provider.Extra != nil {
		if !IsOllamaCloudUsageProvider(provider) {
			delete(provider.Extra, OllamaCloudUsageSessionExtraKey)
			delete(provider.Extra, OllamaCloudUsageAutoRefreshExtraKey)
			delete(provider.Extra, OllamaCloudUsageSnapshotExtraKey)
		} else if !reflect.DeepEqual(previousOllamaUsageIdentity, OllamaCloudUsageIdentity(provider)) {
			delete(provider.Extra, OllamaCloudUsageSessionExtraKey)
			delete(provider.Extra, OllamaCloudUsageAutoRefreshExtraKey)
			delete(provider.Extra, OllamaCloudUsageSnapshotExtraKey)
		}
	}

	if input.Concurrency != nil {
		provider.Concurrency = NormalizeProviderConcurrency(provider.Platform, provider.Type, *input.Concurrency)
		change.Fields |= ConfigConcurrency
	}

	if input.Priority != nil {
		provider.Priority = *input.Priority
		change.Fields |= ConfigPriority
	}
	if input.RateMultiplier != nil {
		if *input.RateMultiplier < 0 {
			return nil, errors.New("rate_multiplier must be >= 0")
		}
		provider.RateMultiplier = input.RateMultiplier
		change.Fields |= ConfigRateMultiplier
	}
	// Bound scheduler denominators before saving the selected load override.
	if input.LoadFactor != nil {
		if *input.LoadFactor <= 0 {
			provider.LoadFactor = nil // Nonpositive values clear the override.
		} else if *input.LoadFactor > 10000 {
			return nil, errors.New("load_factor must be <= 10000")
		} else {
			provider.LoadFactor = input.LoadFactor
		}
		change.Fields |= ConfigLoadFactor
	}
	if input.Status != "" {
		provider.Status = input.Status
		change.Fields |= ConfigStatus
	}
	if input.ExpiresAt != nil {
		if *input.ExpiresAt <= 0 {
			provider.ExpiresAt = nil
		} else {
			// Convert supplied Unix seconds into a separate expiration time value.
			expiresAt := time.Unix(*input.ExpiresAt, 0)
			provider.ExpiresAt = &expiresAt
		}
		change.Fields |= ConfigExpiresAt
	}
	if input.AutoPauseOnExpired != nil {
		provider.AutoPauseOnExpired = *input.AutoPauseOnExpired
		change.Fields |= ConfigAutoPauseOnExpired
	}

	if input.GroupIDs != nil {
		if err := s.ValidateGroupIDs(ctx, *input.GroupIDs); err != nil {
			return nil, err
		}
	}

	// A site change with the same existing PAT can defer exchange validation.
	// Compare site and trimmed PAT so a replaced PAT is checked now; an
	// unreadable original site disables deferral and leaves prospective
	// validation to check the request.
	deferQoderPATValidation := false
	if provider.IsQoder() && originalQoderSiteErr == nil && originalQoderPAT != "" && originalQoderPAT == strings.TrimSpace(provider.GetCredential("pat")) {
		if currentSite, siteErr := s.options.Credentials.Site(provider); siteErr == nil {
			deferQoderPATValidation = currentSite != originalQoderSite
		}
	}
	s.attachProxyForValidation(ctx, provider)
	// usage monitor observations belong to one usage identity. A credential or
	// configuration identity change invalidates that snapshot before
	// prospective validation.
	if previousUsageMonitorIdentity != UsageMonitorIdentityFingerprint(provider) && provider.Extra != nil {
		delete(provider.Extra, UsageMonitorSnapshotExtraKey)
	}
	if err := s.options.Credentials.ValidateEdit(ctx, provider, deferQoderPATValidation); err != nil {
		return nil, err
	}
	if _, err := BalanceAlertConfiguration(provider); err != nil {
		return nil, err
	}
	change.ExtraPatch = extraPatch
	change.ExpectedCredentials = expected
	change.NormalizeProtocols = true
	change.PreserveSensitive = true
	change.CredentialInput = credentialInput
	change.ProtocolExtra = input.Extra
	change.ComputeResetAt = computeResetAt
	change.NormalizeWindowAt = normalizeWindowAt
	if input.PatchCredentials {
		change.CredentialPatch = CloneValues(credentialInput)
	}
	if len(input.Credentials) > 0 {
		change.Fields |= ConfigCredentials
	}
	if input.ProxyID != nil {
		change.Fields |= ConfigProxyID
	}
	if shouldReplaceExtra {
		change.Fields |= ConfigExtra
		if _, provided := input.Extra[UpstreamBalanceAlertExtraKey]; !provided {
			change.PreserveExtraKeys = append(change.PreserveExtraKeys, UpstreamBalanceAlertExtraKey)
		}
		if _, provided := input.Extra[UpstreamUsageQueryExtraKey]; !provided {
			change.PreserveExtraKeys = append(change.PreserveExtraKeys, UpstreamUsageQueryExtraKey)
		}
		if _, provided := input.Extra[ExtraKeyResponsesContinuationSupported]; !provided && IsOpenAIAPIKeyProvider(provider) {
			change.PreserveExtraKeys = append(change.PreserveExtraKeys, ExtraKeyResponsesContinuationSupported)
		}
	}
	if input.GroupIDs != nil {
		if err := writeConfigurationWithGroups(ctx, s.providerRepo, provider, change, *input.GroupIDs); err != nil {
			return nil, err
		}
	} else if err := WriteConfiguration(ctx, s.providerRepo, provider, change); err != nil {
		return nil, err
	}

	updated, err := s.providerRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// UpdateProviderExtra validates and merges a configuration key patch through
// storage. It filters managed snapshots and caller fingerprint seeds; an empty
// effective patch succeeds without reading the provider. Platform-specific
// patches validate their targets before persisting the update.
// Normalization leaves the caller's top-level map unchanged and
// retains shared nested values.
func (s *Admin) UpdateProviderExtra(ctx context.Context, id int64, updates map[string]any) error {
	updates, err := normalizeProviderExtraPatch(updates, providerWritePatchExtra, s.options.Creation.LoadLocation)
	if err != nil {
		return err
	}
	var current *Record
	loadCurrent := func() (*Record, error) {
		if current != nil {
			return current, nil
		}
		loaded, loadErr := s.providerRepo.GetByID(ctx, id)
		if loadErr != nil {
			return nil, loadErr
		}
		current = loaded
		return current, nil
	}
	hasOpenAIConfig := HasOpenAIConfigurationPatch(nil, updates)
	if hasOpenAIConfig {
		provider, err := loadCurrent()
		if err != nil {
			return err
		}
		if !IsOpenAIAPIKeyProvider(provider) {
			return infraerrors.BadRequest(
				"OPENAI_CONFIGURATION_TARGET_INVALID",
				"OpenAI text protocol and continuation configuration only applies to OpenAI API Key providers",
			)
		}
		if err := NormalizeOpenAIAPIKeyConfigurationPatch(nil, updates); err != nil {
			return err
		}
	}
	if hasProtocolSetting(updates) {
		provider, err := loadCurrent()
		if err != nil {
			return err
		}
		if err := validateProtocolSettingTarget(provider, updates); err != nil {
			return err
		}
	}
	if _, hasGrokMedia := updates[GrokMediaEligibleExtraKey]; hasGrokMedia {
		provider, err := loadCurrent()
		if err != nil {
			return err
		}
		updates, err = NormalizeGrokMediaEligibilityExtra(provider.Platform, updates)
		if err != nil {
			return err
		}
	}
	if len(updates) == 0 {
		return nil
	}
	hasLegacyWS := hasLegacyResponsesWSExtra(updates)
	_, hasBalanceAlert := updates[UpstreamBalanceAlertExtraKey]
	hasQuotaReset := hasQuotaResetConfigKeys(updates)
	if hasOpenAIConfig || hasLegacyWS || hasBalanceAlert || hasQuotaReset {
		provider, err := loadCurrent()
		if err != nil {
			return err
		}
		if hasLegacyWS && !provider.IsOpenAI() {
			updates = discardLegacyResponsesWSExtra(updates)
			if len(updates) == 0 {
				return nil
			}
			hasLegacyWS = false
		}
		if !hasOpenAIConfig && !hasLegacyWS && !hasBalanceAlert && !hasQuotaReset {
			return s.providerRepo.UpdateExtra(ctx, id, updates)
		}
		prospective := CloneRecord(provider)
		if prospective.Extra == nil {
			prospective.Extra = map[string]any{}
		}
		maps.Copy(prospective.Extra, updates)
		change := ConfigurationChange{Fields: ConfigExtra, ExtraPatch: updates}
		if hasOpenAIConfig || hasLegacyWS {
			ApplyLegacyProtocolPatch(prospective, nil, updates)
			if err := NormalizeOpenAIAPIKeyConfiguration(prospective); err != nil {
				return err
			}
			if err := NormalizeProviderProtocols(prospective); err != nil {
				return err
			}
			if provider.IsOpenAI() {
				change.Fields |= ConfigCredentials
				change.CredentialPatch = map[string]any{}
			}
			change.NormalizeProtocols = true
			change.ProtocolExtra = updates
		}
		if hasBalanceAlert {
			if _, err := BalanceAlertConfiguration(prospective); err != nil {
				return err
			}
		}
		if hasQuotaReset {
			if err := ValidateQuotaResetConfig(prospective.Extra, s.options.Creation.LoadLocation); err != nil {
				return err
			}
			nowFn := s.options.Creation.Now
			if nowFn == nil {
				nowFn = time.Now
			}
			resetNow := nowFn()
			windowNow := nowFn()
			ComputeQuotaResetAt(prospective.Extra, resetNow, s.options.Creation.LoadLocation)
			NormalizeFixedQuotaWindows(prospective.Extra, windowNow, s.options.Creation.LoadLocation)
			change.ComputeResetAt = &resetNow
			change.NormalizeWindowAt = &windowNow
		}
		return WriteConfiguration(ctx, s.providerRepo, prospective, change)
	}
	return s.providerRepo.UpdateExtra(ctx, id, updates)
}

// BulkUpdateProviders validates a shared configuration patch and updates its
// selected providers. Callers supply a nonnil input. Explicit ProviderIDs take
// precedence over Filters, and the resolved ID sequence determines the returned
// membership outcomes. Normalization can replace or modify input maps, and
// filter resolution installs ProviderIDs before later validation completes.
// Extra retains completed normalization even when a later validation fails.
//
// The shared configuration write precedes group binding. Membership
// errors are reported individually while other bindings continue. Credentials
// and Extra merge by key, and a nonpositive administrative LoadFactor is omitted
// from the storage patch.
//
// Storage's affected-row count is ignored. Requested IDs are reported successful
// when their binding stage has no error, including an unmatched ID when no
// binding is requested. Results therefore counts requested outcomes, not rows
// changed by the shared update.
func (s *Admin) BulkUpdateProviders(ctx context.Context, input *BulkUpdateProvidersInput) (*BulkUpdateProvidersResult, error) {
	// Publish the returned map before checking errors so callers retain the
	// sanitized patch and any normalization completed before validation failed.
	var err error
	input.Extra, err = normalizeProviderExtraPatch(input.Extra, providerWriteBulkUpdate, s.options.Creation.LoadLocation)
	if err != nil {
		return nil, err
	}

	if len(input.ProviderIDs) == 0 && input.Filters != nil {
		providerIDs, err := s.resolveBulkUpdateTargetIDs(ctx, input.Filters)
		if err != nil {
			return nil, err
		}
		input.ProviderIDs = providerIDs
	}

	result := &BulkUpdateProvidersResult{
		SuccessIDs: make([]int64, 0, len(input.ProviderIDs)),
		FailedIDs:  make([]int64, 0, len(input.ProviderIDs)),
		Results:    make([]BulkUpdateProviderResult, 0, len(input.ProviderIDs)),
	}

	if len(input.ProviderIDs) == 0 {
		return result, nil
	}
	if input.GroupIDs != nil {
		if err := s.ValidateGroupIDs(ctx, *input.GroupIDs); err != nil {
			return nil, err
		}
	}
	openAISettings, err := normalizeBulkOpenAISettings(input)
	if err != nil {
		return nil, err
	}

	var cachedTargets []*Record
	hasOpenAIConfigPatch := HasOpenAIConfigurationPatch(input.Credentials, input.Extra)
	hasLegacyWSPatch := hasLegacyResponsesWSExtra(input.Extra)
	hasQuotaResetPatch := hasQuotaResetConfigKeys(input.Extra)
	_, hasGrokMediaPatch := input.Extra[GrokMediaEligibleExtraKey]
	needsConcurrencyNorm := input.Concurrency != nil && *input.Concurrency <= 0
	_, hasBalanceAlertPatch := input.Extra[UpstreamBalanceAlertExtraKey]
	hasSettingPatch := hasProtocolSetting(input.Extra)
	if len(input.Credentials) > 0 || hasOpenAIConfigPatch || hasLegacyWSPatch || hasBalanceAlertPatch || hasSettingPatch || hasQuotaResetPatch || hasGrokMediaPatch || needsConcurrencyNorm {
		loaded, err := s.providerRepo.GetByIDs(ctx, input.ProviderIDs)
		if err != nil {
			return nil, err
		}
		cachedTargets = loaded
	}
	if hasSettingPatch {
		targetsByID := make(map[int64]*Record, len(cachedTargets))
		for _, provider := range cachedTargets {
			if provider != nil {
				targetsByID[provider.ID] = provider
			}
		}
		for _, providerID := range input.ProviderIDs {
			if err := validateProtocolSettingTarget(targetsByID[providerID], input.Extra); err != nil {
				return nil, err
			}
		}
	}
	if hasBalanceAlertPatch || len(input.Credentials) > 0 {
		// Validate every target before writing the shared patch, since wallet
		// eligibility can differ between platforms and change with provider mode.
		for _, target := range cachedTargets {
			if target == nil {
				continue
			}
			prospective := CloneRecord(target)
			if prospective.Extra == nil {
				prospective.Extra = map[string]any{}
			}
			if prospective.Credentials == nil {
				prospective.Credentials = map[string]any{}
			}
			maps.Copy(prospective.Extra, input.Extra)
			maps.Copy(prospective.Credentials, input.Credentials)
			if _, err := BalanceAlertConfiguration(prospective); err != nil {
				return nil, err
			}
		}
	}
	if hasOpenAIConfigPatch {
		targetsByID := make(map[int64]*Record, len(cachedTargets))
		for _, provider := range cachedTargets {
			if provider != nil {
				targetsByID[provider.ID] = provider
			}
		}
		for _, providerID := range input.ProviderIDs {
			provider, ok := targetsByID[providerID]
			if !ok || provider == nil {
				return nil, invalidBulkOpenAITarget(providerID, "provider does not exist")
			}
			if !IsOpenAIAPIKeyProvider(provider) {
				return nil, infraerrors.BadRequest(
					"OPENAI_CONFIGURATION_TARGET_INVALID",
					"OpenAI text protocol and continuation configuration can only be bulk-updated on OpenAI API Key providers",
				)
			}
		}
		if err := validateBulkOpenAISettingsTargets(input, openAISettings, targetsByID); err != nil {
			return nil, err
		}
		if err := NormalizeOpenAIAPIKeyConfigurationPatch(input.Credentials, input.Extra); err != nil {
			return nil, err
		}
	}
	if hasGrokMediaPatch {
		for _, target := range cachedTargets {
			if target == nil {
				continue
			}
			if _, err := NormalizeGrokMediaEligibilityExtra(target.Platform, CloneValues(input.Extra)); err != nil {
				return nil, err
			}
		}
	}
	if input.RateMultiplier != nil {
		if *input.RateMultiplier < 0 {
			return nil, errors.New("rate_multiplier must be >= 0")
		}
	}

	// Run the shared credential preparation pipeline (header overrides, effort
	// mappings, and cross-platform exchange-only key sanitization).
	if input.Credentials != nil {
		preparedCreds, prepErr := prepareProviderWrite(providerWriteInput{
			mode:        providerWriteBulkUpdate,
			credentials: input.Credentials,
		})
		if prepErr != nil {
			return nil, prepErr
		}
		input.Credentials = preparedCreds.credentials
	}
	// Normalize a prospective copy for every target before writing common keys.
	// Store its protocol and derived Extra patches alongside the common update so
	// legacy fields (including openai_ws_force_http) converge together.
	protocolUpdates := map[int64]map[string]any{}
	extraUpdates := map[int64]map[string]any{}
	if len(input.Credentials) > 0 || hasOpenAIConfigPatch || hasLegacyWSPatch || hasQuotaResetPatch {
		nowFn := s.options.Creation.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		for _, provider := range cachedTargets {
			if provider == nil {
				continue
			}
			prospective := *provider
			prospective.Credentials = maps.Clone(provider.Credentials)
			if prospective.Credentials == nil {
				prospective.Credentials = make(map[string]any, len(input.Credentials))
			}
			maps.Copy(prospective.Credentials, input.Credentials)
			prospective.Extra = maps.Clone(provider.Extra)
			if prospective.Extra == nil {
				prospective.Extra = map[string]any{}
			}
			maps.Copy(prospective.Extra, input.Extra)
			if hasQuotaResetPatch {
				if err := ValidateQuotaResetConfig(prospective.Extra, s.options.Creation.LoadLocation); err != nil {
					return nil, err
				}
				ComputeQuotaResetAt(prospective.Extra, nowFn(), s.options.Creation.LoadLocation)
				NormalizeFixedQuotaWindows(prospective.Extra, nowFn(), s.options.Creation.LoadLocation)
				perTarget := extraUpdates[provider.ID]
				if perTarget == nil {
					perTarget = map[string]any{}
					extraUpdates[provider.ID] = perTarget
				}
				for _, key := range []string{"quota_daily_reset_at", "quota_weekly_reset_at", "quota_monthly_reset_at"} {
					if val, ok := prospective.Extra[key]; ok {
						perTarget[key] = val
					}
				}
			}
			if len(input.Credentials) > 0 || hasOpenAIConfigPatch || hasLegacyWSPatch {
				if err := NormalizeTextEndpointCredentials(&prospective, false); err != nil {
					return nil, err
				}
				ApplyLegacyProtocolPatch(&prospective, input.Credentials, input.Extra)
				if err := NormalizeProviderProtocols(&prospective); err != nil {
					return nil, err
				}
				protocolUpdates[provider.ID] = map[string]any{UpstreamProtocolsKey: prospective.Credentials[UpstreamProtocolsKey]}
				if urls, exists := prospective.Credentials["api_base_urls"]; exists {
					protocolUpdates[provider.ID]["api_base_urls"] = urls
				}
				if hasLegacyWSPatch && provider.IsOpenAI() {
					perTarget := extraUpdates[provider.ID]
					if perTarget == nil {
						perTarget = map[string]any{}
						extraUpdates[provider.ID] = perTarget
					}
					if mode, ok := prospective.Extra[ResponsesWSConnectionModeKey]; ok {
						perTarget[ResponsesWSConnectionModeKey] = mode
					}
				}
				if err := ValidateGeminiThirdPartyBaseURL(&prospective); err != nil {
					return nil, err
				}
			}
		}
	}
	if hasLegacyWSPatch {
		input.Extra = discardLegacyResponsesWSExtra(input.Extra)
	}
	normalizedConcurrency, concurrencyUpdates := normalizeBulkConcurrency(cachedTargets, input.Concurrency)

	repoUpdates := ProviderBulkUpdate{
		ProtocolUpdates:            protocolUpdates,
		ExtraUpdates:               extraUpdates,
		ConcurrencyUpdates:         concurrencyUpdates,
		Credentials:                input.Credentials,
		Extra:                      input.Extra,
		EnsureCodexFingerprintSeed: ShouldEnsureCodexFingerprintSeedForExtraUpdates(input.Extra),
	}
	if input.Name != "" {
		repoUpdates.Name = &input.Name
	}
	if input.ProxyID != nil {
		repoUpdates.ProxyID = input.ProxyID
	}
	if normalizedConcurrency != nil {
		repoUpdates.Concurrency = normalizedConcurrency
	}
	if input.Priority != nil {
		repoUpdates.Priority = input.Priority
	}
	if input.RateMultiplier != nil {
		repoUpdates.RateMultiplier = input.RateMultiplier
	}
	// Bound scheduler denominators before saving the selected load override.
	if input.LoadFactor != nil {
		if *input.LoadFactor <= 0 {
			repoUpdates.LoadFactor = nil // Nonpositive values produce a nil patch, leaving the stored override unchanged.
		} else if *input.LoadFactor > 10000 {
			return nil, errors.New("load_factor must be <= 10000")
		} else {
			repoUpdates.LoadFactor = input.LoadFactor
		}
	}
	if input.Status != "" {
		repoUpdates.Status = &input.Status
	}
	if input.Schedulable != nil {
		repoUpdates.Schedulable = input.Schedulable
	}

	// Submit shared configuration before membership writes.
	// This method does not compensate that call after a later failure; a store
	// participating in an outer transaction leaves rollback to its owner.
	if _, err := s.providerRepo.BulkUpdate(ctx, input.ProviderIDs, repoUpdates); err != nil {
		return nil, err
	}

	// Membership writes can fail independently after shared configuration
	// succeeds. Record each failure against its requested ID and continue
	// binding the remaining providers.
	for _, providerID := range input.ProviderIDs {
		entry := BulkUpdateProviderResult{ProviderID: providerID}

		if input.GroupIDs != nil {
			if err := s.providerRepo.BindGroups(ctx, providerID, *input.GroupIDs); err != nil {
				entry.Success = false
				entry.Error = err.Error()
				result.Failed++
				result.FailedIDs = append(result.FailedIDs, providerID)
				result.Results = append(result.Results, entry)
				continue
			}
		}

		entry.Success = true
		result.Success++
		result.SuccessIDs = append(result.SuccessIDs, providerID)
		result.Results = append(result.Results, entry)
	}

	return result, nil
}

// normalizeProviderExtraPatch validates and sanitizes shared configuration keys.
// It preserves nil and explicit empty maps. WebSocket validation returns the
// original map on failure; later errors return the shallow copy with completed
// normalization still applied, so callers must retain that result even on error.
// Unchanged nested values remain shared, while usage normalization replaces its
// own object only after validation. Target-specific configuration and balance
// alert checks belong to the calling administrative operation.
func normalizeProviderExtraPatch(updates map[string]any, mode providerWriteMode, loadLocation func(string) (*time.Location, error)) (map[string]any, error) {
	prepared, err := prepareProviderWrite(providerWriteInput{
		mode:         mode,
		extra:        updates,
		loadLocation: loadLocation,
	})
	return prepared.extra, err
}

// resolveBulkUpdateTargetIDs reads matching provider IDs in pages for
// filter-target batches. A nil filter returns nil IDs; Group accepts an empty
// value, ungrouped, or a trimmed decimal identifier.
func (s *Admin) resolveBulkUpdateTargetIDs(ctx context.Context, filters *BulkUpdateProviderFilters) ([]int64, error) {
	if filters == nil {
		return nil, nil
	}

	groupID := int64(0)
	switch strings.TrimSpace(filters.Group) {
	case "":
	case "ungrouped":
		groupID = ProviderListGroupUngrouped
	default:
		parsedGroupID, err := strconv.ParseInt(strings.TrimSpace(filters.Group), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid group filter: %w", err)
		}
		groupID = parsedGroupID
	}

	// Bound each filter query while collecting all matching IDs for the batch.
	const pageSize = 500
	page := 1
	providerIDs := make([]int64, 0, pageSize)

	for {
		providers, total, err := s.ListProviders(
			ctx,
			page,
			pageSize,
			filters.Platform,
			filters.Type,
			filters.Status,
			filters.Search,
			groupID,
			filters.PrivacyMode,
			"",
			"",
		)
		if err != nil {
			return nil, err
		}
		for _, provider := range providers {
			providerIDs = append(providerIDs, provider.ID)
		}
		if int64(len(providerIDs)) >= total || len(providers) == 0 {
			return providerIDs, nil
		}
		page++
	}
}

// writeConfigurationWithGroups commits configuration and membership replacement
// together when store implements ConfigurationGroupWriter, falling back to
// sequential WriteConfiguration and BindGroups for compatibility stores.
func writeConfigurationWithGroups(ctx context.Context, store AdminStore, value *Record, change ConfigurationChange, groupIDs []int64) error {
	if writer, ok := store.(ConfigurationGroupWriter); ok {
		return writer.UpdateConfigurationWithGroups(ctx, value, change, groupIDs)
	}
	if err := WriteConfiguration(ctx, store, value, change); err != nil {
		return err
	}
	return store.BindGroups(ctx, value.ID, groupIDs)
}

// ValidateGroupIDs delegates a nonempty selection to the configured group
// reader. Empty selections succeed immediately, while a nonempty selection with
// no group reader returns a configuration error.
func (s *Admin) ValidateGroupIDs(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	if s.options.Groups == nil {
		return errors.New("group repository not configured")
	}
	return s.options.Groups.ValidateGroups(ctx, ids)
}
