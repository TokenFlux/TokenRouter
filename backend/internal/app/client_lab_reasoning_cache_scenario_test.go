package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// client_lab_reasoning_cache_scenario_test.go exercises advanced reasoning
// carrier continuity, model-effort dialect adaptation, same-protocol
// cross-account isolation, HTTP 400 signature/ciphertext recovery retries, and
// non-zero cache-bucket usage plus ProtocolConversion diagnostic accuracy
// through real CLI subprocesses against the in-process gateway.
//
// Standard lab_reasoning_tool fixtures cover only single visible thinking
// blocks at medium effort with zero cache counters. These scenarios verify
// redacted_thinking, empty-summary encrypted reasoning, text-attached Gemini
// signatures, multi-effort adaptation, same-scheme account boundaries,
// same-provider 400 recovery loops, and exact settled UsageLog token parity.

const (
	// Reasoning, cache, and recovery scenario slugs identify T6 subtests and
	// deterministic verification markers.
	clientLabScenarioRedactedThinking   = "lab_redacted_thinking"
	clientLabScenarioEmptySummaryEnc    = "lab_empty_summary_encrypted_reasoning"
	clientLabScenarioGeminiTextSig      = "lab_gemini_text_thought_signature"
	clientLabScenarioEffortMatrix       = "lab_reasoning_effort_matrix"
	clientLabScenarioCrossAccountSwitch = "lab_same_protocol_cross_account_switch"
	clientLabScenarioRecovery400        = "lab_400_signature_recovery"
	clientLabScenarioCacheUsageDiag     = "lab_cache_usage_and_diagnostics"
)

// TestClientLabReasoningCacheRecoveryScenarios runs real Codex CLI, Claude
// Code, pi, and DeepSeek Harness (dsh) subprocesses across reasoning carrier
// edge cases, effort adaptation matrices, same-protocol cross-account
// switching, HTTP 400 recovery retries, and non-zero cache usage plus
// diagnostic parity checks when TOKENROUTER_CLIENTLAB=1 is enabled in scripted
// mode.
func TestClientLabReasoningCacheRecoveryScenarios(t *testing.T) {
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

	geminiPro := findLabProviderKind("gemini")
	geminiFlash := findLabProviderKind("gemini")
	geminiFlash.upstreamModel = "gemini-2.5-flash"
	grokAPIKey := grokLabProviderSpecs()[1]
	deepseekChat := labProviderKindSpec{
		kind:             "deepseek_chat",
		platform:         capability.PlatformDeepseek,
		providerType:     capability.ProviderTypeAPIKey,
		upstreamProtocol: protocol.ProtocolOpenAIChatCompletions,
		upstreamModel:    "deepseek-reasoner",
		enabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIChatCompletions},
		validation: testkit.RequestValidationOptions{
			DialectRules: []string{"deepseek-thinking"},
		},
		failoverStatus: 529,
	}

	t.Run(clientLabScenarioRedactedThinking, func(t *testing.T) {
		for _, profSlug := range []string{"codex", "pi_responses", "pi_chat"} {
			route := makeCustomClientLabRoute(profSlug, findLabProviderKind("anthropic"))
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runReasoningRedactedThinkingCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioEmptySummaryEnc, func(t *testing.T) {
		for _, profSlug := range []string{"claude_default", "pi_messages", "dsh"} {
			route := makeCustomClientLabRoute(profSlug, findLabProviderKind("openai"))
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runReasoningEmptySummaryEncryptedCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioGeminiTextSig, func(t *testing.T) {
		for _, profSlug := range []string{"codex", "claude_default", "dsh"} {
			route := makeCustomClientLabRoute(profSlug, geminiPro)
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runReasoningGeminiTextSignatureCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioEffortMatrix, func(t *testing.T) {
		adaptiveAnthropic := findLabProviderKind("anthropic")
		adaptiveAnthropic.upstreamModel = "claude-sonnet-4-6"
		haikuAnthropic := findLabProviderKind("anthropic")
		haikuAnthropic.upstreamModel = "claude-haiku-4-5"

		cases := []struct {
			name   string                   // subtest name
			route  clientLabRoute           // CLI profile and target upstream specification
			effort string                   // explicit CLI reasoning effort override
			check  func(*testing.T, []byte) // optional outbound request assertion
		}{
			{
				name:   "codex_high_to_anthropic_adaptive",
				route:  makeCustomClientLabRoute("codex", adaptiveAnthropic),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					require.Equal(t, "enabled", gjson.GetBytes(body, "thinking.type").String())
					require.Greater(t, gjson.GetBytes(body, "thinking.budget_tokens").Int(), int64(0))
					require.Equal(t, "high", gjson.GetBytes(body, "output_config.effort").String())
				},
			},
			{
				name:   "codex_high_to_anthropic_budget_only",
				route:  makeCustomClientLabRoute("codex", haikuAnthropic),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					require.Equal(t, "enabled", gjson.GetBytes(body, "thinking.type").String())
					require.Greater(t, gjson.GetBytes(body, "thinking.budget_tokens").Int(), int64(0))
					require.Empty(t, gjson.GetBytes(body, "output_config.effort").String(), "budget-only model must not emit output_config.effort")
				},
			},
			{
				name:   "codex_high_to_non_thinking_openai_chat",
				route:  makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					require.Equal(t, "high", gjson.GetBytes(body, "reasoning_effort").String())
					require.False(t, gjson.GetBytes(body, "reasoning").Exists(), "Chat Completions must lower reasoning.effort to top-level reasoning_effort")
				},
			},
			{
				name:   "claude_high_to_openai_responses",
				route:  makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					gotEffort := gjson.GetBytes(body, "reasoning.effort").String()
					require.Contains(t, []string{"medium", "high", "xhigh"}, gotEffort,
						"Claude thinking config must map onto a positive OpenAI Responses reasoning.effort")
				},
			},
			{
				name:   "claude_low_to_gemini_pro",
				route:  makeCustomClientLabRoute("claude_default", geminiPro),
				effort: "low",
				check: func(t *testing.T, body []byte) {
					tc := gjson.GetBytes(body, "generationConfig.thinkingConfig")
					require.True(t, tc.Get("thinkingBudget").Int() > 0 || tc.Get("thinkingLevel").String() != "",
						"Gemini Pro low effort should emit positive thinkingBudget or thinkingLevel: %s", tc.Raw)
				},
			},
			{
				name:   "pi_messages_high_to_deepseek_chat",
				route:  makeCustomClientLabRoute("pi_messages", deepseekChat),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					require.True(t,
						gjson.GetBytes(body, "thinking.type").String() == "enabled" ||
							gjson.GetBytes(body, "reasoning_effort").String() != "",
						"DeepSeek Chat high effort should enable thinking or reasoning_effort: %s", string(body))
				},
			},
			{
				name:   "dsh_high_to_openai_responses",
				route:  makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					gotEffort := gjson.GetBytes(body, "reasoning.effort").String()
					require.Contains(t, []string{"medium", "high", "xhigh"}, gotEffort,
						"DeepSeek Harness thinking config must map onto a positive OpenAI Responses reasoning.effort")
				},
			},
			{
				name:   "dsh_low_to_gemini_pro",
				route:  makeCustomClientLabRoute("dsh", geminiPro),
				effort: "low",
				check: func(t *testing.T, body []byte) {
					tc := gjson.GetBytes(body, "generationConfig.thinkingConfig")
					require.True(t, tc.Get("thinkingBudget").Int() > 0 || tc.Get("thinkingLevel").String() != "",
						"Gemini Pro low effort should emit positive thinkingBudget or thinkingLevel: %s", tc.Raw)
				},
			},
			{
				name:   "dsh_high_to_deepseek_chat",
				route:  makeCustomClientLabRoute("dsh", deepseekChat),
				effort: "high",
				check: func(t *testing.T, body []byte) {
					require.True(t,
						gjson.GetBytes(body, "thinking.type").String() == "enabled" ||
							gjson.GetBytes(body, "reasoning_effort").String() != "",
						"DeepSeek Chat high effort should enable thinking or reasoning_effort: %s", string(body))
				},
			},
			{
				name:   "codex_none_to_gemini_flash",
				route:  makeCustomClientLabRoute("codex", geminiFlash),
				effort: "none",
				check: func(t *testing.T, body []byte) {
					tb := gjson.GetBytes(body, "generationConfig.thinkingConfig.thinkingBudget")
					require.True(t, tb.Exists(), "Gemini Flash effort=none must explicitly emit thinkingBudget=0")
					require.Equal(t, int64(0), tb.Int())
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runReasoningEffortMatrixCell(t, labRoot, tc.route, tc.effort, tc.check)
			})
		}
	})

	t.Run(clientLabScenarioCrossAccountSwitch, func(t *testing.T) {
		cases := []struct {
			name      string              // subtest name
			profSlug  string              // CLI profile slug
			spec      labProviderKindSpec // shared protocol provider spec instantiated as ID 101 and ID 202
			cipherTag string              // Turn 1 account-bound ciphertext expected to be stripped on ID 202
		}{
			{
				name:      "codex_native_openai_acct101_to_acct202",
				profSlug:  "codex",
				spec:      findLabProviderKind("openai"),
				cipherTag: "gAAAA_acct101_secret",
			},
			{
				name:      "claude_converted_openai_acct101_to_acct202",
				profSlug:  "claude_default",
				spec:      findLabProviderKind("openai"),
				cipherTag: "gAAAA_acct101_secret",
			},
			{
				name:      "dsh_converted_openai_acct101_to_acct202",
				profSlug:  "dsh",
				spec:      findLabProviderKind("openai"),
				cipherTag: "gAAAA_acct101_secret",
			},
			{
				name:      "claude_converted_grok_acct101_to_acct202",
				profSlug:  "claude_default",
				spec:      grokAPIKey,
				cipherTag: "xai_acct101_secret",
			},
			{
				name:      "codex_native_grok_acct101_to_acct202",
				profSlug:  "codex",
				spec:      grokAPIKey,
				cipherTag: "xai_acct101_secret",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runSameProtocolCrossAccountSwitchCell(t, labRoot, findClientLabProfile(tc.profSlug), tc.spec, tc.cipherTag)
			})
		}
	})

	t.Run(clientLabScenarioRecovery400, func(t *testing.T) {
		t.Run("anthropic_native_claude_400_strip_and_negcache", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runAnthropic400SignatureRecoveryCell(t, labRoot, makeCustomClientLabRoute("claude_default", findLabProviderKind("anthropic")))
		})
		t.Run("anthropic_converted_codex_400_strip", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runAnthropic400SignatureRecoveryCell(t, labRoot, makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")))
		})
		t.Run("gemini_converted_codex_400_placeholder_retry", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runGemini400SignatureRecoveryCell(t, labRoot, makeCustomClientLabRoute("codex", geminiPro))
		})
		t.Run("gemini_converted_claude_400_placeholder_retry", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runGemini400SignatureRecoveryCell(t, labRoot, makeCustomClientLabRoute("claude_default", geminiPro))
		})
		t.Run("gemini_converted_dsh_400_placeholder_retry", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runGemini400SignatureRecoveryCell(t, labRoot, makeCustomClientLabRoute("dsh", geminiPro))
		})
		t.Run("grok_converted_claude_400_ciphertext_retry", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runGrok400CiphertextRecoveryCell(t, labRoot, makeCustomClientLabRoute("claude_default", grokAPIKey))
		})
	})

	t.Run(clientLabScenarioCacheUsageDiag, func(t *testing.T) {
		t.Run("anthropic_5m_1h_cache/codex_converted", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")), "anthropic_ttl")
		})
		t.Run("anthropic_5m_1h_cache/claude_bare_native", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("claude_bare", findLabProviderKind("anthropic")), "anthropic_ttl")
		})
		t.Run("openai_30m_12h_cache/claude_default_converted", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")), "openai_ttl")
		})
		t.Run("openai_30m_12h_cache/codex_native", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("codex", findLabProviderKind("openai")), "openai_ttl")
		})
		t.Run("deepseek_hit_miss_cache/codex_converted", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("codex", deepseekChat), "deepseek_alias")
		})
		t.Run("deepseek_hit_miss_cache/dsh_converted", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("dsh", deepseekChat), "deepseek_alias")
		})
		t.Run("gemini_cached_content/claude_default_converted", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("claude_default", geminiFlash), "gemini_cached")
		})
		t.Run("gemini_cached_content/pi_gemini_native", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runCacheUsageAndDiagCell(t, labRoot, makeCustomClientLabRoute("pi_gemini", geminiFlash), "gemini_cached")
		})
	})
}

// runReasoningRedactedThinkingCell verifies Anthropic redacted_thinking paired
// with signed thinking and a tool call across cross-protocol clients, asserting
// Turn 2 restores redacted_thinking when the client carries opaque tokens
// (Codex/pi_responses) and drops tokens cleanly on Chat clients without error.
func runReasoningRedactedThinkingCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioRedactedThinking)
	doneToken := "REDACTED_DONE_" + token
	const redactedPayload = "EvQBCgIYAhIMcmVkYWN0ZWRfMDE="

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > redacted.txt", token))
	argsQ, _ := json.Marshal(argsJSON)
	modelQ, _ := json.Marshal(route.provider.upstreamModel)
	nameQ, _ := json.Marshal(route.profile.shellToolName)

	turn1SSE := strings.Join([]string{
		"event: message_start",
		fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_red_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":58,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelQ),
		"",
		"event: content_block_start",
		fmt.Sprintf(`data: {"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":%q}}`, redactedPayload),
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"Verifying redacted pair."}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"signature_delta","signature":"EqQBLabRedactedSig1"}}`,
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":1}`,
		"",
		"event: content_block_start",
		fmt.Sprintf(`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"call_red_1","name":%s,"input":{}}}`, nameQ),
		"",
		"event: content_block_delta",
		fmt.Sprintf(`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":%s}}`, argsQ),
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":2}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":26}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
		"",
	}, "\n")
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolAnthropicMessages, route.provider.upstreamModel, "red_2", "Redacted verified: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolAnthropicMessages, route.provider.upstreamModel, "red_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_redacted_thinking",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &one}, Reply: testkit.Reply{Raw: turn2SSE}},
			},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: route.provider.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Think carefully, execute the shell command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "redacted.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))

	var turn2Body string
	for _, rec := range mockH.Requests() {
		if !rec.UsedDefault && rec.Summary.ToolResults >= 1 && rec.ResponseStatus == http.StatusOK {
			turn2Body = string(rec.Body)
			require.False(t, hasUnstrippedCarrierInTokenPaths(protocol.ProtocolAnthropicMessages, rec.Body))
			break
		}
	}
	require.NotEmpty(t, turn2Body)
	if route.profile.clientProtocol == protocol.ProtocolOpenAIResponses {
		require.Contains(t, turn2Body, `"type":"redacted_thinking"`)
		require.Contains(t, turn2Body, redactedPayload)
		require.Contains(t, turn2Body, "EqQBLabRedactedSig1")
	}
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runReasoningEmptySummaryEncryptedCell verifies OpenAI Responses reasoning
// items carrying encrypted_content with an empty summary array across Messages
// clients, confirming Turn 2 restores the original encrypted_content cleanly.
func runReasoningEmptySummaryEncryptedCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioEmptySummaryEnc)
	doneToken := "EMPTY_SUM_DONE_" + token
	const encCipher = "gAAAA_empty_summary_cipher_01"

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > empty_sum.txt", token))
	argsQ, _ := json.Marshal(argsJSON)
	modelQ, _ := json.Marshal(route.provider.upstreamModel)
	nameQ, _ := json.Marshal(route.profile.shellToolName)

	turn1SSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_es_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_es_1","type":"reasoning","summary":[]}}`,
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":2,"output_index":0,"item":{"id":"rs_es_1","type":"reasoning","summary":[],"encrypted_content":%q}}`, encCipher),
		"",
		"event: response.output_item.added",
		fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":3,"output_index":1,"item":{"id":"fc_es_1","type":"function_call","status":"in_progress","call_id":"call_es_1","name":%s,"arguments":""}}`, nameQ),
		"",
		"event: response.function_call_arguments.delta",
		fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":4,"item_id":"fc_es_1","output_index":1,"delta":%s}`, argsQ),
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":5,"output_index":1,"item":{"id":"fc_es_1","type":"function_call","status":"completed","call_id":"call_es_1","name":%s,"arguments":%s}}`, nameQ, argsQ),
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":6,"response":{"id":"resp_es_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"rs_es_1","type":"reasoning","summary":[],"encrypted_content":%q},{"id":"fc_es_1","type":"function_call","status":"completed","call_id":"call_es_1","name":%s,"arguments":%s}],"usage":{"input_tokens":50,"output_tokens":20,"total_tokens":70,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":8}}}}`, modelQ, encCipher, nameQ, argsQ),
		"",
		"",
	}, "\n")
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, route.provider.upstreamModel, "es_2", "Empty summary ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, route.provider.upstreamModel, "es_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_empty_summary_enc",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &one}, Reply: testkit.Reply{Raw: turn2SSE}},
			},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: route.provider.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Think carefully, execute the command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	sawRestoredCipher := false
	for _, rec := range mockH.Requests() {
		if !rec.UsedDefault && rec.Summary.ToolResults >= 1 && rec.ResponseStatus == http.StatusOK {
			require.False(t, hasUnstrippedCarrierInTokenPaths(protocol.ProtocolOpenAIResponses, rec.Body))
			if strings.Contains(string(rec.Body), encCipher) {
				sawRestoredCipher = true
			}
		}
	}
	require.True(t, sawRestoredCipher, "Turn 2 did not restore empty-summary encrypted_content on %s", route.slug)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runReasoningGeminiTextSignatureCell verifies Gemini responses attaching a
// thoughtSignature to a non-thought text part ahead of a functionCall, checking
// that Codex and Claude Code accept the split trailing reasoning carrier and
// replay Turn 2 cleanly.
func runReasoningGeminiTextSignatureCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioGeminiTextSig)
	doneToken := "GEM_TEXTSIG_DONE_" + token

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > textsig.txt", token))
	modelQ, _ := json.Marshal(route.provider.upstreamModel)
	nameQ, _ := json.Marshal(route.profile.shellToolName)

	turn1SSE := strings.Join([]string{
		fmt.Sprintf(`data: {"responseId":"gem_tsig_1","modelVersion":%s,"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Preparing file write.","thoughtSignature":"CpEBCgIIAxgT"}]}}]}`, modelQ),
		"",
		fmt.Sprintf(`data: {"responseId":"gem_tsig_1","modelVersion":%s,"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"call_tsig_1","name":%s,"args":%s},"thoughtSignature":"CpEBCgQIAxgU"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":18,"thoughtsTokenCount":6,"totalTokenCount":74}}`, modelQ, nameQ, argsJSON),
		"",
		"",
	}, "\n")
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolGeminiGenerateContent, route.provider.upstreamModel, "tsig_2", "Text signature ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolGeminiGenerateContent, route.provider.upstreamModel, "tsig_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_gemini_text_sig",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &one}, Reply: testkit.Reply{Raw: turn2SSE}},
			},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: route.provider.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Run the shell command and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "textsig.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.True(t, hasTurn2ToolResultRequest(mockH.Requests()))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runReasoningEffortMatrixCell executes a real CLI configured at effort against
// route and asserts clean dialect adaptation, outbound reasoning fields via
// check, zero validation violations, and usage settlement parity across
// adaptive, budget-only, and non-thinking targets.
func runReasoningEffortMatrixCell(t *testing.T, labRoot string, route clientLabRoute, effort string, check func(*testing.T, []byte)) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug+"_"+effort, clientLabScenarioEffortMatrix)
	replySSE := buildUpstreamTextSSE(route.provider.upstreamProtocol, route.provider.upstreamModel, "eff_1", "Effort ok: "+token)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "clientlab_effort_matrix",
			Default: testkit.Reply{Raw: replySSE},
		},
		Validation: route.provider.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL,
		"Acknowledge this effort check.", clientLabInvocationOptions{
			reasoningEffort: effort,
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s (effort=%s): %+v", route.slug, effort, mockH.Violations())
	reqs := mockH.Requests()
	require.NotEmpty(t, reqs, "no upstream request captured on %s (effort=%s)", route.slug, effort)
	if check != nil {
		// Inspect the main generation request (carrying user prompt or tools)
		// rather than any auxiliary warmup/title probe.
		targetBody := reqs[len(reqs)-1].Body
		for _, rec := range reqs {
			if strings.Contains(string(rec.Body), "Acknowledge this effort check") {
				targetBody = rec.Body
				break
			}
		}
		check(t, targetBody)
	}
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.finalText, token)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runSameProtocolCrossAccountSwitchCell switches Turn 2 between two distinct
// provider IDs (101 -> 202) sharing the same upstream protocol and account-bound
// replay scheme (openai or xai), asserting that Account 101's encrypted_content
// is stripped before forwarding Turn 2 to Account 202.
func runSameProtocolCrossAccountSwitchCell(
	t *testing.T,
	labRoot string,
	prof clientLabProfile,
	spec labProviderKindSpec,
	cipherTag string,
) {
	t.Helper()
	slug := prof.slug + "_" + spec.kind + "_acct101_to_202"
	token := generateClientLabMarker(t, clientLabModeScripted, slug, clientLabScenarioCrossAccountSwitch)
	doneToken := "ACCT_SW_DONE_" + token

	argsJSON := prof.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > acct_switch.txt", token))
	argsQ, _ := json.Marshal(argsJSON)
	modelQ, _ := json.Marshal(spec.upstreamModel)
	nameQ, _ := json.Marshal(prof.shellToolName)
	thoughtQ, _ := json.Marshal("Account 101 reasoning.")

	turn1SSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_a101","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_a101","type":"reasoning","summary":[]}}`,
		"",
		"event: response.reasoning_summary_text.delta",
		fmt.Sprintf(`data: {"type":"response.reasoning_summary_text.delta","sequence_number":2,"item_id":"rs_a101","output_index":0,"summary_index":0,"delta":%s}`, thoughtQ),
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"rs_a101","type":"reasoning","summary":[{"type":"summary_text","text":%s}],"encrypted_content":%q}}`, thoughtQ, cipherTag),
		"",
		"event: response.output_item.added",
		fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":4,"output_index":1,"item":{"id":"fc_a101","type":"function_call","status":"in_progress","call_id":"call_a101","name":%s,"arguments":""}}`, nameQ),
		"",
		"event: response.function_call_arguments.delta",
		fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":5,"item_id":"fc_a101","output_index":1,"delta":%s}`, argsQ),
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":6,"output_index":1,"item":{"id":"fc_a101","type":"function_call","status":"completed","call_id":"call_a101","name":%s,"arguments":%s}}`, nameQ, argsQ),
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":7,"response":{"id":"resp_a101","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"rs_a101","type":"reasoning","summary":[{"type":"summary_text","text":%s}],"encrypted_content":%q},{"id":"fc_a101","type":"function_call","status":"completed","call_id":"call_a101","name":%s,"arguments":%s}],"usage":{"input_tokens":52,"output_tokens":20,"total_tokens":72,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":8}}}}`, modelQ, thoughtQ, cipherTag, nameQ, argsQ),
		"",
		"",
	}, "\n")
	turn2SSE := buildUpstreamTextSSE(spec.upstreamProtocol, spec.upstreamModel, "a202", "Account 202 ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(spec.upstreamProtocol, spec.upstreamModel, "a_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	firstH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "acct_101",
			Turns:   []testkit.Turn{{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}}},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: spec.validation,
	})
	secondH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "acct_202",
			Turns:   []testkit.Turn{{Match: testkit.Match{ToolResults: &one}, Reply: testkit.Reply{Raw: turn2SSE}}},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: spec.validation,
	})
	firstSrv := httptest.NewServer(firstH)
	defer firstSrv.Close()
	secondSrv := httptest.NewServer(secondH)
	defer secondSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, firstSrv.URL, spec)},
	})

	var switched sync.Once
	switcher := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Body != nil {
			if _, isGen := mockupstream.IdentifyEndpoint(r.URL.Path, r.URL.RawQuery); isGen {
				rawBody, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(rawBody)))
				if clientRequestCarriesToolResult(prof.clientProtocol, rawBody) {
					switched.Do(func() {
						lab.SetProviders(t, []labProvider{makeLabProviderSpec(202, 0, secondSrv.URL, spec)})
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
		"Think carefully, execute the command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, firstH.Violations())
	require.Empty(t, secondH.Violations())
	require.True(t, hasTurn2ToolResultRequest(secondH.Requests()), "Account 202 did not receive Turn 2 on %s", slug)

	for _, rec := range secondH.Requests() {
		require.False(t, hasUnstrippedCarrierInTokenPaths(spec.upstreamProtocol, rec.Body),
			"unstripped trc1 carrier leaked to Account 202 on %s", slug)
		if prof.clientProtocol != spec.upstreamProtocol {
			// Converted Turn 1 sealed Account 101's token inside a provider-scoped trc1
			// carrier; Account 202 must strip that foreign-account ciphertext.
			require.NotContains(t, string(rec.Body), cipherTag,
				"Account 101 ciphertext leaked to Account 202 on %s", slug)
		}
	}

	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "acct_switch.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runAnthropic400SignatureRecoveryCell verifies Anthropic HTTP 400 thinking
// signature recovery on a three-turn tool loop: Turn 2 Attempt 1 rejects the
// Turn 1 signature with HTTP 400, the gateway strips the rejected signature
// while preserving top-level thinking and retries Turn 2 cleanly, and Turn 3
// confirms the remembered signature is pre-filtered on native /v1/messages.
func runAnthropic400SignatureRecoveryCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioRecovery400)
	doneToken := "ANTH_400_OK_" + token
	const badSig = "EqQBLabRejectSig400"

	marshalCmd := func(cmd string) string {
		return route.profile.marshalShellToolArgs(cmd)
	}
	modelQ, _ := json.Marshal(route.provider.upstreamModel)
	nameQ, _ := json.Marshal(route.profile.shellToolName)
	args1Q, _ := json.Marshal(marshalCmd(fmt.Sprintf("printf '%%s' 's1_%s' > rec1.txt", token)))

	turn1SSE := strings.Join([]string{
		"event: message_start",
		fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_r400_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":50,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelQ),
		"",
		"event: content_block_start",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		"",
		"event: content_block_delta",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Step one planning."}}`,
		"",
		"event: content_block_delta",
		fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":%q}}`, badSig),
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":0}`,
		"",
		"event: content_block_start",
		fmt.Sprintf(`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_r400_1","name":%s,"input":{}}}`, nameQ),
		"",
		"event: content_block_delta",
		fmt.Sprintf(`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":%s}}`, args1Q),
		"",
		"event: content_block_stop",
		`data: {"type":"content_block_stop","index":1}`,
		"",
		"event: message_delta",
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":20}}`,
		"",
		"event: message_stop",
		`data: {"type":"message_stop"}`,
		"",
		"",
	}, "\n")
	turn2SSE := buildUpstreamReasoningToolCallSSE(route.provider, "call_r400_2", route.profile.shellToolName,
		marshalCmd(fmt.Sprintf("printf '%%s' 's2_%s' > rec2.txt", token)))
	turn3SSE := buildUpstreamTextSSE(protocol.ProtocolAnthropicMessages, route.provider.upstreamModel, "r400_3", "Anthropic recovery ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolAnthropicMessages, route.provider.upstreamModel, "r400_bg", "Background")

	var (
		mu            sync.Mutex
		reqViolations []string
		rejectedCount atomic.Int32
		turn2Retries  atomic.Int32
		turn3HadBad   atomic.Bool
	)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(protocol.ProtocolAnthropicMessages)}, raw)
		if err != nil {
			mu.Lock()
			reqViolations = append(reqViolations, "inspect: "+err.Error())
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if viols := testkit.ValidateRequestRules(protocol.ProtocolAnthropicMessages, raw, route.provider.validation); len(viols) > 0 {
			mu.Lock()
			for _, v := range viols {
				reqViolations = append(reqViolations, fmt.Sprintf("tr=%d thinking=%s msg1=%s %s: %s",
					insp.ToolResults,
					gjson.GetBytes(raw, "thinking").Raw,
					gjson.GetBytes(raw, "messages.1.content.#.type").Raw,
					v.RuleID, v.Message))
			}
			mu.Unlock()
		}
		bodyStr := string(raw)

		if insp.ToolResults == 1 && strings.Contains(bodyStr, badSig) && rejectedCount.CompareAndSwap(0, 1) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid signature in thinking block"}}`)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		switch {
		case insp.ToolResults == 0 && insp.HasTools:
			_, _ = io.WriteString(w, turn1SSE)
		case insp.ToolResults == 1:
			if strings.Contains(bodyStr, badSig) {
				mu.Lock()
				reqViolations = append(reqViolations, "turn2 retry still contained rejected signature")
				mu.Unlock()
			}
			turn2Retries.Add(1)
			_, _ = io.WriteString(w, turn2SSE)
		case insp.ToolResults >= 2:
			if strings.Contains(bodyStr, badSig) {
				turn3HadBad.Store(true)
			}
			_, _ = io.WriteString(w, turn3SSE)
		default:
			_, _ = io.WriteString(w, bgSSE)
		}
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
		Settings: map[string]string{
			"rectifier_settings": `{"enabled":true,"thinking_signature_enabled":true,"apikey_signature_enabled":true}`,
		},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Think carefully, run both shell steps, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	mu.Lock()
	gotViolations := append([]string(nil), reqViolations...)
	mu.Unlock()
	require.Empty(t, gotViolations, "Anthropic 400 recovery violations on %s: %v", route.slug, gotViolations)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)
	require.Equal(t, int32(1), rejectedCount.Load(), "upstream must reject Turn 2 Attempt 1 once with HTTP 400")
	require.Equal(t, int32(1), turn2Retries.Load(), "gateway must retry Turn 2 once after stripping bad signature")
	if route.isNative {
		require.False(t, turn3HadBad.Load(), "native Anthropic Turn 3 should pre-filter remembered rejected signature")
	}

	got2, err := os.ReadFile(filepath.Join(inv.workDir, "rec2.txt"))
	require.NoError(t, err)
	require.Equal(t, "s2_"+token, strings.TrimSpace(string(got2)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runGemini400SignatureRecoveryCell rejects Turn 2 Attempt 1 on Gemini with
// HTTP 400 Invalid thought_signature and verifies the gateway rebuilds a
// placeholder-signed compatibility retry on the same provider without error.
func runGemini400SignatureRecoveryCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioRecovery400)
	doneToken := "GEM_400_OK_" + token

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > gem_rec.txt", token))

	turn1SSE := buildUpstreamReasoningToolCallSSE(route.provider, "call_g400_1", route.profile.shellToolName, argsJSON)
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolGeminiGenerateContent, route.provider.upstreamModel, "g400_2", "Gemini recovery ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolGeminiGenerateContent, route.provider.upstreamModel, "g400_bg", "Background")

	var (
		rejectedOnce  atomic.Int32
		sawRetryPlace atomic.Bool
		viols         clientLabViolationCollector
	)
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(protocol.ProtocolGeminiGenerateContent, raw, route.provider.validation)

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(protocol.ProtocolGeminiGenerateContent)}, raw)
		if err != nil {
			viols.RecordErr("inspect", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		bodyStr := string(raw)

		if insp.ToolResults >= 1 && rejectedOnce.CompareAndSwap(0, 1) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"Invalid thought_signature","status":"INVALID_ARGUMENT"}}`)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		switch {
		case insp.ToolResults == 0 && insp.HasTools:
			_, _ = io.WriteString(w, turn1SSE)
		case insp.ToolResults >= 1:
			if strings.Contains(bodyStr, "skip_thought_signature_validator") {
				sawRetryPlace.Store(true)
			}
			_, _ = io.WriteString(w, turn2SSE)
		default:
			_, _ = io.WriteString(w, bgSSE)
		}
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Think carefully, run the command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "Gemini 400 recovery violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)
	require.Equal(t, int32(1), rejectedOnce.Load())
	require.True(t, sawRetryPlace.Load(), "Gemini 400 recovery retry did not substitute skip_thought_signature_validator on %s", route.slug)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "gem_rec.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runGrok400CiphertextRecoveryCell rejects Turn 2 Attempt 1 on Grok Responses
// with HTTP 400 invalid_encrypted_content and verifies the gateway strips the
// rejected xai ciphertext and succeeds on its same-provider retry.
func runGrok400CiphertextRecoveryCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioRecovery400)
	doneToken := "GROK_400_OK_" + token

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > grok_rec.txt", token))

	turn1SSE := buildUpstreamReasoningToolCallSSE(route.provider, "call_x400_1", route.profile.shellToolName, argsJSON)
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, route.provider.upstreamModel, "x400_2", "Grok recovery ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, route.provider.upstreamModel, "x400_bg", "Background")

	var (
		rejectedOnce atomic.Int32
		sawStripped  atomic.Bool
		viols        clientLabViolationCollector
	)
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(protocol.ProtocolOpenAIResponses, raw, route.provider.validation)

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(protocol.ProtocolOpenAIResponses)}, raw)
		if err != nil {
			viols.RecordErr("inspect", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		bodyStr := string(raw)

		if insp.ToolResults >= 1 && strings.Contains(bodyStr, "xai_lab_reason_1") && rejectedOnce.CompareAndSwap(0, 1) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_encrypted_content","message":"invalid encrypted content"}}`)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		switch {
		case insp.ToolResults == 0 && insp.HasTools:
			_, _ = io.WriteString(w, turn1SSE)
		case insp.ToolResults >= 1:
			if !strings.Contains(bodyStr, "xai_lab_reason_1") {
				sawStripped.Store(true)
			}
			_, _ = io.WriteString(w, turn2SSE)
		default:
			_, _ = io.WriteString(w, bgSSE)
		}
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL,
		"Think carefully, run the command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "Grok 400 recovery violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)
	require.Equal(t, int32(1), rejectedOnce.Load())
	require.True(t, sawStripped.Load(), "Grok 400 retry still contained rejected xai ciphertext")

	got, err := os.ReadFile(filepath.Join(inv.workDir, "grok_rec.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runCacheUsageAndDiagCell drives one real CLI text exchange against an
// upstream emitting non-zero cache read, cache creation TTL breakdown, and
// reasoning token usage, asserting exact settled UsageLog counters, observed
// UpstreamResponseModel, and ProtocolConversion diagnostics.
func runCacheUsageAndDiagCell(t *testing.T, labRoot string, route clientLabRoute, fixtureKind string) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug+"_"+fixtureKind, clientLabScenarioCacheUsageDiag)
	textQ, _ := json.Marshal("Cache usage verified: " + token)
	modelQ, _ := json.Marshal(route.provider.upstreamModel)

	var (
		upSSE      string
		wantUsage  expectedLabUsage
		wantScheme string
	)
	switch fixtureKind {
	case "anthropic_ttl":
		wantScheme = ir.SchemeAnthropic
		upSSE = strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_cache_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":100,"cache_creation_input_tokens":80,"cache_read_input_tokens":50,"cache_creation":{"ephemeral_5m_input_tokens":30,"ephemeral_1h_input_tokens":50},"output_tokens":1}}}`, modelQ),
			"",
			"event: content_block_start",
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			"",
			"event: content_block_delta",
			fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%s}}`, textQ),
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":25}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		}, "\n")
		wantUsage = expectedLabUsage{
			InputTokens:           100,
			OutputTokens:          25,
			CacheReadTokens:       50,
			CacheCreationTokens:   80,
			CacheCreation5mTokens: 30,
			CacheCreation1hTokens: 50,
			UpstreamResponseModel: route.provider.upstreamModel,
		}

	case "openai_ttl":
		wantScheme = ir.SchemeOpenAI
		w30, w12 := 15, 25
		upSSE = strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_cache_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_cache_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			"",
			"event: response.content_part.added",
			`data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_cache_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`,
			"",
			"event: response.output_text.delta",
			fmt.Sprintf(`data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_cache_1","output_index":0,"content_index":0,"delta":%s}`, textQ),
			"",
			"event: response.output_text.done",
			fmt.Sprintf(`data: {"type":"response.output_text.done","sequence_number":4,"item_id":"msg_cache_1","output_index":0,"content_index":0,"text":%s}`, textQ),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"msg_cache_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}}`, textQ),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":6,"response":{"id":"resp_cache_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"msg_cache_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}],"usage":{"input_tokens":200,"output_tokens":30,"total_tokens":230,"input_tokens_details":{"cached_tokens":60,"cache_write_tokens":40,"cache_write_tokens_details":{"ttl_30m_tokens":15,"ttl_12h_tokens":25}},"output_tokens_details":{"reasoning_tokens":10}}}}`, modelQ, textQ),
			"",
			"",
		}, "\n")
		wantUsage = expectedLabUsage{
			InputTokens:            100,
			OutputTokens:           30,
			CacheReadTokens:        60,
			CacheCreationTokens:    40,
			CacheCreation30mTokens: &w30,
			CacheCreation12hTokens: &w12,
			UpstreamResponseModel:  route.provider.upstreamModel,
		}

	case "deepseek_alias":
		upSSE = strings.Join([]string{
			fmt.Sprintf(`data: {"id":"chatcmpl_ds_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","content":%s},"finish_reason":null}]}`, modelQ, textQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_ds_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, modelQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_ds_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":18,"total_tokens":138,"prompt_cache_hit_tokens":45,"prompt_cache_miss_tokens":75}}`, modelQ),
			"",
			"data: [DONE]",
			"",
			"",
		}, "\n")
		wantUsage = expectedLabUsage{
			InputTokens:           75,
			OutputTokens:          18,
			CacheReadTokens:       45,
			UpstreamResponseModel: route.provider.upstreamModel,
		}

	case "gemini_cached":
		wantScheme = ir.SchemeGemini
		upSSE = fmt.Sprintf(
			"data: {\"responseId\":\"gem_cache_1\",\"modelVersion\":%s,\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%s}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":150,\"cachedContentTokenCount\":55,\"candidatesTokenCount\":20,\"thoughtsTokenCount\":8,\"totalTokenCount\":178}}\n\n",
			modelQ, textQ,
		)
		wantUsage = expectedLabUsage{
			InputTokens:           95,
			OutputTokens:          28,
			CacheReadTokens:       55,
			UpstreamResponseModel: route.provider.upstreamModel,
		}

	default:
		t.Fatalf("unknown cache fixture kind %q", fixtureKind)
	}

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "clientlab_cache_usage_" + fixtureKind,
			Default: testkit.Reply{Raw: upSSE},
		},
		Validation: route.provider.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Acknowledge cache test.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.finalText, token)

	logs := lab.UsageLogs()
	require.Equal(t, gen200, len(logs))
	lastLog := logs[len(logs)-1]
	assertClientLabUsageRow(t, lastLog, wantUsage, route.slug+"/"+fixtureKind)
	wantMode := ""
	if !route.isNative {
		wantMode = telemetry.ConversionModeIRConverted
	}
	assertClientLabProtocolConversion(t, lastLog, wantMode,
		route.profile.clientProtocol, route.provider.upstreamProtocol, wantScheme)
}
