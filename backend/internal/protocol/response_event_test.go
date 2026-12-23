package protocol

import (
	"testing"

	"github.com/tidwall/gjson"
)

// response_event_test.go checks the protocol-level evidence used by both
// gateway execution and provider probes before any local output policy.
func TestInspectEvent(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		proto                         ProtocolID
		event, body                   string
		failed, incomplete, completed bool
	}{
		{"empty placeholder", ProtocolOpenAIResponses, "", `{"type":"response.completed","response":{"error":{}}}`, false, false, true},
		{"empty explicit failure", ProtocolOpenAIResponses, "", `{"type":"response.failed","response":{"error":null}}`, true, false, false},
		{"nested failure", ProtocolOpenAIResponses, "", `{"type":"response.completed","response":{"status":"failed","error":{"message":"denied"}}}`, true, false, false},
		{"incomplete", ProtocolOpenAIResponses, "", `{"type":"response.incomplete"}`, false, true, false},
		{"named SSE", ProtocolAnthropicMessages, "message_stop", `{}`, false, false, true},
		{"named failure", ProtocolAnthropicMessages, "error", `{"error":{}}`, true, false, false},
		{"tool error", ProtocolOpenAIChatCompletions, "", `{"choices":[{"finish_reason":"tool_calls","delta":{"tool_calls":[{"error":{"message":"invalid"}}]}}]}`, false, false, true},
		{"gemini wrapper", ProtocolGeminiGenerateContent, "", `{"error":{},"response":{"candidates":[{"finishReason":"STOP"}]}}`, false, false, true},
		{"error beats finish", ProtocolGeminiGenerateContent, "", `{"response":{"error":{"code":413},"candidates":[{"finishReason":"STOP"}]}}`, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := InspectEvent(tc.proto, tc.event, gjson.Parse(tc.body))
			if facts.Failed != tc.failed || facts.Incomplete != tc.incomplete || facts.Completed != tc.completed {
				t.Errorf("unexpected event facts %+v", facts)
			}
		})
	}
}
