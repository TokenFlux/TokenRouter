package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
)

// replay_test.go verifies cancellation and explicit post-write recovery permission.

// TestOpenAIForwardMayFailoverOnlyAfterNonSemanticWrite writes and flushes an
// SSE comment before checking recovery. It verifies the explicit
// SafeToFailoverAfterWrite flag permits replay after changed output size, while
// its absence rejects that path.
func TestOpenAIForwardMayFailoverOnlyAfterNonSemanticWrite(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	before := gatewayhttp.HeartbeatAdjustedWrittenSize(c)

	_, err := fmt.Fprint(c.Writer, ":\n\n")
	require.NoError(t, err)
	c.Writer.Flush()

	require.True(t, mayFailoverAfterWrite(c, before, &failover.UpstreamFailoverError{
		SafeToFailoverAfterWrite: true,
	}))
	require.False(t, mayFailoverAfterWrite(c, before, &failover.UpstreamFailoverError{}))
}

// TestOpenAIRequestAllowsFailoverReplayStopsCanceledClient supplies missing and
// active request contexts, then cancels the active one. It checks missing input
// rejects replay and cancellation changes the active request from allowed to
// denied.
func TestOpenAIRequestAllowsFailoverReplayStopsCanceledClient(t *testing.T) {
	require.False(t, requestAllowsReplay(nil))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	requestCtx, cancel := context.WithCancel(context.Background())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(requestCtx)

	require.True(t, requestAllowsReplay(c))
	// End the request before another replay check, isolating cancellation
	// from output-size evidence so no disconnected client can authorize an
	// additional upstream attempt.
	cancel()
	require.False(t, requestAllowsReplay(c))
}
