package session

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
)

// TestAnthropicRejectedSignatures_IsolationExpirationAndEviction records
// signature digests across distinct providers, API Keys, and models under a
// bounded three-entry cache. It verifies provider/key/model isolation,
// unattributed-key rejection, zero-allocation reads, earliest-deadline
// eviction, and lazy namespace cleanup after expiration.
func TestAnthropicRejectedSignatures_IsolationExpirationAndEviction(t *testing.T) {
	now := time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC)
	var clockMu sync.RWMutex
	clock := func() time.Time {
		clockMu.RLock()
		defer clockMu.RUnlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	cache := NewAnthropicRejectedSignatures(10*time.Minute, 3, clock)
	d1 := protocolanthropic.SignatureTokenDigest("thinking", "sig_1")
	d2 := protocolanthropic.SignatureTokenDigest("thinking", "sig_2")
	d3 := protocolanthropic.SignatureTokenDigest("thinking", "sig_3")
	d4 := protocolanthropic.SignatureTokenDigest("redacted_thinking", "red_4")

	// Unrecorded or unattributed namespaces return a nil matcher so unaffected requests skip scanning.
	require.Nil(t, cache.Matcher(3740, 17148, "claude-opus-5-5"))
	require.False(t, cache.Has(3740, 17148, "claude-opus-5-5", d1))
	cache.Record(3740, 0, "claude-opus-5-5", d1)
	require.Nil(t, cache.Matcher(3740, 0, "claude-opus-5-5"), "unattributed apiKeyID=0 must not be stored")

	cache.Record(3740, 17148, "Claude-Opus-5-5", d1)
	advance(time.Minute)
	cache.Record(3740, 17148, "claude-opus-5-5", d2)
	advance(time.Minute)
	cache.Record(3741, 17148, "claude-opus-5-5", d3)

	matcher := cache.Matcher(3740, 17148, "claude-opus-5-5")
	require.NotNil(t, matcher)
	require.True(t, matcher(d1))
	require.True(t, matcher(d2))
	require.False(t, matcher(d3), "different provider ID must remain isolated")
	require.Nil(t, cache.Matcher(3740, 99999, "claude-opus-5-5"), "different API Key ID must remain isolated")
	require.Nil(t, cache.Matcher(3740, 17148, "claude-sonnet-4-6"), "different upstream model must remain isolated")

	allocs := testing.AllocsPerRun(20, func() {
		if !cache.Has(3740, 17148, "claude-opus-5-5", d1) {
			t.Fatal("expected hit")
		}
	})
	require.Zero(t, allocs)

	// Recording a fourth live item evicts d1 (earliest deadline) while keeping d2, d3, d4.
	advance(time.Minute)
	cache.Record(3740, 17148, "claude-opus-5-5", d4)
	require.False(t, cache.Has(3740, 17148, "claude-opus-5-5", d1), "earliest entry must be evicted at maxEntries")
	require.True(t, cache.Has(3740, 17148, "claude-opus-5-5", d2))
	require.True(t, cache.Has(3741, 17148, "claude-opus-5-5", d3))
	require.True(t, cache.Has(3740, 17148, "claude-opus-5-5", d4))

	// Advance past all deadlines and verify Matcher sweeps all expired namespaces in one pass.
	advance(15 * time.Minute)
	require.Nil(t, cache.Matcher(3740, 17148, "claude-opus-5-5"), "expired namespace must lazily sweep on Matcher read")
	require.Nil(t, cache.Matcher(3741, 17148, "claude-opus-5-5"), "single expired sweep must clear sibling expired namespaces")
}
