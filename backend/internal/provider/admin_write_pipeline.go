package provider

import (
	"maps"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/egress"
)

const (
	providerWriteCreate providerWriteMode = iota
	providerWriteUpdate
	providerWritePatchExtra
	providerWriteBulkUpdate
	providerWriteReauthorize
)

var (
	// legacyResponsesWSExtraKeys lists retired OpenAI WebSocket Extra flags
	// normalized away by normalizeResponsesWS or discarded on non-OpenAI paths.
	legacyResponsesWSExtraKeys = [...]string{
		"openai_oauth_responses_websockets_v2_mode",
		"openai_apikey_responses_websockets_v2_mode",
		"openai_oauth_responses_websockets_v2_enabled",
		"openai_apikey_responses_websockets_v2_enabled",
		"responses_websockets_v2_enabled",
		"openai_ws_enabled",
		"openai_ws_force_http",
	}
	// quotaResetConfigExtraKeys lists Extra keys that configure periodic quota
	// reset schedules and must pass ValidateQuotaResetConfig.
	quotaResetConfigExtraKeys = [...]string{
		"quota_reset_timezone",
		"quota_daily_reset_mode",
		"quota_daily_reset_hour",
		"quota_weekly_reset_mode",
		"quota_weekly_reset_day",
		"quota_weekly_reset_hour",
		"quota_monthly_reset_mode",
		"quota_monthly_reset_day",
		"quota_monthly_reset_hour",
	}
)

// admin_write_pipeline.go defines the shared prepareProviderWrite normalization
// and validation pipeline used across Create, Update, UpdateExtra, BulkUpdate,
// Duplicate (via BuildProviderForCreate), and Reauthorize write paths.
// Centralizing credential sanitization, Extra validation, quota-reset checks,
// legacy Responses WebSocket key handling, and ManagedConfiguration stripping
// keeps every external write path aligned on one contract.

// providerWriteMode identifies which administrative write entry point invoked
// prepareProviderWrite.
type providerWriteMode uint8

// providerWriteInput carries the mutable input maps and mode options passed
// into prepareProviderWrite.
type providerWriteInput struct {
	mode         providerWriteMode
	platform     string
	credentials  map[string]any
	extra        map[string]any
	loadLocation func(string) (*time.Location, error)
}

// providerWritePrepared returns the normalized credential and Extra maps from
// prepareProviderWrite. Even on a validation error, extra retains completed
// normalization steps so bulk-update callers preserve their documented contract.
type providerWritePrepared struct {
	credentials map[string]any
	extra       map[string]any
}

// prepareProviderWrite normalizes and validates credentials and Extra for one
// administrative write path.
func prepareProviderWrite(in providerWriteInput) (providerWritePrepared, error) {
	out := providerWritePrepared{
		credentials: in.credentials,
		extra:       in.extra,
	}
	if in.credentials != nil {
		if err := egress.NormalizeHeaderOverrideCredentials(in.credentials); err != nil {
			return out, err
		}
		if err := NormalizeEffortModelMappingCredentials(in.credentials); err != nil {
			return out, err
		}
		out.credentials = SanitizeStoredCredentials(in.platform, in.credentials)
	}
	if in.extra == nil {
		return out, nil
	}
	extra := in.extra
	if err := validateResponsesWSConnectionModePatch(extra); err != nil {
		return out, err
	}
	if err := validateProtocolSettingValues(extra); err != nil {
		return out, err
	}
	// Patch-style paths strip caller-supplied Codex fingerprint seeds before
	// further checks (Create and Update invoke PrepareCodexFingerprintExtraFor*).
	if in.mode == providerWritePatchExtra || in.mode == providerWriteBulkUpdate || in.mode == providerWriteReauthorize {
		extra = SanitizedCodexFingerprintExtraUpdates(extra)
		out.extra = extra
	}
	if err := NormalizeCodexImageResponsesModel(extra); err != nil {
		return out, err
	}
	DiscardDeprecatedProviderExtra(extra)
	if err := NormalizeUpstreamUsageExtra(extra); err != nil {
		return out, err
	}
	if err := NormalizeClaudeCodeClientRestrictionExtra(extra); err != nil {
		return out, err
	}
	if err := ValidateUpstreamRequestIDHeaderExtra(extra); err != nil {
		return out, err
	}
	if err := ValidateQuotaResetConfig(extra, in.loadLocation); err != nil {
		return out, err
	}
	// Full-replacement Update restores existing managed keys via
	// RestoreManagedConfigurationExtra; all other external write paths discard
	// every ManagedConfiguration key so callers cannot inject or overwrite
	// billing counters, cooldowns, or maintenance snapshots.
	if in.mode != providerWriteUpdate {
		DiscardManagedConfigurationExtra(extra)
	}
	out.extra = extra
	return out, nil
}

// hasLegacyResponsesWSExtra reports whether extra contains any retired OpenAI
// WebSocket compatibility key (including openai_ws_force_http).
func hasLegacyResponsesWSExtra(extra map[string]any) bool {
	if len(extra) == 0 {
		return false
	}
	for _, key := range legacyResponsesWSExtraKeys {
		if _, exists := extra[key]; exists {
			return true
		}
	}
	return false
}

// discardLegacyResponsesWSExtra deletes retired OpenAI WebSocket keys from a
// shallow copy of extra when present, returning the original map if unchanged.
func discardLegacyResponsesWSExtra(extra map[string]any) map[string]any {
	if !hasLegacyResponsesWSExtra(extra) {
		return extra
	}
	cleaned := maps.Clone(extra)
	for _, key := range legacyResponsesWSExtraKeys {
		delete(cleaned, key)
	}
	return cleaned
}

// hasQuotaResetConfigKeys reports whether extra sets any quota reset schedule key.
func hasQuotaResetConfigKeys(extra map[string]any) bool {
	if len(extra) == 0 {
		return false
	}
	for _, key := range quotaResetConfigExtraKeys {
		if _, exists := extra[key]; exists {
			return true
		}
	}
	return false
}

// normalizeBulkConcurrency resolves the normalized concurrency patch across
// loaded bulk-update targets using NormalizeProviderConcurrency. When every
// target shares one value, a single scalar pointer is returned; mixed batches
// (such as Grok OAuth alongside OpenAI with requested=0) return per-ID values.
func normalizeBulkConcurrency(targets []*Record, requested *int) (*int, map[int64]int) {
	if requested == nil {
		return nil, nil
	}
	if len(targets) == 0 {
		return requested, nil
	}
	perID := make(map[int64]int, len(targets))
	var (
		first    int
		hasFirst bool
		uniform  = true
	)
	for _, target := range targets {
		if target == nil {
			continue
		}
		normalized := NormalizeProviderConcurrency(target.Platform, target.Type, *requested)
		perID[target.ID] = normalized
		if !hasFirst {
			first = normalized
			hasFirst = true
		} else if normalized != first {
			uniform = false
		}
	}
	if !hasFirst {
		return requested, nil
	}
	if uniform {
		value := first
		return &value, nil
	}
	return nil, perID
}
