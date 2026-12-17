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
	"github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/attemptsupport"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	textflow "github.com/TokenFlux/TokenRouter/internal/gateway/text"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// admission_test.go verifies admission timing and client-disconnect
// handling for the Messages attempt adapter. It exercises real HTTP observation
// and scheduler waits so successful acquisition, retries, rejected requests,
// and client cancellations retain distinct timing and error states.

// TestMessagesAcquireAdmissionTiming exercises selected capacity, waiting and
// failed acquisition through the Messages adapter. Successful retries must preserve
// the initial admission timestamp and keep later waiting separate.
func TestMessagesAcquireAdmissionTiming(t *testing.T) {
	testProviderAdmissionTiming(t, "/antigravity/v1/messages", func(base textSession) admissionTimingAttempt {
		bridge := &base
		return admissionTimingAttempt{acquire: bridge.Acquire, release: &bridge.providerReleaseFunc}
	})
}

// TestMessagesAttemptBridge_ClientDisconnectSkipsFallback exercises
// textSession.OtherFailure when a client cancels an unwritten or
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

		streamStarted := false
		bridge := &textSession{
			source:                  protocol.ProtocolAnthropicMessages,
			c:                       c,
			reqLog:                  zap.NewNop(),
			streamStarted:           &streamStarted,
			provider:                gatewayprovider.NewExecutionProvider(&provider.Record{ID: 7, Name: "anthropic", Platform: provider.PlatformAnthropic}),
			writerSizeBeforeForward: gatewayhttp.HeartbeatAdjustedWrittenSize(c),
		}

		bridge.OtherFailure(context.Canceled)

		require.False(t, bridge.wroteFallback)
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
	bridge := &textSession{
		source: protocol.ProtocolAnthropicMessages,
		bindings: Bindings{
			Selection: SelectionPorts{ReportSelection: func(_ *gatewayprovider.SelectionResult, _ int64, _ string, _ bool, _ *int) { scheduleReports++ }},
			Support:   &attemptsupport.Support{Sticky: stickyFunc(func(_ context.Context, _ *int64, _ string, id int64) error { reboundProviderID = id; return nil })},
		},
		c:           c,
		reqLog:      zap.NewNop(),
		apiKey:      &apikey.APIKey{ID: 1, GroupID: &groupID},
		sessionHash: "claude-session",

		selection: selection,
		provider:  target,
	}

	report := func(err error) {
		status, _ := attemptsupport.GetContextInt64(c, gatewayhttp.OpsUpstreamStatusCodeKey)
		bridge.reportAttemptScheduleResult("", false, nil, int(status), err)
	}
	report(&anthropic.BetaBlockedError{Message: "beta blocked"})
	report(&antigravity.PromptTooLongError{StatusCode: http.StatusBadRequest})
	c.Set(gatewayhttp.OpsUpstreamStatusCodeKey, int64(http.StatusBadRequest))
	report(http.ErrBodyNotAllowed)
	require.Zero(t, scheduleReports)

	c.Set(gatewayhttp.OpsUpstreamStatusCodeKey, int64(http.StatusBadGateway))
	failover502 := &forwardcore.UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	report(failover502)
	report(failover502)
	require.Equal(t, 1, scheduleReports)

	bridge.Success()
	require.Equal(t, int64(7702), reboundProviderID)
}

// A terminal frame or an explicitly handled error takes precedence even
// over a failure marked safe after non-semantic prelude bytes.
func TestHandledErrorClosesTextReplay(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	gatewayhttp.MarkResponseCommitted(c)
	b := &textSession{source: protocol.ProtocolOpenAIResponses, c: c, reqLog: zap.NewNop(), streamStarted: new(bool), provider: gatewayprovider.NewExecutionProvider(&provider.Record{ID: 42}), writerSizeBeforeForward: gatewayhttp.HeartbeatAdjustedWrittenSize(c)}
	failure := &forwardcore.UpstreamFailoverError{StatusCode: 503, SafeToFailoverAfterWrite: true}
	require.False(t, b.RetryReady(&textflow.AttemptFailure{Cause: failure, Policy: failure.RetryFailure()}))
	require.Empty(t, rec.Body.String())
}
