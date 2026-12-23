package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
)

// test_streams_test.go checks preview output and terminal evidence for the
// same upstream event sequences used in provider health checks.
type probeEvents []providercore.TestEvent

func (e *probeEvents) Begin(context.Context, bool) error { return nil }
func (e *probeEvents) Emit(_ context.Context, v providercore.TestEvent) error {
	*e = append(*e, v)
	return nil
}

func TestProbeStreamRequiresCompletion(t *testing.T) {
	s := TestStreamOutput{}
	for _, tc := range []struct {
		wire          protocol.ProtocolID
		body, content string
		ok            bool
	}{
		{protocol.ProtocolGeminiGenerateContent, `data: {"candidates":[{"content":{"parts":[{"text":"partial"}]}}]}`, "partial", false},
		{protocol.ProtocolGeminiGenerateContent, `data: {"response":{"error":{},"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}]}}`, "ok", true},
		{protocol.ProtocolGeminiGenerateContent, `data: {"candidates":[{"finishReason":"STOP"}],"error":{"message":"denied"}}`, "", false},
		{protocol.ProtocolAnthropicMessages, `data: {"type":"content_block_delta","delta":{"text":"partial"}}`, "partial", false},
		{protocol.ProtocolAnthropicMessages, "event: message_stop\ndata: {}", "", true},
		{protocol.ProtocolAnthropicMessages, "data: {}\n\n", "", false},
		{protocol.ProtocolOpenAIChatCompletions, `data: {"error":{},"choices":[{"finish_reason":"stop","delta":{"content":"ok"}}]}`, "ok", true},
		{protocol.ProtocolOpenAIChatCompletions, `data: {"choices":[{"delta":{"content":"partial"}}]}`, "partial", false},
		{protocol.ProtocolOpenAIResponses, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\ndata: {\"type\":\"response.incomplete\"}", "partial", false},
		{protocol.ProtocolOpenAIResponses, `data: {"type":"response.completed","response":{"error":{"message":"rejected"}}}`, "", false},
		{protocol.ProtocolOpenAIResponses, `data: {"type":"response.completed","response":{"error":{}}}`, "", true},
		{protocol.ProtocolGeminiGenerateContent, "data: " + `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]}}]}` + "\n\n", "", false},
		{protocol.ProtocolOpenAIResponses, "event: error\ndata: {}", "", false},
	} {
		t.Run(string(tc.wire), func(t *testing.T) {
			var events probeEvents
			run := NewTestRun(t.Context(), nil, &events)
			defer run.Cancel()
			err := s.Preview(run, strings.NewReader(tc.body), tc.wire)
			require.Equal(t, tc.ok, err == nil)
			var text string
			var completed, failed int
			for _, e := range events {
				switch e.Type {
				case "content":
					text += e.Text
				case "test_complete":
					completed++
				case "error":
					failed++
				}
			}
			require.Equal(t, tc.content, text)
			require.Equal(t, 1, completed+failed)
			require.Equal(t, tc.ok, completed == 1)
		})
	}
}
