package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// gateway_error_mapping_scenario_test.go checks the actual HTTP status, envelope
// and dispatch count across gateway routes, provider policy and protocol output.
// Rejections originate on loopback, before the first client event.

// TestProtocolLabGatewayErrorMapping checks both buffered and streaming clients.
func TestProtocolLabGatewayErrorMapping(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden/routes.txt")
	require.NoError(t, err)
	rows, _, err := parseConversionRoutesGolden(string(raw))
	require.NoError(t, err)
	gemini, err := os.ReadFile("../protocol/testkit/testdata/wire/gemini_generate_content/error/request_too_large.json")
	require.NoError(t, err)
	for _, status := range []int{413, 400, 415, 422, 429} {
		for _, row := range rows {
			t.Run(fmt.Sprintf("%d/%s/%s/%s/%s", status, row.Platform, row.ProviderType, row.UpstreamProtocol, row.ClientProtocol), func(t *testing.T) {
				msg := http.StatusText(status)
				body := formatUpstreamJSONError(row.UpstreamProtocol, status, msg)
				if row.UpstreamProtocol == protocol.ProtocolQoderChat {
					body = fmt.Sprintf(`{"code":"BadRequest","message":%q}`, msg)
				}
				if status == 413 {
					switch row.UpstreamProtocol {
					case protocol.ProtocolGeminiGenerateContent:
						body = string(gemini)
					case protocol.ProtocolAnthropicMessages:
						body = `{"type":"error","error":{"type":"request_too_large","message":"Request body too large"}}`
					}
				}
				for _, stream := range []bool{true, false} {
					t.Run(fmt.Sprintf("stream_%t", stream), func(t *testing.T) {
						checkGatewayError(t, row, stream, status, body, nil, status)
					})
				}
			})
		}
	}
}

// checkGatewayError exercises a real router with one isolated upstream route.
func checkGatewayError(t *testing.T, row conversionRouteEntry, stream bool, status int, body string, rules []*errorpolicy.ErrorPassthroughRule, want int) {
	t.Helper()
	checkGatewayErrorMode(t, row, "", stream, status, body, rules, want)
}

// checkGatewayErrorMode also supports PAT and Agent Identity routes.
func checkGatewayErrorMode(t *testing.T, row conversionRouteEntry, mode string, stream bool, status int, body string, rules []*errorpolicy.ErrorPassthroughRule, want int) {
	t.Helper()
	client := stage7ClientSpecForProtocol(row.ClientProtocol)
	req := stage7SampleClientStreamRequest(row.ClientProtocol, client.defaultModel, "ping")
	if !stream {
		if row.ClientProtocol == protocol.ProtocolGeminiGenerateContent {
			client.path = "/v1beta/models/" + client.defaultModel + ":generateContent"
		} else {
			req = bytes.ReplaceAll(req, []byte(`"stream":true`), []byte(`"stream":false`))
		}
	}
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		ct := "application/json"
		if strings.HasPrefix(body, "event:") || strings.HasPrefix(body, "data:") {
			ct = "text/event-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer up.Close()
	spec := makeLabProviderSpec(701, 0, up.URL, stage7ProviderSpecForRouteRow(row))
	if row.Platform == capability.PlatformQoder {
		spec = makeStage6QoderProviderSpec(701, 0, up.URL, stage6QoderLabProviderSpec())
	} else {
		spec = withMatrixAuth(t, spec, mode)
	}
	lab := newProtocolLabRouter(t, labOptions{LocalTarget: up.URL, Providers: []labProvider{spec}, ErrorRules: rules})
	gw := httptest.NewServer(lab)
	defer gw.Close()
	got, _, payload := sendLabClientRequest(t, gw, client, req)
	if status == 200 && want < 500 && (want != 429 || len(rules) > 0) {
		assertUnbilledRejection(t, lab)
	}
	if status == 503 {
		// A single unavailable target may be reopened once under its original budget.
		require.Contains(t, []int32{1, 2}, calls.Load())
	} else {
		require.Equal(t, int32(1), calls.Load(), string(payload))
	}
	if len(rules) > 0 {
		require.Contains(t, string(payload), "Mapped for this client")
	}
	require.Empty(t, lab.UsageLogs())
	require.Equal(t, want, got, string(payload))
	require.True(t, json.Valid(payload), string(payload))
	if row.ClientProtocol == protocol.ProtocolGeminiGenerateContent {
		require.Equal(t, int64(want), gjson.GetBytes(payload, "error.code").Int(), string(payload))
		return
	}
	field := "error.type"
	if row.ClientProtocol == protocol.ProtocolOpenAIResponses && !gjson.GetBytes(payload, field).Exists() {
		field = "error.code"
	}
	typ := "invalid_request_error"
	switch want {
	case 429:
		typ = "rate_limit_error"
	case 404:
		typ = "not_found_error"
	case 451:
		typ = "permission_error"
	case 502:
		typ = "upstream_error"
	}
	if row.ClientProtocol == protocol.ProtocolAnthropicMessages && want == 413 {
		typ = "request_too_large"
	}
	require.Equal(t, typ, gjson.GetBytes(payload, field).String(), string(payload))
}

// TestProtocolLabGatewayErrorVariants distinguishes supplier availability,
// missing resources and payload rejection under the same numeric status.
func TestProtocolLabGatewayErrorVariants(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden/routes.txt")
	require.NoError(t, err)
	rows, _, err := parseConversionRoutesGolden(string(raw))
	require.NoError(t, err)
	for _, row := range rows {
		t.Run(fmt.Sprintf("%s/%s/%s/%s", row.Platform, row.ProviderType, row.UpstreamProtocol, row.ClientProtocol), func(t *testing.T) {
			t.Parallel()
			modelStatus := 502
			if row.UpstreamProtocol == protocol.ProtocolGeminiGenerateContent || row.Platform == capability.PlatformQoder {
				modelStatus = 404
			}
			for _, tc := range []struct {
				name   string
				status int
				body   string
				want   int
			}{
				{"resource", 404, `{"error":{"message":"File does not exist","code":"resource_not_found"}}`, 404},
				{"model", 404, formatUpstreamJSONError(row.UpstreamProtocol, 404, "Model not found"), modelStatus},
				{"size", 413, `{"error":{"message":"Request body too large"}}`, 413},
				{"context", 413, `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"maximum context length exceeded"}}`, 413},
				{"policy", 451, `{"error":{"message":"Denied by policy","type":"invalid_request_error"}}`, 451},
				{"unavailable", 503, formatUpstreamJSONError(row.UpstreamProtocol, 503, "Service unavailable"), 502},
			} {
				t.Run(tc.name, func(t *testing.T) { checkGatewayError(t, row, true, tc.status, tc.body, nil, tc.want) })
			}
		})
	}
}

// TestProtocolLabGatewayRuleMapping exercises direct and exhausted failures
// through the same public routes. Changing display status cannot add attempts.
func TestProtocolLabGatewayRuleMapping(t *testing.T) {
	raw, err := os.ReadFile("testdata/golden/routes.txt")
	require.NoError(t, err)
	rows, _, err := parseConversionRoutesGolden(string(raw))
	require.NoError(t, err)
	msg := "Mapped for this client"
	for _, row := range rows {
		t.Run(fmt.Sprintf("%s/%s/%s/%s", row.Platform, row.ProviderType, row.UpstreamProtocol, row.ClientProtocol), func(t *testing.T) {
			rule := &errorpolicy.ErrorPassthroughRule{Enabled: true, Platforms: []string{row.Platform}, ErrorCodes: []int{413}, MatchMode: errorpolicy.MatchModeAll, ResponseCode: new(429), CustomMessage: &msg}
			checkGatewayError(t, row, true, 413, `{"error":{"message":"Too large"}}`, []*errorpolicy.ErrorPassthroughRule{rule}, 429)
		})
	}
}

// executeRejection drives the same matrix entry with actual upstream failure
// evidence. The status override distinguishes a delivered rejection from a
// locally rejected request or a silently committed empty response.
func (r executionRoute) executeRejection(t *testing.T) {
	t.Helper()
	if r.Operation == capability.ResponsesSession || r.Operation == capability.RealtimeVoice {
		for _, scenario := range []string{"reject", "rewrite"} {
			t.Run(scenario, func(t *testing.T) { r.socketExchange(t, scenario) })
		}
		if r.Operation == capability.ResponsesSession && r.UpstreamProtocol == r.ClientProtocol && r.kind == capability.ProviderTypeAPIKey {
			for _, mode := range []string{"per_session", "pooled"} {
				t.Run(mode, func(t *testing.T) { r.socketExchange(t, mode) })
			}
		}
		return
	}
	t.Run("413", func(t *testing.T) { r.rejectHTTP(t, 413, 0) })
	t.Run("422", func(t *testing.T) { r.rejectHTTP(t, 413, 422) })
	t.Run("legacy_200", func(t *testing.T) { r.rejectHTTP(t, 413, 200) })
	if r.Operation == capability.AlphaSearch {
		// A non-retryable rejection uses the direct search writer.
		t.Run("direct_400_to_422", func(t *testing.T) { r.rejectHTTP(t, 400, 422) })
	}
}

// rejectHTTP uses a zero override for an unconfigured request. An invalid
// stored override must keep the built-in rejection and the custom message.
func (r executionRoute) rejectHTTP(t *testing.T, status, override int) {
	want := status
	var rules []*errorpolicy.ErrorPassthroughRule
	if override != 0 {
		if override >= 400 && override <= 599 {
			want = override
		}
		rules = []*errorpolicy.ErrorPassthroughRule{{
			Enabled: true, Platforms: []string{r.platform}, ErrorCodes: []int{status},
			MatchMode: errorpolicy.MatchModeAll, ResponseCode: &override, CustomMessage: new("Mapped for this client"),
		}}
	}
	body := `{"error":{"message":"Request body too large","type":"invalid_request_error","code":413,"status":"RESOURCE_EXHAUSTED"}}`
	if status != 413 {
		body = formatUpstreamJSONError(r.UpstreamProtocol, status, http.StatusText(status))
	} else if r.UpstreamProtocol == protocol.ProtocolAnthropicMessages {
		body = `{"type":"error","error":{"type":"request_too_large","message":"Request body too large"}}`
	}
	if r.Operation == capability.Conversation {
		row := conversionRouteEntry{ClientProtocol: r.ClientProtocol, Platform: r.platform, ProviderType: r.kind, UpstreamProtocol: r.UpstreamProtocol}
		checkGatewayErrorMode(t, row, r.mode, true, status, body, rules, want)
		return
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, req.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	spec := r.httpSpec(t)
	target := r.httpProvider(t, spec, server.URL)
	lab := newProtocolLabRouter(t, labOptions{LocalTarget: server.URL, Providers: []labProvider{target}, ErrorRules: rules, AllowedProtocols: []protocol.ProtocolID{r.ClientProtocol, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits}})
	req := httptest.NewRequestWithContext(t.Context(), spec.method, spec.path, strings.NewReader(spec.body))
	req.Header.Set("Authorization", "Bearer "+lab.APIKey)
	req.Header.Set("Content-Type", spec.contentType)
	rec := httptest.NewRecorder()
	lab.ServeHTTP(rec, req)
	require.EqualValues(t, 1, calls.Load(), rec.Body.String())
	require.Equal(t, want, rec.Code, rec.Body.String())
	require.True(t, json.Valid(rec.Body.Bytes()), rec.Body.String())
	if override != 0 {
		require.Contains(t, rec.Body.String(), "Mapped for this client")
	}
	require.Empty(t, lab.UsageLogs())
}

// TestProtocolLabGatewayInBandErrors supplies errors inside successful HTTP
// streams. No semantic output exists when the upstream rejects the request.
func TestProtocolLabGatewayInBandErrors(t *testing.T) {
	for _, tc := range []struct {
		target string
		client protocol.ProtocolID
		frame  string
		want   int
	}{
		{"anthropic", protocol.ProtocolOpenAIChatCompletions, "event: error\n" + `data: {"type":"error","error":{"type":"request_too_large","message":"Request body too large"}}`, 413},
		{"gemini", protocol.ProtocolOpenAIResponses, `data: {"error":{"code":413,"status":"RESOURCE_EXHAUSTED","message":"Request body too large"}}`, 413},
		{"openai_chat", protocol.ProtocolOpenAIResponses, `data: {"error":{"status_code":413,"type":"invalid_request_error","message":"Request body too large"}}`, 413},
		{"openai", protocol.ProtocolAnthropicMessages, `data: {"type":"response.failed","response":{"id":"resp_error","status":"failed","error":{"status_code":400,"code":"invalid_request_error","message":"Invalid parameter"}}}`, 400},
	} {
		t.Run(tc.target, func(t *testing.T) {
			prov := findLabProviderKind(tc.target)
			row := conversionRouteEntry{ClientProtocol: tc.client, Platform: prov.platform, ProviderType: prov.providerType, UpstreamProtocol: prov.upstreamProtocol}
			checkGatewayError(t, row, true, 200, tc.frame+"\n\n", nil, tc.want)
		})
	}
}

// TestProtocolLabGatewayResourceWriteLoss keeps a second target eligible and
// counts actual submissions after an ambiguous first outcome.
func TestProtocolLabGatewayResourceWriteLoss(t *testing.T) {
	for _, tc := range []struct {
		path, body, model string
		proto             protocol.ProtocolID
	}{
		{"/v1/custom-voices", `{"name":"demo"}`, "", protocol.ProtocolCustomVoices},
		{"/v1/videos/generations", `{"model":"grok-imagine-video","prompt":"draw waves"}`, "grok-imagine-video", protocol.ProtocolVideosGenerations},
	} {
		for _, reply := range []struct {
			status int
			body   string
		}{
			{0, ""}, {500, ""}, {502, ""}, {503, ""}, {504, ""}, {408, ""}, {201, `{"id":"partial"`}, {202, ""}, {200, `{"error":{"message":"missing receipt"}}`},
		} {
			t.Run(fmt.Sprintf("%s/%d", tc.path, reply.status), func(t *testing.T) {
				var received atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						t.Error(err)
					}
					if received.Add(1) > 1 {
						_, _ = io.WriteString(w, `{"id":"duplicate"}`)
						return
					}
					if reply.status != 0 {
						w.WriteHeader(reply.status)
						_, _ = io.WriteString(w, reply.body)
						return
					}
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
				}))
				defer server.Close()
				opts := labOptions{LocalTarget: server.URL, AllowedProtocols: []protocol.ProtocolID{tc.proto, protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits}, MaxProviderSwitches: 3}
				for _, id := range []int64{701, 702} {
					opts.Providers = append(opts.Providers, labProvider{ID: id, Platform: capability.PlatformGrok, Type: capability.ProviderTypeAPIKey, BaseURL: "https://api.x.ai", Model: tc.model, EnabledProtocols: []protocol.ProtocolID{tc.proto}, Credentials: map[string]any{"model_whitelist": []string{"*"}, "pool_mode": true}, Extra: map[string]any{"grok_media_eligible": true}})
				}
				lab := newProtocolLabRouter(t, opts)
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+lab.APIKey)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				lab.ServeHTTP(rec, req)
				require.EqualValues(t, 1, received.Load(), rec.Body.String())
				require.Equal(t, 502, rec.Code, rec.Body.String())
				require.True(t, json.Valid(rec.Body.Bytes()), rec.Body.String())
				require.Contains(t, rec.Body.String(), "write_outcome_unknown")
				require.Empty(t, lab.UsageLogs())
			})
		}
	}
}

// TestProtocolLabGatewayCountRejections checks all three public count paths.
// The official OpenAI URL is redirected to the fixture by LocalTarget, since
// a custom OpenAI base URL deliberately selects local token estimation.
func TestProtocolLabGatewayCountRejections(t *testing.T) {
	const messages = `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"ping"}]}`
	const google = `{"contents":[{"role":"user","parts":[{"text":"ping"}]}]}`
	const inputs = `{"model":"gpt-5","input":"ping"}`
	for _, tc := range []struct{ path, provider, body string }{
		{"/v1/messages/count_tokens", "gemini", messages},
		{"/v1/messages/count_tokens", "anthropic", messages},
		{"/v1/messages/count_tokens", "openai", messages},
		{"/v1beta/models/gemini-2.5-pro:countTokens", "openai", google},
		{"/v1beta/models/gemini-2.5-pro:countTokens", "anthropic", google},
		{"/v1/responses/input_tokens", "openai", inputs},
	} {
		for _, want := range []int{413, 429} {
			t.Run(fmt.Sprintf("%s/%s/%d", tc.provider, tc.path, want), func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(413)
					_, _ = io.WriteString(w, `{"error":{"code":413,"message":"Request body too large","status":"RESOURCE_EXHAUSTED"}}`)
				}))
				defer server.Close()
				prov := makeLabProviderSpec(701, 0, server.URL, findLabProviderKind(tc.provider))
				if tc.provider == "openai" {
					prov.BaseURL = "https://api.openai.com"
				}
				opts := labOptions{LocalTarget: server.URL, Providers: []labProvider{prov}}
				if want == 429 {
					opts.ErrorRules = []*errorpolicy.ErrorPassthroughRule{{Enabled: true, Platforms: []string{prov.Platform}, ErrorCodes: []int{413}, MatchMode: errorpolicy.MatchModeAll, ResponseCode: new(429), CustomMessage: new("Mapped by rule")}}
				}
				lab := newProtocolLabRouter(t, opts)
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+lab.APIKey)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				lab.ServeHTTP(rec, req)
				require.EqualValues(t, 1, calls.Load(), rec.Body.String())
				require.Equal(t, want, rec.Code, rec.Body.String())
				require.True(t, json.Valid(rec.Body.Bytes()), rec.Body.String())
				if want == 429 {
					require.Contains(t, rec.Body.String(), "Mapped by rule")
				}
				require.Empty(t, lab.UsageLogs())
			})
		}
	}
}
