package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// gateway_openai_text_execution_test.go verifies policy before platform
// selection and checks the actual payload received by the chosen provider.

// TestProtocolLabGroupEffortPolicy covers denial independent of candidate
// availability and one-hop mapping on native and converted routes.
func TestProtocolLabGroupEffortPolicy(t *testing.T) {
	for _, upstream := range []struct {
		platform, model, path string
		wire                  protocol.ProtocolID
	}{
		{"openai", "variant", "reasoning_effort", protocol.ProtocolOpenAIChatCompletions},
		{"deepseek", "variant", "reasoning_effort", protocol.ProtocolOpenAIChatCompletions},
		{"kimi", "variant", "reasoning_effort", protocol.ProtocolOpenAIChatCompletions},
		{"grok", "variant", "reasoning_effort", protocol.ProtocolOpenAIChatCompletions},
		{"anthropic", "claude-sonnet-4-6", "output_config.effort", protocol.ProtocolAnthropicMessages},
		{"gemini", "gemini-3-pro-preview", "generationConfig.thinkingConfig.thinkingLevel", protocol.ProtocolGeminiGenerateContent},
	} {
		t.Run(upstream.platform, func(t *testing.T) {
			wire, model := upstream.wire, upstream.model
			received := make(chan openCodeHTTPExchange, 16)
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				received <- openCodeHTTPExchange{path: r.URL.Path, body: raw}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, buildUpstreamTextSSE(wire, model, "group-effort", "OK"))
			}))
			defer up.Close()
			lab := newProtocolLabRouter(t, labOptions{Providers: []labProvider{{
				Platform: upstream.platform, BaseURL: up.URL, EnabledProtocols: []protocol.ProtocolID{wire},
				Models: []string{model}, Credentials: map[string]any{provider.EffortModelMappingCredentialKey: map[string]any{"gpt-5": map[string]any{"medium": model}}},
			}}})
			lab.groupMu.Lock()
			lab.group.RoutingPolicy = accessview.GroupRoutingPolicy{Enabled: true, ModelMapping: map[string]string{"gpt-4o": "gpt-5"}}
			lab.group.MaxReasoningEffort = "medium"
			lab.group.MaxReasoningEffortOverLimit = "deny"
			lab.group.ReasoningEffortMappings = []accessview.ReasoningEffortMapping{{From: "high", To: "medium", Model: "gpt-5"}, {From: "medium", To: "low", Model: "gpt-5"}}
			lab.groupMu.Unlock()
			// Both aliases are priced in the lab. The final target is reachable
			// only when policy runs once and before candidate selection.
			for _, tc := range []struct{ path, body string }{
				{"/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi","reasoning":{"effort":"max"}}`},
				{"/v1/chat/completions", `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`},
				{"/v1/messages", `{"model":"gpt-4o","stream":true,"max_tokens":128,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"max"}}`},
				{"/v1beta/models/gpt-4o:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"MAX"}}}`},
			} {
				call := func(level string) *httptest.ResponseRecorder {
					body := strings.NewReplacer(`"max"`, `"`+level+`"`, `"MAX"`, `"`+strings.ToUpper(level)+`"`).Replace(tc.body)
					req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
					req.Header.Set("Authorization", "Bearer "+lab.APIKey)
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					lab.ServeHTTP(w, req)
					return w
				}
				for _, check := range []struct {
					action, level string
					status        int
				}{
					{"deny", "max", http.StatusForbidden},
					{"deny", "high", http.StatusOK},
					{"downgrade", "max", http.StatusOK},
				} {
					lab.groupMu.Lock()
					lab.group.MaxReasoningEffortOverLimit = check.action
					lab.groupMu.Unlock()
					w := call(check.level)
					require.Equal(t, check.status, w.Code, "%s: %s", tc.path, w.Body.String())
					if check.status == http.StatusForbidden {
						require.Empty(t, received)
						continue
					}
					require.Len(t, received, 1)
					raw := <-received
					if wire == protocol.ProtocolGeminiGenerateContent {
						require.Contains(t, raw.path, model)
					} else {
						require.Equal(t, model, gjson.GetBytes(raw.body, "model").String(), tc.path)
					}
					require.Equal(t, "medium", strings.ToLower(gjson.GetBytes(raw.body, upstream.path).String()), "%s %s", tc.path, raw.body)
				}
			}
		})
	}
}
