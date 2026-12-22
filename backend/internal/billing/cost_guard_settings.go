package billing

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/pkg/locale"
	settingvalues "github.com/TokenFlux/TokenRouter/internal/settings"
)

// cost_guard_settings.go defines, validates, and caches the runtime settings
// that control API request cost estimation and in-flight holds.
// Gateway pre-flight checks run on every supported API request, so reading the settings
// table directly on each call would add database load to the hot path.
// CostGuardSettingsRuntime caches the guard settings and English balance unit,
// coalesces expired refreshes with singleflight under an independent five-second
// timeout, and uses a publication generation counter so an in-flight refresh
// cannot overwrite a newer administrative save.

const (
	// Setting keys for the four global API cost guard controls persisted in the
	// settings table and owned by the billing settings participant.
	SettingKeyAPICostGuardEnabled            = "api_cost_guard_enabled"
	SettingKeyAPICostGuardMaxRequestCost     = "api_cost_guard_max_request_cost"
	SettingKeyAPICostGuardOverdraftTolerance = "api_cost_guard_overdraft_tolerance"
	SettingKeyAPICostGuardEstimateMultiplier = "api_cost_guard_estimate_multiplier"

	// Default values and validation bounds for API cost guard runtime settings.
	// EstimateMultiplier bounds prevent accidental zeroing or extreme inflation.
	DefaultAPICostGuardEnabled            = true // enabled by default for overdraft protection
	DefaultAPICostGuardMaxRequestCost     = 0.0  // zero disables the global hard cap
	DefaultAPICostGuardOverdraftTolerance = 10.0 // allows a small overdraft buffer for positive accounts
	DefaultAPICostGuardEstimateMultiplier = 1.0  // neutral multiplier on base estimate
	MinAPICostGuardEstimateMultiplier     = 0.1  // lowest allowed estimate multiplier
	MaxAPICostGuardEstimateMultiplier     = 5.0  // highest allowed estimate multiplier
	MaxAPICostGuardAmount                 = 1e12 // exclusive upper bound for monetary settings

	// Cache lifetimes and refresh timeout mirror gateway backend-mode snapshots:
	// normal reads stay valid for one minute, while read errors retry after five seconds.
	costGuardSettingsCacheTTL      = time.Minute
	costGuardSettingsErrorCacheTTL = 5 * time.Second
	costGuardSettingsReadTimeout   = 5 * time.Second
	costGuardSettingsFlightKey     = "api_cost_guard"
)

// APICostGuardSettings holds the effective global runtime configuration for
// API request cost estimation and concurrent in-flight holds.
type APICostGuardSettings struct {
	BalanceUnitName    string  `json:"-"`                                  // English site unit for client rejections
	Enabled            bool    `json:"api_cost_guard_enabled"`             // enables balance/subscription precheck and holds
	MaxRequestCost     float64 `json:"api_cost_guard_max_request_cost"`    // global single-request cap, 0 disables
	OverdraftTolerance float64 `json:"api_cost_guard_overdraft_tolerance"` // allowed overdraft buffer for positive accounts
	EstimateMultiplier float64 `json:"api_cost_guard_estimate_multiplier"` // safety multiplier applied to estimated cost
}

// APICostGuardSettingsReader reads batches of persisted setting strings.
type APICostGuardSettingsReader interface {
	// GetMultiple returns persisted values for the requested keys, omitting
	// unset keys without returning an error.
	GetMultiple(context.Context, []string) (map[string]string, error)
}

// costGuardSettingsSnapshot pairs an immutable settings value with its expiry.
type costGuardSettingsSnapshot struct {
	settings APICostGuardSettings // decoded effective settings
	expires  time.Time            // cache validity deadline
}

// CostGuardSettingsRuntime caches API cost guard settings with generation-guarded publication.
type CostGuardSettingsRuntime struct {
	reader APICostGuardSettingsReader // persisted setting source
	// warn receives storage refresh errors. Nil suppresses warning diagnostics
	// while still falling back to default settings for five seconds.
	warn func(string, ...any)
	// cached points to the latest immutable snapshot for lock-free hot-path reads.
	cached atomic.Pointer[costGuardSettingsSnapshot]
	// mu and generation coordinate administrative Publish calls with concurrent
	// singleflight refreshes so an older database read cannot clobber a newer save.
	mu         sync.Mutex         // generation update guard
	generation uint64             // completed publication version
	flight     singleflight.Group // shared settings refresh
}

// NewCostGuardSettingsRuntime constructs a runtime settings cache backed by
// reader and an optional warning callback. A nil reader returns default
// settings on every read without querying storage.
func NewCostGuardSettingsRuntime(reader APICostGuardSettingsReader, warn func(string, ...any)) *CostGuardSettingsRuntime {
	return &CostGuardSettingsRuntime{reader: reader, warn: warn}
}

// DefaultAPICostGuardSettings returns the baseline configuration used when
// settings keys are absent or storage reads fail.
func DefaultAPICostGuardSettings() APICostGuardSettings {
	return APICostGuardSettings{
		Enabled:            DefaultAPICostGuardEnabled,
		MaxRequestCost:     DefaultAPICostGuardMaxRequestCost,
		OverdraftTolerance: DefaultAPICostGuardOverdraftTolerance,
		EstimateMultiplier: DefaultAPICostGuardEstimateMultiplier,
	}
}

// ValidateAPICostGuardSettings verifies that all numeric settings are finite
// and within their allowed bounds. Invalid values return an HTTP 400 validation
// error so administrative saves fail before persistence.
func ValidateAPICostGuardSettings(settings APICostGuardSettings) error {
	if math.IsNaN(settings.MaxRequestCost) || math.IsInf(settings.MaxRequestCost, 0) || settings.MaxRequestCost < 0 || settings.MaxRequestCost >= MaxAPICostGuardAmount {
		return apperror.BadRequest("INVALID_API_COST_GUARD_MAX_REQUEST_COST", fmt.Sprintf("api_cost_guard_max_request_cost must be between 0 and %.0f", MaxAPICostGuardAmount))
	}
	if math.IsNaN(settings.OverdraftTolerance) || math.IsInf(settings.OverdraftTolerance, 0) || settings.OverdraftTolerance < 0 || settings.OverdraftTolerance >= MaxAPICostGuardAmount {
		return apperror.BadRequest("INVALID_API_COST_GUARD_OVERDRAFT_TOLERANCE", fmt.Sprintf("api_cost_guard_overdraft_tolerance must be between 0 and %.0f", MaxAPICostGuardAmount))
	}
	if math.IsNaN(settings.EstimateMultiplier) || math.IsInf(settings.EstimateMultiplier, 0) || settings.EstimateMultiplier < MinAPICostGuardEstimateMultiplier || settings.EstimateMultiplier > MaxAPICostGuardEstimateMultiplier {
		return apperror.BadRequest("INVALID_API_COST_GUARD_ESTIMATE_MULTIPLIER", fmt.Sprintf("api_cost_guard_estimate_multiplier must be between %.1f and %.1f", MinAPICostGuardEstimateMultiplier, MaxAPICostGuardEstimateMultiplier))
	}
	return nil
}

// ParseAPICostGuardSettings decodes stored settings strings into a validated
// APICostGuardSettings value. Missing or malformed entries fall back to their
// individual defaults so one corrupted value cannot disable the other controls.
func ParseAPICostGuardSettings(values map[string]string) APICostGuardSettings {
	cfg := DefaultAPICostGuardSettings()
	if len(values) == 0 {
		return cfg
	}
	cfg.BalanceUnitName = locale.ResolveSettingText(values, settingvalues.SettingKeyBalanceUnitName, "", "en")
	if raw, ok := values[SettingKeyAPICostGuardEnabled]; ok {
		cfg.Enabled = !settingvalues.IsExplicitFalse(raw)
	}
	if raw := strings.TrimSpace(values[SettingKeyAPICostGuardMaxRequestCost]); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v < MaxAPICostGuardAmount {
			cfg.MaxRequestCost = v
		}
	}
	if raw := strings.TrimSpace(values[SettingKeyAPICostGuardOverdraftTolerance]); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v < MaxAPICostGuardAmount {
			cfg.OverdraftTolerance = v
		}
	}
	if raw := strings.TrimSpace(values[SettingKeyAPICostGuardEstimateMultiplier]); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= MinAPICostGuardEstimateMultiplier && v <= MaxAPICostGuardEstimateMultiplier {
			cfg.EstimateMultiplier = v
		}
	}
	return cfg
}

// APICostGuardSettingKeys loads pricing controls and the localized unit in
// a single snapshot so rejections require no extra settings reads.
func APICostGuardSettingKeys() []string {
	return append([]string{settingvalues.SettingKeyBalanceUnitName, locale.TextSettingKey(settingvalues.SettingKeyBalanceUnitName)}, APICostGuardFields()...)
}

// APICostGuardFields lists the four identical settings and HTTP keys. Each
// caller owns the returned slice.
func APICostGuardFields() []string {
	return []string{SettingKeyAPICostGuardEnabled, SettingKeyAPICostGuardMaxRequestCost, SettingKeyAPICostGuardOverdraftTolerance, SettingKeyAPICostGuardEstimateMultiplier}
}

// Publish installs a newly saved settings value immediately on this instance
// and advances generation so any older in-flight refresh cannot overwrite it.
// Nil receivers are safe no-ops.
func (r *CostGuardSettingsRuntime) Publish(settings APICostGuardSettings) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	r.cached.Store(&costGuardSettingsSnapshot{
		settings: settings,
		expires:  time.Now().Add(costGuardSettingsCacheTTL),
	})
	r.flight.Forget(costGuardSettingsFlightKey)
}

// Get returns the cached or freshly loaded APICostGuardSettings. A nil
// receiver or nil reader returns DefaultAPICostGuardSettings. Concurrent
// misses coalesce into one detached five-second storage read; read errors cache
// defaults for five seconds and report to the optional warning hook.
func (r *CostGuardSettingsRuntime) Get(ctx context.Context) APICostGuardSettings {
	if r == nil {
		return DefaultAPICostGuardSettings()
	}
	if cached := r.cached.Load(); cached != nil && time.Now().Before(cached.expires) {
		return cached.settings
	}
	if r.reader == nil {
		return DefaultAPICostGuardSettings()
	}
	result, _, _ := r.flight.Do(costGuardSettingsFlightKey, func() (any, error) {
		r.mu.Lock()
		generation := r.generation
		cached := r.cached.Load()
		r.mu.Unlock()
		if cached != nil && time.Now().Before(cached.expires) {
			return cached, nil
		}

		// Detach the initiating request's cancellation so one client disconnect
		// does not fail the shared refresh for concurrent callers.
		base := context.Background()
		if ctx != nil {
			base = context.WithoutCancel(ctx)
		}
		readCtx, cancel := context.WithTimeout(base, costGuardSettingsReadTimeout)
		defer cancel()

		raw, err := r.reader.GetMultiple(readCtx, APICostGuardSettingKeys())
		ttl := costGuardSettingsCacheTTL
		nextSettings := DefaultAPICostGuardSettings()
		if err != nil {
			// Cache defaults briefly on read failures so traffic stays protected
			// while allowing storage recovery to take effect within five seconds.
			ttl = costGuardSettingsErrorCacheTTL
			if r.warn != nil {
				r.warn("failed to load api_cost_guard settings", "error", err)
			}
		} else {
			nextSettings = ParseAPICostGuardSettings(raw)
		}

		next := &costGuardSettingsSnapshot{settings: nextSettings, expires: time.Now().Add(ttl)}
		r.mu.Lock()
		defer r.mu.Unlock()
		if generation == r.generation {
			r.cached.Store(next)
		}
		return r.cached.Load(), nil
	})
	if cached := r.cached.Load(); cached != nil {
		return cached.settings
	}
	if snap, ok := result.(*costGuardSettingsSnapshot); ok && snap != nil {
		return snap.settings
	}
	return DefaultAPICostGuardSettings()
}
