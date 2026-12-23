package app

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// gateway_ws_rule_scenario_test.go exercises exhausted HTTP bridge errors
// through a real socket, including matching against the upstream platform.
func TestGatewayWSBridgeRuleScope(t *testing.T) {
	for _, tc := range []struct {
		name      string
		platforms []string
		status    websocket.StatusCode
		reason    string
	}{
		{"global", nil, websocket.StatusPolicyViolation, "mapped by rule"},
		{"actual provider", []string{"grok"}, websocket.StatusPolicyViolation, "mapped by rule"},
		{"client dialect", []string{"openai"}, websocket.StatusTryAgainLater, "upstream service temporarily unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"scripted upstream 503","type":"server_error","code":503}}`))
			}))
			defer up.Close()
			rule := &errorpolicy.ErrorPassthroughRule{Enabled: true, Platforms: tc.platforms, ErrorCodes: []int{503}, MatchMode: errorpolicy.MatchModeAll, ResponseCode: new(413), CustomMessage: new("mapped by rule")}
			lab := newProtocolLabRouter(t, labOptions{
				Providers:        []labProvider{makeLabProviderSpec(501, 0, up.URL, grokLabProviderSpecs()[0])},
				AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolResponsesWebSocket, protocol.ProtocolOpenAIResponses},
				ErrorRules:       []*errorpolicy.ErrorPassthroughRule{rule},
			})
			gw := httptest.NewServer(lab)
			defer gw.Close()
			c, cancel := dialStage5LabWS(t, gw)
			defer cancel()
			events, err := sendAndReadStage5WSTurn(t.Context(), c, []byte(`{"type":"response.create","model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"}]}`))
			_ = c.CloseNow()
			require.EqualValues(t, 1, calls.Load())
			require.Empty(t, events)
			require.Equal(t, tc.status, websocket.CloseStatus(err))
			require.ErrorContains(t, err, tc.reason)
			require.Empty(t, lab.UsageLogs())
		})
	}
}
