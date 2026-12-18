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

	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// execution_session_scenario_test.go terminates the actual gateway transports
// at local HTTP and WebSocket peers. Live captures the observer handoff after
// the session and lease have been durably associated by the creation path.

type matrixDialer struct {
	local    string
	endpoint string
}

type matrixLive struct {
	session.LiveCallStore
	scheduler.LiveConcurrencyCache
	saved     *session.LiveCallRecord
	lease     string
	scheduled bool
}

func (d matrixDialer) Dial(ctx context.Context, target string, headers http.Header, proxy string, _ *tlsfingerprint.Profile) (openai.WSClientConn, int, http.Header, error) {
	if !strings.Contains(target, d.endpoint) || proxy != "" || !strings.HasPrefix(d.local, "http://127.0.0.1:") {
		return nil, 0, nil, fmt.Errorf("unexpected session destination")
	}
	return openai.NewDefaultWSClientDialer().Dial(ctx, "ws"+strings.TrimPrefix(d.local, "http")+d.endpoint, headers, "", nil)
}

func (r executionRoute) executeSocket(t *testing.T) {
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
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if !matrixCredential(req, r.mode) {
			t.Error("upstream socket missing auth")
		}
		if !native {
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
			t.Error(err)
			return
		}
		if !bytes.Contains(body, []byte("matrix-ping")) {
			t.Error("missing request marker")
		}
		if err := peer.Write(ctx, websocket.MessageText, []byte(completed)); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	p := labProvider{ID: 701, Platform: r.platform, Type: r.kind, BaseURL: server.URL, Model: model, EnabledProtocols: []protocol.ProtocolID{r.UpstreamProtocol}, Extra: map[string]any{}}
	if native {
		p.Extra["responses_ws_connection_mode"] = "per_session"
	}
	if r.platform == capability.PlatformGrok {
		p.BaseURL = "https://api.x.ai"
	}
	lab := newProtocolLabRouter(t, labOptions{LocalTarget: server.URL, SocketDialer: matrixDialer{server.URL, strings.TrimPrefix(endpoint, "/v1")}, Providers: []labProvider{withMatrixAuth(t, p, r.mode)}, AllowedProtocols: []protocol.ProtocolID{r.ClientProtocol}})
	gw := httptest.NewServer(lab)
	defer gw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	client, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(gw.URL, "http")+endpoint, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + lab.APIKey}}})
	if err != nil && resp != nil {
		t.Log(resp.Status)
	}
	require.NoError(t, err)
	defer func() { _ = client.CloseNow() }()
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
	}
	require.EqualValues(t, 1, calls.Load())
}

func (r executionRoute) executeLive(t *testing.T) {
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("Authorization") == "" || req.Header.Get(openai.LiveAttestationHeader) != "fixture" {
			t.Error("missing live credentials")
		}
		w.Header().Set("Location", "/calls/rtc_matrix")
		w.Header().Set("Content-Type", "application/sdp")
		_, _ = io.WriteString(w, "v=0\r\ns=matrix-proof\r\n")
	}))
	defer up.Close()
	state := &matrixLive{}
	lab := newProtocolLabRouter(t, labOptions{Live: state, LocalTarget: up.URL, AllowedProtocols: []protocol.ProtocolID{r.ClientProtocol}, Providers: []labProvider{{ID: 701, Platform: r.platform, Type: r.kind, BaseURL: up.URL, Model: "gpt-live", EnabledProtocols: []protocol.ProtocolID{r.UpstreamProtocol}}}})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/live", strings.NewReader(`{"sdp":"v=0","session":{"model":"gpt-live"}}`))
	req.Header.Set("Authorization", "Bearer "+lab.APIKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	lab.ServeHTTP(rec, req)
	require.Equal(t, 200, rec.Code, rec.Body.String())
	require.EqualValues(t, 1, calls.Load())
	require.Contains(t, rec.Body.String(), "matrix-proof")
	require.Contains(t, rec.Header().Get("Location"), "rtc_matrix")
	require.NotNil(t, state.saved)
	require.NotEmpty(t, state.lease)
	require.Equal(t, state.lease, state.saved.LeaseID)
	require.True(t, state.scheduled)
	require.Empty(t, lab.UsageLogs())
}

func (*matrixLive) Check(context.Context) error              { return nil }
func (*matrixLive) Generate(context.Context) (string, error) { return "fixture", nil }
func (m *matrixLive) AcquireLiveLease(_ context.Context, _ int64, _ int, _ int64, _ int, _ int64, id string, _ bool) (bool, error) {
	m.lease = id
	return true, nil
}

func (m *matrixLive) ReleaseLiveLease(context.Context, int64, int64, int64, string) error {
	m.lease = ""
	return nil
}

func (m *matrixLive) SaveLiveCall(_ context.Context, record *session.LiveCallRecord, _ time.Duration) error {
	m.saved = record
	return nil
}

func (m *matrixLive) schedule(string, func()) bool {
	m.scheduled = m.saved != nil
	return true
}
