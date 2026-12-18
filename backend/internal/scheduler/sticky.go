package scheduler

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cespare/xxhash/v2"

	"github.com/TokenFlux/TokenRouter/internal/scheduler/policy"
)

// sticky.go derives group-scoped affinity keys and evaluates provider health.

// StickyCache reads and writes provider affinity under a group-scoped session
// key.
type StickyCache interface {
	// GetSessionProviderID returns the provider ID stored for a group and session
	// key. Missing or failed lookups are interpreted by the owning selector,
	// which can continue selection.
	GetSessionProviderID(context.Context, int64, string) (int64, error)
	// SetSessionProviderID stores provider affinity with the supplied lifetime.
	// Callers pass their platform prefix and group namespace; a zero Redis
	// lifetime leaves the key persistent under the adapter's SET behavior.
	SetSessionProviderID(context.Context, int64, string, int64, time.Duration) error
	// RefreshSessionTTL renews the supplied binding key's lifetime when it
	// exists. The Redis adapter's missing key is a successful no-op, and callers
	// decide whether a refresh error affects selection.
	RefreshSessionTTL(context.Context, int64, string, time.Duration) error
	// DeleteSessionProviderID removes the supplied group/session binding key. The
	// Redis adapter accepts a missing key, while selectors invoke deletion after
	// binding eligibility changes or the corresponding provider becomes
	// unavailable.
	DeleteSessionProviderID(context.Context, int64, string) error
}

// DeriveSessionHash hashes a normalized scheduling identity.
func DeriveSessionHash(seed string) string {
	seed = strings.TrimSpace(seed)
	if seed == "" {
		return ""
	}
	return fmt.Sprintf("%016x", xxhash.Sum64String(seed))
}

// GeminiSessionKey is the cache key shared by native admission, selection and cleanup.
func GeminiSessionKey(hash string) string {
	if hash == "" {
		return ""
	}
	return "gemini:" + hash
}

// StickyKey retains the native Gemini key and namespaces all other text affinity.
func StickyKey(hash string) string {
	hash = strings.TrimSpace(hash)
	if hash == "" || strings.HasPrefix(hash, "gemini:") {
		return hash
	}
	return "openai:" + hash
}

// ShouldEscapeSticky compares shared provider feedback at the runtime's clock
// with the supplied request policy and returns the observed values and escape
// reason. Disabled policy, missing stats, or nonpositive IDs produce no escape.
func ShouldEscapeSticky(stats *RuntimeStats, providerID int64, cfg policy.StickyEscapeConfig) (reason string, errorRate float64, ttft float64, shouldEscape bool) {
	if !cfg.Enabled || stats == nil || providerID <= 0 {
		return "", 0, 0, false
	}
	return ShouldEscapeStickyAt(stats, providerID, "", cfg, stats.nowTime())
}

// ShouldEscapeStickyAt compares time-decayed provider and model feedback at
// now with cfg and returns the escape reason alongside observed error fraction
// and latency. Disabled policy, missing stats, or nonpositive IDs produce no
// escape.
func ShouldEscapeStickyAt(
	stats *RuntimeStats,
	providerID int64,
	model string,
	cfg policy.StickyEscapeConfig,
	now time.Time,
) (reason string, errorRate float64, ttft float64, shouldEscape bool) {
	return ShouldEscapeStickyModelsAt(stats, providerID, cfg, now, model)
}

// ShouldEscapeStickyModelsAt compares time-decayed provider and model feedback
// at now across ordered candidate model aliases and returns the escape reason
// with observed error fraction and latency. Disabled policy, missing stats, or
// nonpositive IDs produce no escape.
//
// Fresh latency observations (TTFTFreshness at least 0.25) exceeding TtftMs
// take precedence, followed by strict error-rate threshold comparison and any
// positive ConsecutiveFailures streak limit. Probing provider-mapped,
// group-mapped, and client model keys in order preserves model-scoped latency
// checks across mapping layers while ignoring stale latency outliers.
func ShouldEscapeStickyModelsAt(
	stats *RuntimeStats,
	providerID int64,
	cfg policy.StickyEscapeConfig,
	now time.Time,
	models ...string,
) (reason string, errorRate float64, ttft float64, shouldEscape bool) {
	if !cfg.Enabled || stats == nil || providerID <= 0 {
		return "", 0, 0, false
	}
	snapshot := stats.DecayedFeedbackSnapshotForModels(providerID, now, models...)
	if !snapshot.HasFeedback {
		return "", 0, 0, false
	}
	errorRate = snapshot.ErrorRate
	ttft = snapshot.TTFT
	// Require latency observations to retain at least 25% freshness weight so
	// half-hour-old latency spikes do not break recovered sticky sessions.
	if snapshot.HasTTFT && snapshot.TTFTFreshness >= 0.25 && ttft > cfg.TtftMs {
		return "ttft", errorRate, ttft, true
	}
	if errorRate > cfg.ErrorRate {
		return "error_rate", errorRate, ttft, true
	}
	if cfg.ConsecutiveFailures > 0 && snapshot.ConsecutiveFailures >= int64(cfg.ConsecutiveFailures) {
		return "consecutive_failures", errorRate, ttft, true
	}
	return "", errorRate, ttft, false
}

// IsHealthStickyEscapeReason reports whether a sticky escape reason indicates
// active provider failure warranting session rebinding once a healthy peer
// serves the escaped request.
func IsHealthStickyEscapeReason(reason string) bool {
	return reason == "error_rate" || reason == "consecutive_failures"
}
