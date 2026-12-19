package httpapi

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// openai_input_token_attempt_test.go verifies temporary-unscheduler delegation
// on inputTokensAttemptBridge for typed upstream failover errors.

type stubUnschedulingTokenExec struct {
	OpenAITokenExecution
	gotID  int64
	gotErr *failover.UpstreamFailoverError
}

func (s *stubUnschedulingTokenExec) TempUnscheduleRetryableError(_ context.Context, id int64, err *failover.UpstreamFailoverError) {
	s.gotID = id
	s.gotErr = err
}

// TestInputTokensAttemptBridgeTempUnschedule verifies callback precedence,
// optional execution-interface fallback, and ignoring of nil or untyped causes.
func TestInputTokensAttemptBridgeTempUnschedule(t *testing.T) {
	t.Parallel()
	cause := &failover.UpstreamFailoverError{StatusCode: 429}

	var cbID int64
	var cbErr *failover.UpstreamFailoverError
	exec := &stubUnschedulingTokenExec{}
	bridge := &inputTokensAttemptBridge{
		ports: OpenAITokenPorts{
			Execution: exec,
			TempUnschedule: func(_ context.Context, id int64, err *failover.UpstreamFailoverError) {
				cbID = id
				cbErr = err
			},
		},
	}

	bridge.TempUnscheduleRetryableError(t.Context(), 11, nil)
	bridge.TempUnscheduleRetryableError(t.Context(), 11, &failover.AttemptFailure{Cause: errors.New("plain")})
	require.Zero(t, cbID)

	bridge.TempUnscheduleRetryableError(t.Context(), 11, &failover.AttemptFailure{Cause: cause})
	require.Equal(t, int64(11), cbID)
	require.Same(t, cause, cbErr)
	require.Zero(t, exec.gotID)

	bridge.ports.TempUnschedule = nil
	bridge.TempUnscheduleRetryableError(t.Context(), 22, &failover.AttemptFailure{Cause: cause})
	require.Equal(t, int64(22), exec.gotID)
	require.Same(t, cause, exec.gotErr)
}
