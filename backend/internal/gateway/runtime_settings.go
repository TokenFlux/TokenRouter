package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"

	"golang.org/x/sync/singleflight"
)

// runtime_settings.go reads and saves gateway rectifier settings and owns
// client and forwarding runtime caches. Missing, empty, or malformed rectifier
// values select the enabled repair defaults. Typed settings readers return
// other storage failures, while the signature and budget rectifier boolean
// accessors return true on those errors. Valid JSON is decoded as supplied, so
// omitted fields retain their zero values rather than being merged with
// defaults.

// SettingKeyRectifierSettings identifies the stored JSON value used by
// request-rectifier readers and administration endpoints.
const SettingKeyRectifierSettings = "rectifier_settings"

// RuntimeSettingsStore reads and writes persisted settings used by gateway policies.
type RuntimeSettingsStore interface {
	// GetMultiple reads string values for the requested keys into a map.
	// Missing entries are omitted so each gateway reader can apply its setting's
	// own defaults; storage failures are returned to that reader.
	GetMultiple(context.Context, []string) (map[string]string, error)
	// GetValue reads one persisted setting using the caller's context. Missing
	// values return an error matching the constructor's notFound through errors.Is,
	// letting readers distinguish policy defaults from other storage failures.
	GetValue(context.Context, string) (string, error)
	// Set persists a prepared string value under its gateway setting key.
	// The caller performs policy validation and encoding before this write, and
	// receives the storage error when persistence fails.
	Set(context.Context, string, string) error
}

// RuntimeSettings reads and caches gateway settings using caller-supplied platform defaults.
type RuntimeSettings struct {
	// clientOptions contains the platform callbacks supplied at construction.
	// Antigravity identity reads and publication require both callbacks; omitted
	// options are left unset by the constructor.
	clientOptions ClientSettingsOptions
	// antigravityUAVersionCache and antigravityUAVersionSF store a typed version
	// snapshot and share expired-entry reads. Publication replaces the atomic
	// value; already-running shared callbacks may still replace it afterward.
	antigravityUAVersionCache atomic.Value       // cached client version snapshot
	antigravityUAVersionSF    singleflight.Group // shared client version refresh
	// openAICodexUACache and openAICodexUASF hold the chosen Codex header and
	// coalesce database refreshes. Getter fallbacks and administrative publication
	// store the same cachedOpenAICodexUserAgent pointer type in the atomic value.
	openAICodexUACache atomic.Value       // cached Codex header snapshot
	openAICodexUASF    singleflight.Group // shared Codex header refresh
	// openAIAllowCodexPluginCache and openAIAllowCodexPluginSF hold interpreted
	// plugin permission and shared refresh work. Missing settings and read failures
	// both disable permission but use different snapshot deadlines.
	openAIAllowCodexPluginCache atomic.Value       // cached plugin permission snapshot
	openAIAllowCodexPluginSF    singleflight.Group // shared plugin permission refresh
	// versionBoundsCache and versionBoundsSF retain a paired client range and
	// share its refresh. Error snapshots have empty bounds, with a shorter
	// deadline than successfully read settings.
	versionBoundsCache atomic.Value       // cached client range snapshot
	versionBoundsSF    singleflight.Group // shared client range refresh
	// gatewayForwardingCache and gatewayForwardingSF retain an interpreted
	// forwarding tuple and share batch reads. Snapshot fields come from that
	// returned settings map or the reader's complete error-default tuple.
	gatewayForwardingCache atomic.Value       // cached forwarding settings snapshot
	gatewayForwardingSF    singleflight.Group // shared forwarding settings refresh
	// settingRepo is the persisted settings source retained by the runtime.
	// Policy and forwarding reads require it; only individually guarded accessors
	// can use a nil repository.
	settingRepo RuntimeSettingsStore
	// notFound identifies absent settings through errors.Is. A matching error
	// selects defaults, while other policy read errors are returned to the caller.
	notFound error
}

// RectifierSettings controls request signature and thinking budget repairs.
type RectifierSettings struct {
	// Enabled gates ThinkingSignatureEnabled and ThinkingBudgetEnabled in their
	// runtime accessors. Each accessor requires both its specific toggle and
	// Enabled after a successful settings read.
	Enabled                  bool `json:"enabled"`                    // global rectifier toggle
	ThinkingSignatureEnabled bool `json:"thinking_signature_enabled"` // thinking signature repair
	ThinkingBudgetEnabled    bool `json:"thinking_budget_enabled"`    // thinking budget repair
	// APIKeySignatureEnabled permits signature recovery for API Key providers.
	// Message forwarding additionally requires Enabled and a successful settings read for this path.
	APIKeySignatureEnabled bool `json:"apikey_signature_enabled"`
	// APIKeySignaturePatterns supplies custom error matching for API Key
	// signature recovery. Message forwarding reads these patterns when classifying
	// the rejected upstream response.
	APIKeySignaturePatterns []string `json:"apikey_signature_patterns"`
}

// NewRuntimeSettings binds the settings store and missing-setting error
// without performing reads. It uses the first supplied client options value
// and leaves omitted callbacks unset; callers provide the dependencies
// required by whichever policy, forwarding, or identity accessors they use.
func NewRuntimeSettings(repo RuntimeSettingsStore, notFound error, clientOptions ...ClientSettingsOptions) *RuntimeSettings {
	value := &RuntimeSettings{settingRepo: repo, notFound: notFound}
	if len(clientOptions) > 0 {
		value.clientOptions = clientOptions[0]
	}
	return value
}

// DefaultRectifierSettings returns a fresh configuration enabling the global
// rectifier and thinking signature and budget repairs. API Key signature repair
// remains disabled with no custom patterns in this default object.
func DefaultRectifierSettings() *RectifierSettings {
	return &RectifierSettings{
		Enabled:                  true,
		ThinkingSignatureEnabled: true,
		ThinkingBudgetEnabled:    true,
	}
}

// GetRectifierSettings returns decoded rectifier settings or a fresh default
// for recognized missing keys, empty values, and invalid JSON. Other storage
// errors are returned; valid JSON keeps supplied zero-valued fields rather than
// merging with the defaults.
func (s *RuntimeSettings) GetRectifierSettings(ctx context.Context) (*RectifierSettings, error) {
	value, err := s.settingRepo.GetValue(ctx, SettingKeyRectifierSettings)
	if err != nil {
		if errors.Is(err, s.notFound) {
			// Deleting the policy key restores its enabled repair defaults. Other
			// storage errors remain visible because they cannot establish an unconfigured policy.
			return DefaultRectifierSettings(), nil
		}
		return nil, fmt.Errorf("get rectifier settings: %w", err)
	}
	if value == "" {
		return DefaultRectifierSettings(), nil
	}

	var settings RectifierSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		// Malformed stored JSON cannot supply usable repair switches. Return the
		// enabled default configuration so the caller can continue with the documented repairs.
		return DefaultRectifierSettings(), nil
	}

	return &settings, nil
}

// SetRectifierSettings encodes and persists rectifier switches and custom
// signature patterns. A nil input is rejected before encoding; the method
// performs no additional rule validation and returns encoding or storage errors.
func (s *RuntimeSettings) SetRectifierSettings(ctx context.Context, settings *RectifierSettings) error {
	if settings == nil {
		return fmt.Errorf("settings cannot be nil")
	}

	data, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("marshal rectifier settings: %w", err)
	}

	return s.settingRepo.Set(ctx, SettingKeyRectifierSettings, string(data))
}

// IsSignatureRectifierEnabled reports whether the global and thinking-signature
// switches are enabled after a successful read. A storage error returns true,
// selecting the repair-enabled behavior for callers using this accessor.
func (s *RuntimeSettings) IsSignatureRectifierEnabled(ctx context.Context) bool {
	settings, err := s.GetRectifierSettings(ctx)
	if err != nil {
		// Signature recovery remains enabled when the accessor cannot read its
		// switches. Provider-specific API Key recovery applies its own read-error rule.
		return true
	}
	return settings.Enabled && settings.ThinkingSignatureEnabled
}

// IsBudgetRectifierEnabled reports whether the global and thinking-budget
// switches are enabled after a successful read. A storage error returns true,
// selecting the repair-enabled behavior for callers using this accessor.
func (s *RuntimeSettings) IsBudgetRectifierEnabled(ctx context.Context) bool {
	settings, err := s.GetRectifierSettings(ctx)
	if err != nil {
		// A storage failure leaves budget repair enabled for this accessor's
		// callers, so a temporary settings outage does not disable that recovery choice.
		return true
	}
	return settings.Enabled && settings.ThinkingBudgetEnabled
}
