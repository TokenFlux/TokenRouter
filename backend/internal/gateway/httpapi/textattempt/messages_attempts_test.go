package textattempt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// messages_attempts_test.go verifies admission timing and client-disconnect
// handling for the Messages attempt adapter. It exercises real HTTP observation
// and scheduler waits so successful acquisition, retries, rejected requests,
// and client cancellations retain distinct timing and error states.

// TestMessagesAcquireAdmissionTiming exercises selected capacity, waiting and
// failed acquisition through the Messages adapter. Successful retries must preserve
// the initial admission timestamp and keep later waiting separate.
func TestMessagesAcquireAdmissionTiming(t *testing.T) {
	testProviderAdmissionTiming(t, "/antigravity/v1/messages", func(base messageAttemptBridge) admissionTimingAttempt {
		bridge := &base
		return admissionTimingAttempt{acquire: bridge.Acquire, release: &bridge.providerReleaseFunc}
	})
}

// TestMessagesAttemptBridge_ClientDisconnectSkipsFallback exercises
// messageAttemptBridge.OtherFailure when a client cancels an unwritten or
// keepalive-committed request. Disconnected clients must select 499 or keep
// committed 200 without invoking fallback 502 error synthesis.
func TestMessagesAttemptBridge_ClientDisconnectSkipsFallback(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, committedSSE := range []bool{false, true} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		ctx, cancel := context.WithCancel(context.Background())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
		if committedSSE {
			c.Header("Content-Type", "text/event-stream")
			n, err := c.Writer.Write([]byte("event: ping\ndata: {\"type\": \"ping\"}\n\n"))
			require.NoError(t, err)
			gatewayhttp.RecordStreamHeartbeat(c, n)
			c.Writer.Flush()
		}
		cancel()

		fallbackCalls := 0
		streamStarted := false
		bridge := &messageAttemptBridge{
			fixed: &messageExecutionDependencies{
				ensureForwardErrorResponse: func(*gin.Context, bool) bool {
					fallbackCalls++
					return true
				},
			},
			c:                       c,
			reqLog:                  zap.NewNop(),
			streamStarted:           &streamStarted,
			provider:                gatewayprovider.NewExecutionProvider(&provider.Record{ID: 7, Name: "anthropic", Platform: provider.PlatformAnthropic}),
			writerSizeBeforeForward: gatewayhttp.HeartbeatAdjustedWrittenSize(c),
		}

		bridge.OtherFailure(context.Canceled)

		require.Zero(t, fallbackCalls)
		if committedSSE {
			require.Equal(t, http.StatusOK, rec.Code)
		} else {
			require.Equal(t, gatewayhttp.StatusClientClosedRequest, c.Writer.Status())
			require.Zero(t, rec.Body.Len())
		}
	}
}
