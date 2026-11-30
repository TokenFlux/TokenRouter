package session

import (
	"strings"
	"sync"
	"time"
)

// anthropic_rejected_signatures.go remembers rejected Anthropic thinking and
// redacted-thinking digests per provider, API Key, and upstream model so later
// turns in a conversation pre-filter known invalid blocks before Attempt 1.
// Upstream HTTP 400 signature recovery strips rejected reasoning only on the
// retried outbound payload while the client's local transcript continues to
// replay the rejected signature on every subsequent turn. Scoping confirmed
// rejected digests by provider, authenticated API Key, and resolved model
// avoids per-turn 400 round-trips without poisoning signatures when a caller
// switches back to the originating model or uses another provider.
//
// All map reads, namespace summaries, deadline sweeps, and capacity evictions
// run under one RWMutex using value-typed keys so read checks allocate zero
// heap memory and namespace presence stays consistent with stored entries.

const (
	// DefaultAnthropicRejectedSignatureTTL and
	// DefaultAnthropicRejectedSignatureMaxEntries bound how long and how many
	// rejected thinking digests remain active in process memory when callers
	// pass nonpositive limits.
	DefaultAnthropicRejectedSignatureTTL        = 2 * time.Hour // default rejected-digest retention window
	DefaultAnthropicRejectedSignatureMaxEntries = 65536         // default maximum stored digest entries

	// rejectedSignatureSweepStride bounds how many Record calls can occur
	// between opportunistic expired-entry scans below capacity.
	rejectedSignatureSweepStride = 256
)

// anthropicRejectedNamespace scopes rejected signature digests to one upstream
// provider, authenticated inbound API Key, and normalized upstream model.
type anthropicRejectedNamespace struct {
	providerID int64  // upstream execution provider identifier
	apiKeyID   int64  // positive authenticated API Key identifier
	model      string // trimmed lowercase resolved upstream model identifier
}

// anthropicNamespaceSummary tracks the stored entry count and upper-bound
// expiration timestamp for one namespace so Matcher can reclaim expired
// namespaces lazily on read without waiting for writes.
type anthropicNamespaceSummary struct {
	count        int       // stored entry count in entries for this namespace
	maxExpiresAt time.Time // latest expiration deadline recorded in this namespace
}

// anthropicRejectedSigKey combines a provider/key/model namespace with a
// 32-byte domain-separated signature or redacted-thinking digest.
type anthropicRejectedSigKey struct {
	ns     anthropicRejectedNamespace // owning provider, API Key, and model scope
	digest [32]byte                   // SHA-256 token digest from protocol/anthropic
}

// AnthropicRejectedSignatures holds bounded, TTL-scoped rejected reasoning
// digests in process memory for Anthropic Messages pre-filtering.
type AnthropicRejectedSignatures struct {
	// mu serializes writes, sweeps, and evictions across entries, namespaces,
	// and writes while permitting concurrent zero-allocation lookup and
	// namespace-presence reads under RLock.
	mu         sync.RWMutex                                             // guards entries, namespaces, and writes
	entries    map[anthropicRejectedSigKey]time.Time                    // active digest expiration deadlines
	namespaces map[anthropicRejectedNamespace]anthropicNamespaceSummary // entry count and deadline bound per namespace
	writes     uint64                                                   // accepted Record invocations

	ttl        time.Duration // per-record retention duration
	maxEntries int           // hard upper bound on entries length
	// clock supplies current time for expirations and lookups; injected test
	// clocks must be safe for concurrent reads when used across goroutines.
	clock func() time.Time
}

// NewAnthropicRejectedSignatures constructs a bounded in-memory rejected
// signature cache using ttl and maxEntries to govern entry retention.
// Nonpositive ttl or maxEntries values select package defaults, and a nil clock
// selects time.Now.
func NewAnthropicRejectedSignatures(ttl time.Duration, maxEntries int, clock func() time.Time) *AnthropicRejectedSignatures {
	if ttl <= 0 {
		ttl = DefaultAnthropicRejectedSignatureTTL
	}
	if maxEntries <= 0 {
		maxEntries = DefaultAnthropicRejectedSignatureMaxEntries
	}
	if clock == nil {
		clock = time.Now
	}
	return &AnthropicRejectedSignatures{
		entries:    make(map[anthropicRejectedSigKey]time.Time),
		namespaces: make(map[anthropicRejectedNamespace]anthropicNamespaceSummary),
		ttl:        ttl,
		maxEntries: maxEntries,
		clock:      clock,
	}
}

// Record stores or refreshes expiration deadlines for digests under providerID,
// apiKeyID, and model. Nil receivers, nonpositive provider or API Key IDs,
// blank models, or empty digest slices are ignored without modifying counters.
//
// Periodic sweeps remove expired entries every 256 writes so stale namespaces
// release their counters during write traffic. When a new key would exceed
// maxEntries, Record sweeps expired entries once before evicting the
// earliest-expiring live entry so active storage never grows past maxEntries.
func (s *AnthropicRejectedSignatures) Record(providerID, apiKeyID int64, model string, digests ...[32]byte) {
	normModel := normalizeRejectedSignatureModel(model)
	if s == nil || providerID <= 0 || apiKeyID <= 0 || normModel == "" || len(digests) == 0 {
		return
	}
	now := s.clock()
	expiresAt := now.Add(s.ttl)
	ns := anthropicRejectedNamespace{providerID: providerID, apiKeyID: apiKeyID, model: normModel}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.writes++
	swept := false
	// Opportunistically reclaim expired entries across quiet namespaces before
	// inserting new digests even when total storage remains below maxEntries.
	if s.writes%rejectedSignatureSweepStride == 0 {
		s.sweepExpiredLocked(now)
		swept = true
	}

	for _, d := range digests {
		key := anthropicRejectedSigKey{ns: ns, digest: d}
		if _, exists := s.entries[key]; exists {
			s.entries[key] = expiresAt
			summary := s.namespaces[ns]
			if expiresAt.After(summary.maxExpiresAt) {
				summary.maxExpiresAt = expiresAt
				s.namespaces[ns] = summary
			}
			continue
		}
		if len(s.entries) >= s.maxEntries {
			// Reclaim expired slots once before evicting the earliest-expiring
			// live entry to keep active session digests within maxEntries.
			if !swept {
				s.sweepExpiredLocked(now)
				swept = true
			}
			for len(s.entries) >= s.maxEntries {
				s.evictEarliestLocked()
			}
		}
		s.entries[key] = expiresAt
		summary := s.namespaces[ns]
		summary.count++
		if expiresAt.After(summary.maxExpiresAt) {
			summary.maxExpiresAt = expiresAt
		}
		s.namespaces[ns] = summary
	}
}

// Has reports whether digest is currently marked rejected for providerID,
// apiKeyID, and model. Nil caches, nonpositive identifiers, blank models,
// missing keys, and entries strictly past their expiration instant return
// false; expired hits lazily delete their stored entry under the write lock.
func (s *AnthropicRejectedSignatures) Has(providerID, apiKeyID int64, model string, digest [32]byte) bool {
	normModel := normalizeRejectedSignatureModel(model)
	if s == nil || providerID <= 0 || apiKeyID <= 0 || normModel == "" {
		return false
	}
	key := anthropicRejectedSigKey{
		ns:     anthropicRejectedNamespace{providerID: providerID, apiKeyID: apiKeyID, model: normModel},
		digest: digest,
	}
	now := s.clock()
	s.mu.RLock()
	expiresAt, ok := s.entries[key]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	if !now.After(expiresAt) {
		return true
	}
	// Lazily evict expired entries observed during lookups so quiet namespaces
	// release their last counter without requiring subsequent Record calls.
	s.mu.Lock()
	if currentExp, stillOK := s.entries[key]; stillOK && now.After(currentExp) {
		s.deleteKeyLocked(key)
	}
	s.mu.Unlock()
	return false
}

// Matcher returns a digest predicate for providerID, apiKeyID, and model when
// at least one unexpired entry exists under that namespace, or nil when no
// active rejections exist. Namespaces past their recorded maximum deadline
// trigger a single expired-entry sweep so subsequent requests skip scanning.
func (s *AnthropicRejectedSignatures) Matcher(providerID, apiKeyID int64, model string) func([32]byte) bool {
	normModel := normalizeRejectedSignatureModel(model)
	if s == nil || providerID <= 0 || apiKeyID <= 0 || normModel == "" {
		return nil
	}
	ns := anthropicRejectedNamespace{providerID: providerID, apiKeyID: apiKeyID, model: normModel}
	now := s.clock()
	s.mu.RLock()
	summary, ok := s.namespaces[ns]
	s.mu.RUnlock()
	if !ok || summary.count <= 0 {
		return nil
	}
	if now.After(summary.maxExpiresAt) {
		// Sweep all expired entries in one write-lock pass so every concurrently
		// expired namespace clears its summary for subsequent O(1) RLock reads.
		s.mu.Lock()
		s.sweepExpiredLocked(now)
		live := s.namespaces[ns].count
		s.mu.Unlock()
		if live <= 0 {
			return nil
		}
	}
	return func(digest [32]byte) bool {
		return s.Has(providerID, apiKeyID, normModel, digest)
	}
}

// sweepExpiredLocked deletes every entry strictly past now and updates
// namespace summaries accordingly. Callers must hold s.mu for writing before
// invoking this sweep.
func (s *AnthropicRejectedSignatures) sweepExpiredLocked(now time.Time) {
	for key, expiresAt := range s.entries {
		if now.After(expiresAt) {
			s.deleteKeyLocked(key)
		}
	}
}

// evictEarliestLocked selects and removes one stored entry carrying the
// smallest expiration timestamp when active storage reaches maxEntries. Callers
// must hold s.mu for writing while mutating entries and namespaces.
func (s *AnthropicRejectedSignatures) evictEarliestLocked() {
	var victim anthropicRejectedSigKey
	var victimExp time.Time
	found := false
	for key, expiresAt := range s.entries {
		if !found || expiresAt.Before(victimExp) {
			victim = key
			victimExp = expiresAt
			found = true
		}
	}
	if found {
		s.deleteKeyLocked(victim)
	}
}

// deleteKeyLocked removes key from entries and decrements or deletes its owning
// namespace summary. Callers must hold s.mu for writing before calling it.
func (s *AnthropicRejectedSignatures) deleteKeyLocked(key anthropicRejectedSigKey) {
	if _, ok := s.entries[key]; !ok {
		return
	}
	delete(s.entries, key)
	summary := s.namespaces[key.ns]
	if remaining := summary.count - 1; remaining > 0 {
		summary.count = remaining
		s.namespaces[key.ns] = summary
	} else {
		delete(s.namespaces, key.ns)
	}
}

// normalizeRejectedSignatureModel trims surrounding whitespace and ASCII-folds
// model names to lowercase without allocating when model is already canonical.
func normalizeRejectedSignatureModel(model string) string {
	trimmed := strings.TrimSpace(model)
	for i := range len(trimmed) {
		if trimmed[i] >= 'A' && trimmed[i] <= 'Z' {
			return strings.ToLower(trimmed)
		}
	}
	return trimmed
}
