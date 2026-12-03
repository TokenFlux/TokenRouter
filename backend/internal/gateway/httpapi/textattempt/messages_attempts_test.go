package textattempt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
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

// TestMessagesAttemptBridge_FeedbackHygieneDedupAndStickyRebind exercises
// Messages attempt reporting across beta-policy rejections, prompt-length
// errors, upstream 502 retries, and escaped completions. It verifies that
// client-attributable rejections skip penalties, retries deduplicate to one
// negative sample, and StickyRebindOnSuccess updates session affinity.
func TestMessagesAttemptBridge_FeedbackHygieneDedupAndStickyRebind(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	groupID := int64(88)
	scheduleReports := 0
	var reboundProviderID int64
	target := gatewayprovider.NewExecutionProvider(&provider.Record{
		ID:       7702,
		Name:     "healthy-peer",
		Platform: provider.PlatformAnthropic,
	})
	selection := &gatewayprovider.SelectionResult{
		Provider:              target,
		AdvancedScheduler:     true,
		StickyRebindOnSuccess: true,
	}
	bridge := &messageAttemptBridge{
		fixed: &messageExecutionDependencies{
			reportSchedule: func(_ *gatewayprovider.SelectionResult, _ int64, _ bool, _ *forwardcore.MessagesResult) {
				scheduleReports++
			},
			bindSticky: func(_ context.Context, _ *int64, _ string, providerID int64) error {
				reboundProviderID = providerID
				return nil
			},
		},
		c:                      c,
		reqLog:                 zap.NewNop(),
		currentAPIKey:          &apikey.APIKey{ID: 1, GroupID: &groupID},
		sessionKey:             "claude-session",
		sessionBoundProviderID: 7701,
		selection:              selection,
		provider:               target,
	}

	bridge.reportAttemptSchedule(&anthropic.BetaBlockedError{Message: "beta blocked"})
	bridge.reportAttemptSchedule(&antigravity.PromptTooLongError{StatusCode: http.StatusBadRequest})
	c.Set(gatewayhttp.OpsUpstreamStatusCodeKey, int64(http.StatusBadRequest))
	bridge.reportAttemptSchedule(http.ErrBodyNotAllowed)
	require.Zero(t, scheduleReports)

	c.Set(gatewayhttp.OpsUpstreamStatusCodeKey, int64(http.StatusBadGateway))
	failover502 := &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	bridge.reportAttemptSchedule(failover502)
	bridge.reportAttemptSchedule(failover502)
	require.Equal(t, 1, scheduleReports)

	bridge.Success()
	require.Equal(t, int64(7702), reboundProviderID)
}
