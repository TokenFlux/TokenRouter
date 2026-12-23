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
				observer.consume([]byte("discarded suffix\n\n"))
			} else {
				observer.consume([]byte("data: {broken"))
				observer.consume([]byte("}\n\n"))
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

// TestSystemUsageMultilineFrames sends equivalent complete events through both
// consumers. Every byte boundary must preserve the event name, final usage
// and the optional last frame without an empty line or final newline.
func TestSystemUsageMultilineFrames(t *testing.T) {
	const receipt = `"response":{"usage":{"input_tokens":7,"output_tokens":1}}}`
	for _, tc := range []struct {
		name, wire, outcome string
	}{
		{"single", "data: {\"type\":\"response.completed\", " + receipt + "\n\n", "success"},
		{"multiline", "data: {\"type\":\"response.completed\",\ndata: " + receipt + "\n\n", "success"},
		{"label after data", "\ufeffdata: {\r\n: comment\r\ndata: " + receipt + "\r\nevent: response.completed\r\n\r\n", "success"},
		{"tail", "event: response.completed\ndata: {\ndata: " + receipt, "success"},
		{"named error", "data: {\ndata: " + receipt + "\nevent: error\n\n", "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events probeEvents
			run := NewTestRun(t.Context(), nil, &events)
			defer run.Cancel()
			err := (TestStreamOutput{}).Preview(run, strings.NewReader(tc.wire), protocol.ProtocolOpenAIResponses)
			require.Equal(t, tc.outcome == "success", err == nil)
			require.Len(t, events, 1)
			require.Equal(t, tc.outcome == "success", events[0].Success)
			body := []byte(tc.wire)
			for split := 0; split <= len(body); split++ {
				observer := systemUsageObserver{wire: protocol.ProtocolOpenAIResponses, sse: true}
				observer.consume(body[:split])
				observer.consume(body[split:])
				observer.finish(io.EOF)
				row := &usage.UsageLog{SystemUsage: &usage.SystemUsage{HTTPStatus: 200, Outcome: "failed", UsageState: "missing"}}
				observer.apply(row, nil)
				require.Equal(t, tc.outcome, row.SystemUsage.Outcome, "split=%d", split)
				require.Equal(t, "complete", row.SystemUsage.UsageState, "split=%d", split)
				require.Equal(t, 7, row.InputTokens)
				require.Equal(t, 1, row.OutputTokens)
				require.Nil(t, observer.decoder)
			}
		})
	}
}

// TestSystemUsageFrameIntegrity prevents a malformed or oversized frame from
// injecting independent usage through a syntactically valid suffix. A later
// complete frame can still supply partial accounting evidence.
func TestSystemUsageFrameIntegrity(t *testing.T) {
	const usageFrame = "data: {\"type\":\"response.completed\",\ndata: \"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\n"
	for _, oversized := range []bool{false, true} {
		o := systemUsageObserver{wire: protocol.ProtocolOpenAIResponses, sse: true}
		if oversized {
			// Neither physical line exceeds the frame budget by itself.
			line := []byte(":" + strings.Repeat("x", systemUsageFrameLimit/2) + "\n")
			o.consume(line)
			o.consume(line)
		} else {
			o.consume([]byte("data: {bad}\n"))
		}
		o.consume([]byte(usageFrame))
		require.False(t, o.seenUsage)
		require.False(t, o.terminal)
		require.True(t, o.truncated)
		o.consume([]byte(usageFrame))
		o.finish(io.EOF)
		row := &usage.UsageLog{SystemUsage: &usage.SystemUsage{HTTPStatus: 200, Outcome: "failed", UsageState: "missing"}}
		o.apply(row, nil)
		require.Equal(t, "failed", row.SystemUsage.Outcome)
		require.Equal(t, "partial", row.SystemUsage.UsageState)
		require.Equal(t, 7, row.InputTokens)
		require.Equal(t, 1, row.OutputTokens)
	}
}

// TestSystemUsageInterruptedTail retains valid costs even when the terminal
// frame arrived together with a transport error. Partial JSON cannot replace it.
func TestSystemUsageInterruptedTail(t *testing.T) {
	const frame = "data: {\"type\":\"response.completed\",\ndata: \"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}"
	for _, valid := range []bool{false, true} {
		data := []byte(frame)
		if !valid {
			data = data[:len(data)-1]
		}
		o := systemUsageObserver{wire: protocol.ProtocolOpenAIResponses, sse: true}
		for i := range data {
			o.consume(data[i : i+1])
		}
		o.finish(io.ErrUnexpectedEOF)
		row := &usage.UsageLog{SystemUsage: &usage.SystemUsage{HTTPStatus: 200, Outcome: "failed", UsageState: "missing"}}
		o.apply(row, nil)
		require.Equal(t, "failed", row.SystemUsage.Outcome)
		if valid {
			require.Equal(t, "partial", row.SystemUsage.UsageState)
			require.Equal(t, 7, row.InputTokens)
			require.Equal(t, 1, row.OutputTokens)
		} else {
			require.Equal(t, "missing", row.SystemUsage.UsageState)
		}
	}
}
