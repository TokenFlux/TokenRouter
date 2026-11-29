package session

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

// compat_responses.go stores opaque turn-state values for converted Messages
// requests across turns. Bindings are keyed by provider, API Key, and
// prompt-cache identity so converted Codex OAuth sessions echo upstream
// x-codex-turn-state headers only back to the provider and downstream key that
// produced them.
//
// Reads and writes use separate concurrent map operations with lazy expiration
// on lookup and no background sweep. An expired entry is deleted when observed
// during lookup, which can race with a concurrent replacement for the same key.
// Callers coordinate same-session updates when ordering across overlapping
// turns matters.

// CompatResponses holds process-local opaque turn-state bindings for
// provider/key/prompt identities. Individual map operations support concurrent
// access across independent sessions.
type CompatResponses struct {
	bindings sync.Map // session key to compatResponseBinding
	// TTL supplies each write's lifetime; nil selects one hour and concurrent
	// writers require a callback safe for overlapping calls.
	TTL func() time.Duration
}

// compatResponseBinding pairs one trimmed opaque turn-state value with its
// expiration deadline.
type compatResponseBinding struct {
	TurnState string // trimmed opaque upstream turn state
	// ExpiresAt accepts the exact deadline and expires strictly afterward; a zero
	// value keeps the loaded binding unbounded during reads.
	ExpiresAt time.Time
}

// CompatResponseKey joins provider ID, API Key ID, and trimmed prompt identity
// with NUL separators. A whitespace-only prompt returns empty; numeric IDs are
// included as supplied, including nonpositive values. The key separates
// same-prompt sessions sent through different provider/key pairs.
//
// Decimal IDs precede the prompt, so NUL delimiters keep their components
// distinct when the prompt contains ordinary punctuation. The function builds a
// storage identity without validating authenticated ownership or hashing the prompt.
func CompatResponseKey(providerID, apiKeyID int64, prompt string) string {
	key := strings.TrimSpace(prompt)
	if key == "" {
		return ""
	}
	return strings.Join([]string{strconv.FormatInt(providerID, 10), strconv.FormatInt(apiKeyID, 10), key}, "\x00")
}

// TurnState returns the trimmed opaque state from a live binding, or empty when
// unavailable. Nil stores, empty keys, and missing, malformed, or blank-state
// entries return empty.
//
// An expired or malformed binding is deleted on observation; the exact deadline
// remains live and zero means no deadline. Lookup does not refresh lifetime.
// Load and expiration cleanup are separate map operations, so cleanup can
// remove a concurrently installed replacement for the same key.
func (s *CompatResponses) TurnState(key string) string {
	if s == nil || key == "" {
		return ""
	}
	raw, ok := s.bindings.Load(key)
	if !ok {
		return ""
	}
	binding, ok := raw.(compatResponseBinding)
	if !ok || strings.TrimSpace(binding.TurnState) == "" {
		// Remove undecodable or blank-state entries so later lookups see absence
		// rather than retaining unusable turn-state records.
		s.bindings.Delete(key)
		return ""
	}
	if !binding.ExpiresAt.IsZero() && time.Now().After(binding.ExpiresAt) {
		// Retire expired turn state so subsequent turns omit stale upstream
		// continuity headers; a concurrent replacement on key may also be removed.
		s.bindings.Delete(key)
		return ""
	}
	return strings.TrimSpace(binding.TurnState)
}

// BindTurnState stores a trimmed opaque value under key with a fresh TTL
// deadline. Nil stores, empty keys, and blank state values are ignored. Each
// write replaces the prior binding for key directly.
func (s *CompatResponses) BindTurnState(key, turnState string) {
	if s == nil {
		return
	}
	state := strings.TrimSpace(turnState)
	if key == "" || state == "" {
		return
	}
	s.bindings.Store(key, compatResponseBinding{
		TurnState: state,
		ExpiresAt: time.Now().Add(s.ttl()),
	})
}

// ttl returns the configured turn-state lifetime or a one-hour default. Nil
// receivers and absent callbacks select the default; callback durations pass
// through unchanged, including zero or negative values.
func (s *CompatResponses) ttl() time.Duration {
	if s != nil && s.TTL != nil {
		return s.TTL()
	}
	return time.Hour
}
