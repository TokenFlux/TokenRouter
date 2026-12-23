package mediaentry

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

type realtimeDeliverySink struct{ upstream.FrameConn }

// pendingRealtimeSink simulates a client that closes immediately after it
// receives the frame, before the sender has returned from WriteFrame.
type pendingRealtimeSink struct {
	upstream.FrameConn
	delivered, ack chan struct{}
}

// Realtime audio billing needs actual observed audio and positive connection
// duration. These fixtures inspect refusal of unobserved/empty sessions and
// the generated identity and minutes-based quantity for two independent
// measured audio connections.

// TestGrokRealtimeBillingResultRequiresObservedAudio supplies an unobserved
// session and a zero-duration observed session. It checks both return no
// billing result before any completion recorder or financial operation is
// involved.
func TestGrokRealtimeBillingResultRequiresObservedAudio(t *testing.T) {
	if grokRealtimeBillingResult("grok-voice-latest", time.Second, false) != nil {
		t.Fatal("a session without observed audio must not be billed")
	}
	if grokRealtimeBillingResult("grok-voice-latest", 0, true) != nil {
		t.Fatal("zero-duration sessions must not be billed")
	}
}

// TestGrokRealtimeBillingResultUsesForcedUniqueID creates two independent
// ninety-second observed sessions. It checks a nonempty first request ID,
// different IDs for the two results and one and a half Realtime minutes in
// the first returned usage record.
func TestGrokRealtimeBillingResultUsesForcedUniqueID(t *testing.T) {
	first := grokRealtimeBillingResult("grok-voice-latest", 90*time.Second, true)
	second := grokRealtimeBillingResult("grok-voice-latest", 90*time.Second, true)
	if first == nil || second == nil {
		t.Fatal("observed audio sessions should be billable")
	}
	if first.RequestID == "" {
		t.Fatalf("unexpected billing request ID %q", first.RequestID)
	}
	if first.RequestID == second.RequestID {
		t.Fatal("independent realtime connections must not share a billing request ID")
	}
	if first.AudioUsage == nil || first.AudioUsage.Mode != "realtime" || first.AudioUsage.DurationOrUnits != 1.5 {
		t.Fatalf("unexpected audio usage: %#v", first.AudioUsage)
	}
}

func (realtimeDeliverySink) WriteFrame(context.Context, upstream.FrameKind, []byte) error { return nil }

// Realtime responses can interleave before a paired failed event.
func TestRealtimeInterleavedFailures(t *testing.T) {
	var turns []int
	c := realtimeClient{FrameConn: realtimeDeliverySink{}, record: func(event gatewayhttp.OpsStreamError) { turns = append(turns, event.Turn) }}
	for _, frame := range []string{
		`{"type":"error","response_id":"A","error":{"status_code":413,"message":"first"}}`,
		`{"type":"error","response_id":"B","error":{"status_code":400,"message":"second"}}`,
		`{"type":"response.failed","response":{"id":"A","status":"failed","error":{"status_code":413,"message":"first"}}}`,
	} {
		require.NoError(t, c.WriteFrame(t.Context(), upstream.FrameText, []byte(frame)))
	}
	require.Equal(t, []int{1, 2, 1}, turns)
}

// TestRealtimeHistoryWindow covers adjacent, anonymous and expired IDs.
func TestRealtimeHistoryWindow(t *testing.T) {
	var c realtimeClient
	require.Equal(t, 1, c.failureTurn("id"))
	require.Equal(t, 1, c.failureTurn("id"))
	for i := range gatewayhttp.MaxOpsStreamErrorsPerRequest {
		require.Equal(t, i+2, c.failureTurn(""))
	}
	require.Equal(t, gatewayhttp.MaxOpsStreamErrorsPerRequest+2, c.failureTurn("id"))
}

func (c pendingRealtimeSink) WriteFrame(context.Context, upstream.FrameKind, []byte) error {
	close(c.delivered)
	<-c.ack
	return nil
}

// TestRealtimeCloseDuringFailureDelivery forces the reverse relay to exit
// first. The request must retain the observer for a write already in flight.
func TestRealtimeCloseDuringFailureDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := pendingRealtimeSink{delivered: make(chan struct{}), ack: make(chan struct{})}
		c, _ := gin.CreateTestContext(nil)
		writeDone := make(chan error, 1)
		relay := func(ctx context.Context, out, _ upstream.FrameConn) (bool, error) {
			go func() {
				writeDone <- out.WriteFrame(ctx, upstream.FrameText, []byte(`{"type":"error","status":413,"error":{"message":"too large"}}`))
			}()
			<-client.delivered
			return false, nil
		}
		adapter := grokRealtimeAdapter{c: c, h: &Runtime{bindings: Bindings{Platform: PlatformPorts{RelayRealtime: relay}}}}
		stopped := make(chan error, 1)
		go func() { _, err := adapter.Relay(t.Context(), client, nil); stopped <- err }()
		synctest.Wait()
		premature := len(stopped) > 0
		close(client.ack)
		require.NoError(t, <-writeDone)
		require.NoError(t, <-stopped)
		require.False(t, premature)
		events := gatewayhttp.GetOpsStreamErrors(c)
		require.Len(t, events, 1)
		require.Equal(t, 413, events[0].IntendedStatus)
	})
}
