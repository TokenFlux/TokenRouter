package image

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestImageOutcomePreservesPartialAndTransportBoundaries combines failed
// partial streams with successful OAuth, API-key JSON and API-key SSE
// outcomes. It checks count and retention separately, including a retained
// SSE success with zero observed images.
func TestImageOutcomePreservesPartialAndTransportBoundaries(t *testing.T) {
	failure := errors.New("read failure")
	cases := []struct {
		name string // case scenario label
		// stream, oauth and sse jointly select the retention and fallback path
		// under test. The table varies those flags independently while a
		// requested count of three remains fixed.
		stream, oauth, sse bool  // request uses streaming, transport uses OAuth and response uses SSE
		observed           int   // observed completed image count
		err                error // injected response read failure
		count              int   // expected retained image count
		retain             bool  // expected result retention decision
	}{
		{"native buffered delivery error", false, false, false, 1, failure, 1, true},
		{"OAuth buffered error", false, true, true, 1, failure, 0, false},
		{"native aggregated stream error", false, false, true, 1, failure, 1, true},
		{"stream partial", true, false, true, 2, failure, 2, true},
		{"stream empty error", true, true, true, 0, failure, 0, false},
		{"API SSE no fallback", true, false, true, 0, nil, 0, true},
		{"API JSON fallback", true, false, false, 0, nil, 3, true},
		{"OAuth fallback", true, true, true, 0, nil, 3, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			count, retain := ImageOutcome(tc.stream, tc.oauth, tc.sse, 3, tc.observed, tc.err)
			require.Equal(t, tc.count, count)
			require.Equal(t, tc.retain, retain)
		})
	}
}
