package app

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	infratelemetry "github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	opscore "github.com/TokenFlux/TokenRouter/internal/ops"
	opsprovider "github.com/TokenFlux/TokenRouter/internal/ops/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// native_delivery_scenario_test.go exercises response shape, framing and
// settlement at a real HTTP gateway with one or two isolated targets.

type deliveryObservation struct {
	status                                  int
	content, body                           string
	calls, logs, settlements, input, output int
}

type deliveryOptions struct {
	capture                          *captureOpsErrorQueue // optional structured failure assertions
	passthrough                      bool
	stream, heartbeat, override, two bool
}

func runNativeDelivery(t *testing.T, provider, body, mime string, cfg deliveryOptions) deliveryObservation {
	t.Helper()
	spec := findLabProviderKind(provider)
	client := stage7ClientSpecForProtocol(spec.upstreamProtocol)
	req := stage7SampleClientStreamRequest(client.protocol, client.defaultModel, "ping")
	if !cfg.stream {
		req = bytes.ReplaceAll(req, []byte(`"stream":true`), []byte(`"stream":false`))
		if client.protocol == protocol.ProtocolGeminiGenerateContent {
			client.path = "/v1beta/models/" + client.defaultModel + ":generateContent"
		}
	}
	var calls atomic.Int32
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		if cfg.heartbeat {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", mime)
		_, _ = io.WriteString(w, body)
	}))
	defer up.Close()
	opts := labOptions{LocalTarget: up.URL, Providers: []labProvider{makeLabProviderSpec(701, 0, up.URL, spec)}}
	if cfg.capture != nil {
		opts.Ops = opscore.NewOpsService(nil, nil, nil, nil, nil, nil, nil, opsprovider.LogControl{})
		opts.OpsQueue = cfg.capture
		opts.OnTelemetry = func(infratelemetry.RequestRecord) {}
	}
	if cfg.passthrough {
		opts.Providers[0].Extra = map[string]any{"openai_passthrough": true}
	}
	if cfg.two {
		opts.Providers = append(opts.Providers, makeLabProviderSpec(702, 1, up.URL, spec))
		opts.MaxProviderSwitches = 2
	}
	if cfg.override {
		opts.ErrorRules = []*errorpolicy.ErrorPassthroughRule{{Enabled: true, ErrorCodes: []int{413}, MatchMode: errorpolicy.MatchModeAll, ResponseCode: new(429), CustomMessage: new("RULE_MARK")}}
	}
	if cfg.heartbeat {
		opts.KeepaliveInterval = 10 * time.Millisecond
	}
	lab := newProtocolLabRouter(t, opts)
	gw := httptest.NewServer(lab)
	defer gw.Close()
	var out deliveryObservation
	if cfg.heartbeat {
		// Hold the upstream until the gateway has really committed SSE.
		url := gw.URL + map[string]string{"openai_chat": "/v1/chat/completions", "openai": "/v1/responses", "anthropic": "/v1/messages", "gemini": "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse"}[provider]
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(req))
		require.NoError(t, err)
		request.Header.Set("Authorization", "Bearer "+lab.APIKey)
		request.Header.Set("Content-Type", "application/json")
		gw.Client().Timeout = 8 * time.Second
		res, err := gw.Client().Do(request)
		close(release)
		require.NoError(t, err)
		raw, err := io.ReadAll(res.Body)
		require.NoError(t, res.Body.Close())
		require.NoError(t, err)
		out.status, out.content, out.body = res.StatusCode, res.Header.Get("Content-Type"), string(raw)
	} else {
		st, ct, data := sendLabClientRequest(t, gw, client, req)
		out.status, out.content, out.body = st, ct, string(data)
	}
	out.calls = int(calls.Load())
	for _, row := range lab.UsageLogs() {
		out.logs++
		out.input += row.InputTokens
		out.output += row.OutputTokens
	}
	lab.settlements.mu.Lock()
	out.settlements = len(lab.settlements.commands)
	lab.settlements.mu.Unlock()
	t.Logf("wire=%d content=%q attempts=%d logs=%d settlements=%d tokens=%d/%d body=%.500q", out.status, out.content, out.calls, out.logs, out.settlements, out.input, out.output, out.body)
	return out
}

// TestNativeDeliveryBoundaries checks that framing decisions are independent
// of provider selection, error presentation and usage settlement.
func TestNativeDeliveryBoundaries(t *testing.T) {
	const jsonType = "application/json"
	const sse = "text/event-stream"
	const delta = "data: " + `{"id":"chatcmpl_1","model":"gpt-4o","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"DONE_TEXT"},"finish_reason":null}]}` + "\n\n"
	const errObj = `{"type":"invalid_request_error","code":"request_too_large","status_code":413,"message":"too large"}`
	const usage = `{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}`
	for name, body := range map[string]string{
		"openai_chat": `{"id":"chatcmpl-ok","model":"gpt-4o","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"DONE_TEXT"},"finish_reason":"stop"}],"usage":` + usage + `}`,
		"openai":      `{"id":"resp_test","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"DONE_TEXT"}]}],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`,
		"anthropic":   `{"type":"message","id":"msg_01","model":"claude-sonnet-4-5","role":"assistant","content":[{"type":"text","text":"DONE_TEXT"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":7}}`,
		"gemini":      `{"candidates":[{"content":{"parts":[{"text":"DONE_TEXT"}],"role":"model"},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7,"totalTokenCount":18}}`,
	} {
		for _, suffix := range []string{"null", "{}"} {
			t.Run(name+"_error_"+suffix, func(t *testing.T) {
				o := runNativeDelivery(t, name, body[:len(body)-1]+`,"error":`+suffix+"}", jsonType, deliveryOptions{two: true})
				require.Equal(t, 1, o.calls)
				require.Equal(t, 200, o.status)
				require.Contains(t, o.body, "DONE_TEXT")
				require.Equal(t, 1, o.settlements)
			})
		}
		t.Run(name+"_success_after_heartbeat", func(t *testing.T) {
			o := runNativeDelivery(t, name, body, jsonType, deliveryOptions{stream: true, heartbeat: true})
			require.Contains(t, o.content, sse)
			require.Equal(t, 1, o.settlements)
			require.Equal(t, 11, o.input)
			require.Equal(t, 7, o.output)
			switch name {
			case "openai_chat":
				require.Equal(t, 1, strings.Count(o.body, "data: [DONE]"))
			case "openai":
				require.Equal(t, 1, strings.Count(o.body, "event: response.completed"))
			case "anthropic":
				require.Equal(t, 1, strings.Count(o.body, "event: message_stop"))
			case "gemini":
				require.Contains(t, o.body, `"finishReason":"STOP"`)
			}
			for line := range strings.SplitSeq(o.body, "\n") {
				if strings.HasPrefix(line, "data:") && strings.Contains(line, "DONE_TEXT") {
					return
				}
			}
			t.Fatal("missing SSE data line with business output")
		})
	}
	for _, pos := range []string{"before", "during", "after", "cumulative", "zero"} {
		t.Run("partial_usage_"+pos, func(t *testing.T) {
			tail := "data: " + `{"choices":[],"usage":` + usage + "}\n\n"
			body := delta
			if pos == "cumulative" {
				body += "data: " + `{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":0,"total_tokens":11}}` + "\n\n"
			}
			if pos == "before" {
				body += tail
			}
			body += "data: " + `{"error":` + errObj
			if pos == "zero" {
				body += `,"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`
			}
			if pos == "during" {
				body += `,"usage":` + usage
			}
			body += "}\n\n"
			if pos == "after" || pos == "cumulative" {
				body += tail
			}
			o := runNativeDelivery(t, "openai_chat", body+"data: [DONE]\n\n", sse, deliveryOptions{stream: true, override: true})
			require.Contains(t, o.body, "DONE_TEXT")
			require.Equal(t, 1, o.calls)
			require.Equal(t, 1, o.settlements)
			if pos == "zero" {
				require.Zero(t, o.input)
				require.Zero(t, o.output)
			} else {
				require.Equal(t, 11, o.input)
				require.Equal(t, 7, o.output)
			}
			require.Equal(t, 1, strings.Count(o.body, "RULE_MARK"))
			require.NotContains(t, o.body, "[DONE]")
		})
	}
	for code, reason := range map[string]string{"415": `"message":"Unsupported format"`, "451": `"message":"Denied by policy"`, "400": `"message":"Invalid input parameter"`, "404": `"message":"File does not exist","code":"resource_not_found"`, "422": `"message":"Invalid schema"`} {
		for _, stream := range []bool{true, false} {
			name := "json"
			if stream {
				name = "sse"
			}
			t.Run(name+"_"+code, func(t *testing.T) {
				body := `{"status":"failed","id":"resp_001","error":{"status_code":` + code + "," + reason + "}}"
				if stream {
					body = "data: " + `{"type":"response.failed","response":` + body + "}\n\n"
				}
				o := runNativeDelivery(t, "openai", body, map[bool]string{true: sse, false: jsonType}[stream], deliveryOptions{stream: stream, two: true})
				require.Equal(t, 1, o.calls)
				require.Equal(t, map[string]int{"415": 415, "451": 451, "400": 400, "404": 404, "422": 422}[code], o.status)
			})
		}
	}
	for _, late := range []bool{false, true} {
		name := "early"
		if late {
			name = "late"
		}
		for _, mode := range []string{"managed", "passthrough"} {
			t.Run(name+"_rule_"+mode, func(t *testing.T) {
				body := "data: " + `{"type":"response.failed","response":{"id":"resp_01","status":"failed","error":` + errObj + "}}\n\n"
				if late {
					body = "data: " + `{"type":"response.created","response":{"id":"resp_01","model":"gpt-5.4","status":"in_progress","output":[]}}` + "\n\ndata: " + `{"type":"response.output_text.delta","item_id":"msg_01","delta":"DONE_TEXT","output_index":0,"content_index":0}` + "\n\n" + body
				}
				o := runNativeDelivery(t, "openai", body, sse, deliveryOptions{stream: true, override: true, passthrough: mode == "passthrough"})
				if late {
					require.Equal(t, 200, o.status)
					require.Contains(t, o.body, "DONE_TEXT")
				}
				require.Equal(t, 1, strings.Count(o.body, "RULE_MARK"))
				require.NotContains(t, o.body, "request_too_large")
				require.Equal(t, 1, o.calls)
			})
		}
	}
	t.Run("chat_named_error", func(t *testing.T) {
		body := "event: error\ndata: " + `{"error":` + errObj + "}\n\n"
		o := runNativeDelivery(t, "openai_chat", body, sse, deliveryOptions{stream: true, override: true})
		require.Equal(t, 429, o.status)
	})
}

// TestNativeDeliveryFraming changes only the declared Content-Type. Every
// payload is a complete, successful event stream with an explicit receipt.
func TestNativeDeliveryFraming(t *testing.T) {
	for _, tc := range []struct{ provider, body string }{
		{"openai_chat", "data: {\"id\":\"chatcmpl-ok\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"DONE_TEXT\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"chatcmpl-ok\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\ndata: [DONE]\n\n"},
		{"openai", "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_abcdef\",\"object\":\"response\",\"model\":\"gpt-5.4\",\"status\":\"in_progress\",\"output\":[]}}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"DONE_TEXT\",\"output_index\":0,\"content_index\":0,\"item_id\":\"msg_1\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_abcdef\",\"object\":\"response\",\"model\":\"gpt-5.4\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"DONE_TEXT\"}]}],\"usage\":{\"input_tokens\":11,\"output_tokens\":7,\"total_tokens\":18}}}\n\n"},
		{"gemini", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"DONE_TEXT\"}],\"role\":\"model\"},\"finishReason\":\"STOP\",\"index\":0}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7,\"totalTokenCount\":18}}\n\n"},
		{"anthropic", "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude-sonnet-4-5\",\"usage\":{\"input_tokens\":11,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"DONE_TEXT\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":7}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
	} {
		for _, ct := range []string{"text/event-stream", "application/json"} {
			t.Run(tc.provider+"_"+ct, func(t *testing.T) {
				o := runNativeDelivery(t, tc.provider, tc.body, ct, deliveryOptions{stream: true})
				require.Equal(t, 200, o.status)
				require.Contains(t, o.content, "text/event-stream")
				require.Contains(t, o.body, "DONE_TEXT")
				require.Equal(t, 1, o.settlements)
			})
		}
	}
}

// TestNativeDeliveryMultipleChoices ensures the unary fallback preserves
// all Chat choices and tool call indices, with one usage receipt.
func TestNativeDeliveryMultipleChoices(t *testing.T) {
	const reply = `{"id":"chatcmpl_a","model":"gpt-4o","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"first output"},"finish_reason":"stop"},{"index":1,"message":{"role":"assistant","tool_calls":[{"id":"call_city","type":"function","function":{"name":"weather","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`
	o := runNativeDelivery(t, "openai_chat", reply, "application/json", deliveryOptions{stream: true})
	require.Contains(t, o.content, "text/event-stream")
	require.Contains(t, o.body, "first output")
	require.Contains(t, o.body, "call_city")
	require.Contains(t, o.body, `"index":1`)
	require.Equal(t, 1, strings.Count(o.body, "[DONE]"))
	require.Equal(t, 1, o.settlements)
	require.Equal(t, 7, o.output)
}

// TestNativeDeliveryEventEvidence sends the same in-band failure through the
// registered clients. The attempt retains its own event and HTTP provenance
// even though a rule overrides the logical status.
func TestNativeDeliveryEventEvidence(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"openai", `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"status_code":413,"message":"payload too large"}}}`},
		{"openai_chat", `{"error":{"status_code":413,"message":"payload too large"}}`},
		{"anthropic", `{"type":"error","error":{"type":"request_too_large","status_code":413,"message":"payload too large"}}`},
		{"gemini", `{"error":{"code":413,"status":"RESOURCE_EXHAUSTED","message":"Gemini request exceeds 20 MiB"}}`},
	} {
		for _, heartbeat := range []bool{false, true} {
			label := "early"
			if heartbeat {
				label = "heartbeat"
			}
			t.Run(tc.name+"/"+label, func(t *testing.T) {
				q := newOpsCaptureQueue(2)
				body := "data: " + tc.body + "\n\n"
				got := runNativeDelivery(t, tc.name, body, "text/event-stream", deliveryOptions{stream: true, heartbeat: heartbeat, override: true, capture: q})
				require.Equal(t, 1, got.calls)
				require.Zero(t, got.settlements)
				require.Contains(t, got.body, "RULE_MARK")
				require.Len(t, q.jobs, 1)
				e := (<-q.jobs).entry
				require.Equal(t, 429, e.StatusCode)
				require.Equal(t, new(got.status), e.ClientStatusCode)
				require.Equal(t, new(200), e.UpstreamStatusCode)
				require.Equal(t, 413, e.UpstreamEventStatusCode)
				require.Len(t, e.Attempts, 1)
				require.Equal(t, 413, e.Attempts[0].EventStatus)
				require.Equal(t, 200, e.Attempts[0].HTTPStatus)
			})
		}
	}
}
