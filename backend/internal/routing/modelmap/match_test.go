package modelmap

import (
	"testing"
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

// TestResolveFoldAndTrimmedFallback verifies longest-prefix precedence and
// deterministic tie-breaking for case-insensitive mappings, and confirms exact
// keys beat untrimmed wildcards in both ResolveTrimmedFallback and Compiled.
func TestResolveFoldAndTrimmedFallback(t *testing.T) {
	foldMap := map[string]string{
		"gpt-*":  "broad",
		"GPT-4*": "narrow",
		"exact":  "lower",
		"EXACT":  "upper",
	}
	for range 50 {
		got, ok := ResolveFold(foldMap, "gpt-4o")
		if !ok || got != "narrow" {
			t.Fatalf("ResolveFold(gpt-4o) = (%q, %v), want (narrow, true)", got, ok)
		}
		got, ok = ResolveFold(foldMap, "Exact")
		if !ok || got != "upper" {
			t.Fatalf("ResolveFold(Exact) = (%q, %v), want (upper, true)", got, ok)
		}
	}

	rawMap := map[string]string{
		" *":    "space-wild",
		"gpt-*": "prefix",
		"gpt-4": "exact",
	}
	compiled := Compile(rawMap)
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{" gpt-4", "exact", true},
		{" gpt-5 ", "prefix", true},
		{" other", "space-wild", true},
		{"other", "other", false},
	} {
		got, ok := ResolveTrimmedFallback(rawMap, tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ResolveTrimmedFallback(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
		cgot, cok := compiled.ResolveTrimmedFallback(tc.in)
		if cgot != tc.want || cok != tc.ok {
			t.Errorf("Compiled.ResolveTrimmedFallback(%q) = (%q, %v), want (%q, %v)", tc.in, cgot, cok, tc.want, tc.ok)
		}
	}
}
