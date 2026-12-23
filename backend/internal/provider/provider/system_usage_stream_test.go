package provider

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// system_usage_stream_test.go checks recovery at SSE frame boundaries after
// malformed or oversized data. Later numeric observations must remain available
// for provider accounting, while evidence lost from an earlier frame prevents
// the observer from reporting complete usage.

// TestSystemUsageObserverRecoversAfterBadFrames splits invalid and oversized SSE
// frames across reads. Later valid usage survives, including an EOF tail, while
// the lost frame keeps the accounting evidence explicitly partial.
func TestSystemUsageObserverRecoversAfterBadFrames(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		for _, newline := range []string{"", "\n"} {
			observer := systemUsageObserver{sse: true}
			if oversized {
				observer.consume([]byte("data: "))
				observer.consume([]byte(strings.Repeat("x", systemUsageFrameLimit)))
				observer.consume([]byte("discarded suffix\n"))
			} else {
				observer.consume([]byte("data: {broken"))
				observer.consume([]byte("}\n"))
			}
			observer.consume([]byte("data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":12,\"output_tokens\":3}}}" + newline))
			observer.finish(io.EOF)
			row := &usage.UsageLog{SystemUsage: &usage.SystemUsage{HTTPStatus: 200, Outcome: "failed", UsageState: "missing"}}
			observer.apply(row, nil)
			require.Equal(t, 12, row.InputTokens)
			require.Equal(t, 3, row.OutputTokens)
			require.Equal(t, "partial", row.SystemUsage.UsageState)
			require.Empty(t, observer.buffer)
		}
	}
}

// TestSystemUsageCompletionEvidence distinguishes the outcome from measured
// usage and checks that a transport sentinel cannot certify a failed response.
func TestSystemUsageCompletionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		wire                 protocol.ProtocolID
		data, outcome, state string
	}{
		{"incomplete messages", protocol.ProtocolAnthropicMessages, `data: {"type":"message_start","message":{"usage":{"input_tokens":7,"output_tokens":1}}}`, "failed", "partial"},
		{"responses marker without terminal", protocol.ProtocolOpenAIResponses, "data: {\"type\":\"response.created\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\ndata: [DONE]", "failed", "partial"},
		{"empty error", protocol.ProtocolOpenAIResponses, `data: {"type":"response.completed","response":{"error":{},"usage":{"input_tokens":7,"output_tokens":1}}}`, "success", "complete"},
		{"nested denial", protocol.ProtocolOpenAIResponses, `data: {"type":"response.completed","response":{"error":{"message":"denied"},"usage":{"input_tokens":7,"output_tokens":1}}}`, "failed", "complete"},
		{"status failed", protocol.ProtocolOpenAIResponses, `data: {"type":"response.completed","response":{"status":"failed","error":null,"usage":{"input_tokens":7,"output_tokens":1}}}`, "failed", "complete"},
		{"gemini wrapper", protocol.ProtocolGeminiGenerateContent, `data:{"response":{"error":{},"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":1}}}`, "success", "complete"},
		{"late error", protocol.ProtocolOpenAIChatCompletions, "data: {\"choices\":[{\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":1}}\n\nevent: error\ndata: {}", "failed", "complete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := systemUsageObserver{sse: true, wire: tc.wire}
			for i := range len(tc.data) {
				observer.consume([]byte(tc.data[i : i+1]))
			}
			observer.finish(io.EOF)
			row := &usage.UsageLog{SystemUsage: &usage.SystemUsage{HTTPStatus: 200, Outcome: "failed", UsageState: "missing"}}
			observer.apply(row, nil)
			require.Equal(t, tc.outcome, row.SystemUsage.Outcome)
			require.Equal(t, tc.state, row.SystemUsage.UsageState)
			require.Equal(t, 7, row.InputTokens)
			require.Equal(t, 1, row.OutputTokens)
		})
	}
}
