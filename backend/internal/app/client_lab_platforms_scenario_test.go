package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
)

// client_lab_platforms_scenario_test.go extends the T6 client laboratory across
// Antigravity OAuth, Qoder COSY, and cloud/OAuth/regional upstream families.
//
// Antigravity v1internal routes reuse protocolLabAntigravityUpstream through
// newClientLabScriptedUpstreamServer, while Qoder COSY routes reuse
// protocolLabQoderUpstream and wrapStage6QoderSSE to exercise desktop payload
// validation, tool-name aliasing, XML/JSON/DSML text-tool decoding, and
// cross-provider switching with real CLI subprocesses. Cloud and OAuth
// platforms promote Bedrock EventStream, Vertex Claude, Anthropic/OpenAI/Gemini
// OAuth, Kimi Responses, and Zhipu Messages beyond lab_text smoke coverage.

const (
	// clientLabScenarioAntigravityCore identifies Antigravity OAuth core T6 cells.
	clientLabScenarioAntigravityCore = "lab_antigravity_core"
	// clientLabScenarioAntigravitySwitch identifies Antigravity cross-provider switches and 400 retries.
	clientLabScenarioAntigravitySwitch = "lab_antigravity_switch_and_400_recovery"
	// clientLabScenarioQoderCore identifies Qoder COSY core text, tool, parallel, and reasoning T6 cells.
	clientLabScenarioQoderCore = "lab_qoder_core"
	// clientLabScenarioQoderTextTools identifies Qoder XML/JSON/DSML text-tool decoding and native switches.
	clientLabScenarioQoderTextTools = "lab_qoder_text_tools_and_switch"
)

// TestClientLabAntigravityAndQoderScenarios executes real Codex, Claude Code,
// pi, and DeepSeek Harness (dsh) CLI subprocesses against Antigravity OAuth
// (Claude and Gemini v1internal) and Qoder COSY upstreams when
// TOKENROUTER_CLIENTLAB=1 is enabled in scripted mode. Every subtest asserts
// strict upstream envelope compliance, zero gateway 5xx responses, real CLI
// workspace side effects, and exact per-request UsageLog settlement.
func TestClientLabAntigravityAndQoderScenarios(t *testing.T) {
	if !clientLabEnabled() {
		return
	}

	mode, err := parseClientLabMode(os.Getenv(clientLabModeEnv))
	require.NoError(t, err)
	if mode != clientLabModeScripted {
		return
	}

	labRoot := resolveClientLabDir(t)
	verifyInstalledClientBinaries(t, labRoot)

	agSpecs := antigravityLabProviderSpecs()
	agClaudeSpec := agSpecs[0]
	agGeminiSpec := agSpecs[1]
	// Use toggle-capable gemini-2.5-flash on Antigravity Gemini routes so
	// non-reasoning CLI invocations map cleanly to thinkingBudget=0.
	agGeminiSpec.upstreamModel = "gemini-2.5-flash"
	qoderSpec := stage6QoderLabProviderSpec()
	cliSlugs := []string{"claude_default", "codex", "pi_chat", "dsh"}

	t.Run(clientLabScenarioAntigravityCore, func(t *testing.T) {
		for _, agSpec := range []labProviderKindSpec{agClaudeSpec, agGeminiSpec} {
			for _, profSlug := range cliSlugs {
				route := makeCustomClientLabRoute(profSlug, agSpec)
				for _, sc := range []string{clientLabScenarioText, clientLabScenarioTool} {
					t.Run(route.slug+"/"+sc, func(t *testing.T) {
						enableClientLabParallel(t, mode)
						entry, diag := executeClientLabScriptedCell(t, labRoot, route, sc, mode, "")
						require.Equal(t, labCellPass, entry.Status,
							"Antigravity T6 cell %s/%s failed (rules=%v): %s", route.slug, sc, entry.Rules, diag)
					})
				}
				t.Run(route.slug+"/"+clientLabScenarioToolParallel, func(t *testing.T) {
					enableClientLabParallel(t, mode)
					runExtendedParallelToolCell(t, labRoot, route)
				})
				t.Run(route.slug+"/"+clientLabScenarioReasoningTool, func(t *testing.T) {
					enableClientLabParallel(t, mode)
					runExtendedReasoningToolCell(t, labRoot, route)
				})
			}
		}
	})

	t.Run(clientLabScenarioAntigravitySwitch, func(t *testing.T) {
		t.Run("claude_default_antigravity_claude_to_anthropic", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runExtendedSwitchProviderCell(t, labRoot, findClientLabProfile("claude_default"), agClaudeSpec, findLabProviderKind("anthropic"))
		})
		t.Run("codex_antigravity_gemini_to_gemini", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			gemFlash := findLabProviderKind("gemini")
			gemFlash.upstreamModel = "gemini-2.5-flash"
			runExtendedSwitchProviderCell(t, labRoot, findClientLabProfile("codex"), agGeminiSpec, gemFlash)
		})
		for _, profSlug := range []string{"claude_default", "codex"} {
			route := makeCustomClientLabRoute(profSlug, agClaudeSpec)
			t.Run("400_recovery_"+route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runAntigravityClaude400RecoveryCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioQoderCore, func(t *testing.T) {
		for _, profSlug := range append(slices.Clone(cliSlugs), "pi_gemini") {
			route := makeCustomClientLabRoute(profSlug, qoderSpec)
			for _, sc := range []string{
				clientLabScenarioText,
				clientLabScenarioTool,
				clientLabScenarioToolParallel,
				clientLabScenarioReasoningTool,
			} {
				t.Run(route.slug+"/"+sc, func(t *testing.T) {
					enableClientLabParallel(t, mode)
					runQoderCoreClientLabCell(t, labRoot, route, sc)
				})
			}
		}
	})

	t.Run(clientLabScenarioQoderTextTools, func(t *testing.T) {
		textToolCases := []struct {
			name     string // subtest identifier
			profSlug string // CLI profile slug
			format   string // Qoder text-tool syntax: xml, json, or dsml
		}{
			{name: "xml_claude_default", profSlug: "claude_default", format: "xml"},
			{name: "xml_codex", profSlug: "codex", format: "xml"},
			{name: "json_codex", profSlug: "codex", format: "json"},
			{name: "json_pi_chat", profSlug: "pi_chat", format: "json"},
			{name: "dsml_claude_default", profSlug: "claude_default", format: "dsml"},
			{name: "dsml_pi_chat", profSlug: "pi_chat", format: "dsml"},
			{name: "dsml_dsh", profSlug: "dsh", format: "dsml"},
		}
		for _, tc := range textToolCases {
			t.Run(tc.name, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				route := makeCustomClientLabRoute(tc.profSlug, qoderSpec)
				runQoderTextToolClientLabCell(t, labRoot, route, tc.format)
			})
		}

		t.Run("switch_claude_default_qoder_to_anthropic", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runQoderToNativeSwitchCell(t, labRoot, findClientLabProfile("claude_default"), qoderSpec, findLabProviderKind("anthropic"))
		})
		t.Run("switch_codex_qoder_to_openai", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runQoderToNativeSwitchCell(t, labRoot, findClientLabProfile("codex"), qoderSpec, findLabProviderKind("openai"))
		})
	})
}

// TestClientLabCloudAndOAuthExtendedScenarios promotes previously smoke-only
// cloud, OAuth, and regional upstream platforms (Bedrock EventStream, Vertex
// Claude, Anthropic/OpenAI/Gemini OAuth, Kimi Responses, and Zhipu Messages) to
// extended T6 scenarios covering reasoning replay, parallel tools, failover,
// and long fragmented streams.
func TestClientLabCloudAndOAuthExtendedScenarios(t *testing.T) {
	if !clientLabEnabled() {
		return
	}

	mode, err := parseClientLabMode(os.Getenv(clientLabModeEnv))
	require.NoError(t, err)
	if mode != clientLabModeScripted {
		return
	}

	labRoot := resolveClientLabDir(t)
	verifyInstalledClientBinaries(t, labRoot)

	// Index the canonical Stage 7 platform specs so Bedrock, Vertex, OAuth,
	// Kimi, and Zhipu share exact validation rules and failover status codes.
	specByKind := make(map[string]labProviderKindSpec)
	for _, r := range stage7RemainingClientLabRoutes() {
		if _, exists := specByKind[r.provider.kind]; !exists {
			specByKind[r.provider.kind] = r.provider
		}
	}

	platformMatrix := []struct {
		providerKind string   // labProviderKindSpec.kind from stage7RemainingClientLabRoutes
		profiles     []string // CLI profile slugs exercised on this platform
	}{
		{providerKind: "anthropic_bedrock", profiles: []string{"codex", "claude_default", "dsh"}},
		{providerKind: "anthropic_vertex", profiles: []string{"codex", "claude_default"}},
		{providerKind: "anthropic_oauth", profiles: []string{"codex", "pi_chat"}},
		{providerKind: "openai_oauth", profiles: []string{"claude_default", "pi_chat"}},
		{providerKind: "gemini_oauth", profiles: []string{"codex", "claude_default"}},
		{providerKind: "kimi_responses", profiles: []string{"claude_default", "pi_chat", "dsh"}},
		{providerKind: "zhipu_messages", profiles: []string{"codex", "pi_chat"}},
	}

	for _, entry := range platformMatrix {
		spec, ok := specByKind[entry.providerKind]
		require.True(t, ok, "missing stage7 spec for %s", entry.providerKind)
		for _, profSlug := range entry.profiles {
			route := makeCustomClientLabRoute(profSlug, spec)
			t.Run(route.slug+"/"+clientLabScenarioReasoningTool, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runExtendedReasoningToolCell(t, labRoot, route)
			})
			t.Run(route.slug+"/"+clientLabScenarioToolParallel, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runExtendedParallelToolCell(t, labRoot, route)
			})
			t.Run(route.slug+"/"+clientLabScenarioFailover, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runExtendedFailoverCell(t, labRoot, route)
			})
			t.Run(route.slug+"/"+clientLabScenarioLongStream, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runExtendedLongStreamCell(t, labRoot, route)
			})
		}
	}
}

// runAntigravityClaude400RecoveryCell verifies Antigravity Claude HTTP 400
// thinking-signature recovery end to end: Turn 2 Attempt 1 returns a Google
// INVALID_ARGUMENT signature error, and the gateway strips historical thinking
// and retries on the same provider so the real CLI completes without error.
func runAntigravityClaude400RecoveryCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioAntigravitySwitch)
	doneToken := "AG_400_OK_" + token

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > ag_rec.txt", token))

	turn1SSE := buildUpstreamReasoningToolCallSSE(route.provider, "call_ag400_1", route.profile.shellToolName, argsJSON)
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolGeminiGenerateContent, route.provider.upstreamModel, "ag400_2", "Antigravity recovery ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolGeminiGenerateContent, route.provider.upstreamModel, "ag400_bg", "Background")

	var (
		mu             sync.Mutex
		reqViolations  []string
		rejectedOnce   atomic.Int32
		sawRetrySupply atomic.Bool
	)
	innerH := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(protocol.ProtocolGeminiGenerateContent)}, raw)
		if err != nil {
			mu.Lock()
			reqViolations = append(reqViolations, "inspect: "+err.Error())
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if viols := testkit.ValidateRequestRules(protocol.ProtocolGeminiGenerateContent, raw, route.provider.validation); len(viols) > 0 {
			mu.Lock()
			for _, v := range viols {
				reqViolations = append(reqViolations, v.RuleID+": "+v.Message)
			}
			mu.Unlock()
		}

		if insp.ToolResults >= 1 && rejectedOnce.CompareAndSwap(0, 1) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Invalid signature in thinking block","status":"INVALID_ARGUMENT"}}`)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		switch {
		case insp.ToolResults == 0 && insp.HasTools:
			_, _ = io.WriteString(w, turn1SSE)
		case insp.ToolResults >= 1:
			sawRetrySupply.Store(true)
			_, _ = io.WriteString(w, turn2SSE)
		default:
			_, _ = io.WriteString(w, bgSSE)
		}
	})

	// Wrap innerH inside the Antigravity v1internal envelope adapter so outer
	// request unwrapping and {"response": ...} SSE wrapping match production.
	agSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		captured, envErr := unwrapAntigravityV1InternalEnvelope(r.URL.Path, r.URL.RawQuery, r.Header, rawBody)
		if envErr != nil {
			mu.Lock()
			reqViolations = append(reqViolations, "ANTIGRAVITY-V1INTERNAL: "+envErr.Error())
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"error":{"code":400,"message":%q,"status":"INVALID_ARGUMENT"}}`, envErr.Error())
			return
		}

		innerReq := r.Clone(r.Context())
		innerReq.Body = io.NopCloser(bytes.NewReader(captured.InnerBody))
		innerReq.ContentLength = int64(len(captured.InnerBody))
		rec := httptest.NewRecorder()
		innerH.ServeHTTP(rec, innerReq)

		if rec.Code != http.StatusOK {
			for k, vals := range rec.Header() {
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		wrapped := wrapAntigravityGeminiSSE(rec.Body.Bytes())
		_, _ = w.Write(wrapped)
	}))
	defer agSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, agSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Think carefully, run the command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	mu.Lock()
	gotViols := append([]string(nil), reqViolations...)
	mu.Unlock()
	require.Empty(t, gotViols, "Antigravity 400 recovery violations on %s: %v", route.slug, gotViols)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)
	require.Equal(t, int32(1), rejectedOnce.Load())
	require.True(t, sawRetrySupply.Load(), "Antigravity 400 recovery retry did not complete on %s", route.slug)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "ag_rec.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// wrapAntigravityGeminiSSE wraps each Gemini SSE data line in Antigravity's
// {"response": ...} v1internal envelope while preserving frame boundaries.
func wrapAntigravityGeminiSSE(raw []byte) []byte {
	var out bytes.Buffer
	for line := range strings.SplitSeq(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "data:"); ok {
			payload := strings.TrimSpace(rest)
			if payload != "" && payload != "[DONE]" {
				_, _ = out.WriteString(`data: {"response":`)
				_, _ = out.WriteString(payload)
				_, _ = out.WriteString("}\n")
				continue
			}
		}
		_, _ = out.WriteString(line)
		_ = out.WriteByte('\n')
	}
	return out.Bytes()
}

// runQoderCoreClientLabCell executes lab_text, lab_tool, lab_tool_parallel, or
// lab_reasoning_tool against a local protocolLabQoderUpstream server with a
// real CLI subprocess, asserting zero Qoder desktop payload violations, real
// workspace file execution, and settled UsageLog parity.
func runQoderCoreClientLabCell(t *testing.T, labRoot string, route clientLabRoute, scenario string) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, scenario)
	doneToken := "QODER_DONE_" + token

	marshalCmd := func(cmd string) string {
		return route.profile.marshalShellToolArgs(cmd)
	}

	var qUp *protocolLabQoderUpstream
	qUp = &protocolLabQoderUpstream{
		custom: func(w http.ResponseWriter) {
			bodies := qUp.Bodies()
			raw := bodies[len(bodies)-1]
			toolResCount := countQoderToolResults(raw)
			wireShell := findQoderWireToolName(raw, route.profile.shellToolName)

			var sseBytes []byte
			switch scenario {
			case clientLabScenarioText:
				sseBytes = buildQoderTextSSE("Qoder text ok: " + token)

			case clientLabScenarioTool:
				if toolResCount >= 1 {
					sseBytes = buildQoderTextSSE("Qoder tool ok: " + doneToken)
				} else if wireShell != "" {
					sseBytes = buildQoderToolCallSSE("call_q_tool_1", wireShell,
						marshalCmd(fmt.Sprintf("printf '%%s' '%s' > qoder_tool.txt", token)), "")
				} else {
					sseBytes = buildQoderTextSSE("Background")
				}

			case clientLabScenarioToolParallel:
				if toolResCount >= 2 {
					sseBytes = buildQoderTextSSE("Qoder parallel ok: " + doneToken)
				} else if wireShell != "" {
					sseBytes = buildQoderParallelToolCallSSE(
						"call_qp_1", wireShell, marshalCmd(fmt.Sprintf("printf '%%s' '%s_a' > qp_a.txt", token)),
						"call_qp_2", wireShell, marshalCmd(fmt.Sprintf("printf '%%s' '%s_b' > qp_b.txt", token)),
					)
				} else {
					sseBytes = buildQoderTextSSE("Background")
				}

			case clientLabScenarioReasoningTool:
				if toolResCount >= 1 {
					sseBytes = buildQoderTextSSE("Qoder reasoning ok: " + doneToken)
				} else if wireShell != "" {
					sseBytes = buildQoderToolCallSSE("call_qr_1", wireShell,
						marshalCmd(fmt.Sprintf("printf '%%s' '%s' > qoder_rsn.txt", token)),
						"Evaluating Qoder reasoning step before running shell command.")
				} else {
					sseBytes = buildQoderTextSSE("Background")
				}
			}

			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(sseBytes)
		},
	}
	upSrv := newStage6QoderServer(t, qUp)

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeStage6QoderProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	enableReasoning := scenario == clientLabScenarioReasoningTool
	prompt := "Reply concisely to confirm."
	if scenario != clientLabScenarioText {
		prompt = "Run the requested shell command(s) and confirm completion."
	}
	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, prompt, enableReasoning)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, qUp.Violations(), "Qoder desktop payload violations on %s/%s: %v", route.slug, scenario, qUp.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages, "errors=%v stdout=%s", res.errorMessages, res.stdout)
	require.Empty(t, res.toolErrors)

	switch scenario {
	case clientLabScenarioText:
		require.Contains(t, res.finalText, token)
	case clientLabScenarioTool:
		require.Contains(t, res.finalText, doneToken)
		got, err := os.ReadFile(filepath.Join(inv.workDir, "qoder_tool.txt"))
		require.NoError(t, err)
		require.Equal(t, token, strings.TrimSpace(string(got)))
	case clientLabScenarioToolParallel:
		require.Contains(t, res.finalText, doneToken)
		gotA, err := os.ReadFile(filepath.Join(inv.workDir, "qp_a.txt"))
		require.NoError(t, err)
		require.Equal(t, token+"_a", strings.TrimSpace(string(gotA)))
		gotB, err := os.ReadFile(filepath.Join(inv.workDir, "qp_b.txt"))
		require.NoError(t, err)
		require.Equal(t, token+"_b", strings.TrimSpace(string(gotB)))
	case clientLabScenarioReasoningTool:
		require.Contains(t, res.finalText, doneToken)
		got, err := os.ReadFile(filepath.Join(inv.workDir, "qoder_rsn.txt"))
		require.NoError(t, err)
		require.Equal(t, token, strings.TrimSpace(string(got)))
	}

	require.GreaterOrEqual(t, gen200, 1)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runQoderTextToolClientLabCell emits XML, JSON, or DSML text-encoded tool
// calls from Qoder COSY and verifies TokenRouter decodes them into native
// client tool calls, restores QoderToolNameMapper aliases, and executes the
// shell tool in the real CLI workspace.
func runQoderTextToolClientLabCell(t *testing.T, labRoot string, route clientLabRoute, format string) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug+"_"+format, clientLabScenarioQoderTextTools)
	doneToken := "QODER_TXTTOOL_OK_" + token
	fileName := fmt.Sprintf("qoder_%s.txt", format)
	shellCmd := fmt.Sprintf("printf '%%s' '%s' > %s", token, fileName)

	var qUp *protocolLabQoderUpstream
	qUp = &protocolLabQoderUpstream{
		custom: func(w http.ResponseWriter) {
			bodies := qUp.Bodies()
			raw := bodies[len(bodies)-1]
			toolResCount := countQoderToolResults(raw)
			wireShell := findQoderWireToolName(raw, route.profile.shellToolName)

			var sseBytes []byte
			if toolResCount >= 1 {
				sseBytes = buildQoderTextSSE("Qoder text-tool done: " + doneToken)
			} else if wireShell != "" {
				argsMap := route.profile.shellToolArgs(shellCmd)
				argKeys := slices.Sorted(maps.Keys(argsMap))
				var textPayload string
				switch format {
				case "xml":
					var b strings.Builder
					_, _ = b.WriteString("Running shell: <tool_call>")
					_, _ = b.WriteString(wireShell)
					for _, k := range argKeys {
						_, _ = fmt.Fprintf(&b, "<arg_key>%s</arg_key><arg_value>%s</arg_value>", k, argsMap[k])
					}
					_, _ = b.WriteString("</tool_call>")
					textPayload = b.String()
				case "json":
					argsJSON, _ := json.Marshal(map[string]any{
						"name":      wireShell,
						"arguments": argsMap,
					})
					textPayload = "Running shell: <tool_call>" + string(argsJSON) + "</tool_call>"
				case "dsml":
					var b strings.Builder
					_, _ = fmt.Fprintf(&b, "Running shell: <｜｜DSML｜｜tool_calls><｜｜DSML｜｜invoke name=%q>", wireShell)
					for _, k := range argKeys {
						_, _ = fmt.Fprintf(&b, "<｜｜DSML｜｜parameter name=%q>%s</｜｜DSML｜｜parameter>", k, argsMap[k])
					}
					_, _ = b.WriteString("</｜｜DSML｜｜invoke></｜｜DSML｜｜tool_calls>")
					textPayload = b.String()
				}
				// Split across two chunks so the streaming text-tool tag parser
				// exercises cross-chunk buffering on every format.
				mid := len(textPayload) / 2
				c1Q, _ := json.Marshal(textPayload[:mid])
				c2Q, _ := json.Marshal(textPayload[mid:])
				sseBytes = wrapStage6QoderSSE([]string{
					fmt.Sprintf(`{"choices":[{"delta":{"role":"assistant","content":%s}}]}`, c1Q),
					fmt.Sprintf(`{"choices":[{"delta":{"content":%s}}]}`, c2Q),
					`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
					`{"usage":{"prompt_tokens":44,"completion_tokens":20}}`,
				}, true)
			} else {
				sseBytes = buildQoderTextSSE("Background")
			}

			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(sseBytes)
		},
	}
	upSrv := newStage6QoderServer(t, qUp)

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeStage6QoderProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Run the requested shell command and confirm.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, qUp.Violations(), "Qoder violations on %s/%s: %v", route.slug, format, qUp.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, fileName))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runQoderToNativeSwitchCell runs Turn 1 on Qoder COSY (emitting reasoning and
// a shell tool call) and switches the gateway to a native upstream provider on
// Turn 2, asserting zero trc1 carrier leakage, zero dialect violations, and
// clean real-CLI completion.
func runQoderToNativeSwitchCell(
	t *testing.T,
	labRoot string,
	prof clientLabProfile,
	qoderSpec labProviderKindSpec,
	nativeSpec labProviderKindSpec,
) {
	t.Helper()
	slug := prof.slug + "_qoder_to_" + nativeSpec.kind
	token := generateClientLabMarker(t, clientLabModeScripted, slug, clientLabScenarioQoderTextTools)
	doneToken := "QODER_SW_OK_" + token

	cmdArgs := prof.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > qoder_sw.txt", token))

	var qUp *protocolLabQoderUpstream
	qUp = &protocolLabQoderUpstream{
		custom: func(w http.ResponseWriter) {
			bodies := qUp.Bodies()
			raw := bodies[len(bodies)-1]
			wireShell := findQoderWireToolName(raw, prof.shellToolName)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if wireShell != "" && countQoderToolResults(raw) == 0 {
				_, _ = w.Write(buildQoderToolCallSSE("call_qsw_1", wireShell, cmdArgs,
					"Qoder reasoning before switching to native provider."))
				return
			}
			_, _ = w.Write(buildQoderTextSSE("Background"))
		},
	}
	qSrv := newStage6QoderServer(t, qUp)

	oneRes := 1
	turn2SSE := buildUpstreamTextSSE(nativeSpec.upstreamProtocol, nativeSpec.upstreamModel, "qsw_2", "Native Turn 2 ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(nativeSpec.upstreamProtocol, nativeSpec.upstreamModel, "qsw_bg", "Background")
	nativeH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_qoder_switch_native",
			Turns: []testkit.Turn{{
				Match: testkit.Match{ToolResults: &oneRes},
				Reply: testkit.Reply{Raw: turn2SSE},
			}},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: nativeSpec.validation,
	})
	nativeSrv := httptest.NewServer(nativeH)
	defer nativeSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeStage6QoderProviderSpec(101, 0, qSrv.URL, qoderSpec)},
	})
	var switched sync.Once
	switcher := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Body != nil {
			if _, isGen := mockupstream.IdentifyEndpoint(r.URL.Path, r.URL.RawQuery); isGen {
				rawBody, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(bytes.NewReader(rawBody))
				if clientRequestCarriesToolResult(prof.clientProtocol, rawBody) {
					switched.Do(func() {
						lab.SetProviders(t, []labProvider{makeLabProviderSpec(202, 0, nativeSrv.URL, nativeSpec)})
					})
				}
			}
		}
		lab.ServeHTTP(w, r)
	})

	gwRec := &clientLabGatewayRecorder{next: switcher}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, prof, gwSrv.URL,
		"Think carefully, run the command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, qUp.Violations())
	require.Empty(t, nativeH.Violations())
	require.True(t, hasTurn2ToolResultRequest(nativeH.Requests()), "native provider did not serve Turn 2 on %s", slug)
	for _, rec := range nativeH.Requests() {
		require.False(t, hasUnstrippedCarrierInTokenPaths(nativeSpec.upstreamProtocol, rec.Body),
			"unstripped trc1 carrier leaked into native Turn 2 on %s", slug)
	}
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "qoder_sw.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// countQoderToolResults counts role=="tool" entries inside a Qoder desktop JSON
// request's messages array so multi-turn Qoder mocks distinguish Turn 1 from
// Turn 2 tool results.
func countQoderToolResults(raw []byte) int {
	count := 0
	gjson.GetBytes(raw, "messages").ForEach(func(_, msg gjson.Result) bool {
		if msg.Get("role").String() == "tool" {
			count++
		}
		return true
	})
	return count
}

// findQoderWireToolName finds the wire tool name declared in a Qoder desktop
// request's tools array matching shellToolName case-insensitively (handling
// QoderToolNameMapper's uppercase renaming such as Bash -> BASH).
func findQoderWireToolName(raw []byte, shellToolName string) string {
	want := strings.ToLower(shellToolName)
	var exact, fallback string
	gjson.GetBytes(raw, "tools").ForEach(func(_, item gjson.Result) bool {
		name := item.Get("function.name").String()
		lower := strings.ToLower(name)
		if lower == want {
			exact = name
			return false
		}
		if fallback == "" && strings.Contains(lower, want) {
			fallback = name
		}
		return true
	})
	if exact != "" {
		return exact
	}
	return fallback
}

// buildQoderTextSSE constructs a wrapped Qoder COSY text stream carrying text
// and deterministic prompt/completion usage counters.
func buildQoderTextSSE(text string) []byte {
	textQ, _ := json.Marshal(text)
	return wrapStage6QoderSSE([]string{
		fmt.Sprintf(`{"model":"qwen3.8-max-2026","choices":[{"delta":{"role":"assistant","content":%s}}]}`, textQ),
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		`{"usage":{"prompt_tokens":32,"completion_tokens":14}}`,
	}, true)
}

// buildQoderToolCallSSE constructs a wrapped Qoder COSY tool-call stream with
// optional leading reasoning_content deltas and two-chunk fragmented arguments.
func buildQoderToolCallSSE(callID, toolName, argsJSON, reasoning string) []byte {
	callIDQ, _ := json.Marshal(callID)
	nameQ, _ := json.Marshal(toolName)
	mid := len(argsJSON) / 2
	p1Q, _ := json.Marshal(argsJSON[:mid])
	p2Q, _ := json.Marshal(argsJSON[mid:])

	var frames []string
	if reasoning != "" {
		rsnQ, _ := json.Marshal(reasoning)
		frames = append(frames, fmt.Sprintf(`{"model":"qwen3.8-max-2026","choices":[{"delta":{"role":"assistant","reasoning_content":%s}}]}`, rsnQ))
	}
	frames = append(frames,
		fmt.Sprintf(`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%s,"type":"function","function":{"name":%s,"arguments":%s}}]}}]}`, callIDQ, nameQ, p1Q),
		fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":%s,"function":{"arguments":%s}}]}}]}`, callIDQ, p2Q),
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"usage":{"prompt_tokens":64,"completion_tokens":28,"completion_tokens_details":{"reasoning_tokens":10}}}`,
	)
	return wrapStage6QoderSSE(frames, true)
}

// buildQoderParallelToolCallSSE constructs a wrapped Qoder COSY stream emitting
// two parallel tool calls in one assistant turn.
func buildQoderParallelToolCallSSE(id1, name1, args1, id2, name2, args2 string) []byte {
	id1Q, _ := json.Marshal(id1)
	name1Q, _ := json.Marshal(name1)
	args1Q, _ := json.Marshal(args1)
	id2Q, _ := json.Marshal(id2)
	name2Q, _ := json.Marshal(name2)
	args2Q, _ := json.Marshal(args2)
	return wrapStage6QoderSSE([]string{
		fmt.Sprintf(`{"model":"qwen3.8-max-2026","choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%s,"type":"function","function":{"name":%s,"arguments":%s}}]}}]}`, id1Q, name1Q, args1Q),
		fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":%s,"type":"function","function":{"name":%s,"arguments":%s}}]}}]}`, id2Q, name2Q, args2Q),
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"usage":{"prompt_tokens":88,"completion_tokens":36}}`,
	}, true)
}
