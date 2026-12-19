package moderation

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
)

// runtime_settings.go caches Cyber session blocking settings, guards TTL
// conversion against int64 duration overflow, and coordinates versioned reloads
// and invalidation with settings.Store or an attached ContentModerationService.

// Cyber runtime reads use separate successful-cache, failed-enable-read, and
// database budgets to control reload frequency and detached storage work.
const (
	cyberSessionBlockRuntimeCacheTTL  = 60 * time.Second
	cyberSessionBlockRuntimeErrorTTL  = 5 * time.Second
	cyberSessionBlockRuntimeDBTimeout = 5 * time.Second

	defaultCyberSessionBlockTTL    = time.Hour
	maxCyberSessionBlockTTLSeconds = math.MaxInt64 / int64(time.Second)
)

// settingUpdateSubscriber matches settings.Store.Subscribe without coupling the
// repository interface to a concrete settings store.
type settingUpdateSubscriber interface {
	Subscribe(func()) func()
}

// settingBatchReader matches settings.Store.GetMultiple so RuntimeSettings can
// fetch enablement and TTL in a single read when supported.
type settingBatchReader interface {
	GetMultiple(context.Context, []string) (map[string]string, error)
}

// RuntimeSettings publishes cached Cyber session enablement and lifetime for
// gateway session-block reads. When bound to a ContentModerationService via
// BindService, reads delegate directly to its unified versioned runtimeSnapshot.
type RuntimeSettings struct {
	settingRepo            RuntimeSettingsStore                     // runtime setting value reader
	notFound               error                                    // recognized missing setting error
	service                atomic.Pointer[ContentModerationService] // optional unified snapshot owner
	cyberSessionBlockCache atomic.Pointer[cachedCyberSessionBlockRuntime]
	version                atomic.Uint64
	cyberSessionBlockSF    singleflight.Group // shared storage read group
	unsubMu                sync.Mutex
	unsubscribe            func()
}

// RuntimeSettingsStore reads individual settings for the cached Cyber
// session-block gateway configuration.
type RuntimeSettingsStore interface {
	GetValue(context.Context, string) (string, error)
}

// cachedCyberSessionBlockRuntime is one immutable enablement and lifetime entry
// published to gateway readers.
type cachedCyberSessionBlockRuntime struct {
	enabled   bool          // session blocking effective switch
	ttl       time.Duration // converted session entry lifetime
	expiresAt int64         // Unix nanoseconds
}

// parseCyberSessionBlockTTL parses positive decimal seconds into a duration,
// clamping values above maxCyberSessionBlockTTLSeconds so multiplying by
// time.Second cannot overflow int64 nanoseconds. Blank, malformed, or
// nonpositive values return defaultCyberSessionBlockTTL.
func parseCyberSessionBlockTTL(raw string) time.Duration {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultCyberSessionBlockTTL
	}
	seconds, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && seconds > 0 {
			return time.Duration(maxCyberSessionBlockTTLSeconds) * time.Second
		}
		return defaultCyberSessionBlockTTL
	}
	if seconds <= 0 {
		return defaultCyberSessionBlockTTL
	}
	if seconds > maxCyberSessionBlockTTLSeconds {
		seconds = maxCyberSessionBlockTTLSeconds
	}
	return time.Duration(seconds) * time.Second
}

// NewRuntimeSettings binds the setting reader and its missing-key error for
// lazy Cyber configuration reads. When repo implements Subscribe, updates
// automatically invalidate the cached entry.
func NewRuntimeSettings(repo RuntimeSettingsStore, notFound error) *RuntimeSettings {
	rs := &RuntimeSettings{settingRepo: repo, notFound: notFound}
	if sub, ok := repo.(settingUpdateSubscriber); ok && repo != nil {
		rs.unsubscribe = sub.Subscribe(rs.Invalidate)
	}
	return rs
}

// BindService attaches svc so GetCyberSessionBlockRuntime reads directly from
// svc's unified versioned runtime snapshot.
func (s *RuntimeSettings) BindService(svc *ContentModerationService) {
	if s == nil {
		return
	}
	s.service.Store(svc)
	s.Invalidate()
}

// Invalidate increments the cache version and drops the cached entry so an
// in-flight reload from an earlier revision cannot overwrite the invalidation.
func (s *RuntimeSettings) Invalidate() {
	if s == nil {
		return
	}
	s.version.Add(1)
	s.cyberSessionBlockCache.Store(nil)
}

// Close unsubscribes from setting update notifications when registered.
func (s *RuntimeSettings) Close() {
	if s == nil {
		return
	}
	s.unsubMu.Lock()
	fn := s.unsubscribe
	s.unsubscribe = nil
	s.unsubMu.Unlock()
	if fn != nil {
		fn()
	}
}

// GetCyberSessionBlockRuntime returns cached session enablement and lifetime,
// using disabled and one hour when no reader is available.
func (s *RuntimeSettings) GetCyberSessionBlockRuntime(ctx context.Context) (bool, time.Duration) {
	if s == nil {
		return false, defaultCyberSessionBlockTTL
	}
	if svc := s.service.Load(); svc != nil {
		return svc.GetCyberSessionBlockRuntime(ctx)
	}
	if s.settingRepo == nil {
		return false, defaultCyberSessionBlockTTL
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if cached := s.cyberSessionBlockCache.Load(); cached != nil {
		if time.Now().UnixNano() < cached.expiresAt {
			return cached.enabled, cached.ttl
		}
	}
	rev := s.version.Load()
	sfKey := "cyber_session_block_runtime:" + strconv.FormatUint(rev, 10)
	result, _, _ := s.cyberSessionBlockSF.Do(sfKey, func() (any, error) {
		if cached := s.cyberSessionBlockCache.Load(); cached != nil {
			if time.Now().UnixNano() < cached.expiresAt && s.version.Load() == rev {
				return cached, nil
			}
		}
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cyberSessionBlockRuntimeDBTimeout)
		defer cancel()

		var enabledVal, ttlVal string
		var enabledErr, ttlErr error
		// Use GetMultiple only when the store also advertises Subscribe (e.g.
		// settings.Store), avoiding panicking test stubs that only satisfy
		// RuntimeSettingsStore.GetValue.
		if _, isSub := s.settingRepo.(settingUpdateSubscriber); isSub {
			if batch, ok := s.settingRepo.(settingBatchReader); ok {
				values, err := batch.GetMultiple(dbCtx, []string{
					SettingKeyCyberSessionBlockEnabled,
					SettingKeyCyberSessionBlockTTLSeconds,
				})
				if err != nil {
					enabledErr = err
					ttlErr = err
				} else {
					enabledVal = values[SettingKeyCyberSessionBlockEnabled]
					ttlVal = values[SettingKeyCyberSessionBlockTTLSeconds]
				}
			} else {
				enabledVal, enabledErr = s.settingRepo.GetValue(dbCtx, SettingKeyCyberSessionBlockEnabled)
				ttlVal, ttlErr = s.settingRepo.GetValue(dbCtx, SettingKeyCyberSessionBlockTTLSeconds)
			}
		} else {
			enabledVal, enabledErr = s.settingRepo.GetValue(dbCtx, SettingKeyCyberSessionBlockEnabled)
			ttlVal, ttlErr = s.settingRepo.GetValue(dbCtx, SettingKeyCyberSessionBlockTTLSeconds)
		}
		if enabledErr != nil && !errors.Is(enabledErr, s.notFound) {
			slog.Warn("failed to get cyber session block setting", "error", enabledErr)
			entry := &cachedCyberSessionBlockRuntime{
				enabled:   false,
				ttl:       defaultCyberSessionBlockTTL,
				expiresAt: time.Now().Add(cyberSessionBlockRuntimeErrorTTL).UnixNano(),
			}
			if s.version.Load() == rev {
				s.cyberSessionBlockCache.Store(entry)
			}
			return entry, nil
		}

		ttl := defaultCyberSessionBlockTTL
		if ttlErr == nil {
			ttl = parseCyberSessionBlockTTL(ttlVal)
		}
		entry := &cachedCyberSessionBlockRuntime{
			enabled:   enabledErr == nil && strings.TrimSpace(enabledVal) == "true",
			ttl:       ttl,
			expiresAt: time.Now().Add(cyberSessionBlockRuntimeCacheTTL).UnixNano(),
		}
		if s.version.Load() == rev {
			s.cyberSessionBlockCache.Store(entry)
		}
		return entry, nil
	})
	if entry, ok := result.(*cachedCyberSessionBlockRuntime); ok && entry != nil {
		return entry.enabled, entry.ttl
	}
	return false, defaultCyberSessionBlockTTL
}
