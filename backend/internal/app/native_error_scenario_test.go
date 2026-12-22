package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
)

// TestProtocolLabGatewayNativeRejections exercises the gateway's native
// readers with actual HTTP 200 response headers and explicit failure evidence.
func TestProtocolLabGatewayNativeRejections(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		stream       bool
		body         string
	}{
		{"chat_json_when_streaming", "openai_chat", true, `{"error":{"type":"invalid_request_error","status_code":413,"message":"too large"}}`},
		{"messages_json_when_streaming", "anthropic", true, `{"type":"error","error":{"type":"request_too_large","message":"too large"}}`},
		{"messages_sse_when_buffered", "anthropic", false, "event: error\ndata: " + `{"type":"error","error":{"type":"request_too_large","message":"too large"}}` + "\n\n"},
		{"responses_json_when_streaming", "openai", true, `{"id":"resp_1","object":"response","status":"failed","error":{"status_code":413,"type":"invalid_request_error","message":"too large"}}`},
		{"gemini_json_when_streaming", "gemini", true, `{"error":{"code":413,"message":"too large","status":"RESOURCE_EXHAUSTED"}}`},
		{"chat_json", "openai_chat", false, `{"error":{"type":"invalid_request_error","status_code":413,"message":"too large"}}`},
		{"chat_sse", "openai_chat", true, "data: " + `{"error":{"type":"invalid_request_error","status_code":413,"message":"too large"}}` + "\n\n"},
		{"messages_json", "anthropic", false, `{"type":"error","error":{"type":"request_too_large","message":"too large"}}`},
		{"messages_sse", "anthropic", true, "event: error\ndata: " + `{"type":"error","error":{"type":"request_too_large","message":"too large"}}` + "\n\n"},
		{"responses_json", "openai", false, `{"id":"resp_1","object":"response","status":"failed","error":{"status_code":413,"type":"invalid_request_error","message":"too large"}}`},
		{"responses_buffered", "openai", false, "data: " + `{"type":"response.failed","response":{"status":"failed","error":{"status_code":413,"code":"context_length_exceeded","message":"maximum context length exceeded"}}}` + "\n\n"},
		{"responses_bare", "openai", false, "data: " + `{"type":"error","status_code":413,"error":{"type":"invalid_request_error","message":"too large"}}` + "\n\n"},
		{"responses_stream", "openai", true, "data: " + `{"type":"response.failed","response":{"status":"failed","error":{"status_code":413,"type":"invalid_request_error","message":"too large"}}}` + "\n\n"},
		{"gemini_json", "gemini", false, `{"error":{"code":413,"message":"too large","status":"RESOURCE_EXHAUSTED"}}`},
	} {
		spec := findLabProviderKind(tc.target)
		row := conversionRouteEntry{ClientProtocol: spec.upstreamProtocol, Platform: spec.platform, ProviderType: spec.providerType, UpstreamProtocol: spec.upstreamProtocol}
		t.Run(tc.name, func(t *testing.T) { checkGatewayError(t, row, tc.stream, 200, tc.body, nil, 413) })
		t.Run(tc.name+"_override", func(t *testing.T) {
			rule := &errorpolicy.ErrorPassthroughRule{Enabled: true, MatchMode: errorpolicy.MatchModeAll, ErrorCodes: []int{413}, ResponseCode: new(429), CustomMessage: new("Mapped for this client")}
			checkGatewayError(t, row, tc.stream, 200, tc.body, []*errorpolicy.ErrorPassthroughRule{rule}, 429)
		})
	}
}

// assertUnbilledRejection checks the actual selected provider and both
// settlement stores, including commands that would have charged zero.
func assertUnbilledRejection(t *testing.T, lab *protocolLabRouter) {
	t.Helper()
	rec, ok := lab.ProviderRecord(701)
	require.True(t, ok)
	require.True(t, rec.Schedulable, rec.Status)
	require.Zero(t, lab.FeedbackSnapshot(701).ErrorRate)
	lab.settlements.mu.Lock()
	defer lab.settlements.mu.Unlock()
	require.Empty(t, lab.settlements.commands)
}

// TestProtocolLabGatewayMessageStatus prevents the native event path from
// attributing ordinary input failures to provider credentials.
func TestProtocolLabGatewayMessageStatus(t *testing.T) {
	spec := findLabProviderKind("anthropic")
	row := conversionRouteEntry{ClientProtocol: spec.upstreamProtocol, Platform: spec.platform, ProviderType: spec.providerType, UpstreamProtocol: spec.upstreamProtocol}
	for _, tc := range []struct {
		kind string
		want int
	}{
		{"invalid_request_error", 400}, {"not_found_error", 404}, {"rate_limit_error", 429},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			checkGatewayError(t, row, true, 200, "event: error\ndata: "+`{"type":"error","error":{"type":"`+tc.kind+`","message":"request rejected"}}`+"\n\n", nil, tc.want)
		})
	}
}

// TestProtocolLabGatewayResponseHeartbeat holds the upstream until the
// client has seen committed SSE headers. A failure must finish the same
// response with exactly one event, including on API-key passthrough.
func TestProtocolLabGatewayResponseHeartbeat(t *testing.T) {
	for _, mode := range []string{"managed", "passthrough"} {
		t.Run(mode, func(t *testing.T) {
			release := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"status_code":413,"type":"invalid_request_error","message":"too large"}}}`+"\n\n")
			}))
			defer up.Close()
			spec := makeLabProviderSpec(701, 0, up.URL, findLabProviderKind("openai"))
			spec.Extra = map[string]any{"openai_passthrough": mode == "passthrough"}
			lab := newProtocolLabRouter(t, labOptions{Providers: []labProvider{spec}, LocalTarget: up.URL, KeepaliveInterval: 10 * time.Millisecond})
			gw := httptest.NewServer(lab)
			defer gw.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gw.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-5","input":"hello","stream":true}`))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			gw.Client().Timeout = 8 * time.Second
			resp, err := gw.Client().Do(req)
			close(release)
			require.NoError(t, err)
			raw, err := io.ReadAll(resp.Body)
			require.NoError(t, resp.Body.Close())
			require.NoError(t, err)
			require.Equal(t, 200, resp.StatusCode)
			require.Contains(t, string(raw), "keepalive")
			require.Equal(t, 1, strings.Count(string(raw), "event: response.failed"), string(raw))
			require.Contains(t, string(raw), `"code":"invalid_request"`)
			require.NotContains(t, string(raw), `"rate_limit_error"`)
			assertUnbilledRejection(t, lab)
		})
	}
}
