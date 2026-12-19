package ir

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// TestFlattenNamespaceToolName covers bare/default scopes, exact length bounds,
// deterministic SHA-256 suffix preimage, UTF-8 rune-boundary truncation, and
// tiny or nonpositive maxBytes limits.
func TestFlattenNamespaceToolName(t *testing.T) {
	require.Equal(t, "wait", FlattenNamespaceToolName("", "wait", 64))
	require.Equal(t, "wait", FlattenNamespaceToolName("functions", "wait", 64))
	require.Equal(t, "functions_extra__wait", FlattenNamespaceToolName("functions_extra", "wait", 64))
	require.Equal(t, "crm__lookup", FlattenNamespaceToolName("crm", "lookup", 64))
	require.Equal(t, "crm__lookup", FlattenNamespaceToolName("crm", "lookup", 0))
	require.Equal(t, "crm__lookup", FlattenNamespaceToolName("crm", "lookup", -5))

	// Bare and default "functions" names return unchanged even when longer than maxBytes.
	longBare := strings.Repeat("a", 80)
	require.Equal(t, longBare, FlattenNamespaceToolName("", longBare, 64))
	require.Equal(t, longBare, FlattenNamespaceToolName("functions", longBare, 64))

	// Exact boundary stays unhashed; one byte past appends "__" + 8-hex SHA-256(full).
	ns := "enterprise_observability_telemetry_connector"
	exactChild := strings.Repeat("x", 64-len(ns)-2)
	require.Equal(t, ns+"__"+exactChild, FlattenNamespaceToolName(ns, exactChild, 64))

	overChild := "query_distributed_trace_spans_by_service_alpha"
	full := ns + "__" + overChild
	sum := sha256.Sum256([]byte(full))
	wantSuffix := "__" + hex.EncodeToString(sum[:4])
	got64 := FlattenNamespaceToolName(ns, overChild, 64)
	require.Len(t, got64, 64)
	require.Equal(t, full[:54]+wantSuffix, got64)
	require.Equal(t, got64, FlattenNamespaceToolName(ns, overChild, 0))

	// Positive limits larger than 64 (such as Anthropic's 128-byte cap) are honored.
	require.Equal(t, full, FlattenNamespaceToolName(ns, overChild, 128))
	veryLongChild := strings.Repeat("z", 100)
	got128 := FlattenNamespaceToolName(ns, veryLongChild, 128)
	require.Len(t, got128, 128)
	full128 := ns + "__" + veryLongChild
	sum128 := sha256.Sum256([]byte(full128))
	require.Equal(t, full128[:118]+"__"+hex.EncodeToString(sum128[:4]), got128)

	// Distinct suffixes sharing a long prefix stay distinct.
	other := FlattenNamespaceToolName(ns, "query_distributed_trace_spans_by_service_bravo", 64)
	require.NotEqual(t, got64, other)

	// UTF-8 multi-byte runes are never split mid-sequence.
	utf8Name := "tool_" + strings.Repeat("中", 25)
	gotUTF8 := FlattenNamespaceToolName("ns", utf8Name, 20)
	require.LessOrEqual(t, len(gotUTF8), 20)
	require.True(t, utf8.ValidString(gotUTF8))

	// Small maxBytes <= len(suffix) returns trailing maxBytes of suffix.
	require.Equal(t, wantSuffix[len(wantSuffix)-10:], FlattenNamespaceToolName(ns, overChild, 10))
	require.Equal(t, wantSuffix[len(wantSuffix)-8:], FlattenNamespaceToolName(ns, overChild, 8))
	require.Equal(t, wantSuffix[len(wantSuffix)-1:], FlattenNamespaceToolName(ns, overChild, 1))
}
