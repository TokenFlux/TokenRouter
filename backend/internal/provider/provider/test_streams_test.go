package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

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
		name, body, content string
		ok                  bool
	}{
		{"gemini", `data: {"candidates":[{"content":{"parts":[{"text":"partial"}]}}]}`, "partial", false},
		{"gemini", `data: {"response":{"error":{},"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"ok"}]}}]}}`, "ok", true},
		{"gemini", `data: {"candidates":[{"finishReason":"STOP"}],"error":{"message":"denied"}}`, "", false},
		{"messages", `data: {"type":"content_block_delta","delta":{"text":"partial"}}`, "partial", false},
		{"messages", "event: message_stop\ndata: {}", "", true},
		{"messages", "data: {}\n\n", "", false},
		{"chat", `data: {"error":{},"choices":[{"finish_reason":"stop","delta":{"content":"ok"}}]}`, "ok", true},
		{"chat", `data: {"choices":[{"delta":{"content":"partial"}}]}`, "partial", false},
		{"responses", "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\ndata: {\"type\":\"response.incomplete\"}", "partial", false},
		{"responses", `data: {"type":"response.completed","response":{"error":{"message":"rejected"}}}`, "", false},
		{"responses", `data: {"type":"response.completed","response":{"error":{}}}`, "", true},
		{"gemini", "data: " + `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"QUJD"}}]}}]}` + "\n\n", "", false},
		{"responses", "event: error\ndata: {}", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events probeEvents
			run := NewTestRun(t.Context(), nil, &events)
			defer run.Cancel()
			read := s.Gemini
			switch tc.name {
			case "messages":
				read = s.Anthropic
			case "chat":
				read = s.ChatCompletions
			case "responses":
				read = s.Responses
			}
			err := read(run, strings.NewReader(tc.body))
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
