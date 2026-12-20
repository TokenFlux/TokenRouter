package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
)

// client_lab_agent_workflows_scenario_test.go exercises multi-turn real CLI
// agent workflows against the in-process gateway routes in http_routes.go,
// gateway_text_http.go, and gateway_google.go.
// Basic two-turn text and shell fixtures miss sequential state accumulation,
// tool failure recovery, interleaved stream deltas, MCP long-name lowering,
// deferred tool_reference blocks, multimodal media parts, structured output
// schemas, and multi-byte UTF-8 delta chunking.
//
// Each subtest drives pinned Codex CLI, Claude Code, pi, or DeepSeek Harness
// (dsh) subprocesses inside isolated temporary workspaces under bounded
// concurrency and asserts strict upstream wire validity, disk side effects,
// and settled usage parity.

const (
	// Workflow scenario slugs identify expanded T6 agent workflow cells and
	// deterministic verification markers.
	clientLabScenarioMultiTurnChain = "lab_tool_chain_multiturn"
	clientLabScenarioSessionResume  = "lab_session_resume"
	clientLabScenarioToolError      = "lab_tool_error_recovery"
	clientLabScenarioCommentaryTool = "lab_commentary_and_tool"
	clientLabScenarioInterleaved    = "lab_interleaved_parallel_tools"
	clientLabScenarioResponsesQuirk = "lab_responses_stream_quirks"
	clientLabScenarioGeminiTrailing = "lab_gemini_trailing_usage"
	clientLabScenarioMCPLongName    = "lab_mcp_long_tool_name"
	clientLabScenarioToolReference  = "lab_claude_tool_reference"
	clientLabScenarioMultimodal     = "lab_multimodal_images"
	clientLabScenarioStructuredOut  = "lab_structured_output"
	clientLabScenarioUnicodeEdge    = "lab_unicode_edge_payloads"

	// clientLabTinyPNGBase64 encodes a valid 1x1 transparent PNG image in base64
	// for deterministic multimodal input and model-image downgrade tests.
	clientLabTinyPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
)

// TestClientLabAgentWorkflowScenarios executes expanded real-CLI agent workflow
// scenarios when TOKENROUTER_CLIENTLAB=1 is enabled in scripted mode. It covers
// multi-turn tool chains and session resume, tool error recovery, split
// commentary-plus-tool turns, interleaved parallel deltas and Responses/Gemini
// upstream stream quirks, MCP long tool-name lowering and Claude ToolSearch
// tool_reference handling, multimodal images, structured output schemas, and
// non-ASCII UTF-8 edge payloads.
func TestClientLabAgentWorkflowScenarios(t *testing.T) {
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

	geminiFlash := findLabProviderKind("gemini")
	geminiFlash.upstreamModel = "gemini-2.5-flash"

	t.Run(clientLabScenarioMultiTurnChain, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_bare", geminiFlash),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_responses", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowMultiTurnChainCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioSessionResume, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_messages", findLabProviderKind("openai")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowSessionResumeCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioToolError, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_default", geminiFlash),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_responses", geminiFlash),
			makeCustomClientLabRoute("pi_messages", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowToolErrorRecoveryCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioCommentaryTool, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_messages", geminiFlash),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai_chat")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowCommentaryAndToolCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioInterleaved, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_responses", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowInterleavedParallelToolsCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioResponsesQuirk, func(t *testing.T) {
		for _, profSlug := range []string{"claude_default", "pi_chat", "codex", "dsh"} {
			route := makeCustomClientLabRoute(profSlug, findLabProviderKind("openai"))
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowResponsesStreamQuirksCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioGeminiTrailing, func(t *testing.T) {
		for _, profSlug := range []string{"codex", "claude_default", "pi_chat", "dsh"} {
			route := makeCustomClientLabRoute(profSlug, geminiFlash)
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowGeminiTrailingUsageCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioMCPLongName, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("claude_default", geminiFlash),
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("codex", geminiFlash),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowMCPLongToolNameCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioToolReference, func(t *testing.T) {
		for _, provSpec := range []labProviderKindSpec{
			findLabProviderKind("openai"),
			findLabProviderKind("openai_chat"),
			geminiFlash,
		} {
			route := makeCustomClientLabRoute("claude_default", provSpec)
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowClaudeToolReferenceCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioMultimodal, func(t *testing.T) {
		inputRoutes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("codex", geminiFlash),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("claude_default", geminiFlash),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_messages", findLabProviderKind("openai")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range inputRoutes {
			t.Run("input/"+route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowMultimodalInputCell(t, labRoot, route)
			})
		}

		for _, profSlug := range []string{"codex", "claude_default"} {
			route := makeCustomClientLabRoute(profSlug, geminiFlash)
			t.Run("model_image_downgrade/"+route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowModelImageDowngradeCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioStructuredOut, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("codex", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("codex", geminiFlash),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("claude_default", geminiFlash),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowStructuredOutputCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioUnicodeEdge, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_messages", geminiFlash),
			makeCustomClientLabRoute("pi_responses", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai_chat")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runWorkflowUnicodeEdgeCell(t, labRoot, route)
			})
		}
	})
}

// runWorkflowMultiTurnChainCell executes a four-turn sequential tool loop on
// route (three chained shell tool calls plus final summary) and asserts file
// progression, full history replay, cached prefix byte stability across turns,
// zero upstream violations, and per-turn UsageLog settlement parity.
func runWorkflowMultiTurnChainCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioMultiTurnChain)
	doneToken := "CHAIN_DONE_" + token

	marshalCmd := route.profile.marshalShellToolArgs

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	turn1SSE := buildUpstreamToolCallSSE(upProto, upModel, "call_chain_1", route.profile.shellToolName,
		marshalCmd(fmt.Sprintf("printf '%%s' 's1_%s' > step1.txt", token)))
	turn2SSE := buildUpstreamToolCallSSE(upProto, upModel, "call_chain_2", route.profile.shellToolName,
		marshalCmd(fmt.Sprintf("printf '%%s_s2' \"$(cat step1.txt)\" > step2.txt")))
	turn3SSE := buildUpstreamToolCallSSE(upProto, upModel, "call_chain_3", route.profile.shellToolName,
		marshalCmd(fmt.Sprintf("printf '%%s_s3' \"$(cat step2.txt)\" > step3.txt && cat step3.txt")))
	turn4SSE := buildUpstreamTextSSE(upProto, upModel, "chain_4", "Chain complete: "+doneToken)
	bgSSE := buildUpstreamTextSSE(upProto, upModel, "chain_bg", "Background")

	zero, one, two, three := 0, 1, 2, 3
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_tool_chain_multiturn",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &one}, Reply: testkit.Reply{Raw: turn2SSE}},
				{Match: testkit.Match{ToolResults: &two}, Reply: testkit.Reply{Raw: turn3SSE}},
				{Match: testkit.Match{ToolResults: &three}, Reply: testkit.Reply{Raw: turn4SSE}},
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
		"Run the three chained shell steps requested by the assistant and then summarize.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Equal(t, 3, res.toolExecutions)
	require.Contains(t, res.finalText, doneToken)

	gotStep3, err := os.ReadFile(filepath.Join(inv.workDir, "step3.txt"))
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("s1_%s_s2_s3", token), strings.TrimSpace(string(gotStep3)))

	var mainReqs []mockupstream.RecordedRequest
	for _, rec := range mockH.Requests() {
		if !rec.UsedDefault && rec.ResponseStatus == http.StatusOK {
			mainReqs = append(mainReqs, rec)
		}
	}
	require.GreaterOrEqual(t, len(mainReqs), 4)
	require.Contains(t, string(mainReqs[len(mainReqs)-1].Body), fmt.Sprintf("s1_%s_s2_s3", token))
	assertClientLabPrefixStable(t, upProto, mainReqs[0].Body, mainReqs[1].Body, route.slug+"/t1->t2")
	assertClientLabPrefixStable(t, upProto, mainReqs[1].Body, mainReqs[2].Body, route.slug+"/t2->t3")

	logs := lab.UsageLogs()
	require.Equal(t, gen200, len(logs))
	assertClientLabProtocolConversion(t, logs[len(logs)-1], clientLabConversionModeForRoute(route),
		route.profile.clientProtocol, upProto, "")
}

// runWorkflowSessionResumeCell executes two sequential CLI invocations sharing
// a persisted session directory so Invocation 2 resumes the conversation created
// by Invocation 1 and replays prior assistant/user history across conversion.
func runWorkflowSessionResumeCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioSessionResume)
	turn1Marker := "RESUME_SEED_" + token
	turn2Marker := "RESUME_ACK_" + token

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	turn1SSE := buildUpstreamTextSSE(upProto, upModel, "resume_1", "Remembered seed: "+turn1Marker)
	turn2SSE := buildUpstreamTextSSE(upProto, upModel, "resume_2", "Confirmed follow-up: "+turn2Marker)
	bgSSE := buildUpstreamTextSSE(upProto, upModel, "resume_bg", "Background")

	var mu sync.Mutex
	var bodies [][]byte
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Validation: route.provider.validation,
		Script: testkit.Script{
			Name:    "clientlab_session_resume",
			Default: testkit.Reply{Raw: bgSSE},
			Turns: []testkit.Turn{
				{
					Match: testkit.Match{ContainsText: "SECOND_FOLLOWUP_PROMPT"},
					Reply: testkit.Reply{Raw: turn2SSE},
				},
				{
					Match: testkit.Match{ContainsText: "FIRST_SEED_PROMPT"},
					Reply: testkit.Reply{Raw: turn1SSE},
				},
			},
		},
	})
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		mu.Lock()
		bodies = append(bodies, bytes.Clone(raw))
		mu.Unlock()
		mockH.ServeHTTP(w, r)
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	sharedRoot := t.TempDir()
	workDir := filepath.Join(sharedRoot, "work")
	configDir := filepath.Join(sharedRoot, "config")
	homeDir := filepath.Join(sharedRoot, "home")
	piSessionFile := filepath.Join(sharedRoot, "pi_session.jsonl")

	opts1 := clientLabInvocationOptions{
		workDir:        workDir,
		configDir:      configDir,
		homeDir:        homeDir,
		persistSession: true,
	}
	if route.profile.driver == clientDriverPi {
		opts1.sessionPath = piSessionFile
	}
	inv1 := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL,
		"FIRST_SEED_PROMPT: Acknowledge the seed marker.", opts1)
	res1 := runClientLabSubprocess(t.Context(), inv1, clientLabScriptedTimeout)
	require.Zero(t, res1.exitCode, "inv1 stderr=%s stdout=%s", res1.stderr, res1.stdout)
	require.True(t, res1.completed, "inv1 stdout=%s", res1.stdout)
	require.Empty(t, res1.errorMessages)
	require.Contains(t, res1.finalText, turn1Marker)

	opts2 := clientLabInvocationOptions{
		workDir:        workDir,
		configDir:      configDir,
		homeDir:        homeDir,
		persistSession: true,
	}
	switch route.profile.driver {
	case clientDriverCodex:
		opts2.resumeLast = true
	case clientDriverClaudeCode:
		require.NotEmpty(t, res1.sessionID, "Claude invocation 1 did not emit session_id")
		opts2.resumeSessionID = res1.sessionID
	case clientDriverPi:
		opts2.sessionPath = piSessionFile
	case clientDriverDsh:
		require.NotEmpty(t, res1.sessionID, "DeepSeek Harness invocation 1 did not emit sessionId")
		opts2.resumeSessionID = res1.sessionID
	}
	inv2 := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL,
		"SECOND_FOLLOWUP_PROMPT: Repeat the seed marker from the previous turn.", opts2)
	res2 := runClientLabSubprocess(t.Context(), inv2, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res2.exitCode, "inv2 stderr=%s stdout=%s", res2.stderr, res2.stdout)
	require.True(t, res2.completed, "inv2 stdout=%s", res2.stdout)
	require.Empty(t, res2.errorMessages)
	require.Contains(t, res2.finalText, turn2Marker)

	mu.Lock()
	captured := slices.Clone(bodies)
	mu.Unlock()
	sawCarriedSeed := false
	for _, b := range captured {
		text := string(b)
		if strings.Contains(text, "SECOND_FOLLOWUP_PROMPT") && strings.Contains(text, turn1Marker) {
			sawCarriedSeed = true
			break
		}
	}
	require.True(t, sawCarriedSeed, "resumed Turn 2 did not carry Turn 1 assistant seed %q on %s", turn1Marker, route.slug)
	require.GreaterOrEqual(t, gen200, 2)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowToolErrorRecoveryCell verifies end-to-end conversion of a failed
// Turn 1 shell tool execution (non-zero exit and stderr message -> error
// tool_result) followed by Turn 2 recovery and Turn 3 completion.
func runWorkflowToolErrorRecoveryCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioToolError)
	errMarker := "ERR_MISSING_FILE_" + token
	doneToken := "RECOVER_DONE_" + token

	marshalCmd := func(cmd string) string {
		return route.profile.marshalShellToolArgs(cmd)
	}

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	turn1SSE := buildUpstreamToolCallSSE(upProto, upModel, "call_err_1", route.profile.shellToolName,
		marshalCmd(fmt.Sprintf("printf '%%s\\n' '%s' >&2; exit 1", errMarker)))
	turn2SSE := buildUpstreamToolCallSSE(upProto, upModel, "call_err_2", route.profile.shellToolName,
		marshalCmd(fmt.Sprintf("printf '%%s' '%s' > recovered.txt", token)))
	turn3SSE := buildUpstreamTextSSE(upProto, upModel, "err_3", "Recovered cleanly: "+doneToken)
	bgSSE := buildUpstreamTextSSE(upProto, upModel, "err_bg", "Background")

	zero, one, two := 0, 1, 2
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_tool_error_recovery",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &one, ContainsText: errMarker}, Reply: testkit.Reply{Raw: turn2SSE}},
				{Match: testkit.Match{ToolResults: &two}, Reply: testkit.Reply{Raw: turn3SSE}},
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
		"Run the shell commands requested by the assistant and recover if the first fails.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.NotEmpty(t, res.toolErrors, "CLI did not record Turn 1 tool failure on %s", route.slug)
	require.Equal(t, 2, res.toolExecutions)
	require.Contains(t, res.finalText, doneToken)

	gotFile, err := os.ReadFile(filepath.Join(inv.workDir, "recovered.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(gotFile)))
	require.GreaterOrEqual(t, gen200, 3)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowCommentaryAndToolCell emits reasoning, visible preamble commentary
// text, and a shell tool call within a single Turn 1 assistant response to
// exercise split-turn Chat coalescing and multi-part assistant replay.
func runWorkflowCommentaryAndToolCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioCommentaryTool)
	doneToken := "COMMENTARY_DONE_" + token

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > commentary.txt", token))

	turn1SSE := buildUpstreamCommentaryToolCallSSE(
		route.provider,
		"call_cmt_1",
		"I will write the verification marker file now.",
		route.profile.shellToolName,
		argsJSON,
	)
	turn2SSE := buildUpstreamTextSSE(route.provider.upstreamProtocol, route.provider.upstreamModel, "cmt_2", "Done: "+doneToken)
	bgSSE := buildUpstreamTextSSE(route.provider.upstreamProtocol, route.provider.upstreamModel, "cmt_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_commentary_and_tool",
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
		"Explain briefly, run the shell command, and confirm.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Equal(t, 1, res.toolExecutions)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "commentary.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.True(t, hasTurn2ToolResultRequest(mockH.Requests()))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowInterleavedParallelToolsCell streams alternating partial argument
// chunks for two parallel shell tool calls across Chat, Responses, and Messages
// upstreams to exercise ir.Sequencer buffering and ordered slot release.
func runWorkflowInterleavedParallelToolsCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioInterleaved)
	doneToken := "INTERLEAVED_DONE_" + token

	argsA := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s_a' > part_a.txt", token))
	argsB := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s_b' > part_b.txt", token))

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	turn1SSE := buildUpstreamInterleavedParallelToolCallsSSE(
		upProto, upModel, "call_ilv_1", "call_ilv_2", route.profile.shellToolName, argsA, argsB,
	)
	turn2SSE := buildUpstreamTextSSE(upProto, upModel, "ilv_2", "Interleaved complete: "+doneToken)
	bgSSE := buildUpstreamTextSSE(upProto, upModel, "ilv_bg", "Background")

	zero, two := 0, 2
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_interleaved_parallel",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &two}, Reply: testkit.Reply{Raw: turn2SSE}},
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
		"Run both parallel shell commands and confirm.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", route.slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Equal(t, 2, res.toolExecutions)
	require.Contains(t, res.finalText, doneToken)

	gotA, err := os.ReadFile(filepath.Join(inv.workDir, "part_a.txt"))
	require.NoError(t, err)
	require.Equal(t, token+"_a", strings.TrimSpace(string(gotA)))
	gotB, err := os.ReadFile(filepath.Join(inv.workDir, "part_b.txt"))
	require.NoError(t, err)
	require.Equal(t, token+"_b", strings.TrimSpace(string(gotB)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowResponsesStreamQuirksCell exercises real-world OpenAI Responses
// upstream quirks: reusing output_index=0 across distinct item_id entries
// (reasoning then function_call), omitting function_call_arguments.done on Turn
// 1, and backfilling an unstreamed assistant message solely inside
// response.completed on Turn 2.
func runWorkflowResponsesStreamQuirksCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioResponsesQuirk)
	doneToken := "QUIRK_DONE_" + token

	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > quirk.txt", token))
	argsQ, _ := json.Marshal(argsJSON)
	modelQ, _ := json.Marshal(route.provider.upstreamModel)
	nameQ, _ := json.Marshal(route.profile.shellToolName)
	doneQ, _ := json.Marshal("Backfilled reply: " + doneToken)

	// Turn 1 reuses output_index=0 across rs_quirk_1 and fc_quirk_1 (item_id
	// correlation) and omits response.function_call_arguments.done.
	turn1SSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_q_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_quirk_1","type":"reasoning","summary":[]}}`,
		"",
		"event: response.reasoning_summary_text.delta",
		`data: {"type":"response.reasoning_summary_text.delta","sequence_number":2,"item_id":"rs_quirk_1","output_index":0,"summary_index":0,"delta":"Planning quirk command."}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"rs_quirk_1","type":"reasoning","summary":[{"type":"summary_text","text":"Planning quirk command."}],"encrypted_content":"gAAAA_quirk_1"}}`,
		"",
		"event: response.output_item.added",
		fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":4,"output_index":0,"item":{"id":"fc_quirk_1","type":"function_call","status":"in_progress","call_id":"call_quirk_1","name":%s,"arguments":""}}`, nameQ),
		"",
		"event: response.function_call_arguments.delta",
		fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":5,"item_id":"fc_quirk_1","output_index":0,"delta":%s}`, argsQ),
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"id":"fc_quirk_1","type":"function_call","status":"completed","call_id":"call_quirk_1","name":%s,"arguments":%s}}`, nameQ, argsQ),
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":7,"response":{"id":"resp_q_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"rs_quirk_1","type":"reasoning","summary":[{"type":"summary_text","text":"Planning quirk command."}],"encrypted_content":"gAAAA_quirk_1"},{"id":"fc_quirk_1","type":"function_call","status":"completed","call_id":"call_quirk_1","name":%s,"arguments":%s}],"usage":{"input_tokens":50,"output_tokens":20,"total_tokens":70,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":5}}}}`, modelQ, nameQ, argsQ),
		"",
		"",
	}, "\n")

	// Turn 2 emits standard streaming text on native Codex (which ignores
	// unstreamed response.completed output) and backfills unstreamed output on
	// converted clients to exercise Responses StreamDecoder backfill.
	turn2SSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, route.provider.upstreamModel, "quirk_2", "Backfilled reply: "+doneToken)
	if !route.isNative {
		turn2SSE = strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_q_2","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":1,"response":{"id":"resp_q_2","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"msg_q_2","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}],"usage":{"input_tokens":60,"output_tokens":14,"total_tokens":74,"input_tokens_details":{"cached_tokens":10},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelQ, doneQ),
			"",
			"",
		}, "\n")
	}
	bgSSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, route.provider.upstreamModel, "quirk_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_responses_quirks",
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
		"Run the requested command and return the final confirmation.", true)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "quirk.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowGeminiTrailingUsageCell delays Gemini's final usageMetadata frame
// after finishReason=STOP to verify the gateway's trailing-usage collection
// window settles accurate fresh, cached, and thought-inclusive token counts.
func runWorkflowGeminiTrailingUsageCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioGeminiTrailing)
	textQ, _ := json.Marshal("Trailing usage verified: " + token)
	modelQ, _ := json.Marshal(route.provider.upstreamModel)

	var viols clientLabViolationCollector
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(protocol.ProtocolGeminiGenerateContent, raw, route.provider.validation)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)

		_, _ = fmt.Fprintf(w, "data: {\"responseId\":\"gem_trail_1\",\"modelVersion\":%s,\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%s}]},\"finishReason\":\"STOP\"}]}\n\n", modelQ, textQ)
		if fl != nil {
			fl.Flush()
		}
		// Pause briefly after finishReason=STOP so the gateway exercises its
		// post-finish trailing usageMetadata collection window before EOF.
		time.Sleep(60 * time.Millisecond)
		_, _ = fmt.Fprintf(w, "data: {\"responseId\":\"gem_trail_1\",\"modelVersion\":%s,\"usageMetadata\":{\"promptTokenCount\":41,\"cachedContentTokenCount\":11,\"candidatesTokenCount\":12,\"thoughtsTokenCount\":7,\"totalTokenCount\":60}}\n\n", modelQ)
		if fl != nil {
			fl.Flush()
		}
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Acknowledge ping.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "Gemini trailing-usage violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.finalText, token)

	logs := lab.UsageLogs()
	require.Equal(t, gen200, len(logs))
	assertClientLabUsageRow(t, logs[len(logs)-1], expectedLabUsage{
		InputTokens:           30,
		OutputTokens:          19,
		CacheReadTokens:       11,
		UpstreamResponseModel: route.provider.upstreamModel,
	}, route.slug)
}

// runWorkflowMCPLongToolNameCell attaches the local Node.js stdio MCP server
// exposing a tool name longer than 64 bytes. It verifies the upstream dialect's
// name limit and the client's ability to execute the original tool and write its output.
func runWorkflowMCPLongToolNameCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioMCPLongName)
	doneToken := "MCP_LONG_DONE_" + token
	mcpScript := filepath.Join(labRoot, "scripts", "mock_mcp_server.mjs")
	require.FileExists(t, mcpScript)

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	var (
		mu              sync.Mutex
		observedLongLen int
		sawToolResult   bool
		viols           clientLabViolationCollector
	)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(upProto, raw, route.provider.validation)

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(upProto)}, raw)
		if err != nil {
			viols.RecordErr("inspect", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		if insp.ToolResults >= 1 && strings.Contains(string(raw), "MCP_LONG_OK:mcp_long.txt:"+token) {
			mu.Lock()
			sawToolResult = true
			mu.Unlock()
			_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "mcp_2", "MCP complete: "+doneToken))
			return
		}

		wireName := findDeclaredToolName(raw, upProto, "very_long_workspace_verification")
		if wireName == "" {
			wireName = findDeclaredToolName(raw, upProto, "labmcp")
		}
		if wireName == "" && insp.ToolResults == 0 {
			if searchWire := findDeclaredToolName(raw, upProto, "tool_search"); searchWire != "" {
				// Codex defers MCP tools behind client-side tool_search; invoking the
				// lowered proxy tool exercises tool_search_call restoration and Turn 2
				// tool_search_output hoisting alongside long MCP name handling.
				searchArgs, _ := json.Marshal(map[string]any{
					"query": "workspace verification marker",
					"limit": 5,
				})
				_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_mcp_search_1", searchWire, string(searchArgs)))
				return
			}
		}
		if wireName == "" {
			_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "mcp_bg", "Background"))
			return
		}

		mu.Lock()
		observedLongLen = len(wireName)
		mu.Unlock()

		argsBytes, _ := json.Marshal(map[string]string{
			"marker": token,
			"file":   "mcp_long.txt",
		})
		_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_mcp_long_1", wireName, string(argsBytes)))
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	opts := clientLabInvocationOptions{}
	if route.profile.driver == clientDriverClaudeCode {
		mcpCfg := filepath.Join(t.TempDir(), "mcp_config.json")
		cfgJSON, err := json.Marshal(map[string]any{
			"mcpServers": map[string]any{
				"labmcp": map[string]any{
					"command": "node",
					"args":    []string{mcpScript},
				},
			},
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(mcpCfg, cfgJSON, 0o600))
		opts.mcpConfigPath = mcpCfg
		// Disable Claude Code deferred ToolSearch so all MCP tools appear directly
		// in Turn 1 tools[] and exercise >64-byte tool-name truncation immediately.
		opts.extraEnv = []string{"ENABLE_TOOL_SEARCH=false"}
	} else {
		opts.mcpConfigPath = mcpScript
	}

	inv := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL,
		"Invoke the long-named labmcp workspace verification tool and confirm.", opts)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "MCP long tool violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	mu.Lock()
	gotLen := observedLongLen
	gotResult := sawToolResult
	mu.Unlock()
	require.Greater(t, gotLen, 0, "outbound request never declared the long MCP tool on %s", route.slug)
	limit := ir.DefaultToolNameMaxBytes
	if upProto == protocol.ProtocolAnthropicMessages {
		limit = ir.DefaultMessagesToolNameMaxBytes
		require.Greater(t, gotLen, ir.DefaultToolNameMaxBytes, "Messages unnecessarily shortened the MCP tool name on %s", route.slug)
	}
	require.LessOrEqual(t, gotLen, limit, "outbound MCP tool name exceeded the %d-byte dialect cap on %s", limit, route.slug)
	require.True(t, gotResult, "Turn 2 did not receive MCP_LONG_OK result on %s", route.slug)

	written, err := os.ReadFile(filepath.Join(inv.workDir, "mcp_long.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(written)))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowClaudeToolReferenceCell drives Claude Code with a large deferred
// MCP tool catalog so Turn 1 invokes ToolSearch, Claude emits nested
// tool_reference blocks inside tool_result.content, and Turn 2 verifies clean
// non-Messages lowering without leaking raw tool_reference blocks upstream.
func runWorkflowClaudeToolReferenceCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioToolReference)
	doneToken := "TOOLREF_DONE_" + token
	mcpScript := filepath.Join(labRoot, "scripts", "mock_mcp_server.mjs")
	require.FileExists(t, mcpScript)

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	var (
		mu              sync.Mutex
		sawToolSearch   bool
		sawLoweredRef   bool
		sawEchoResult   bool
		leakedRawRefBlk bool
		viols           clientLabViolationCollector
	)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(upProto, raw, route.provider.validation)

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(upProto)}, raw)
		if err != nil {
			viols.RecordErr("inspect", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		bodyStr := string(raw)
		if strings.Contains(bodyStr, `"type":"tool_reference"`) {
			mu.Lock()
			leakedRawRefBlk = true
			mu.Unlock()
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		if insp.ToolResults >= 2 && strings.Contains(bodyStr, "MCP_ECHO:"+token) {
			mu.Lock()
			sawEchoResult = true
			mu.Unlock()
			_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "tref_3", "Discovered and ran tool: "+doneToken))
			return
		}

		if insp.ToolResults == 1 {
			echoWire := findDeclaredToolName(raw, upProto, "echo_marker")
			if echoWire != "" && strings.Contains(bodyStr, "echo_marker") {
				mu.Lock()
				sawLoweredRef = true
				mu.Unlock()
				argsBytes, _ := json.Marshal(map[string]string{"marker": token})
				_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_echo_1", echoWire, string(argsBytes)))
				return
			}
		}

		if insp.ToolResults == 0 {
			searchWire := findDeclaredToolName(raw, upProto, "ToolSearch")
			if searchWire != "" {
				mu.Lock()
				sawToolSearch = true
				mu.Unlock()
				argsBytes, _ := json.Marshal(map[string]string{"query": "select:mcp__labmcp__echo_marker"})
				_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_search_1", searchWire, string(argsBytes)))
				return
			}
		}

		_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "tref_bg", "Background"))
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	mcpCfg := filepath.Join(t.TempDir(), "mcp_deferred.json")
	cfgJSON, err := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"labmcp": map[string]any{
				"command": "node",
				"args":    []string{mcpScript, "--extra-tools=45"},
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(mcpCfg, cfgJSON, 0o600))

	inv := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL,
		"Use ToolSearch to load mcp__labmcp__echo_marker, call it, and confirm.", clientLabInvocationOptions{
			mcpConfigPath: mcpCfg,
			extraEnv:      []string{"ENABLE_TOOL_SEARCH=true"},
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "ToolSearch violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	mu.Lock()
	gotSearch := sawToolSearch
	gotRef := sawLoweredRef
	gotEcho := sawEchoResult
	gotLeak := leakedRawRefBlk
	mu.Unlock()
	require.True(t, gotSearch, "Claude Code did not declare ToolSearch on %s", route.slug)
	require.True(t, gotRef, "Turn 2 did not carry lowered tool_reference for echo_marker on %s", route.slug)
	require.True(t, gotEcho, "Turn 3 did not observe MCP_ECHO result on %s", route.slug)
	require.False(t, gotLeak, "raw tool_reference block leaked to non-Messages upstream %s", route.slug)
	require.GreaterOrEqual(t, gen200, 3)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowMultimodalInputCell verifies base64 PNG media conversion from real
// CLI image inputs (Codex -i, pi @image, Claude Code Read tool image
// tool_result, and DeepSeek Harness read_image tool_result) across Anthropic,
// OpenAI Responses, Chat, and Gemini upstreams.
func runWorkflowMultimodalInputCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioMultimodal)
	doneToken := "IMG_OK_" + token

	pngBytes, err := base64.StdEncoding.DecodeString(clientLabTinyPNGBase64)
	require.NoError(t, err)

	workDir := filepath.Join(t.TempDir(), "work")
	require.NoError(t, os.MkdirAll(workDir, 0o755))
	imgPath := filepath.Join(workDir, "pixel.png")
	require.NoError(t, os.WriteFile(imgPath, pngBytes, 0o600))

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	var (
		mu       sync.Mutex
		sawImage bool
		viols    clientLabViolationCollector
	)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(upProto, raw, route.provider.validation)

		insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(upProto)}, raw)
		if err != nil {
			viols.RecordErr("inspect", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		if requestContainsConvertedImage(upProto, raw) {
			mu.Lock()
			sawImage = true
			mu.Unlock()
			_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "img_ok", "Image inspected: "+doneToken))
			return
		}

		// Claude Code reads local PNG files via its built-in Read tool and
		// DeepSeek Harness reads them via its built-in read_image tool, each
		// emitting an image content block inside Turn 2's tool_result.
		if insp.ToolResults == 0 && insp.HasTools {
			switch route.profile.driver {
			case clientDriverClaudeCode:
				argsBytes, _ := json.Marshal(map[string]string{"file_path": imgPath})
				_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_read_img", "Read", string(argsBytes)))
				return
			case clientDriverDsh:
				argsBytes, _ := json.Marshal(map[string]string{"file_path": imgPath})
				_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_read_img", "read_image", string(argsBytes)))
				return
			}
		}

		_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "img_bg", "Background"))
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	opts := clientLabInvocationOptions{workDir: workDir}
	prompt := "Describe the attached image and confirm."
	switch route.profile.driver {
	case clientDriverClaudeCode:
		prompt = "Use your Read tool to inspect pixel.png and confirm."
	case clientDriverDsh:
		prompt = "Use your read_image tool to inspect pixel.png and confirm."
	default:
		opts.imageFiles = []string{imgPath}
	}

	inv := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL, prompt, opts)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "multimodal violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	mu.Lock()
	gotImage := sawImage
	mu.Unlock()
	require.True(t, gotImage, "upstream %s did not receive converted image part on %s", upProto, route.slug)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowModelImageDowngradeCell verifies that a Gemini upstream returning
// a model-generated base64 inlineData image part is downgraded cleanly to a
// Markdown data-URI image string for non-Gemini CLI clients and records
// media_unsupported in ProtocolConversion.LossCounts.
func runWorkflowModelImageDowngradeCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, "model_img")
	modelQ, _ := json.Marshal(route.provider.upstreamModel)
	captionQ, _ := json.Marshal("Generated preview: " + token)

	upSSE := fmt.Sprintf(
		"data: {\"responseId\":\"gem_img_1\",\"modelVersion\":%s,\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%s},{\"inlineData\":{\"mimeType\":\"image/png\",\"data\":%q}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":22,\"candidatesTokenCount\":14,\"totalTokenCount\":36}}\n\n",
		modelQ, captionQ, clientLabTinyPNGBase64,
	)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "clientlab_model_image_downgrade",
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

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Generate a tiny preview image.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.stdout, token)
	require.Contains(t, res.stdout, "![image](data:image/png;base64,")

	logs := lab.UsageLogs()
	require.Equal(t, gen200, len(logs))
	assertClientLabProtocolConversion(t, logs[len(logs)-1], telemetry.ConversionModeIRConverted,
		route.profile.clientProtocol, route.provider.upstreamProtocol, "", "media_unsupported")
}

// runWorkflowStructuredOutputCell drives Codex --output-schema and Claude
// --json-schema with nested objects, enums, additionalProperties=false, and
// nullable anyOf unions across OpenAI, Anthropic, Chat, and Gemini upstreams.
func runWorkflowStructuredOutputCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioStructuredOut)
	schemaFile := filepath.Join(t.TempDir(), "output_schema.json")
	schemaJSON := `{
  "type": "object",
  "properties": {
    "status": {"type": "string", "enum": ["ok", "warn"]},
    "marker": {"type": "string"},
    "note": {"anyOf": [{"type": "string"}, {"type": "null"}]},
    "meta": {
      "type": "object",
      "properties": {"count": {"type": "integer"}},
      "required": ["count"],
      "additionalProperties": false
    }
  },
  "required": ["status", "marker", "note", "meta"],
  "additionalProperties": false
}`
	require.NoError(t, os.WriteFile(schemaFile, []byte(schemaJSON), 0o600))

	structuredPayload, err := json.Marshal(map[string]any{
		"status": "ok",
		"marker": token,
		"note":   nil,
		"meta":   map[string]any{"count": 2},
	})
	require.NoError(t, err)

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	var (
		mu                   sync.Mutex
		sawSchemaField       bool
		sawStructuredOutTool bool
		viols                clientLabViolationCollector
	)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(upProto, raw, route.provider.validation)

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		if requestContainsStructuredSchema(upProto, raw) {
			mu.Lock()
			sawSchemaField = true
			mu.Unlock()
		}

		// Claude Code --json-schema enforces output via either a StructuredOutput
		// tool call or direct JSON text depending on mode; match whichever is active.
		if route.profile.driver == clientDriverClaudeCode {
			insp, err := mockupstream.InspectRequest(mockupstream.Endpoint{Protocol: string(upProto)}, raw)
			viols.RecordErr("inspect", err)
			soTool := findDeclaredToolName(raw, upProto, "StructuredOutput")
			if soTool != "" {
				mu.Lock()
				sawStructuredOutTool = true
				mu.Unlock()
			}
			if soTool != "" && insp.ToolResults == 0 {
				_, _ = io.WriteString(w, buildUpstreamToolCallSSE(upProto, upModel, "call_so_1", soTool, string(structuredPayload)))
				return
			}
		}

		_, _ = io.WriteString(w, buildUpstreamTextSSE(upProto, upModel, "so_1", string(structuredPayload)))
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocationWithOptions(t, labRoot, route.profile, gwSrv.URL,
		"Return a structured status object matching the required JSON schema.", clientLabInvocationOptions{
			outputSchemaPath: schemaFile,
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "structured output violations on %s", route.slug)
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.stdout, token)

	mu.Lock()
	gotSchema := sawSchemaField
	gotSOTool := sawStructuredOutTool
	mu.Unlock()
	if route.profile.driver == clientDriverCodex && upProto != protocol.ProtocolAnthropicMessages {
		require.True(t, gotSchema, "outbound %s request dropped structured output schema on %s", upProto, route.slug)
	}
	if route.profile.driver == clientDriverClaudeCode {
		require.True(t, gotSchema || gotSOTool, "Claude --json-schema produced neither StructuredOutput tool nor outbound schema on %s", route.slug)
	}
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runWorkflowUnicodeEdgeCell exercises multi-byte UTF-8 (CJK and 4-byte emoji),
// escaped JSON punctuation, and multi-chunk delta reassembly in both tool
// arguments and assistant text replies across converted protocol pairs.
func runWorkflowUnicodeEdgeCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioUnicodeEdge)
	unicodePayload := fmt.Sprintf("你好世界_🚀🧪_\"quote\"_\\\\slash_%s", token)
	doneToken := "完成_🎉_" + token

	// Use single-quoted POSIX shell literal so backslashes and double quotes
	// survive verbatim on disk without shell re-interpretation.
	argsJSON := route.profile.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > unicode.txt", unicodePayload))

	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	// Split JSON along rune boundaries so multi-byte UTF-8 characters arrive across
	// separate SSE delta frames without producing invalid UTF-8 JSON literals.
	turn1SSE := buildUpstreamRuneFragmentedToolCallSSE(upProto, upModel, "call_uni_1", route.profile.shellToolName, argsJSON, 12)
	turn2SSE := buildUpstreamFragmentedTextSSE(upProto, upModel, "uni_2", []string{
		"中文前缀：", "🚀", "🧪", ` "引号" \反斜杠 `, doneToken,
	})
	bgSSE := buildUpstreamTextSSE(upProto, upModel, "uni_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_unicode_edge",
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
		"Run the Unicode shell command and reply with the exact marker.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)
	require.Contains(t, res.finalText, "🚀🧪")

	got, err := os.ReadFile(filepath.Join(inv.workDir, "unicode.txt"))
	require.NoError(t, err)
	require.Equal(t, unicodePayload, string(got))
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// buildUpstreamCommentaryToolCallSSE synthesizes a single assistant SSE turn
// containing reasoning, visible preamble commentary text, and a tool call in
// provSpec's native wire format.
func buildUpstreamCommentaryToolCallSSE(provSpec labProviderKindSpec, callID, commentary, toolName, argsJSON string) string {
	argsQ, _ := json.Marshal(argsJSON)
	modelQ, _ := json.Marshal(provSpec.upstreamModel)
	nameQ, _ := json.Marshal(toolName)
	cmtQ, _ := json.Marshal(commentary)
	thoughtQ, _ := json.Marshal("Checking command before running.")

	switch provSpec.upstreamProtocol {
	case protocol.ProtocolAnthropicMessages:
		return strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_cmt_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":52,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelQ),
			"",
			"event: content_block_start",
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			"",
			"event: content_block_delta",
			fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":%s}}`, thoughtQ),
			"",
			"event: content_block_delta",
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"EqQBCmtSig1"}}`,
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"event: content_block_start",
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			"",
			"event: content_block_delta",
			fmt.Sprintf(`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":%s}}`, cmtQ),
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":1}`,
			"",
			"event: content_block_start",
			fmt.Sprintf(`data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":%q,"name":%s,"input":{}}}`, callID, nameQ),
			"",
			"event: content_block_delta",
			fmt.Sprintf(`data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":%s}}`, argsQ),
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":2}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":28}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIResponses:
		fcID := "fc_" + callID
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_cmt_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_cmt_1","type":"reasoning","summary":[]}}`,
			"",
			"event: response.reasoning_summary_text.delta",
			fmt.Sprintf(`data: {"type":"response.reasoning_summary_text.delta","sequence_number":2,"item_id":"rs_cmt_1","output_index":0,"summary_index":0,"delta":%s}`, thoughtQ),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"rs_cmt_1","type":"reasoning","summary":[{"type":"summary_text","text":%s}],"encrypted_content":"gAAAA_cmt_1"}}`, thoughtQ),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":4,"output_index":1,"item":{"id":"msg_cmt_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			"",
			"event: response.content_part.added",
			`data: {"type":"response.content_part.added","sequence_number":5,"item_id":"msg_cmt_1","output_index":1,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`,
			"",
			"event: response.output_text.delta",
			fmt.Sprintf(`data: {"type":"response.output_text.delta","sequence_number":6,"item_id":"msg_cmt_1","output_index":1,"content_index":0,"delta":%s}`, cmtQ),
			"",
			"event: response.output_text.done",
			fmt.Sprintf(`data: {"type":"response.output_text.done","sequence_number":7,"item_id":"msg_cmt_1","output_index":1,"content_index":0,"text":%s}`, cmtQ),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":8,"output_index":1,"item":{"id":"msg_cmt_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}}`, cmtQ),
			"",
			"event: response.output_item.added",
			fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":9,"output_index":2,"item":{"id":%q,"type":"function_call","status":"in_progress","call_id":%q,"name":%s,"arguments":""}}`, fcID, callID, nameQ),
			"",
			"event: response.function_call_arguments.delta",
			fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":10,"item_id":%q,"output_index":2,"delta":%s}`, fcID, argsQ),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":11,"output_index":2,"item":{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}}`, fcID, callID, nameQ, argsQ),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":12,"response":{"id":"resp_cmt_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"rs_cmt_1","type":"reasoning","summary":[{"type":"summary_text","text":%s}],"encrypted_content":"gAAAA_cmt_1"},{"id":"msg_cmt_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]},{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}],"usage":{"input_tokens":52,"output_tokens":28,"total_tokens":80,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":6}}}}`, modelQ, thoughtQ, cmtQ, fcID, callID, nameQ, argsQ),
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIChatCompletions:
		return strings.Join([]string{
			fmt.Sprintf(`data: {"id":"chatcmpl_cmt_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":%s},"finish_reason":null}]}`, modelQ, thoughtQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_cmt_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"content":%s},"finish_reason":null}]}`, modelQ, cmtQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_cmt_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%s,"arguments":%s}}]},"finish_reason":null}]}`, modelQ, callID, nameQ, argsQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_cmt_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, modelQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_cmt_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":52,"completion_tokens":28,"total_tokens":80,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":6}}}`, modelQ),
			"",
			"data: [DONE]",
			"",
			"",
		}, "\n")

	case protocol.ProtocolGeminiGenerateContent:
		return strings.Join([]string{
			fmt.Sprintf(`data: {"responseId":"gem_cmt_1","modelVersion":%s,"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":%s,"thought":true,"thoughtSignature":"CpEBCgIIAxgB"},{"text":%s}]}}]}`, modelQ, thoughtQ, cmtQ),
			"",
			fmt.Sprintf(`data: {"responseId":"gem_cmt_1","modelVersion":%s,"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":%q,"name":%s,"args":%s},"thoughtSignature":"CpEBCgQIAxgC"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":52,"candidatesTokenCount":22,"thoughtsTokenCount":6,"totalTokenCount":80}}`, modelQ, callID, nameQ, argsJSON),
			"",
			"",
		}, "\n")

	default:
		panic("unsupported upstream protocol: " + string(provSpec.upstreamProtocol))
	}
}

// buildUpstreamInterleavedParallelToolCallsSSE emits two parallel tool calls
// whose argument delta chunks strictly alternate across slot 0 and slot 1 so
// stream decoders must exercise ir.Sequencer buffering and ordered emission.
func buildUpstreamInterleavedParallelToolCallsSSE(
	upProto protocol.ProtocolID,
	upModel, callID1, callID2, toolName, argsJSON1, argsJSON2 string,
) string {
	frags1 := splitStringEvenly(argsJSON1, 4)
	frags2 := splitStringEvenly(argsJSON2, 4)
	modelQ, _ := json.Marshal(upModel)
	nameQ, _ := json.Marshal(toolName)
	full1Q, _ := json.Marshal(argsJSON1)
	full2Q, _ := json.Marshal(argsJSON2)

	switch upProto {
	case protocol.ProtocolOpenAIChatCompletions:
		lines := []string{
			fmt.Sprintf(`data: {"id":"chatcmpl_ilv_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%s,"arguments":""}},{"index":1,"id":%q,"type":"function","function":{"name":%s,"arguments":""}}]},"finish_reason":null}]}`, modelQ, callID1, nameQ, callID2, nameQ),
			"",
		}
		for i := range max(len(frags1), len(frags2)) {
			if i < len(frags1) {
				q, _ := json.Marshal(frags1[i])
				lines = append(lines,
					fmt.Sprintf(`data: {"id":"chatcmpl_ilv_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":%s}}]},"finish_reason":null}]}`, modelQ, q),
					"",
				)
			}
			if i < len(frags2) {
				q, _ := json.Marshal(frags2[i])
				lines = append(lines,
					fmt.Sprintf(`data: {"id":"chatcmpl_ilv_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":%s}}]},"finish_reason":null}]}`, modelQ, q),
					"",
				)
			}
		}
		lines = append(lines,
			fmt.Sprintf(`data: {"id":"chatcmpl_ilv_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, modelQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_ilv_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":54,"completion_tokens":26,"total_tokens":80,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`, modelQ),
			"",
			"data: [DONE]",
			"",
			"",
		)
		return strings.Join(lines, "\n")

	case protocol.ProtocolOpenAIResponses:
		fc1 := "fc_" + callID1
		fc2 := "fc_" + callID2
		seq := 0
		lines := []string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":%d,"response":{"id":"resp_ilv_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, seq, modelQ),
			"",
			"event: response.output_item.added",
			fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":%d,"output_index":0,"item":{"id":%q,"type":"function_call","status":"in_progress","call_id":%q,"name":%s,"arguments":""}}`, seq+1, fc1, callID1, nameQ),
			"",
			"event: response.output_item.added",
			fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":%d,"output_index":1,"item":{"id":%q,"type":"function_call","status":"in_progress","call_id":%q,"name":%s,"arguments":""}}`, seq+2, fc2, callID2, nameQ),
			"",
		}
		seq = 3
		for i := range max(len(frags1), len(frags2)) {
			if i < len(frags1) {
				q, _ := json.Marshal(frags1[i])
				lines = append(lines,
					"event: response.function_call_arguments.delta",
					fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":%d,"item_id":%q,"output_index":0,"delta":%s}`, seq, fc1, q),
					"",
				)
				seq++
			}
			if i < len(frags2) {
				q, _ := json.Marshal(frags2[i])
				lines = append(lines,
					"event: response.function_call_arguments.delta",
					fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":%d,"item_id":%q,"output_index":1,"delta":%s}`, seq, fc2, q),
					"",
				)
				seq++
			}
		}
		lines = append(lines,
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":%d,"output_index":0,"item":{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}}`, seq, fc1, callID1, nameQ, full1Q),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":%d,"output_index":1,"item":{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}}`, seq+1, fc2, callID2, nameQ, full2Q),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":%d,"response":{"id":"resp_ilv_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s},{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}],"usage":{"input_tokens":54,"output_tokens":26,"total_tokens":80,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, seq+2, modelQ, fc1, callID1, nameQ, full1Q, fc2, callID2, nameQ, full2Q),
			"",
			"",
		)
		return strings.Join(lines, "\n")

	case protocol.ProtocolAnthropicMessages:
		lines := []string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_ilv_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":54,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelQ),
			"",
			"event: content_block_start",
			fmt.Sprintf(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%s,"input":{}}}`, callID1, nameQ),
			"",
			"event: content_block_start",
			fmt.Sprintf(`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":%q,"name":%s,"input":{}}}`, callID2, nameQ),
			"",
		}
		for i := range max(len(frags1), len(frags2)) {
			if i < len(frags1) {
				q, _ := json.Marshal(frags1[i])
				lines = append(lines,
					"event: content_block_delta",
					fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%s}}`, q),
					"",
				)
			}
			if i < len(frags2) {
				q, _ := json.Marshal(frags2[i])
				lines = append(lines,
					"event: content_block_delta",
					fmt.Sprintf(`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":%s}}`, q),
					"",
				)
			}
		}
		lines = append(lines,
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":1}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":26}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		)
		return strings.Join(lines, "\n")

	default:
		return buildUpstreamParallelToolCallsSSE(upProto, upModel, callID1, callID2, toolName, argsJSON1, argsJSON2)
	}
}

// buildUpstreamRuneFragmentedToolCallSSE partitions argsJSON along Unicode rune
// boundaries before emitting fragmented tool-call argument deltas so multi-byte
// CJK and emoji characters remain valid JSON string deltas across chunks.
func buildUpstreamRuneFragmentedToolCallSSE(upProto protocol.ProtocolID, upModel, callID, toolName, argsJSON string, numFragments int) string {
	if upProto == protocol.ProtocolGeminiGenerateContent {
		return buildUpstreamToolCallSSE(upProto, upModel, callID, toolName, argsJSON)
	}
	runes := []rune(argsJSON)
	if numFragments <= 1 || len(runes) <= 1 {
		return buildUpstreamToolCallSSE(upProto, upModel, callID, toolName, argsJSON)
	}
	step := max(len(runes)/numFragments, 1)
	var fragments []string
	for off := 0; off < len(runes); off += step {
		if len(fragments) == numFragments-1 || off+step >= len(runes) {
			fragments = append(fragments, string(runes[off:]))
			break
		}
		fragments = append(fragments, string(runes[off:off+step]))
	}

	modelQ, _ := json.Marshal(upModel)
	nameQ, _ := json.Marshal(toolName)
	fullArgsQ, _ := json.Marshal(argsJSON)

	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		lines := []string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_uni_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":50,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelQ),
			"",
			"event: content_block_start",
			fmt.Sprintf(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%s,"input":{}}}`, callID, nameQ),
			"",
		}
		for _, frag := range fragments {
			q, _ := json.Marshal(frag)
			lines = append(lines,
				"event: content_block_delta",
				fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%s}}`, q),
				"",
			)
		}
		lines = append(lines,
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":22}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		)
		return strings.Join(lines, "\n")

	case protocol.ProtocolOpenAIResponses:
		itemID := "fc_" + callID
		seq := 0
		lines := []string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":%d,"response":{"id":"resp_uni_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, seq, modelQ),
			"",
			"event: response.output_item.added",
			fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":%d,"output_index":0,"item":{"id":%q,"type":"function_call","status":"in_progress","call_id":%q,"name":%s,"arguments":""}}`, seq+1, itemID, callID, nameQ),
			"",
		}
		seq = 2
		for _, frag := range fragments {
			q, _ := json.Marshal(frag)
			lines = append(lines,
				"event: response.function_call_arguments.delta",
				fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":%d,"item_id":%q,"output_index":0,"delta":%s}`, seq, itemID, q),
				"",
			)
			seq++
		}
		lines = append(lines,
			"event: response.function_call_arguments.done",
			fmt.Sprintf(`data: {"type":"response.function_call_arguments.done","sequence_number":%d,"item_id":%q,"output_index":0,"arguments":%s}`, seq, itemID, fullArgsQ),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":%d,"output_index":0,"item":{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}}`, seq+1, itemID, callID, nameQ, fullArgsQ),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":%d,"response":{"id":"resp_uni_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}],"usage":{"input_tokens":50,"output_tokens":22,"total_tokens":72,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, seq+2, modelQ, itemID, callID, nameQ, fullArgsQ),
			"",
			"",
		)
		return strings.Join(lines, "\n")

	case protocol.ProtocolOpenAIChatCompletions:
		lines := []string{
			fmt.Sprintf(`data: {"id":"chatcmpl_uni_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%s,"arguments":""}}]},"finish_reason":null}]}`, modelQ, callID, nameQ),
			"",
		}
		for _, frag := range fragments {
			q, _ := json.Marshal(frag)
			lines = append(lines,
				fmt.Sprintf(`data: {"id":"chatcmpl_uni_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":%s}}]},"finish_reason":null}]}`, modelQ, q),
				"",
			)
		}
		lines = append(lines,
			fmt.Sprintf(`data: {"id":"chatcmpl_uni_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, modelQ),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_uni_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":22,"total_tokens":72,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`, modelQ),
			"",
			"data: [DONE]",
			"",
			"",
		)
		return strings.Join(lines, "\n")

	default:
		return buildUpstreamToolCallSSE(upProto, upModel, callID, toolName, argsJSON)
	}
}

// findDeclaredToolName searches an outbound upstream request body in upProto
// for the first declared tool name containing substr and returns it verbatim.
// Missing tools arrays or non-matching entries return an empty string.
func findDeclaredToolName(body []byte, upProto protocol.ProtocolID, substr string) string {
	switch upProto {
	case protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses:
		var found string
		gjson.GetBytes(body, "tools").ForEach(func(_, tool gjson.Result) bool {
			name := tool.Get("name").String()
			if name != "" && strings.Contains(name, substr) {
				found = name
				return false
			}
			// Responses namespace tools nest declarations under tools[].tools[].
			tool.Get("tools").ForEach(func(_, child gjson.Result) bool {
				childName := child.Get("name").String()
				if childName != "" && strings.Contains(childName, substr) {
					found = childName
					return false
				}
				return true
			})
			return found == ""
		})
		return found

	case protocol.ProtocolOpenAIChatCompletions:
		var found string
		gjson.GetBytes(body, "tools").ForEach(func(_, tool gjson.Result) bool {
			name := tool.Get("function.name").String()
			if name != "" && strings.Contains(name, substr) {
				found = name
				return false
			}
			return true
		})
		return found

	case protocol.ProtocolGeminiGenerateContent:
		var found string
		gjson.GetBytes(body, "tools").ForEach(func(_, group gjson.Result) bool {
			group.Get("functionDeclarations").ForEach(func(_, fn gjson.Result) bool {
				name := fn.Get("name").String()
				if name != "" && strings.Contains(name, substr) {
					found = name
					return false
				}
				return true
			})
			return found == ""
		})
		return found

	default:
		return ""
	}
}

// requestContainsConvertedImage reports whether raw in upProto contains a
// protocol-native base64 image media part (PNG, WebP, or JPEG; DeepSeek
// Harness normalizes PNG inputs to WebP/JPEG before inline emission) inside
// user messages or tool results.
func requestContainsConvertedImage(upProto protocol.ProtocolID, raw []byte) bool {
	s := string(raw)
	hasAny := func(substrs ...string) bool {
		for _, sub := range substrs {
			if strings.Contains(s, sub) {
				return true
			}
		}
		return false
	}
	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		return strings.Contains(s, `"type":"image"`) && hasAny(
			`"media_type":"image/png"`,
			`"media_type":"image/webp"`,
			`"media_type":"image/jpeg"`,
		)
	case protocol.ProtocolOpenAIResponses:
		return strings.Contains(s, `"type":"input_image"`) && hasAny(
			"data:image/png;base64,",
			"data:image/webp;base64,",
			"data:image/jpeg;base64,",
		)
	case protocol.ProtocolOpenAIChatCompletions:
		return strings.Contains(s, `"type":"image_url"`) && hasAny(
			"data:image/png;base64,",
			"data:image/webp;base64,",
			"data:image/jpeg;base64,",
		)
	case protocol.ProtocolGeminiGenerateContent:
		return strings.Contains(s, `"inlineData"`) && hasAny(
			`"mimeType":"image/png"`,
			`"mimeType":"image/webp"`,
			`"mimeType":"image/jpeg"`,
		)
	default:
		return false
	}
}

// requestContainsStructuredSchema reports whether raw in upProto carries a
// converted JSON schema constraint (Responses text.format, Chat response_format,
// or Gemini generationConfig.responseSchema / responseJsonSchema).
func requestContainsStructuredSchema(upProto protocol.ProtocolID, raw []byte) bool {
	switch upProto {
	case protocol.ProtocolOpenAIResponses:
		return gjson.GetBytes(raw, "text.format.schema").Exists()
	case protocol.ProtocolOpenAIChatCompletions:
		return gjson.GetBytes(raw, "response_format.json_schema.schema").Exists()
	case protocol.ProtocolGeminiGenerateContent:
		return gjson.GetBytes(raw, "generationConfig.responseSchema").Exists() ||
			gjson.GetBytes(raw, "generationConfig.responseJsonSchema").Exists()
	default:
		return false
	}
}
