package modelmap

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Trailing-star model patterns accept both populated and empty suffixes while
// ordinary text requires exact equality.

// TestMatchWildcard compares exact text, trailing-star prefixes, empty inputs,
// and a universal star. Each supplied pattern must produce the expected
// boolean, including acceptance of an empty suffix after its prefix.
func TestMatchWildcard(t *testing.T) {
	tests := []struct {
		name     string // subtest case display name
		pattern  string // model pattern under test
		str      string // candidate model string
		expected bool   // expected pattern match result
	}{
		// Exact matches.
		{"exact match", "claude-sonnet-4-5", "claude-sonnet-4-5", true},
		{"exact mismatch", "claude-sonnet-4-5", "claude-opus-4-5", false},

		// Trailing wildcards.
		{"wildcard prefix match", "claude-*", "claude-sonnet-4-5", true},
		{"wildcard prefix match 2", "claude-*", "claude-opus-4-5-thinking", true},
		{"wildcard prefix mismatch", "claude-*", "gemini-3-flash", false},
		{"wildcard partial match", "gemini-3*", "gemini-3-flash", true},
		{"wildcard partial match 2", "gemini-3*", "gemini-3-pro-image", true},
		{"wildcard partial mismatch", "gemini-3*", "gemini-2.5-flash", false},

		// Empty strings and patterns.
		{"empty pattern exact", "", "", true},
		{"empty pattern mismatch", "", "claude", false},
		{"single star", "*", "anything", true},
		{"star at end only", "abc*", "abcdef", true},
		{"star at end empty suffix", "abc*", "abc", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := Matches(tt.pattern, tt.str)
			if result != tt.expected {
				t.Errorf("Matches(%q, %q) = %v, want %v", tt.pattern, tt.str, result, tt.expected)
			}
		})
	}
}

// TestMappingPatternSyntax keeps multi-star rules out of the mapping language
// and prevents the new matcher from expanding unrelated policy filters.
func TestMappingPatternSyntax(t *testing.T) {
	for _, source := range []string{"", "  ", "a*b*c", "**"} {
		_, ok := Parse(source)
		require.False(t, ok)
	}
	require.False(t, Matches("a*b", "axb"))
	require.False(t, MatchesFold("a*B", "axb"))
}
