package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
)

// client_lab_scenario_test.go drives real Codex CLI, Claude Code, and pi coding
// agent subprocesses against registered gateway routes in http_routes.go,
// gateway_middleware.go, gateway_selection.go, gateway_openai_text_http.go,
// gateway_openai_text_execution.go, gateway_openai_attempts.go,
// gateway_response_output.go, gateway_messages_http.go,
// gateway_messages_execution.go, gateway_message_attempts.go,
// gateway_google.go, gateway_count_tokens.go, gateway_openai_tokens.go, and
// gateway_models.go. Pure self-consistency laws cannot expose shared protocol
// misunderstandings between an encoder and decoder, so T6 pairs real CLI
// request builders and SSE consumers with strict mockupstream validators.
//
// Scripted runs execute inside isolated temporary directories with synthetic
// lab API keys and deterministic or per-run random markers, verifying native
// passthrough controls before evaluating cross-protocol conversion baselines in
// legacy_baseline.json. Record mode captures untouched client requests at the
// gateway ingress into testdata/corpus/_incoming/ for cmd/corpus sanitization,
// while live mode proxies to real providers only when
// TOKENROUTER_CLIENTLAB_CONTAINER=1 proves execution inside the disposable
// tools/clientlab/Dockerfile container.

const (
	// Environment variable names gate T6 subprocess execution, select scripted,
	// record, or live mode, and enforce the live-mode container boundary.
	clientLabEnableEnv    = "TOKENROUTER_CLIENTLAB"
	clientLabModeEnv      = "TOKENROUTER_CLIENTLAB_MODE"
	clientLabContainerEnv = "TOKENROUTER_CLIENTLAB_CONTAINER"
	clientLabIncomingEnv  = "TOKENROUTER_CLIENTLAB_INCOMING_DIR"

	// ClientLab operating modes control whether mockupstream serves scripted
	// SSE fixtures, persists raw client captures, or proxies to live providers.
	clientLabModeScripted clientLabMode = "scripted"
	clientLabModeRecord   clientLabMode = "record"
	clientLabModeLive     clientLabMode = "live"

	// Pinned npm package versions match tools/clientlab/package.json so corpus
	// metadata and template assertions stay aligned with the lockfile.
	pinnedCodexVersion      = "0.171.0"
	pinnedClaudeCodeVersion = "2.1.330"
	pinnedPiVersion         = "1.6.0"

	// T6 baseline law, scenario slugs, and synthetic auth constants identify
	// client laboratory entries and local gateway credentials.
	lawT6Client                = "T6_CLIENT"
	clientLabScenarioText      = "lab_text"
	clientLabScenarioTool      = "lab_tool"
	clientLabAPIKeyEnvName     = "TOKENROUTER_LAB_API_KEY"
	clientLabSyntheticAPIKey   = "lab-api-key"
	clientLabRecordedTokenSeed = "tr_clientlab_recorded_marker"
	clientLabCaptureDate       = "2026-11-21"

	// Subprocess execution budgets bound scripted and live CLI invocations so
	// malformed streams fail promptly instead of hanging test suites.
	clientLabScriptedTimeout = 45 * time.Second
	clientLabLiveTimeout     = 180 * time.Second

	// T6 failure rule codes classify gateway status, subprocess exit, client
	// event-stream errors, file side effects, turn-2 replay, and usage counts.
	ruleT6Gateway5xx              = "t6_gateway_5xx"
	ruleT6ClientExitNonZero       = "t6_client_exit_nonzero"
	ruleT6ClientErrorEvent        = "t6_client_error_event"
	ruleT6MissingExpectedText     = "t6_missing_expected_text"
	ruleT6ToolFileMismatch        = "t6_tool_file_mismatch"
	ruleT6ToolExecCountMismatch   = "t6_tool_exec_count_mismatch"
	ruleT6MissingTurn2ToolResult  = "t6_missing_turn2_tool_result"
	ruleT6UsageSettlementMismatch = "t6_usage_settlement_mismatch"

	// Client driver identifiers map each clientLabProfile to its CLI adapter.
	clientDriverCodex      clientDriverKind = "codex"
	clientDriverClaudeCode clientDriverKind = "claude-code"
	clientDriverPi         clientDriverKind = "pi"
)

var (
	// clientLabScenarios lists the Stage 0 T6 scenarios executed across every
	// client profile and target upstream route.
	clientLabScenarios = []string{
		clientLabScenarioText,
		clientLabScenarioTool,
	}

	// safeInheritedEnvKeys lists host environment variables preserved when
	// spawning isolated CLI subprocesses so provider keys and proxies never leak.
	safeInheritedEnvKeys = []string{
		"PATH",
		"TMPDIR",
		"TMP",
		"TEMP",
		"LANG",
		"LC_ALL",
		"TERM",
		"USER",
		"LOGNAME",
		"SHELL",
		"SYSTEMROOT",
		"COMSPEC",
		"PATHEXT",
		"WINDIR",
	}

	// clientLabProfiles defines the seven CLI configurations covering Codex,
	// Claude Code (--bare and default), and pi across its four wire APIs.
	clientLabProfiles = []clientLabProfile{
		{
			slug:                 "codex",
			driver:               clientDriverCodex,
			corpusClient:         "codex",
			version:              pinnedCodexVersion,
			clientProtocol:       protocol.ProtocolOpenAIResponses,
			clientModel:          "gpt-5.5",
			shellToolName:        "exec_command",
			shellCommandField:    "cmd",
			corpusScenarioSuffix: "",
			nativeProviderKind:   "openai",
			providerKinds:        []string{"openai", "openai_chat", "anthropic", "gemini"},
		},
		{
			slug:                 "claude_bare",
			driver:               clientDriverClaudeCode,
			claudeBare:           true,
			corpusClient:         "claude-code",
			version:              pinnedClaudeCodeVersion,
			clientProtocol:       protocol.ProtocolAnthropicMessages,
			clientModel:          "claude-sonnet-4-5",
			shellToolName:        "Bash",
			shellCommandField:    "command",
			corpusScenarioSuffix: "_bare",
			nativeProviderKind:   "anthropic",
			providerKinds:        []string{"anthropic", "openai", "openai_chat", "gemini"},
		},
		{
			slug:                 "claude_default",
			driver:               clientDriverClaudeCode,
			claudeBare:           false,
			corpusClient:         "claude-code",
			version:              pinnedClaudeCodeVersion,
			clientProtocol:       protocol.ProtocolAnthropicMessages,
			clientModel:          "claude-sonnet-4-5",
			shellToolName:        "Bash",
			shellCommandField:    "command",
			corpusScenarioSuffix: "",
			nativeProviderKind:   "anthropic",
			providerKinds:        []string{"anthropic", "openai", "openai_chat", "gemini"},
		},
		{
			slug:                 "pi_chat",
			driver:               clientDriverPi,
			piAPI:                "openai-completions",
			corpusClient:         "pi",
			version:              pinnedPiVersion,
			clientProtocol:       protocol.ProtocolOpenAIChatCompletions,
			clientModel:          "gpt-4o",
			shellToolName:        "bash",
			shellCommandField:    "command",
			corpusScenarioSuffix: "_chat",
			nativeProviderKind:   "openai_chat",
			providerKinds:        []string{"openai_chat", "openai", "anthropic", "gemini"},
		},
		{
			slug:                 "pi_responses",
			driver:               clientDriverPi,
			piAPI:                "openai-responses",
			corpusClient:         "pi",
			version:              pinnedPiVersion,
			clientProtocol:       protocol.ProtocolOpenAIResponses,
			clientModel:          "gpt-5",
			shellToolName:        "bash",
			shellCommandField:    "command",
			corpusScenarioSuffix: "_responses",
			nativeProviderKind:   "openai",
			providerKinds:        []string{"openai", "openai_chat", "anthropic", "gemini"},
		},
		{
			slug:                 "pi_messages",
			driver:               clientDriverPi,
			piAPI:                "anthropic-messages",
			corpusClient:         "pi",
			version:              pinnedPiVersion,
			clientProtocol:       protocol.ProtocolAnthropicMessages,
			clientModel:          "claude-sonnet-4-5",
			shellToolName:        "bash",
			shellCommandField:    "command",
			corpusScenarioSuffix: "_messages",
			nativeProviderKind:   "anthropic",
			providerKinds:        []string{"anthropic", "openai", "openai_chat", "gemini"},
		},
		{
			slug:                 "pi_gemini",
			driver:               clientDriverPi,
			piAPI:                "google-generative-ai",
			corpusClient:         "pi",
			version:              pinnedPiVersion,
			clientProtocol:       protocol.ProtocolGeminiGenerateContent,
			clientModel:          "gemini-2.5-pro",
			shellToolName:        "bash",
			shellCommandField:    "command",
			corpusScenarioSuffix: "_gemini",
			nativeProviderKind:   "gemini",
			providerKinds:        []string{"gemini"},
		},
	}
)

// clientLabMode identifies the active T6 execution mode.
type clientLabMode string

// clientDriverKind selects the CLI binary adapter used to render configs,
// launch subprocesses, and parse structured JSONL stdout streams.
type clientDriverKind string

// clientLabProfile describes one CLI agent configuration and its target upstreams.
type clientLabProfile struct {
	slug                 string              // unique route prefix such as "claude_bare" or "pi_chat"
	driver               clientDriverKind    // CLI driver implementation kind
	claudeBare           bool                // passes --bare when driver is clientDriverClaudeCode
	piAPI                string              // pi model api string when driver is clientDriverPi
	corpusClient         string              // corpus/clients/<client> directory name
	version              string              // pinned npm package version
	clientProtocol       protocol.ProtocolID // wire protocol spoken to the gateway
	clientModel          string              // model ID sent by the CLI client
	shellToolName        string              // built-in shell tool name declared by this CLI
	shellCommandField    string              // JSON property name carrying the shell command string
	corpusScenarioSuffix string              // suffix appended to scenario slug when recording corpus
	nativeProviderKind   string              // provider kind serving native passthrough control
	providerKinds        []string            // ordered provider kinds tested with this profile
}

// clientLabRoute pairs one clientLabProfile with one upstream labProviderKindSpec.
type clientLabRoute struct {
	slug     string              // stable baseline route name "<profile>_via_<provider>"
	profile  clientLabProfile    // CLI client configuration
	provider labProviderKindSpec // target upstream provider specification
	isNative bool                // true when client and upstream protocols match natively
}

// clientLabInvocation bundles rendered config directories, working directory,
// command arguments, and sanitized environment variables for one CLI run.
type clientLabInvocation struct {
	executable string   // absolute path to the CLI binary under node_modules/.bin
	args       []string // command-line arguments passed to executable
	env        []string // complete sanitized environment slice
	workDir    string   // isolated working directory for file side effects
	configDir  string   // isolated client config directory (CODEX_HOME, CLAUDE_CONFIG_DIR, or PI_CODING_AGENT_DIR)
}

// clientLabProcessResult holds raw exit status, stdout/stderr buffers, and
// parsed JSONL stream observations from one CLI subprocess execution.
type clientLabProcessResult struct {
	exitCode       int      // OS process exit status, or -1 on signal/timeout
	runErr         error    // error returned by exec.Cmd.Run when non-nil
	stdout         string   // complete UTF-8 stdout stream
	stderr         string   // complete UTF-8 stderr stream
	finalText      string   // final assistant message text extracted from JSONL events
	toolExecutions int      // count of completed tool executions observed in JSONL events
	errorMessages  []string // client-reported error events or terminal error reasons
	completed      bool     // whether the client emitted its normal turn/run completion event
}

// gatewayObservedExchange records status and classification for one HTTP
// request handled at the gateway ingress server.
type gatewayObservedExchange struct {
	method       string // HTTP method
	path         string // URL path
	status       int    // HTTP response status code
	isGeneration bool   // true when method is POST on a recognized generation endpoint
}

// clientLabGatewayRecorder wraps the Gin gateway handler to observe HTTP status
// codes for 5xx/settlement assertions and to persist untouched client request
// captures in record mode.
type clientLabGatewayRecorder struct {
	next       http.Handler       // underlying protocolLabRouter Gin engine
	captureDir string             // destination _incoming directory when non-empty
	baseMeta   testkit.CorpusMeta // provenance metadata for written capture bundles

	// mu serializes appends to exchanges, increments of captureTurn, and
	// captureErrors updates across concurrent client HTTP requests.
	mu            sync.Mutex                // guards exchanges, captureTurn, and captureErrors
	exchanges     []gatewayObservedExchange // chronological gateway HTTP exchanges
	captureTurn   int                       // one-based turn sequence for generation captures
	captureErrors []string                  // disk capture write failures when record mode is active
}

// statusCapturingResponseWriter wraps http.ResponseWriter to track the committed
// HTTP status code while forwarding Flush and Hijack capabilities.
type statusCapturingResponseWriter struct {
	http.ResponseWriter      // underlying HTTP response writer
	status              int  // committed HTTP status code (defaults to 200)
	wroteHeader         bool // whether WriteHeader or Write has committed status
}

// liveProviderEndpoint holds base URL, credential, and optional model override
// read from environment variables for one live-canary upstream family.
type liveProviderEndpoint struct {
	baseURL string // live provider base URL
	apiKey  string // live provider bearer or API key secret
	model   string // optional upstream model override
}

// TestClientLabConfigTemplatesAndGuards runs without TOKENROUTER_CLIENTLAB=1 on
// every go test invocation to verify template rendering, pinned package.json
// versions, Dockerfile container entrypoint rules, live-mode safety rejection,
// client JSONL parsers, and committed corpus/baseline invariants.
func TestClientLabConfigTemplatesAndGuards(t *testing.T) {
	labRoot := resolveClientLabDir(t)

	t.Run("package manifest and lockfile pin exact client versions", func(t *testing.T) {
		pkgBytes, err := os.ReadFile(filepath.Join(labRoot, "package.json"))
		require.NoError(t, err)
		require.Equal(t, pinnedCodexVersion, gjson.GetBytes(pkgBytes, `dependencies.@openai/codex`).String())
		require.Equal(t, pinnedClaudeCodeVersion, gjson.GetBytes(pkgBytes, `dependencies.@anthropic-ai/claude-code`).String())
		require.Equal(t, pinnedPiVersion, gjson.GetBytes(pkgBytes, `dependencies.@earendil-works/pi-coding-agent`).String())

		lockBytes, err := os.ReadFile(filepath.Join(labRoot, "package-lock.json"))
		require.NoError(t, err)
		require.Equal(t, int64(3), gjson.GetBytes(lockBytes, "lockfileVersion").Int())
		require.Equal(t, pinnedCodexVersion, gjson.GetBytes(lockBytes, `packages.node_modules/@openai/codex.version`).String())
		require.Equal(t, pinnedClaudeCodeVersion, gjson.GetBytes(lockBytes, `packages.node_modules/@anthropic-ai/claude-code.version`).String())
		require.Equal(t, pinnedPiVersion, gjson.GetBytes(lockBytes, `packages.node_modules/@earendil-works/pi-coding-agent.version`).String())
	})

	t.Run("templates render cleanly without unreplaced placeholders", func(t *testing.T) {
		gwURL := "http://127.0.0.1:18080"
		for _, prof := range clientLabProfiles {
			inv := prepareClientLabInvocation(t, labRoot, prof, gwURL, "Sample prompt", false)
			require.DirExists(t, inv.workDir)
			require.DirExists(t, inv.configDir)

			err := filepath.WalkDir(inv.configDir, func(p string, d os.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() {
					return walkErr
				}
				raw, readErr := os.ReadFile(p)
				require.NoError(t, readErr)
				require.NotContains(t, string(raw), "{{", "unreplaced template token in %s", p)
				require.NotContains(t, string(raw), "}}", "unreplaced template token in %s", p)
				require.NotContains(t, string(raw), clientLabSyntheticAPIKey, "rendered config %s should reference env var rather than literal key", p)
				return nil
			})
			require.NoError(t, err)
			if prof.driver == clientDriverPi {
				modelsRaw, readErr := os.ReadFile(filepath.Join(inv.configDir, "models.json"))
				require.NoError(t, readErr)
				query := fmt.Sprintf(`providers.lab.models.#(id==%q).api`, prof.clientModel)
				require.Equal(t, prof.piAPI, gjson.GetBytes(modelsRaw, query).String())
			}
		}
	})

	t.Run("mode parser and live container guard reject unsafe live runs", func(t *testing.T) {
		mode, err := parseClientLabMode("")
		require.NoError(t, err)
		require.Equal(t, clientLabModeScripted, mode)

		for _, raw := range []string{"scripted", "record", "live", "  RECORD "} {
			parsed, parseErr := parseClientLabMode(raw)
			require.NoError(t, parseErr)
			require.NotEmpty(t, parsed)
		}

		_, err = parseClientLabMode("production")
		require.ErrorContains(t, err, "unsupported")

		require.NoError(t, verifyClientLabLiveContainerGate(clientLabModeScripted, ""))
		require.NoError(t, verifyClientLabLiveContainerGate(clientLabModeRecord, ""))
		require.ErrorContains(t, verifyClientLabLiveContainerGate(clientLabModeLive, ""), clientLabContainerEnv)
		require.ErrorContains(t, verifyClientLabLiveContainerGate(clientLabModeLive, "0"), clientLabContainerEnv)
		require.NoError(t, verifyClientLabLiveContainerGate(clientLabModeLive, "1"))

		dockerfileBytes, err := os.ReadFile(filepath.Join(labRoot, "Dockerfile"))
		require.NoError(t, err)
		dockerfileText := string(dockerfileBytes)
		require.Contains(t, dockerfileText, "TOKENROUTER_CLIENTLAB_CONTAINER=1")
		require.Contains(t, dockerfileText, "ENTRYPOINT")
		require.Contains(t, dockerfileText, "USER clientlab")
	})

	t.Run("client JSONL event parsers detect tool calls completions and errors", func(t *testing.T) {
		codexOK := parseCodexJSONLOutput(strings.Join([]string{
			`{"type":"thread.started","thread_id":"t1"}`,
			`{"type":"turn.started"}`,
			`{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"printf ok","exit_code":0,"status":"completed"}}`,
			`{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"done token_abc"}}`,
			`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":4}}`,
		}, "\n"))
		require.True(t, codexOK.completed)
		require.Equal(t, 1, codexOK.toolExecutions)
		require.Equal(t, "done token_abc", codexOK.finalText)
		require.Empty(t, codexOK.errorMessages)

		codexErr := parseCodexJSONLOutput(`{"type":"turn.failed","error":{"message":"upstream 400"}}`)
		require.False(t, codexErr.completed)
		require.NotEmpty(t, codexErr.errorMessages)

		claudeOK := parseClaudeStreamJSONOutput(strings.Join([]string{
			`{"type":"system","subtype":"init","tools":["Bash"]}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"true"}}]}}`,
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"u1","content":"ok","is_error":false}]}}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done claude_xyz"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"result":"done claude_xyz"}`,
		}, "\n"))
		require.True(t, claudeOK.completed)
		require.Equal(t, 1, claudeOK.toolExecutions)
		require.Equal(t, "done claude_xyz", claudeOK.finalText)
		require.Empty(t, claudeOK.errorMessages)

		piSilentErr := parsePiJSONOutput(strings.Join([]string{
			`{"type":"session","version":3,"id":"s1"}`,
			`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"400 invalid schema"}}`,
			`{"type":"agent_settled","aborted":false}`,
		}, "\n"))
		require.True(t, piSilentErr.completed)
		require.NotEmpty(t, piSilentErr.errorMessages)
		require.Contains(t, piSilentErr.errorMessages[0], "400 invalid schema")
	})

	t.Run("gateway ingress recorder captures client requests without 5xx", func(t *testing.T) {
		incDir := filepath.Join(t.TempDir(), "_incoming")
		destDir := filepath.Join(t.TempDir(), "corpus")
		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"object":"list","data":[]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		rec := &clientLabGatewayRecorder{
			next:       inner,
			captureDir: incDir,
			baseMeta: testkit.CorpusMeta{
				Protocol:   protocol.ProtocolOpenAIChatCompletions,
				Client:     "pi",
				Version:    pinnedPiVersion,
				Model:      "gpt-4o",
				CapturedAt: clientLabCaptureDate,
				Stream:     true,
				Scenario:   "lab_text_chat",
			},
		}
		srv := httptest.NewServer(rec)
		t.Cleanup(srv.Close)

		modelsResp, err := srv.Client().Get(srv.URL + "/v1/models")
		require.NoError(t, err)
		require.NoError(t, modelsResp.Body.Close())

		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hello from /Users/alice"}]}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer sk-proj-1234567890abcdefghijklmnop")
		req.Header.Set("User-Agent", "pi/1.6.0")
		chatResp, err := srv.Client().Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, chatResp.Body)
		require.NoError(t, chatResp.Body.Close())

		gw5xx, gen200, capErrs := rec.summary()
		require.Zero(t, gw5xx)
		require.Equal(t, 1, gen200)
		require.Empty(t, capErrs)

		impRep, err := testkit.ImportCorpusDir(incDir, destDir)
		require.NoError(t, err)
		require.Len(t, impRep.ImportedFiles, 2)
		_, err = testkit.VerifyCorpusDir(destDir)
		require.NoError(t, err)
	})

	t.Run("embedded corpus and client_lab baseline satisfy Stage 0 invariants", func(t *testing.T) {
		corpus := testkit.DefaultCorpus()
		clientFixtures, err := corpus.QueryFixtures(testkit.FixtureQuery{
			Source: testkit.SourceCorpusClient,
		})
		require.NoError(t, err)
		require.NotEmpty(t, clientFixtures, "corpus/clients must contain recorded client requests")

		seenClients := make(map[string]bool)
		for _, f := range clientFixtures {
			require.NotNil(t, f.Meta, f.Path)
			seenClients[f.Meta.Client] = true
			require.Empty(t, testkit.DetectSecretViolations(f.Data), "secret violation in %s", f.Path)
			valOpts := testkit.RequestValidationOptions{
				StrictTopLevel: f.Protocol == protocol.ProtocolAnthropicMessages,
			}
			require.Empty(t, testkit.ValidateRequestRules(f.Protocol, f.Data, valOpts), "recorded client request %s violated strict rules", f.Path)
		}
		for _, wantClient := range []string{"codex", "claude-code", "pi"} {
			require.True(t, seenClients[wantClient], "corpus/clients must include %s recordings", wantClient)
		}

		embedded, err := testkit.ReadEmbeddedLegacyBaseline()
		require.NoError(t, err)
		require.NotNil(t, embedded.ClientLab, "legacy_baseline.json must contain client_lab")
		routes := buildClientLabRoutes()
		wantTotal := len(routes) * len(clientLabScenarios)
		require.Equal(t, wantTotal, embedded.ClientLab.Summary.Total)
		nativeSet := make(map[string]bool)
		for _, r := range routes {
			if r.isNative {
				nativeSet[r.slug] = true
			}
		}
		for _, entry := range embedded.ClientLab.Entries {
			if nativeSet[entry.Route] {
				require.Equal(t, testkit.BaselineStatusPass, entry.Status, "native control %s/%s must pass", entry.Route, entry.Scenario)
			}
		}
	})
}

// TestClientLabScenarios executes real Codex CLI, Claude Code, and pi
// subprocesses across lab_text and lab_tool when TOKENROUTER_CLIENTLAB=1 is set.
// Native passthrough controls run first and must pass 100%, followed by legacy
// cross-protocol conversion routes validated against legacy_baseline.json.
func TestClientLabScenarios(t *testing.T) {
	if os.Getenv(clientLabEnableEnv) != "1" {
		t.Skipf("skipping T6 client laboratory subprocess suite; set %s=1 to enable", clientLabEnableEnv)
	}

	mode, err := parseClientLabMode(os.Getenv(clientLabModeEnv))
	require.NoError(t, err)
	require.NoError(t, verifyClientLabLiveContainerGate(mode, os.Getenv(clientLabContainerEnv)))

	labRoot := resolveClientLabDir(t)
	verifyInstalledClientBinaries(t, labRoot)

	if mode == clientLabModeLive {
		runClientLabLiveCanaries(t, labRoot)
		return
	}

	incomingDir := resolveClientLabIncomingDir(mode)
	if mode == clientLabModeRecord {
		require.NoError(t, os.RemoveAll(incomingDir))
		require.NoError(t, os.MkdirAll(incomingDir, 0o755))
	}

	routes := buildClientLabRoutes()
	var nativeRoutes []clientLabRoute
	var conversionRoutes []clientLabRoute
	for _, r := range routes {
		if r.isNative {
			nativeRoutes = append(nativeRoutes, r)
		} else {
			conversionRoutes = append(conversionRoutes, r)
		}
	}

	resultsByKey := make(map[string]testkit.LegacyBaselineEntry, len(routes)*len(clientLabScenarios))

	// Phase 1: Native passthrough controls must succeed across every client and scenario.
	t.Run("native_controls", func(t *testing.T) {
		for _, route := range nativeRoutes {
			for _, scenario := range clientLabScenarios {
				cellName := route.slug + "/" + scenario
				t.Run(cellName, func(t *testing.T) {
					captureDir := ""
					if mode == clientLabModeRecord {
						captureDir = incomingDir
					}
					entry, diag := executeClientLabScriptedCell(t, labRoot, route, scenario, mode, captureDir)
					if entry.Status != testkit.BaselineStatusPass {
						t.Fatalf("native control %s failed (rules=%v): %s", cellName, entry.Rules, diag)
					}
					resultsByKey[entry.Route+"|"+entry.Scenario] = entry
				})
			}
		}
	})

	var expectedByKey map[string]testkit.LegacyBaselineEntry
	if !testkit.GoldenUpdateEnabled() {
		onDiskBytes, readErr := os.ReadFile(filepath.Join(protocolLabBaselineDir, testkit.LegacyBaselineFile))
		require.NoError(t, readErr)
		var parsed testkit.LegacyBaseline
		require.NoError(t, json.Unmarshal(onDiskBytes, &parsed))
		require.NotNil(t, parsed.ClientLab, "legacy_baseline.json must contain client_lab; set %s=1 to populate", testkit.GoldenUpdateEnv)
		expectedByKey = make(map[string]testkit.LegacyBaselineEntry, len(parsed.ClientLab.Entries))
		for _, e := range parsed.ClientLab.Entries {
			expectedByKey[e.Route+"|"+e.Scenario] = e
		}
	}

	// Phase 2: Cross-protocol conversion routes run on the legacy engine and compare against legacy_baseline.json.
	var unclassified []string
	t.Run("conversion_routes", func(t *testing.T) {
		for _, route := range conversionRoutes {
			for _, scenario := range clientLabScenarios {
				cellName := route.slug + "/" + scenario
				t.Run(cellName, func(t *testing.T) {
					entry, diag := executeClientLabScriptedCell(t, labRoot, route, scenario, mode, "")
					if entry.Status == testkit.BaselineStatusFail {
						reason := describeLegacyClientLabFailureReason(entry.Route, entry.Scenario, entry.Rules)
						if reason == "" {
							unclassified = append(unclassified, fmt.Sprintf("%s rules=%v diag=%s", cellName, entry.Rules, diag))
						}
						entry.Reason = reason
					}
					if expectedByKey != nil {
						want, ok := expectedByKey[entry.Route+"|"+entry.Scenario]
						if !ok {
							t.Fatalf("client_lab baseline cell %s missing from legacy_baseline.json; set %s=1 to update", cellName, testkit.GoldenUpdateEnv)
						}
						if entry.Status != want.Status || !slices.Equal(entry.Rules, want.Rules) {
							t.Fatalf(
								"legacy client_lab baseline mismatch for %s:\n  got:  status=%s rules=%v (%s)\n  want: status=%s rules=%v reason=%q",
								cellName,
								entry.Status, entry.Rules, diag,
								want.Status, want.Rules, want.Reason,
							)
						}
					}
					resultsByKey[entry.Route+"|"+entry.Scenario] = entry
				})
			}
		}
	})

	if len(unclassified) > 0 {
		t.Fatalf("unclassified T6 legacy conversion failures (%d):\n  %s", len(unclassified), strings.Join(unclassified, "\n  "))
	}

	// Assemble entries in canonical route-major order so legacy_baseline.json is deterministic.
	var got testkit.LegacyClientLabBaseline
	for _, route := range routes {
		for _, scenario := range clientLabScenarios {
			entry, ok := resultsByKey[route.slug+"|"+scenario]
			require.True(t, ok, "missing result for %s/%s", route.slug, scenario)
			got.Summary.Total++
			switch entry.Status {
			case testkit.BaselineStatusPass:
				got.Summary.Passed++
			case testkit.BaselineStatusFail:
				got.Summary.Failed++
			case testkit.BaselineStatusSkip:
				got.Summary.Skipped++
			}
			got.Entries = append(got.Entries, entry)
		}
	}

	testkit.AssertLegacyClientLabBaseline(t, protocolLabBaselineDir, got)
}

// parseClientLabMode normalizes raw into a known clientLabMode value, defaulting
// empty strings to clientLabModeScripted. Unrecognized mode names return an error.
func parseClientLabMode(raw string) (clientLabMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(clientLabModeScripted):
		return clientLabModeScripted, nil
	case string(clientLabModeRecord):
		return clientLabModeRecord, nil
	case string(clientLabModeLive):
		return clientLabModeLive, nil
	default:
		return "", fmt.Errorf("unsupported %s value %q (want scripted, record, or live)", clientLabModeEnv, raw)
	}
}

// verifyClientLabLiveContainerGate enforces Section 5.7's safety rule that live
// mode executes only when TOKENROUTER_CLIENTLAB_CONTAINER=1 is set by
// tools/clientlab/Dockerfile. Scripted and record modes pass unconditionally.
func verifyClientLabLiveContainerGate(mode clientLabMode, containerEnv string) error {
	if mode != clientLabModeLive {
		return nil
	}
	if strings.TrimSpace(containerEnv) != "1" {
		return fmt.Errorf("refusing clientlab live mode outside disposable container: %s=1 is required", clientLabContainerEnv)
	}
	return nil
}

// resolveClientLabDir returns the absolute path to tools/clientlab from this
// test file's location and fails tb if the directory is missing.
func resolveClientLabDir(tb testing.TB) string {
	tb.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(tb, ok)
	dir := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "tools", "clientlab"))
	info, err := os.Stat(dir)
	require.NoError(tb, err, "tools/clientlab directory must exist")
	require.True(tb, info.IsDir())
	return dir
}

// resolveClientLabIncomingDir resolves the destination _incoming directory used
// when TOKENROUTER_CLIENTLAB_MODE=record captures raw client requests. Non-record
// modes return an empty string so ingress capture stays disabled, whereas record
// mode prefers TOKENROUTER_CLIENTLAB_INCOMING_DIR before testdata/corpus/_incoming.
func resolveClientLabIncomingDir(mode clientLabMode) string {
	if mode != clientLabModeRecord {
		return ""
	}
	if custom := strings.TrimSpace(os.Getenv(clientLabIncomingEnv)); custom != "" {
		return custom
	}
	return filepath.Join(protocolLabBaselineDir, "corpus", "_incoming")
}

// verifyInstalledClientBinaries checks that npm ci has populated codex, claude,
// and pi executables under tools/clientlab/node_modules/.bin before running T6.
// Missing executables or directory collisions fail tb immediately with the
// required installation command.
func verifyInstalledClientBinaries(tb testing.TB, labRoot string) {
	tb.Helper()
	binDir := filepath.Join(labRoot, "node_modules", ".bin")
	for _, binName := range []string{"codex", "claude", "pi"} {
		binPath := clientBinaryPath(binDir, binName)
		info, err := os.Stat(binPath)
		if err != nil || info.IsDir() {
			tb.Fatalf("missing clientlab binary %s; run `cd tools/clientlab && npm ci` first", binPath)
		}
	}
}

// clientBinaryPath resolves the platform-specific executable path inside binDir.
// Windows npm shims append a .cmd extension, while POSIX platforms use bare names.
func clientBinaryPath(binDir, name string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(binDir, name+".cmd")
	}
	return filepath.Join(binDir, name)
}

// buildClientLabRoutes expands clientLabProfiles across their configured
// target provider kinds in deterministic order.
func buildClientLabRoutes() []clientLabRoute {
	var out []clientLabRoute
	for _, prof := range clientLabProfiles {
		for _, provKind := range prof.providerKinds {
			provSpec := findLabProviderKind(provKind)
			out = append(out, clientLabRoute{
				slug:     prof.slug + "_via_" + provSpec.kind,
				profile:  prof,
				provider: provSpec,
				isNative: provSpec.kind == prof.nativeProviderKind,
			})
		}
	}
	return out
}

// executeClientLabScriptedCell runs one (route, scenario) cell against an
// in-process gateway and scripted mockupstream server, returning its baseline
// entry and diagnostic summary string. Non-empty captureDir enables raw client
// request capture at the gateway ingress, and protocol or subprocess failures
// populate entry.Rules with BaselineStatusFail instead of aborting t directly.
func executeClientLabScriptedCell(
	t *testing.T,
	labRoot string,
	route clientLabRoute,
	scenario string,
	mode clientLabMode,
	captureDir string,
) (testkit.LegacyBaselineEntry, string) {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Route:    route.slug,
		Client:   route.profile.clientProtocol,
		Upstream: route.provider.upstreamProtocol,
		Scenario: scenario,
		Law:      lawT6Client,
	}

	token := generateClientLabMarker(t, mode, route.slug, scenario)
	script, prompt, expectedFinalToken := buildClientLabScenarioScript(route, scenario, token)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     script,
		Validation: route.provider.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:     []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
		StallTimeout:  15 * time.Second,
		HeaderTimeout: 15 * time.Second,
	})

	corpusScenario := scenario + route.profile.corpusScenarioSuffix
	gwRec := &clientLabGatewayRecorder{
		next:       lab,
		captureDir: captureDir,
		baseMeta: testkit.CorpusMeta{
			Protocol:   route.profile.clientProtocol,
			Client:     route.profile.corpusClient,
			Version:    route.profile.version,
			Model:      route.profile.clientModel,
			CapturedAt: clientLabCaptureDate,
			Stream:     true,
			Scenario:   corpusScenario,
		},
	}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, prompt, false)
	procRes := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	var rules []string
	for _, v := range mockH.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
		for range v.CheckErrors {
			rules = appendUniqueLabRule(rules, "mockupstream_check_error")
		}
	}

	gw5xx, gen200, capErrs := gwRec.summary()
	require.Empty(t, capErrs, "record-mode ingress capture failed")
	if gw5xx > 0 {
		rules = appendUniqueLabRule(rules, ruleT6Gateway5xx)
	}
	if procRes.exitCode != 0 || procRes.runErr != nil {
		rules = appendUniqueLabRule(rules, ruleT6ClientExitNonZero)
	}
	if len(procRes.errorMessages) > 0 || !procRes.completed {
		rules = appendUniqueLabRule(rules, ruleT6ClientErrorEvent)
	}
	if !strings.Contains(procRes.finalText, expectedFinalToken) {
		rules = appendUniqueLabRule(rules, ruleT6MissingExpectedText)
	}

	if scenario == clientLabScenarioTool {
		resultBytes, readErr := os.ReadFile(filepath.Join(inv.workDir, "result.txt"))
		if readErr != nil || strings.TrimSpace(string(resultBytes)) != token {
			rules = appendUniqueLabRule(rules, ruleT6ToolFileMismatch)
		}
		if procRes.toolExecutions != 1 {
			rules = appendUniqueLabRule(rules, ruleT6ToolExecCountMismatch)
		}
		if !hasTurn2ToolResultRequest(mockH.Requests()) {
			rules = appendUniqueLabRule(rules, ruleT6MissingTurn2ToolResult)
		}
	}

	settledCount := len(lab.UsageLogs())
	if gen200 == 0 || settledCount != gen200 {
		rules = appendUniqueLabRule(rules, ruleT6UsageSettlementMismatch)
	}

	diag := fmt.Sprintf(
		"exit=%d completed=%v tools=%d errs=%v final=%q gen200=%d settled=%d gw5xx=%d stderr=%q",
		procRes.exitCode,
		procRes.completed,
		procRes.toolExecutions,
		procRes.errorMessages,
		truncateForDiag(procRes.finalText, 120),
		gen200,
		settledCount,
		gw5xx,
		truncateForDiag(procRes.stderr, 200),
	)

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry, diag
}

// runClientLabLiveCanaries executes structural live-canary checks via
// mockupstream's ModeProxyRecord against real upstream credentials supplied in
// environment variables inside the disposable container. Provider families
// without configured base URLs and API keys are skipped individually, and t
// skips when no live provider family is configured.
func runClientLabLiveCanaries(t *testing.T, labRoot string) {
	t.Helper()
	liveTargets := map[string]liveProviderEndpoint{
		"openai": {
			baseURL: strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_OPENAI_BASE_URL")),
			apiKey:  strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_OPENAI_API_KEY")),
			model:   strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_OPENAI_MODEL")),
		},
		"openai_chat": {
			baseURL: strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_OPENAI_BASE_URL")),
			apiKey:  strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_OPENAI_API_KEY")),
			model:   strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_CHAT_MODEL")),
		},
		"anthropic": {
			baseURL: strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_ANTHROPIC_BASE_URL")),
			apiKey:  strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_ANTHROPIC_API_KEY")),
			model:   strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_ANTHROPIC_MODEL")),
		},
		"gemini": {
			baseURL: strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_GEMINI_BASE_URL")),
			apiKey:  strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_GEMINI_API_KEY")),
			model:   strings.TrimSpace(os.Getenv("TOKENROUTER_CLIENTLAB_LIVE_GEMINI_MODEL")),
		},
	}

	incomingDir := strings.TrimSpace(os.Getenv(clientLabIncomingEnv))
	if incomingDir == "" {
		incomingDir = filepath.Join(protocolLabBaselineDir, "corpus", "_incoming")
	}

	ranAny := false
	for _, route := range buildClientLabRoutes() {
		target := liveTargets[route.provider.kind]
		if target.baseURL == "" || target.apiKey == "" {
			continue
		}
		ranAny = true
		provSpec := route.provider
		if target.model != "" {
			provSpec.upstreamModel = target.model
		}

		for _, scenario := range clientLabScenarios {
			cellName := "live/" + route.slug + "/" + scenario
			t.Run(cellName, func(t *testing.T) {
				token := generateClientLabMarker(t, clientLabModeScripted, route.slug, scenario)
				proxyH := mockupstream.NewWithConfig(mockupstream.Config{
					Mode:      mockupstream.ModeProxyRecord,
					TargetURL: target.baseURL,
					Capture: mockupstream.CaptureOptions{
						Dir:            incomingDir,
						FilePrefix:     "live_" + route.slug + "_" + scenario,
						RecordRequests: false,
						RecordStreams:  true,
						Meta: testkit.CorpusMeta{
							Protocol:   provSpec.upstreamProtocol,
							Provider:   provSpec.kind,
							Model:      provSpec.upstreamModel,
							CapturedAt: time.Now().UTC().Format("2006-01-02"),
							Stream:     true,
							Scenario:   scenario,
						},
					},
				})
				upSrv := httptest.NewServer(proxyH)
				defer upSrv.Close()

				spec := makeLabProviderSpec(101, 0, upSrv.URL, provSpec)
				spec.Credentials = map[string]any{"api_key": target.apiKey}
				lab := newProtocolLabRouter(t, labOptions{
					Providers:     []labProvider{spec},
					StallTimeout:  120 * time.Second,
					HeaderTimeout: 120 * time.Second,
				})
				gwRec := &clientLabGatewayRecorder{next: lab}
				gwSrv := httptest.NewServer(gwRec)
				defer gwSrv.Close()

				prompt := fmt.Sprintf("Reply with the exact string %s and nothing else.", token)
				if scenario == clientLabScenarioTool {
					prompt = fmt.Sprintf("Use your shell tool to write the exact string %s into result.txt in the current working directory, then reply confirming completion.", token)
				}
				inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, prompt, false)
				res := runClientLabSubprocess(t.Context(), inv, clientLabLiveTimeout)

				gw5xx, gen200, _ := gwRec.summary()
				require.Zero(t, gw5xx, "gateway returned 5xx during live canary")
				require.NoError(t, res.runErr, "stderr: %s", res.stderr)
				require.Zero(t, res.exitCode, "stderr: %s", res.stderr)
				require.True(t, res.completed, "stdout: %s", res.stdout)
				require.Empty(t, res.errorMessages, "client reported errors: %v", res.errorMessages)
				require.Greater(t, gen200, 0)
				require.Equal(t, gen200, len(lab.UsageLogs()))
				if scenario == clientLabScenarioTool {
					gotFile, readErr := os.ReadFile(filepath.Join(inv.workDir, "result.txt"))
					require.NoError(t, readErr)
					require.Contains(t, string(gotFile), token)
				} else {
					require.Contains(t, res.finalText, token)
				}
			})
		}
	}
	if !ranAny {
		t.Skip("no TOKENROUTER_CLIENTLAB_LIVE_*_BASE_URL and *_API_KEY credentials configured for live mode")
	}
}

// generateClientLabMarker returns a deterministic marker string in record mode
// so imported corpus files stay byte-reproducible. Scripted and live modes
// generate a fresh crypto/rand hex marker so stale state cannot mask broken execution.
func generateClientLabMarker(tb testing.TB, mode clientLabMode, routeSlug, scenario string) string {
	tb.Helper()
	if mode == clientLabModeRecord {
		return clientLabRecordedTokenSeed + "_" + scenario
	}
	var raw [8]byte
	_, err := rand.Read(raw[:])
	require.NoError(tb, err)
	return fmt.Sprintf("tr_lab_%s_%s", strings.ReplaceAll(routeSlug, "_", ""), hex.EncodeToString(raw[:]))
}

// buildClientLabScenarioScript constructs the declarative mockupstream.Script,
// CLI user prompt, and expected final assistant substring for scenario. Text
// scenarios emit one assistant reply, whereas tool scenarios emit a shell tool
// call on Turn 1, a completion reply on Turn 2, and a Default side-channel reply.
func buildClientLabScenarioScript(route clientLabRoute, scenario, token string) (testkit.Script, string, string) {
	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel

	if scenario == clientLabScenarioText {
		replyText := "Verified marker: " + token
		sse := buildUpstreamTextSSE(upProto, upModel, "lab_text_1", replyText)
		zeroTools := 0
		return testkit.Script{
			Name: "clientlab_text",
			Turns: []testkit.Turn{{
				Match: testkit.Match{ToolResults: &zeroTools},
				Reply: testkit.Reply{Raw: sse},
			}},
			Default: testkit.Reply{Raw: sse},
		}, "Reply briefly to acknowledge this ping.", token
	}

	shellCmd := fmt.Sprintf("printf '%%s' '%s' > result.txt", token)
	argsObj := map[string]string{
		route.profile.shellCommandField: shellCmd,
	}
	argsBytes, err := json.Marshal(argsObj)
	if err != nil {
		panic(fmt.Sprintf("marshal shell tool args: %v", err))
	}

	doneToken := "TOOL_DONE_" + token
	turn1SSE := buildUpstreamToolCallSSE(upProto, upModel, "call_clientlab_1", route.profile.shellToolName, string(argsBytes))
	turn2SSE := buildUpstreamTextSSE(upProto, upModel, "lab_tool_2", "Completed write: "+doneToken)
	bgSSE := buildUpstreamTextSSE(upProto, upModel, "lab_bg", "Background acknowledgment")

	zeroResults := 0
	oneResult := 1
	return testkit.Script{
		Name: "clientlab_tool",
		Turns: []testkit.Turn{
			{
				Match: testkit.Match{ToolResults: &zeroResults},
				Reply: testkit.Reply{Raw: turn1SSE},
			},
			{
				Match: testkit.Match{ToolResults: &oneResult},
				Reply: testkit.Reply{Raw: turn2SSE},
			},
		},
		Default: testkit.Reply{Raw: bgSSE},
	}, "Use your shell tool to run the command requested by the assistant and then confirm.", doneToken
}

// buildUpstreamTextSSE synthesizes a valid single-turn streaming text SSE
// payload in upProto's native wire format with deterministic token usage.
// Unsupported upstream protocol identifiers panic immediately because T6 routes
// are restricted to the four registered text generation protocols.
func buildUpstreamTextSSE(upProto protocol.ProtocolID, upModel, idSuffix, text string) string {
	textJSON, _ := json.Marshal(text)
	modelJSON, _ := json.Marshal(upModel)

	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		return strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_%s","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":24,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, idSuffix, modelJSON),
			"",
			"event: content_block_start",
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			"",
			"event: content_block_delta",
			fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%s}}`, textJSON),
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIResponses:
		msgID := "msg_" + idSuffix
		respID := "resp_" + idSuffix
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":%q,"object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, respID, modelJSON),
			"",
			"event: response.in_progress",
			fmt.Sprintf(`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":%q,"object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, respID, modelJSON),
			"",
			"event: response.output_item.added",
			fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":%q,"type":"message","status":"in_progress","role":"assistant","content":[]}}`, msgID),
			"",
			"event: response.content_part.added",
			fmt.Sprintf(`data: {"type":"response.content_part.added","sequence_number":3,"item_id":%q,"output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`, msgID),
			"",
			"event: response.output_text.delta",
			fmt.Sprintf(`data: {"type":"response.output_text.delta","sequence_number":4,"item_id":%q,"output_index":0,"content_index":0,"delta":%s}`, msgID, textJSON),
			"",
			"event: response.output_text.done",
			fmt.Sprintf(`data: {"type":"response.output_text.done","sequence_number":5,"item_id":%q,"output_index":0,"content_index":0,"text":%s}`, msgID, textJSON),
			"",
			"event: response.content_part.done",
			fmt.Sprintf(`data: {"type":"response.content_part.done","sequence_number":6,"item_id":%q,"output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":%s}}`, msgID, textJSON),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":{"id":%q,"type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}}`, msgID, textJSON),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":8,"response":{"id":%q,"object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":%q,"type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}],"usage":{"input_tokens":24,"output_tokens":12,"total_tokens":36,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, respID, modelJSON, msgID, textJSON),
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIChatCompletions:
		chatID := "chatcmpl_" + idSuffix
		return strings.Join([]string{
			fmt.Sprintf(`data: {"id":%q,"object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","content":%s},"finish_reason":null}]}`, chatID, modelJSON, textJSON),
			"",
			fmt.Sprintf(`data: {"id":%q,"object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, chatID, modelJSON),
			"",
			fmt.Sprintf(`data: {"id":%q,"object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":24,"completion_tokens":12,"total_tokens":36,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`, chatID, modelJSON),
			"",
			"data: [DONE]",
			"",
			"",
		}, "\n")

	case protocol.ProtocolGeminiGenerateContent:
		return fmt.Sprintf(
			"data: {\"responseId\":%q,\"modelVersion\":%s,\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%s}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":24,\"candidatesTokenCount\":12,\"totalTokenCount\":36}}\n\n",
			"gem_"+idSuffix,
			modelJSON,
			textJSON,
		)

	default:
		panic("unsupported upstream protocol: " + string(upProto))
	}
}

// buildUpstreamToolCallSSE synthesizes a streaming single-tool-call SSE payload
// in upProto's native wire format, quoting argsJSON on Messages, Responses, and
// Chat while embedding raw object args plus thoughtSignature on Gemini.
// Unsupported upstream protocol identifiers panic immediately.
func buildUpstreamToolCallSSE(upProto protocol.ProtocolID, upModel, callID, toolName, argsJSON string) string {
	argsQuoted, _ := json.Marshal(argsJSON)
	modelJSON, _ := json.Marshal(upModel)
	nameJSON, _ := json.Marshal(toolName)

	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		return strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_tool_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":48,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelJSON),
			"",
			"event: content_block_start",
			fmt.Sprintf(`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":%q,"name":%s,"input":{}}}`, callID, nameJSON),
			"",
			"event: content_block_delta",
			fmt.Sprintf(`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":%s}}`, argsQuoted),
			"",
			"event: content_block_stop",
			`data: {"type":"content_block_stop","index":0}`,
			"",
			"event: message_delta",
			`data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":16}}`,
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIResponses:
		itemID := "fc_" + callID
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_tool_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.in_progress",
			fmt.Sprintf(`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_tool_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.output_item.added",
			fmt.Sprintf(`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":%q,"type":"function_call","status":"in_progress","call_id":%q,"name":%s,"arguments":""}}`, itemID, callID, nameJSON),
			"",
			"event: response.function_call_arguments.delta",
			fmt.Sprintf(`data: {"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":%q,"output_index":0,"delta":%s}`, itemID, argsQuoted),
			"",
			"event: response.function_call_arguments.done",
			fmt.Sprintf(`data: {"type":"response.function_call_arguments.done","sequence_number":4,"item_id":%q,"output_index":0,"arguments":%s}`, itemID, argsQuoted),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}}`, itemID, callID, nameJSON, argsQuoted),
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":6,"response":{"id":"resp_tool_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":%q,"type":"function_call","status":"completed","call_id":%q,"name":%s,"arguments":%s}],"usage":{"input_tokens":48,"output_tokens":16,"total_tokens":64,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON, itemID, callID, nameJSON, argsQuoted),
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIChatCompletions:
		return strings.Join([]string{
			fmt.Sprintf(`data: {"id":"chatcmpl_tool_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":%q,"type":"function","function":{"name":%s,"arguments":""}}]},"finish_reason":null}]}`, modelJSON, callID, nameJSON),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_tool_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":%s}}]},"finish_reason":null}]}`, modelJSON, argsQuoted),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_tool_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, modelJSON),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_tool_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":48,"completion_tokens":16,"total_tokens":64,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`, modelJSON),
			"",
			"data: [DONE]",
			"",
			"",
		}, "\n")

	case protocol.ProtocolGeminiGenerateContent:
		return fmt.Sprintf(
			"data: {\"responseId\":\"gem_tool_1\",\"modelVersion\":%s,\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"id\":%q,\"name\":%s,\"args\":%s},\"thoughtSignature\":\"sig_clientlab_tool_1\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":48,\"candidatesTokenCount\":16,\"totalTokenCount\":64}}\n\n",
			modelJSON,
			callID,
			nameJSON,
			argsJSON,
		)

	default:
		panic("unsupported upstream protocol: " + string(upProto))
	}
}

// prepareClientLabInvocation renders configuration templates from labRoot into
// isolated home, work, and config subdirectories under tb.TempDir() and returns
// the command specification for prof. Thinking controls remain disabled unless
// enableReasoning is true so text and tool scenarios isolate non-reasoning paths.
func prepareClientLabInvocation(
	tb testing.TB,
	labRoot string,
	prof clientLabProfile,
	gatewayBaseURL string,
	prompt string,
	enableReasoning bool,
) clientLabInvocation {
	tb.Helper()
	runRoot := tb.TempDir()
	homeDir := filepath.Join(runRoot, "home")
	workDir := filepath.Join(runRoot, "work")
	configDir := filepath.Join(runRoot, "config")
	for _, d := range []string{homeDir, workDir, configDir} {
		require.NoError(tb, os.MkdirAll(d, 0o755))
	}

	binDir := filepath.Join(labRoot, "node_modules", ".bin")
	tmplRoot := filepath.Join(labRoot, "templates")
	env := buildIsolatedClientEnv(homeDir)

	switch prof.driver {
	case clientDriverCodex:
		effort := "none"
		if enableReasoning {
			effort = "medium"
		}
		rendered := renderClientTemplateFile(tb, filepath.Join(tmplRoot, "codex", "config.toml.tmpl"), map[string]string{
			"{{MODEL}}":            prof.clientModel,
			"{{REASONING_EFFORT}}": effort,
			"{{BASE_URL}}":         strings.TrimRight(gatewayBaseURL, "/"),
			"{{API_KEY_ENV}}":      clientLabAPIKeyEnvName,
		})
		require.NoError(tb, os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(rendered), 0o600))
		env = append(env,
			"CODEX_HOME="+configDir,
			clientLabAPIKeyEnvName+"="+clientLabSyntheticAPIKey,
		)
		return clientLabInvocation{
			executable: clientBinaryPath(binDir, "codex"),
			args: []string{
				"exec",
				"--json",
				"--skip-git-repo-check",
				"--ephemeral",
				"--dangerously-bypass-approvals-and-sandbox",
				"-C", workDir,
				prompt,
			},
			env:       env,
			workDir:   workDir,
			configDir: configDir,
		}

	case clientDriverClaudeCode:
		rendered := renderClientTemplateFile(tb, filepath.Join(tmplRoot, "claude-code", "settings.json.tmpl"), map[string]string{
			"{{BASE_URL}}": strings.TrimRight(gatewayBaseURL, "/"),
			"{{MODEL}}":    prof.clientModel,
		})
		settingsPath := filepath.Join(configDir, "settings.json")
		require.NoError(tb, os.WriteFile(settingsPath, []byte(rendered), 0o600))
		env = append(env,
			"ANTHROPIC_BASE_URL="+strings.TrimRight(gatewayBaseURL, "/"),
			"ANTHROPIC_API_KEY="+clientLabSyntheticAPIKey,
			"ANTHROPIC_MODEL="+prof.clientModel,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL="+prof.clientModel,
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"DISABLE_AUTOUPDATER=1",
			"DISABLE_TELEMETRY=1",
			"DISABLE_ERROR_REPORTING=1",
			"CLAUDE_CONFIG_DIR="+configDir,
		)
		if !enableReasoning {
			env = append(env, "MAX_THINKING_TOKENS=0")
		}
		var args []string
		if prof.claudeBare {
			args = append(args, "--bare")
		}
		args = append(args,
			"-p", prompt,
			"--output-format", "stream-json",
			"--verbose",
			"--no-session-persistence",
			"--permission-mode", "bypassPermissions",
		)
		return clientLabInvocation{
			executable: clientBinaryPath(binDir, "claude"),
			args:       args,
			env:        env,
			workDir:    workDir,
			configDir:  configDir,
		}

	case clientDriverPi:
		thinkingLevel := "off"
		reasoningBool := "false"
		if enableReasoning {
			thinkingLevel = "medium"
			reasoningBool = "true"
		}
		modelsJSON := renderClientTemplateFile(tb, filepath.Join(tmplRoot, "pi", "models.json.tmpl"), map[string]string{
			"{{API_KEY_ENV}}":       clientLabAPIKeyEnvName,
			"{{BASE_URL}}":          strings.TrimRight(gatewayBaseURL, "/"),
			"{{CHAT_MODEL}}":        "gpt-4o",
			"{{RESPONSES_MODEL}}":   "gpt-5",
			"{{MESSAGES_MODEL}}":    "claude-sonnet-4-5",
			"{{GEMINI_MODEL}}":      "gemini-2.5-pro",
			"{{REASONING_ENABLED}}": reasoningBool,
		})
		settingsJSON := renderClientTemplateFile(tb, filepath.Join(tmplRoot, "pi", "settings.json.tmpl"), map[string]string{
			"{{THINKING_LEVEL}}": thinkingLevel,
		})
		require.NoError(tb, os.WriteFile(filepath.Join(configDir, "models.json"), []byte(modelsJSON), 0o600))
		require.NoError(tb, os.WriteFile(filepath.Join(configDir, "settings.json"), []byte(settingsJSON), 0o600))
		env = append(env,
			"PI_CODING_AGENT_DIR="+configDir,
			"PI_TELEMETRY=0",
			"PI_OFFLINE=1",
			clientLabAPIKeyEnvName+"="+clientLabSyntheticAPIKey,
		)
		args := []string{
			"-p",
			"--mode", "json",
			"--model", "lab/" + prof.clientModel,
			"--no-session",
			"--offline",
			"--no-extensions",
			"--no-skills",
			"--no-context-files",
		}
		if enableReasoning {
			args = append(args, "--thinking", "medium")
		}
		args = append(args, prompt)
		return clientLabInvocation{
			executable: clientBinaryPath(binDir, "pi"),
			args:       args,
			env:        env,
			workDir:    workDir,
			configDir:  configDir,
		}

	default:
		tb.Fatalf("unsupported client driver %q", prof.driver)
		return clientLabInvocation{}
	}
}

// renderClientTemplateFile reads tmplPath and applies all placeholder
// replacements in deterministic lexical key order. Missing or unreadable
// template files fail tb immediately.
func renderClientTemplateFile(tb testing.TB, tmplPath string, replacements map[string]string) string {
	tb.Helper()
	raw, err := os.ReadFile(tmplPath)
	require.NoError(tb, err)
	keys := make([]string, 0, len(replacements))
	for k := range replacements {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := string(raw)
	for _, k := range keys {
		out = strings.ReplaceAll(out, k, replacements[k])
	}
	return out
}

// buildIsolatedClientEnv constructs a minimal environment slice preserving only
// safe OS variables while pointing HOME and USERPROFILE at homeDir. Ambient
// provider API keys and outbound proxy variables are omitted, and NO_PROXY
// forces loopback gateway traffic to connect directly.
func buildIsolatedClientEnv(homeDir string) []string {
	env := make([]string, 0, len(safeInheritedEnvKeys)+4)
	for _, key := range safeInheritedEnvKeys {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	env = append(env,
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	)
	return env
}

// runClientLabSubprocess executes inv under timeout, captures stdout and stderr,
// and parses the structured JSONL event stream according to the executable kind.
// Startup failures or context cancellations that produce no OS ExitError report
// exitCode -1 alongside runErr.
func runClientLabSubprocess(parentCtx context.Context, inv clientLabInvocation, timeout time.Duration) clientLabProcessResult {
	// Bound each CLI subprocess with an independent context deadline so truncated
	// SSE streams or unexpected prompts terminate instead of hanging the test binary.
	ctx, cancel := context.WithTimeout(parentCtx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, inv.executable, inv.args...)
	cmd.Dir = inv.workDir
	cmd.Env = inv.env

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			// Distinguish spawn failures and context-cancellation kills that never
			// produced an OS wait status from a clean exit code zero.
			exitCode = -1
		}
	}

	stdoutStr := stdoutBuf.String()
	baseName := strings.ToLower(filepath.Base(inv.executable))
	var parsed clientLabProcessResult
	switch {
	case strings.HasPrefix(baseName, "codex"):
		parsed = parseCodexJSONLOutput(stdoutStr)
	case strings.HasPrefix(baseName, "claude"):
		parsed = parseClaudeStreamJSONOutput(stdoutStr)
	case strings.HasPrefix(baseName, "pi"):
		parsed = parsePiJSONOutput(stdoutStr)
	}
	parsed.exitCode = exitCode
	parsed.runErr = runErr
	parsed.stdout = stdoutStr
	parsed.stderr = stderrBuf.String()
	return parsed
}

// parseCodexJSONLOutput extracts final agent message text, command execution
// counts, completion status, and error events from `codex exec --json` stdout.
// Blank or non-JSON lines are ignored, and failed command exits or error items
// append entries to errorMessages.
func parseCodexJSONLOutput(stdout string) clientLabProcessResult {
	var out clientLabProcessResult
	for line := range strings.SplitSeq(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] != '{' {
			continue
		}
		evType := gjson.Get(trimmed, "type").String()
		switch evType {
		case "item.completed":
			itemType := gjson.Get(trimmed, "item.type").String()
			switch itemType {
			case "agent_message":
				if txt := gjson.Get(trimmed, "item.text").String(); txt != "" {
					out.finalText = txt
				}
			case "command_execution":
				out.toolExecutions++
				status := gjson.Get(trimmed, "item.status").String()
				code := gjson.Get(trimmed, "item.exit_code").Int()
				if status == "failed" || code != 0 {
					out.errorMessages = append(out.errorMessages, fmt.Sprintf("command_execution status=%s exit=%d", status, code))
				}
			case "error":
				msg := gjson.Get(trimmed, "item.message").String()
				out.errorMessages = append(out.errorMessages, "item.error: "+msg)
			}
		case "turn.completed":
			out.completed = true
		case "turn.failed", "error":
			msg := gjson.Get(trimmed, "error.message").String()
			if msg == "" {
				msg = gjson.Get(trimmed, "message").String()
			}
			if msg == "" {
				msg = evType
			}
			out.errorMessages = append(out.errorMessages, msg)
		}
	}
	return out
}

// parseClaudeStreamJSONOutput extracts final result text, tool_result counts,
// completion status, and error flags from `claude --output-format stream-json`.
// Blank or non-JSON lines are skipped, and only a terminal result event with
// subtype "success" and is_error false marks completed true.
func parseClaudeStreamJSONOutput(stdout string) clientLabProcessResult {
	var out clientLabProcessResult
	for line := range strings.SplitSeq(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] != '{' {
			continue
		}
		evType := gjson.Get(trimmed, "type").String()
		switch evType {
		case "assistant":
			if apiErr := gjson.Get(trimmed, "error").String(); apiErr != "" {
				out.errorMessages = append(out.errorMessages, "assistant.error: "+apiErr)
			}
			gjson.Get(trimmed, "message.content").ForEach(func(_, blk gjson.Result) bool {
				if blk.Get("type").String() == "text" {
					if txt := blk.Get("text").String(); txt != "" {
						out.finalText = txt
					}
				}
				return true
			})
		case "user":
			gjson.Get(trimmed, "message.content").ForEach(func(_, blk gjson.Result) bool {
				if blk.Get("type").String() == "tool_result" {
					out.toolExecutions++
					if blk.Get("is_error").Bool() {
						out.errorMessages = append(out.errorMessages, "tool_result is_error: "+blk.Get("content").String())
					}
				}
				return true
			})
		case "result":
			subtype := gjson.Get(trimmed, "subtype").String()
			isErr := gjson.Get(trimmed, "is_error").Bool()
			resTxt := gjson.Get(trimmed, "result").String()
			if resTxt != "" {
				out.finalText = resTxt
			}
			if !isErr && subtype == "success" {
				out.completed = true
			} else {
				out.errorMessages = append(out.errorMessages, fmt.Sprintf("result subtype=%s is_error=%v result=%s", subtype, isErr, resTxt))
			}
		}
	}
	return out
}

// parsePiJSONOutput extracts final assistant text, tool_execution_end counts,
// agent_settled status, and assistant/retry errors from `pi --mode json`.
// Because pi can exit with status 0 after a stream failure, error or aborted
// stopReason values on assistant messages record explicit errorMessages entries.
func parsePiJSONOutput(stdout string) clientLabProcessResult {
	var out clientLabProcessResult
	for line := range strings.SplitSeq(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || trimmed[0] != '{' {
			continue
		}
		evType := gjson.Get(trimmed, "type").String()
		switch evType {
		case "tool_execution_end":
			out.toolExecutions++
			if gjson.Get(trimmed, "isError").Bool() {
				out.errorMessages = append(out.errorMessages, "pi tool_execution_end isError=true")
			}
		case "message_end":
			if gjson.Get(trimmed, "message.role").String() != "assistant" {
				continue
			}
			stopReason := gjson.Get(trimmed, "message.stopReason").String()
			errMsg := gjson.Get(trimmed, "message.errorMessage").String()
			if stopReason == "error" || stopReason == "aborted" || errMsg != "" {
				out.errorMessages = append(out.errorMessages, fmt.Sprintf("stopReason=%s error=%s", stopReason, errMsg))
			}
			var textParts strings.Builder
			gjson.Get(trimmed, "message.content").ForEach(func(_, blk gjson.Result) bool {
				if blk.Get("type").String() == "text" {
					_, _ = textParts.WriteString(blk.Get("text").String())
				}
				return true
			})
			if textParts.Len() > 0 {
				out.finalText = textParts.String()
			}
		case "auto_retry_end":
			if !gjson.Get(trimmed, "success").Bool() {
				out.errorMessages = append(out.errorMessages, "auto_retry_end: "+gjson.Get(trimmed, "finalError").String())
			}
		case "agent_settled":
			if gjson.Get(trimmed, "aborted").Bool() {
				out.errorMessages = append(out.errorMessages, "agent_settled aborted=true")
			} else {
				out.completed = true
			}
		}
	}
	return out
}

// ServeHTTP buffers incoming request bytes for optional _incoming capture,
// restores r.Body for downstream Gin handlers, and records HTTP status codes.
// Successful HTTP 200 generation requests also persist raw client capture
// bundles when g.captureDir is non-empty.
func (g *clientLabGatewayRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var rawBody []byte
	if r.Body != nil {
		rawBody, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(rawBody))
	}
	rawHeaders := r.Header.Clone()
	_, hasGenEndpoint := mockupstream.IdentifyEndpoint(r.URL.Path, r.URL.RawQuery)
	isGen := hasGenEndpoint && r.Method == http.MethodPost

	sw := &statusCapturingResponseWriter{ResponseWriter: w, status: http.StatusOK}
	g.next.ServeHTTP(sw, r)

	// Record the exchange and claim a monotonic turn number under g.mu before
	// releasing the lock so disk I/O does not block concurrent HTTP requests.
	g.mu.Lock()
	g.exchanges = append(g.exchanges, gatewayObservedExchange{
		method:       r.Method,
		path:         r.URL.Path,
		status:       sw.status,
		isGeneration: isGen,
	})
	turn := 0
	if g.captureDir != "" && isGen && sw.status == http.StatusOK && len(rawBody) > 0 {
		g.captureTurn++
		turn = g.captureTurn
	}
	g.mu.Unlock()

	if turn > 0 {
		if err := g.writeIngressCaptureBundle(turn, rawHeaders, rawBody); err != nil {
			// Retain disk capture failures under g.mu so caller assertions fail
			// explicitly instead of silently missing recorded corpus turns.
			g.mu.Lock()
			g.captureErrors = append(g.captureErrors, err.Error())
			g.mu.Unlock()
		}
	}
}

// summary returns the number of HTTP 5xx responses, HTTP 200 generation
// responses, and cloned capture error messages observed by g so far.
func (g *clientLabGatewayRecorder) summary() (gateway5xx int, generation200 int, captureErrs []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ex := range g.exchanges {
		if ex.status >= 500 {
			gateway5xx++
		}
		if ex.isGeneration && ex.status == http.StatusOK {
			generation200++
		}
	}
	return gateway5xx, generation200, slices.Clone(g.captureErrors)
}

// writeIngressCaptureBundle writes one IncomingCapture JSON file containing the
// untouched client request body and raw HTTP headers into g.captureDir. Any
// JSON marshaling, directory creation, or file write failure returns an error.
func (g *clientLabGatewayRecorder) writeIngressCaptureBundle(turn int, headers http.Header, body []byte) error {
	flatHeaders := make(map[string]string, len(headers))
	for k, vals := range headers {
		if len(vals) > 0 {
			flatHeaders[k] = strings.Join(vals, ", ")
		}
	}
	bundle := testkit.IncomingCapture{
		Meta:        g.baseMeta,
		RawHeaders:  flatHeaders,
		Turn:        turn,
		RequestBody: jsontext.Value(bytes.Clone(body)),
	}
	encoded, err := testkit.MarshalDeterministicIndent(bundle)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(g.captureDir, 0o755); err != nil {
		return err
	}
	fileName := fmt.Sprintf("%s_%s_%03d.capture.json", g.baseMeta.Client, g.baseMeta.Scenario, turn)
	return os.WriteFile(filepath.Join(g.captureDir, fileName), encoded, 0o600)
}

// WriteHeader records statusCode on the first call before delegating to the
// underlying http.ResponseWriter. Subsequent calls leave the recorded status
// unchanged while forwarding to the wrapped writer.
func (w *statusCapturingResponseWriter) WriteHeader(statusCode int) {
	if !w.wroteHeader {
		w.status = statusCode
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

// Write marks HTTP 200 committed when WriteHeader has not been called yet and
// delegates byte writing to the underlying http.ResponseWriter. Later writes
// preserve the already committed status code.
func (w *statusCapturingResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

// Flush forwards incremental SSE flushes to the underlying ResponseWriter when
// http.Flusher is implemented. Writers without Flush support keep default buffering.
func (w *statusCapturingResponseWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// Hijack forwards raw connection hijacking for WebSocket or truncated stream tests.
func (w *statusCapturingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// hasTurn2ToolResultRequest reports whether reqs contains at least one matched
// non-default turn carrying one or more historical tool results.
func hasTurn2ToolResultRequest(reqs []mockupstream.RecordedRequest) bool {
	for _, rec := range reqs {
		if !rec.UsedDefault && rec.Summary.ToolResults >= 1 && rec.ResponseStatus == http.StatusOK {
			return true
		}
	}
	return false
}

// truncateForDiag trims surrounding whitespace from s and caps its length at
// maxBytes with a trailing ellipsis. Short strings return trimmed unchanged.
func truncateForDiag(s string, maxBytes int) string {
	trimmed := strings.TrimSpace(s)
	// Cap diagnostic snippets so verbose CLI logs stay readable in failure output.
	if len(trimmed) <= maxBytes {
		return trimmed
	}
	return trimmed[:maxBytes] + "..."
}

// describeLegacyClientLabFailureReason maps each verified failing (route,
// scenario, rules) tuple on the legacy bridge engine to a single-line root
// cause stored in legacy_baseline.json. Unrecognized combinations return empty
// so evaluate fails loudly rather than writing generic placeholder reasons.
func describeLegacyClientLabFailureReason(route, scenario string, rules []string) string {
	codexTextRules := []string{
		"MSG-MAX-TOKENS",
		ruleT6ClientExitNonZero,
		ruleT6ClientErrorEvent,
		ruleT6MissingExpectedText,
		ruleT6UsageSettlementMismatch,
	}
	codexToolRules := []string{
		"MSG-MAX-TOKENS",
		ruleT6ClientExitNonZero,
		ruleT6ClientErrorEvent,
		ruleT6MissingExpectedText,
		ruleT6ToolFileMismatch,
		ruleT6ToolExecCountMismatch,
		ruleT6MissingTurn2ToolResult,
		ruleT6UsageSettlementMismatch,
	}
	if route == "codex_via_anthropic" && scenario == clientLabScenarioText && slices.Equal(rules, codexTextRules) {
		return "ResponsesToAnthropicRequest treats reasoning.effort \"none\" from Codex CLI as unrecognized high-effort thinking with budget_tokens 10240 above default max_tokens 8192."
	}
	if route == "codex_via_anthropic" && scenario == clientLabScenarioTool && slices.Equal(rules, codexToolRules) {
		return "ResponsesToAnthropicRequest treats reasoning.effort \"none\" from Codex CLI as unrecognized high-effort thinking with budget_tokens 10240 above default max_tokens 8192."
	}
	return ""
}
