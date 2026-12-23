package app

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
)

// gateway_ws_receipt_scenario_test.go exercises settlement through the production
// Responses WebSocket entry with a scripted Grok HTTP bridge.

// TestGatewayWSBridgeInterruptedUsage keeps the reader result and connection
// outcome independent. All three endings follow delivered text and measured work.
func TestGatewayWSBridgeInterruptedUsage(t *testing.T) {
	for _, end := range []string{"response.completed", "response.incomplete", "eof"} {
		t.Run(end, func(t *testing.T) {
			spec := grokLabProviderSpecs()[0]
			data := `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_usage","object":"response","status":"in_progress","model":"grok-4.5","output":[]}}

data: {"type":"response.output_text.delta","sequence_number":1,"delta":"visible"}

data: {"type":"response.in_progress","sequence_number":2,"response":{"id":"resp_usage","object":"response","status":"in_progress","model":"grok-4.5","usage":{"input_tokens":15,"output_tokens":8,"total_tokens":23}}}

`
			if end != "eof" {
				data += fmt.Sprintf(`data: {"type":%q,"sequence_number":3,"response":{"id":"resp_usage","object":"response","status":%q,"model":"grok-4.5","output":[]}}`+"\n\n", end, strings.TrimPrefix(end, "response."))
			}
			mock := mockupstream.NewWithConfig(mockupstream.Config{Script: testkit.Script{Name: "ws_usage", Default: testkit.Reply{Raw: data}}, Validation: spec.validation})
			up := httptest.NewServer(mock)
			defer up.Close()
			lab := newProtocolLabRouter(t, labOptions{Providers: []labProvider{makeLabProviderSpec(501, 0, up.URL, spec)}, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolResponsesWebSocket, protocol.ProtocolOpenAIResponses}})
			gw := httptest.NewServer(lab)
			defer gw.Close()
			c, cancel := dialStage5LabWS(t, gw)
			defer cancel()
			events, err := sendAndReadStage5WSTurn(t.Context(), c, []byte(`{"type":"response.create","model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"}]}`))
			_ = c.CloseNow()
			if end == "eof" {
				require.Equal(t, websocket.StatusInternalError, websocket.CloseStatus(err))
				require.Len(t, events, 3)
			} else {
				require.NoError(t, err)
				require.Len(t, events, 4)
			}
			require.Contains(t, string(events[1]), "visible")
			require.Len(t, mock.Requests(), 1)
			require.Eventually(t, func() bool { return len(lab.UsageLogs()) == 1 }, time.Second, 10*time.Millisecond)
			logs := lab.UsageLogs()
			require.Len(t, logs, 1)
			require.EqualValues(t, 15, logs[0].InputTokens)
			require.EqualValues(t, 8, logs[0].OutputTokens)
			lab.settlements.mu.Lock()
			defer lab.settlements.mu.Unlock()
			require.Len(t, lab.settlements.commands, 1)
		})
	}
}
