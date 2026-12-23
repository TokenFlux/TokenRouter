package conversation

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// Exercise the same request through loop.go and outcome.go to pin
// dispatch and completion counts independently of the HTTP protocol.
func TestTextSwitchAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		budget, calls, completed int
		allow                    bool
	}{
		{"policy stop", 3, 1, 0, false},
		{"exhausted", 0, 1, 0, true},
		{"recovered", 1, 2, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.New("upstream unavailable")
			fail := Outcome{Err: cause, Failure: &failover.AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 502, RetryNext: tc.allow}}}
			success := Outcome{Completion: Completed}
			r := &responseFixture{outcomes: []Outcome{fail, success}}
			_, err := Run(Options{MaxSwitches: tc.budget}, r)
			require.Equal(t, tc.completed == 1, err == nil)
			require.Equal(t, tc.calls, r.forwarded)
			require.Equal(t, tc.completed, r.completed)
		})
	}
}
