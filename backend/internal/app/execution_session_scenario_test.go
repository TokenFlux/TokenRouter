package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// execution_session_scenario_test.go terminates the actual gateway transports
// at local HTTP and WebSocket peers.

type matrixDialer struct {
	local    string
	endpoint string
}

func (d matrixDialer) Dial(ctx context.Context, target string, headers http.Header, proxy string, _ *tlsfingerprint.Profile) (openai.WSClientConn, int, http.Header, error) {
	if !strings.Contains(target, d.endpoint) || proxy != "" || !strings.HasPrefix(d.local, "http://127.0.0.1:") {
		return nil, 0, nil, fmt.Errorf("unexpected session destination")
	}
	return openai.NewDefaultWSClientDialer().Dial(ctx, "ws"+strings.TrimPrefix(d.local, "http")+d.endpoint, headers, "", nil)
}

func (r executionRoute) executeSocket(t *testing.T) { r.socketExchange(t, "success") }

// socketExchange checks live delivery, closure and per-turn observation.
func (r executionRoute) socketExchange(t *testing.T, scenario string) {
	reject := scenario != "success"
	paired := scenario == "pooled" || scenario == "per_session"
	var rules []*errorpolicy.ErrorPassthroughRule
	if paired || scenario == "rewrite" {
		rules = []*errorpolicy.ErrorPassthroughRule{{Enabled: true, Platforms: []string{r.platform}, ErrorCodes: []int{413, 422}, MatchMode: errorpolicy.MatchModeAny, ResponseCode: new(429), CustomMessage: new("Retry later"), SkipMonitoring: true}}
	}
	var snapshots []gatewayhttp.OpsStreamError
	rt := r.Operation == capability.RealtimeVoice
	native := r.UpstreamProtocol != protocol.ProtocolOpenAIResponses
	endpoint, model := "/v1/responses", "gpt-5.4"
	if r.platform == capability.PlatformGrok {
		model = "grok-4.5"
	}
	if rt {
		endpoint, model = "/v1/realtime", "grok-voice-latest"
	}
	completed := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_matrix","object":"response","status":"completed","model":%q,"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"matrix-proof"}]}],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}}`, model)
	if reject {
		completed = `{"type":"error","status":413,"error":{"type":"invalid_request_error","code":"rate_limit_exceeded","status_code":413,"message":"Request body too large. projects/private-fixture"},"message":"projects/private-fixture"}`
	}
	if paired {
		completed = `{"type":"response.failed","response":{"id":"resp_a","status":"failed","error":{"type":"invalid_request_error","status_code":422,"message":"first"}}}`
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !matrixCredential(req, r.mode) {
			t.Error("upstream socket missing auth")
		}
		if !native {
			calls.Add(1)
			if req.Method != http.MethodPost || !strings.Contains(req.URL.Path, "/responses") {
				t.Errorf("unexpected bridge path %s", req.URL.Path)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+completed+"\n\n")
			return
		}
		peer, err := websocket.Accept(w, req, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = peer.CloseNow() }()
		ctx, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		defer cancel()
		_, body, err := peer.Read(ctx)
		if err != nil {
			if scenario != "pooled" {
				t.Error(err)
			}
			return // idle prewarmed connections carry no turn
		}
		calls.Add(1)
		if !bytes.Contains(body, []byte("matrix-ping")) {
			t.Error("missing request marker")
		}
		if err := peer.Write(ctx, websocket.MessageText, []byte(completed)); err != nil {
			t.Error(err)
			return
		}
		if paired {
			if _, _, err := peer.Read(ctx); err != nil {
				t.Error(err)
				return
			}
			calls.Add(1)
			if err := peer.Write(ctx, websocket.MessageText, []byte(`{"type":"response.failed","response":{"id":"resp_b","status":"failed","error":{"code":"context_length_exceeded","status_code":400,"message":"maximum context length exceeded"}}}`)); err != nil {
				t.Error(err)
			}
		}
	}))
	defer server.Close()
	p := labProvider{ID: 701, Platform: r.platform, Type: r.kind, BaseURL: server.URL, Model: model, EnabledProtocols: []protocol.ProtocolID{r.UpstreamProtocol}, Extra: map[string]any{}}
	if native {
		p.Extra["responses_ws_connection_mode"] = "per_session"
		if paired {
			p.Extra["responses_ws_connection_mode"] = scenario
		}
	}
	if r.platform == capability.PlatformGrok {
		p.BaseURL = "https://api.x.ai"
	}
	lab := newProtocolLabRouter(t, labOptions{ErrorRules: rules, StreamFailures: func(events []gatewayhttp.OpsStreamError) { snapshots = events }, LocalTarget: server.URL, SocketDialer: matrixDialer{server.URL, strings.TrimPrefix(endpoint, "/v1")}, Providers: []labProvider{withMatrixAuth(t, p, r.mode)}, AllowedProtocols: []protocol.ProtocolID{r.ClientProtocol}})
	finished := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(finished)
		lab.ServeHTTP(w, req)
	}))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(gw.URL, "http")+endpoint, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + lab.APIKey}}})
	if err != nil && resp != nil {
		t.Log(resp.Status)
	}
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
	if reject {
		frame := fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"role":"user","content":"matrix-ping"}]}`, model)
		if rt {
			frame = `{"type":"conversation.item.create","id":"matrix-ping"}`
		}
		require.NoError(t, client.Write(ctx, websocket.MessageText, []byte(frame)))
		_, body, readErr := client.Read(ctx)
		if !native && r.platform == capability.PlatformOpenAI {
			// An exhausted first-turn HTTP bridge closes without replaying the request.
			require.Error(t, readErr)
			require.NotContains(t, readErr.Error(), "private-fixture")
			if scenario == "rewrite" {
				require.Equal(t, websocket.StatusTryAgainLater, websocket.CloseStatus(readErr))
				require.ErrorContains(t, readErr, "Retry later")
			} else {
				require.Equal(t, websocket.StatusPolicyViolation, websocket.CloseStatus(readErr))
				require.ErrorContains(t, readErr, "Request payload is too large")
			}
		} else {
			require.NoError(t, readErr)
			require.NotContains(t, string(body), "private-fixture")
			require.NotContains(t, string(body), "rate_limit_exceeded")
			if len(rules) > 0 {
				require.Contains(t, string(body), "Retry later")
				require.Contains(t, string(body), "rate_limit_error")
			} else {
				require.Contains(t, string(body), "Request payload is too large")
				require.Contains(t, string(body), "invalid_request_error")
				require.NotContains(t, string(body), "rate_limit_error")
			}
		}
		if paired {
			require.NoError(t, client.Write(ctx, websocket.MessageText, []byte(frame)))
			_, next, readErr := client.Read(ctx)
			require.NoError(t, readErr)
			require.Equal(t, "context_length_exceeded", gjson.GetBytes(next, "response.error.code").String(), string(next))
		}
		// Wait for the end of the upstream turn, even when the client
		// received the error before the relay published its completion.
		_ = client.CloseNow()
		select {
		case <-finished:
		case <-ctx.Done():
			t.Fatal("session failed to release after client close")
		}
		if paired {
			require.EqualValues(t, 2, calls.Load())
			require.Len(t, snapshots, 2)
			require.Equal(t, 1, snapshots[0].Turn)
			require.True(t, snapshots[0].SkipMonitoring)
			require.Equal(t, 429, snapshots[0].IntendedStatus)
			require.Equal(t, 2, snapshots[1].Turn)
			require.False(t, snapshots[1].SkipMonitoring)
			require.False(t, snapshots[1].SkipSLA)
			require.Equal(t, 400, snapshots[1].IntendedStatus)
		} else {
			require.EqualValues(t, 1, calls.Load())
			require.Len(t, snapshots, 1)
			require.Equal(t, 1, snapshots[0].Turn)
			require.Equal(t, len(rules) > 0, snapshots[0].SkipMonitoring)
		}
		require.Empty(t, lab.UsageLogs())
		return
	}
	if rt {
		require.NoError(t, client.Write(ctx, websocket.MessageText, []byte(`{"type":"conversation.item.create","id":"matrix-ping"}`)))
		_, body, err := client.Read(ctx)
		require.NoError(t, err)
		require.Contains(t, string(body), "matrix-proof")
		require.Empty(t, lab.UsageLogs())
	} else {
		frame := fmt.Sprintf(`{"type":"response.create","model":%q,"input":[{"role":"user","content":"matrix-ping"}]}`, model)
		events, err := sendAndReadStage5WSTurn(ctx, client, []byte(frame))
		require.NoError(t, err, "%s", events)
		require.Equal(t, "resp_matrix", extractStage5WSCompletedID(events), "%s", events)
		require.Eventually(t, func() bool { return len(lab.UsageLogs()) == 1 }, 2*time.Second, time.Millisecond*10)
		require.Equal(t, 7, lab.UsageLogs()[0].InputTokens)
		require.Equal(t, 3, lab.UsageLogs()[0].OutputTokens)
		// A pure transport switch must not fabricate a semantic conversion.
		require.Nil(t, lab.UsageLogs()[0].ProtocolConversion)
	}
	require.EqualValues(t, 1, calls.Load())
}
