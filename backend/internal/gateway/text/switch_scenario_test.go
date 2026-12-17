package text

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// Exercise the same request through messages.go and responses.go to pin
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
			fail := Outcome{Err: cause, Failure: &AttemptFailure{Cause: cause, Policy: &failover.FailureInfo{StatusCode: 502, RetryNext: tc.allow}}}
			success := Outcome{HasResult: true}
			m := &messageFixture{outcomes: []Outcome{fail, success}}
			RunMessages(MessageOptions{MaxSwitches: tc.budget}, m)
			r := &responseFixture{outcomes: []ResponseOutcome{{Outcome: fail}, {Outcome: success}}}
			RunResponses(ResponseOptions{MaxSwitches: tc.budget}, r)
			require.Equal(t, tc.calls, m.forwards)
			require.Equal(t, tc.calls, r.forwarded)
			require.Equal(t, tc.completed, m.completed)
			require.Equal(t, tc.completed, r.completed)
		})
	}
}
