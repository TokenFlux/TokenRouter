package protocol

import (
	"testing"
)

// usage_test.go verifies independent reasoning overlap rules on protocol usage
// counters. Reasoning observations can either sit outside or inside reported
// output tokens, so the fixtures protect gap-bounded additions and unchanged
// output on inconsistent totals.

// TestIncludeIndependentReasoningTokens supplies separate reasoning counts,
// inclusive output, incomplete gaps, and inconsistent totals. Added reasoning
// must fit the observed gap and its own count, while unusable totals leave
// the supplied output unchanged.
func TestIncludeIndependentReasoningTokens(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                         string // reasoning usage scenario
		input, output, total, reason int64  // supplied token observations
		want                         int64  // expected inclusive output
	}{
		{name: "xAI chat example", input: 32, output: 9, total: 135, reason: 94, want: 103},
		{name: "xAI responses example", input: 32, output: 9, total: 151, reason: 110, want: 119},
		{name: "OpenAI inclusive output", input: 32, output: 103, total: 135, reason: 94, want: 103},
		{name: "gap smaller than reasoning", input: 10, output: 20, total: 33, reason: 5, want: 23},
		{name: "absent total", input: 10, output: 20, total: 0, reason: 5, want: 20},
		{name: "total already complete", input: 10, output: 20, total: 30, reason: 5, want: 20},
		{name: "inconsistent undershoot", input: 10, output: 20, total: 25, reason: 5, want: 20},
		{name: "zero reasoning", input: 10, output: 20, total: 35, reason: 0, want: 20},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IncludeIndependentReasoningTokens(tt.input, tt.output, tt.total, tt.reason)
			if got != tt.want {
				t.Fatalf("got %d, want %d", got, tt.want)
			}
		})
	}
}
