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
// that control chat request cost estimation and in-flight holds.
// Gateway pre-flight checks run on every chat request, so reading the settings
// table directly on each call would add database load to the hot path.
// CostGuardSettingsRuntime caches the guard settings and English balance unit,
// coalesces expired refreshes with singleflight under an independent five-second
// timeout, and uses a publication generation counter so an in-flight refresh
// cannot overwrite a newer administrative save.

const (
	// Setting keys for the four global chat cost guard controls persisted in the
	// settings table and owned by the billing settings participant.
	SettingKeyChatCostGuardEnabled            = "chat_cost_guard_enabled"
	SettingKeyChatCostGuardMaxRequestCost     = "chat_cost_guard_max_request_cost"
	SettingKeyChatCostGuardOverdraftTolerance = "chat_cost_guard_overdraft_tolerance"
	SettingKeyChatCostGuardEstimateMultiplier = "chat_cost_guard_estimate_multiplier"

	// Default values and validation bounds for chat cost guard runtime settings.
	// EstimateMultiplier bounds prevent accidental zeroing or extreme inflation.
	DefaultChatCostGuardEnabled            = true // enabled by default for overdraft protection
	DefaultChatCostGuardMaxRequestCost     = 0.0  // zero disables the global hard cap
	DefaultChatCostGuardOverdraftTolerance = 10.0 // allows a small overdraft buffer for positive accounts
	DefaultChatCostGuardEstimateMultiplier = 1.0  // neutral multiplier on base estimate
	MinChatCostGuardEstimateMultiplier     = 0.1  // lowest allowed estimate multiplier
	MaxChatCostGuardEstimateMultiplier     = 5.0  // highest allowed estimate multiplier
	MaxChatCostGuardAmount                 = 1e12 // exclusive upper bound for monetary settings

	// Cache lifetimes and refresh timeout mirror gateway backend-mode snapshots:
	// normal reads stay valid for one minute, while read errors retry after five seconds.
	costGuardSettingsCacheTTL      = time.Minute
	costGuardSettingsErrorCacheTTL = 5 * time.Second
	costGuardSettingsReadTimeout   = 5 * time.Second
	costGuardSettingsFlightKey     = "chat_cost_guard"
)

// ChatCostGuardSettings holds the effective global runtime configuration for
// chat request cost estimation and concurrent in-flight holds.
type ChatCostGuardSettings struct {
	BalanceUnitName    string  `json:"-"`                                   // English site unit for client rejections
	Enabled            bool    `json:"chat_cost_guard_enabled"`             // enables balance/subscription precheck and holds
	MaxRequestCost     float64 `json:"chat_cost_guard_max_request_cost"`    // global single-request cap, 0 disables
	OverdraftTolerance float64 `json:"chat_cost_guard_overdraft_tolerance"` // allowed overdraft buffer for positive accounts
	EstimateMultiplier float64 `json:"chat_cost_guard_estimate_multiplier"` // safety multiplier applied to estimated cost
}

// ChatCostGuardSettingsReader reads batches of persisted setting strings.
type ChatCostGuardSettingsReader interface {
	// GetMultiple returns persisted values for the requested keys, omitting
	// unset keys without returning an error.
	GetMultiple(context.Context, []string) (map[string]string, error)
}

// costGuardSettingsSnapshot pairs an immutable settings value with its expiry.
type costGuardSettingsSnapshot struct {
	settings ChatCostGuardSettings // decoded effective settings
	expires  time.Time             // cache validity deadline
}

// CostGuardSettingsRuntime caches chat cost guard settings with generation-guarded publication.
type CostGuardSettingsRuntime struct {
	reader ChatCostGuardSettingsReader // persisted setting source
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
func NewCostGuardSettingsRuntime(reader ChatCostGuardSettingsReader, warn func(string, ...any)) *CostGuardSettingsRuntime {
	return &CostGuardSettingsRuntime{reader: reader, warn: warn}
}

// DefaultChatCostGuardSettings returns the baseline configuration used when
// settings keys are absent or storage reads fail.
func DefaultChatCostGuardSettings() ChatCostGuardSettings {
	return ChatCostGuardSettings{
		Enabled:            DefaultChatCostGuardEnabled,
		MaxRequestCost:     DefaultChatCostGuardMaxRequestCost,
		OverdraftTolerance: DefaultChatCostGuardOverdraftTolerance,
		EstimateMultiplier: DefaultChatCostGuardEstimateMultiplier,
	}
}

// ValidateChatCostGuardSettings verifies that all numeric settings are finite
// and within their allowed bounds. Invalid values return an HTTP 400 validation
// error so administrative saves fail before persistence.
func ValidateChatCostGuardSettings(settings ChatCostGuardSettings) error {
	if math.IsNaN(settings.MaxRequestCost) || math.IsInf(settings.MaxRequestCost, 0) || settings.MaxRequestCost < 0 || settings.MaxRequestCost >= MaxChatCostGuardAmount {
		return apperror.BadRequest("INVALID_CHAT_COST_GUARD_MAX_REQUEST_COST", fmt.Sprintf("chat_cost_guard_max_request_cost must be between 0 and %.0f", MaxChatCostGuardAmount))
	}
	if math.IsNaN(settings.OverdraftTolerance) || math.IsInf(settings.OverdraftTolerance, 0) || settings.OverdraftTolerance < 0 || settings.OverdraftTolerance >= MaxChatCostGuardAmount {
		return apperror.BadRequest("INVALID_CHAT_COST_GUARD_OVERDRAFT_TOLERANCE", fmt.Sprintf("chat_cost_guard_overdraft_tolerance must be between 0 and %.0f", MaxChatCostGuardAmount))
	}
	if math.IsNaN(settings.EstimateMultiplier) || math.IsInf(settings.EstimateMultiplier, 0) || settings.EstimateMultiplier < MinChatCostGuardEstimateMultiplier || settings.EstimateMultiplier > MaxChatCostGuardEstimateMultiplier {
		return apperror.BadRequest("INVALID_CHAT_COST_GUARD_ESTIMATE_MULTIPLIER", fmt.Sprintf("chat_cost_guard_estimate_multiplier must be between %.1f and %.1f", MinChatCostGuardEstimateMultiplier, MaxChatCostGuardEstimateMultiplier))
	}
	return nil
}

// ParseChatCostGuardSettings decodes stored settings strings into a validated
// ChatCostGuardSettings value. Missing or malformed entries fall back to their
// individual defaults so one corrupted value cannot disable the other controls.
func ParseChatCostGuardSettings(values map[string]string) ChatCostGuardSettings {
	cfg := DefaultChatCostGuardSettings()
	if len(values) == 0 {
		return cfg
	}
	cfg.BalanceUnitName = locale.ResolveSettingText(values, settingvalues.SettingKeyBalanceUnitName, "", "en")
	if raw, ok := values[SettingKeyChatCostGuardEnabled]; ok {
		cfg.Enabled = !settingvalues.IsExplicitFalse(raw)
	}
	if raw := strings.TrimSpace(values[SettingKeyChatCostGuardMaxRequestCost]); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v < MaxChatCostGuardAmount {
			cfg.MaxRequestCost = v
		}
	}
	if raw := strings.TrimSpace(values[SettingKeyChatCostGuardOverdraftTolerance]); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v < MaxChatCostGuardAmount {
			cfg.OverdraftTolerance = v
		}
	}
	if raw := strings.TrimSpace(values[SettingKeyChatCostGuardEstimateMultiplier]); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= MinChatCostGuardEstimateMultiplier && v <= MaxChatCostGuardEstimateMultiplier {
			cfg.EstimateMultiplier = v
		}
	}
	return cfg
}

// ChatCostGuardSettingKeys loads pricing controls and the localized unit in
// a single snapshot so rejections require no extra settings reads.
func ChatCostGuardSettingKeys() []string {
	return []string{
		settingvalues.SettingKeyBalanceUnitName,
		locale.TextSettingKey(settingvalues.SettingKeyBalanceUnitName),
		SettingKeyChatCostGuardEnabled,
		SettingKeyChatCostGuardMaxRequestCost,
		SettingKeyChatCostGuardOverdraftTolerance,
		SettingKeyChatCostGuardEstimateMultiplier,
	}
}

// Publish installs a newly saved settings value immediately on this instance
// and advances generation so any older in-flight refresh cannot overwrite it.
// Nil receivers are safe no-ops.
func (r *CostGuardSettingsRuntime) Publish(settings ChatCostGuardSettings) {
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

// Get returns the cached or freshly loaded ChatCostGuardSettings. A nil
// receiver or nil reader returns DefaultChatCostGuardSettings. Concurrent
// misses coalesce into one detached five-second storage read; read errors cache
// defaults for five seconds and report to the optional warning hook.
func (r *CostGuardSettingsRuntime) Get(ctx context.Context) ChatCostGuardSettings {
	if r == nil {
		return DefaultChatCostGuardSettings()
	}
	if cached := r.cached.Load(); cached != nil && time.Now().Before(cached.expires) {
		return cached.settings
	}
	if r.reader == nil {
		return DefaultChatCostGuardSettings()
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

		raw, err := r.reader.GetMultiple(readCtx, ChatCostGuardSettingKeys())
		ttl := costGuardSettingsCacheTTL
		nextSettings := DefaultChatCostGuardSettings()
		if err != nil {
			// Cache defaults briefly on read failures so traffic stays protected
			// while allowing storage recovery to take effect within five seconds.
			ttl = costGuardSettingsErrorCacheTTL
			if r.warn != nil {
				r.warn("failed to load chat_cost_guard settings", "error", err)
			}
		} else {
			nextSettings = ParseChatCostGuardSettings(raw)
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
	return DefaultChatCostGuardSettings()
}
