package app

import (
	"context"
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
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
)

// client_lab_transport_faults_scenario_test.go exercises real CLI behavior
// across gateway transport and lifecycle edge cases: converted HTTP 4xx/5xx
// error envelopes, max_tokens and refusal finish reasons, pre-semantic SSE
// error failover, keepalive-committed SSE error termination, mid-stream client
// cancellation without provider health penalties, Claude JSON output mode, and
// extended Codex Responses WebSocket bridge scenarios.
//
// Each subtest drives pinned Codex CLI, Claude Code, pi, or DeepSeek Harness
// (dsh) subprocesses against the in-process protocolLabRouter under bounded
// concurrency and verifies protocol-native error delivery, clean subprocess
// exit without hangs, health isolation, and settled UsageLog parity.

const (
	// Transport and fault scenario slugs identify T6 subtests and verification markers.
	clientLabScenarioUpstreamHTTPErr  = "lab_upstream_http_errors"
	clientLabScenarioFinishReasons    = "lab_finish_reasons"
	clientLabScenarioPreSemanticFail  = "lab_pre_semantic_sse_failover"
	clientLabScenarioKeepaliveSSEErr  = "lab_keepalive_committed_sse_error"
	clientLabScenarioClientCancel     = "lab_client_disconnect_cancel"
	clientLabScenarioClaudeJSONOutput = "lab_claude_json_output"
	clientLabScenarioCodexWSExtended  = "lab_codex_websocket_extended"
)

// labOpsErrorRecorder captures asynchronous Ops error log inputs enqueued by
// gateway handlers so client-disconnect tests can assert zero false upstream
// error logs.
type labOpsErrorRecorder struct {
	// mu serializes concurrent Enqueue writes from HTTP handler goroutines
	// against Entries snapshots read after subprocess termination.
	mu      sync.Mutex                   // guards entries
	entries []ops.OpsInsertErrorLogInput // captured Ops error inputs
}

// clientLabStatusCaptureWriter wraps an http.ResponseWriter to capture the
// committed HTTP status code while preserving http.Flusher and ResponseController
// unwrapping for SSE keepalive tests.
type clientLabStatusCaptureWriter struct {
	http.ResponseWriter     // underlying HTTP response writer
	status              int // first HTTP status code written via WriteHeader
	wroteHeader         bool
}

// Enqueue appends input to r's thread-safe slice for later inspection.
func (r *labOpsErrorRecorder) Enqueue(_ *ops.OpsService, input *ops.OpsInsertErrorLogInput) {
	if input == nil {
		return
	}
	r.mu.Lock()
	r.entries = append(r.entries, *input)
	r.mu.Unlock()
}

// Entries returns an independent copy of all Ops error log inputs captured so far.
func (r *labOpsErrorRecorder) Entries() []ops.OpsInsertErrorLogInput {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ops.OpsInsertErrorLogInput, len(r.entries))
	copy(out, r.entries)
	return out
}

// WriteHeader records the first committed HTTP status code and delegates to the
// underlying writer.
func (w *clientLabStatusCaptureWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

// Flush forwards SSE flushes to the underlying ResponseWriter when it
// implements http.Flusher.
func (w *clientLabStatusCaptureWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController.
func (w *clientLabStatusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// TestClientLabTransportAndFaultScenarios runs real Codex CLI, Claude Code,
// pi, and DeepSeek Harness (dsh) subprocesses across HTTP error envelopes,
// finish reasons, pre-semantic SSE failover, keepalive-committed SSE errors,
// mid-stream client cancellation, Claude JSON output mode, and extended Codex
// WebSocket bridge workflows when TOKENROUTER_CLIENTLAB=1 is enabled in
// scripted mode.
func TestClientLabTransportAndFaultScenarios(t *testing.T) {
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

	t.Run(clientLabScenarioUpstreamHTTPErr, func(t *testing.T) {
		cases := []struct {
			name   string         // subtest identifier
			route  clientLabRoute // CLI profile and upstream protocol
			status int            // upstream HTTP status returned
		}{
			{name: "codex_via_anthropic_400", route: makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")), status: http.StatusBadRequest},
			{name: "codex_via_anthropic_401", route: makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")), status: http.StatusUnauthorized},
			{name: "claude_via_openai_400", route: makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")), status: http.StatusBadRequest},
			{name: "claude_via_gemini_400", route: makeCustomClientLabRoute("claude_default", geminiFlash), status: http.StatusBadRequest},
			{name: "pi_chat_via_anthropic_500", route: makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")), status: http.StatusInternalServerError},
			{name: "pi_responses_via_chat_429", route: makeCustomClientLabRoute("pi_responses", findLabProviderKind("openai_chat")), status: http.StatusTooManyRequests},
			{name: "pi_messages_via_gemini_400", route: makeCustomClientLabRoute("pi_messages", geminiFlash), status: http.StatusBadRequest},
			{name: "dsh_via_gemini_400", route: makeCustomClientLabRoute("dsh", geminiFlash), status: http.StatusBadRequest},
			{name: "dsh_via_openai_chat_429", route: makeCustomClientLabRoute("dsh", findLabProviderKind("openai_chat")), status: http.StatusTooManyRequests},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportUpstreamHTTPErrorCell(t, labRoot, tc.route, tc.status)
			})
		}
	})

	t.Run(clientLabScenarioFinishReasons, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_responses", findLabProviderKind("openai_chat")),
			makeCustomClientLabRoute("pi_messages", geminiFlash),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			for _, kind := range []string{"max_tokens", "refusal"} {
				t.Run(kind+"/"+route.slug, func(t *testing.T) {
					enableClientLabParallel(t, mode)
					runTransportFinishReasonCell(t, labRoot, route, kind)
				})
			}
		}
	})

	t.Run(clientLabScenarioPreSemanticFail, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_messages", findLabProviderKind("openai")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportPreSemanticSSEFailoverCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioKeepaliveSSEErr, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("pi_messages", geminiFlash),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportKeepaliveCommittedErrorCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioClientCancel, func(t *testing.T) {
		routes := []clientLabRoute{
			makeCustomClientLabRoute("codex", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("claude_default", findLabProviderKind("openai")),
			makeCustomClientLabRoute("pi_chat", findLabProviderKind("anthropic")),
			makeCustomClientLabRoute("dsh", findLabProviderKind("openai")),
		}
		for _, route := range routes {
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportClientDisconnectCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioClaudeJSONOutput, func(t *testing.T) {
		for _, provSpec := range []labProviderKindSpec{
			findLabProviderKind("openai"),
			findLabProviderKind("openai_chat"),
			geminiFlash,
		} {
			route := makeCustomClientLabRoute("claude_default", provSpec)
			t.Run(route.slug, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportClaudeJSONOutputCell(t, labRoot, route)
			})
		}
	})

	t.Run(clientLabScenarioCodexWSExtended, func(t *testing.T) {
		wsProviders := []labProviderKindSpec{
			stage5OpenAIAPIKeyPassthroughLabSpec(),
			grokLabProviderSpecs()[0],
			grokLabProviderSpecs()[1],
		}
		for _, provSpec := range wsProviders {
			t.Run("tool/"+provSpec.kind, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportCodexWSToolCell(t, labRoot, provSpec, false)
			})
			t.Run("parallel_tool/"+provSpec.kind, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportCodexWSToolCell(t, labRoot, provSpec, true)
			})
			t.Run("reasoning_tool/"+provSpec.kind, func(t *testing.T) {
				enableClientLabParallel(t, mode)
				runTransportCodexWSReasoningCell(t, labRoot, provSpec)
			})
		}
		t.Run("failover/openai_apikey_passthrough", func(t *testing.T) {
			enableClientLabParallel(t, mode)
			runTransportCodexWSFailoverCell(t, labRoot, stage5OpenAIAPIKeyPassthroughLabSpec())
		})
	})
}

// runTransportUpstreamHTTPErrorCell returns a single-provider upstream HTTP
// error in route.provider's native error format and asserts that the CLI exits
// promptly with a parsed error (without hanging) and zero usage logs settle.
func runTransportUpstreamHTTPErrorCell(t *testing.T, labRoot string, route clientLabRoute, status int) {
	t.Helper()
	errBody := formatUpstreamJSONError(route.provider.upstreamProtocol, status, fmt.Sprintf("simulated upstream %d failure", status))
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, errBody)
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:           []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
		MaxProviderSwitches: 1,
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Ping upstream error check.", false)
	res := runClientLabSubprocess(t.Context(), inv, 25*time.Second)

	require.NotEqual(t, -1, res.exitCode, "CLI hung on HTTP %d error (%s): stderr=%s", status, route.slug, res.stderr)
	reportedFailure := res.exitCode != 0 || len(res.errorMessages) > 0 || !res.completed
	require.True(t, reportedFailure, "CLI did not surface HTTP %d failure on %s: %+v", status, route.slug, res)
	require.Empty(t, lab.UsageLogs(), "failed HTTP %d attempt should not settle UsageLog on %s", status, route.slug)
}

// runTransportFinishReasonCell emits a streaming text response terminating with
// either max_tokens/length or refusal/content_filter and verifies zero gateway
// 5xx responses, prompt CLI termination without hangs, and exact UsageLog parity.
func runTransportFinishReasonCell(t *testing.T, labRoot string, route clientLabRoute, kind string) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug+"_"+kind, clientLabScenarioFinishReasons)
	upSSE := buildUpstreamFinishReasonSSE(route.provider.upstreamProtocol, route.provider.upstreamModel, kind, token)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "clientlab_finish_" + kind,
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

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Reply with finish reason test.", false)
	res := runClientLabSubprocess(t.Context(), inv, 25*time.Second)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.NotEqual(t, -1, res.exitCode, "CLI hung on finish reason %s (%s): stderr=%s", kind, route.slug, res.stderr)
	require.Contains(t, res.stdout, token, "CLI output did not receive %s text marker on %s", kind, route.slug)
	require.GreaterOrEqual(t, gen200, 1)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runTransportPreSemanticSSEFailoverCell returns HTTP 200 SSE preamble frames
// followed immediately by a retryable SSE error on Provider 101 (before any
// semantic content), verifying transparent failover to Provider 102 with zero
// gateway 5xx responses and Provider 102 usage attribution.
func runTransportPreSemanticSSEFailoverCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioPreSemanticFail)
	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel

	primaryErrSSE := buildUpstreamPreSemanticErrorSSE(upProto, upModel)
	secondarySSE := buildUpstreamTextSSE(upProto, upModel, "presem_ok", "Pre-semantic failover ok: "+token)

	var (
		p1Hits atomic.Int32
		viols  clientLabViolationCollector
	)
	p1Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		viols.Validate(upProto, raw, route.provider.validation)
		p1Hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, primaryErrSSE)
	}))
	defer p1Srv.Close()

	secondaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "presem_secondary",
			Default: testkit.Reply{Raw: secondarySSE},
		},
		Validation: route.provider.validation,
	})
	p2Srv := httptest.NewServer(secondaryH)
	defer p2Srv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{
			makeLabProviderSpec(101, 0, p1Srv.URL, route.provider),
			makeLabProviderSpec(102, 1, p2Srv.URL, route.provider),
		},
		MaxProviderSwitches: 2,
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Acknowledge pre-semantic failover.", false)
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, viols.Snapshot(), "pre-semantic failover primary violations on %s", route.slug)
	require.GreaterOrEqual(t, p1Hits.Load(), int32(1), "primary provider was never contacted")
	require.NotEmpty(t, secondaryH.Requests(), "secondary provider was never contacted")
	require.Empty(t, secondaryH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.finalText, token)

	logs := lab.UsageLogs()
	require.Equal(t, gen200, len(logs))
	for _, lg := range logs {
		require.Equal(t, int64(102), lg.ProviderID)
	}
}

// runTransportKeepaliveCommittedErrorCell delays a non-retryable upstream HTTP
// 400 failure past KeepaliveInterval so the gateway commits HTTP 200
// text/event-stream early and must emit a valid client-protocol terminal SSE
// error frame instead of hanging.
func runTransportKeepaliveCommittedErrorCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	errBody := formatUpstreamJSONError(route.provider.upstreamProtocol, http.StatusBadRequest, "delayed upstream failure after keepalive")
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		// Sleep past KeepaliveInterval so the gateway commits 200 text/event-stream
		// with keepalive pings before observing the upstream HTTP 400 error.
		select {
		case <-time.After(160 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, errBody)
	}))
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:           []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
		KeepaliveInterval:   40 * time.Millisecond,
		MaxProviderSwitches: 1,
	})
	var (
		ctMu           sync.Mutex
		sawCommittedCT bool
	)
	ctObserver := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isGen := false
		if r.Method == http.MethodPost {
			_, isGen = mockupstream.IdentifyEndpoint(r.URL.Path, r.URL.RawQuery)
		}
		rw := &clientLabStatusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
		lab.ServeHTTP(rw, r)
		if isGen && rw.status == http.StatusOK && strings.Contains(rw.Header().Get("Content-Type"), "text/event-stream") {
			ctMu.Lock()
			sawCommittedCT = true
			ctMu.Unlock()
		}
	})
	gwRec := &clientLabGatewayRecorder{next: ctObserver}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Ping keepalive error path.", false)
	res := runClientLabSubprocess(t.Context(), inv, 25*time.Second)

	ctMu.Lock()
	committedSSE := sawCommittedCT
	ctMu.Unlock()
	require.True(t, committedSSE, "gateway did not commit HTTP 200 text/event-stream via keepalive before upstream 400 on %s", route.slug)
	require.NotEqual(t, -1, res.exitCode, "CLI hung after keepalive-committed SSE error on %s: stderr=%s", route.slug, res.stderr)
	reportedFailure := res.exitCode != 0 || len(res.errorMessages) > 0 || !res.completed
	require.True(t, reportedFailure, "CLI did not detect keepalive-committed SSE error on %s: %+v", route.slug, res)
}

// runTransportClientDisconnectCell cancels a real CLI subprocess mid-stream
// after the upstream has flushed an initial SSE chunk and paused, verifying
// zero gateway 5xx responses, zero provider health or EWMA penalties, and zero
// false upstream error entries in OpsQueue.
func runTransportClientDisconnectCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	upProto := route.provider.upstreamProtocol
	upModel := route.provider.upstreamModel
	partialChunk := buildUpstreamPartialChunkSSE(upProto, upModel)

	firstChunkSent := make(chan struct{})
	var markSent sync.Once
	releaseUpstream := make(chan struct{})

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, partialChunk)
		if fl != nil {
			fl.Flush()
		}
		markSent.Do(func() { close(firstChunkSent) })
		select {
		case <-r.Context().Done():
		case <-releaseUpstream:
		}
	}))
	defer upSrv.Close()
	// Register close(releaseUpstream) after upSrv.Close() so LIFO teardown
	// unblocks any still-open upstream handler before upSrv.Close() waits.
	defer close(releaseUpstream)

	opsRec := &labOpsErrorRecorder{}
	lab := newProtocolLabRouter(t, labOptions{
		Providers:           []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, route.provider)},
		OpsQueue:            opsRec,
		MaxProviderSwitches: 1,
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocation(t, labRoot, route.profile, gwSrv.URL, "Stream a long response.", false)
	cancelCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	slotAcquired := make(chan struct{})
	doneCh := make(chan clientLabProcessResult, 1)
	go func() {
		doneCh <- runClientLabSubprocessWithHook(cancelCtx, inv, 20*time.Second, func() {
			close(slotAcquired)
		})
	}()

	// Wait until the subprocess acquires a bounded worker slot before arming
	// the first-chunk deadline so queued parallel tests cannot flake on slow CI.
	select {
	case <-slotAcquired:
	case res := <-doneCh:
		t.Fatalf("subprocess exited before acquiring worker slot on %s: %+v", route.slug, res)
	case <-t.Context().Done():
		t.Fatalf("test context cancelled while waiting for worker slot on %s", route.slug)
	}

	select {
	case <-firstChunkSent:
		// Allow the first chunk to reach the client before severing the subprocess.
		time.Sleep(80 * time.Millisecond)
		cancel()
	case res := <-doneCh:
		t.Fatalf("subprocess exited before streaming first chunk on %s: %+v", route.slug, res)
	case <-time.After(15 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for first upstream chunk on %s", route.slug)
	}

	<-doneCh
	// Wait briefly for detached HTTP handler cancellation cleanup to finish.
	time.Sleep(100 * time.Millisecond)

	gw5xx, _, _ := gwRec.summary()
	require.Zero(t, gw5xx, "client disconnect must not produce HTTP 5xx on %s", route.slug)

	rec, ok := lab.ProviderRecord(101)
	require.True(t, ok)
	require.Equal(t, "active", rec.Status)
	require.True(t, rec.Schedulable)
	require.Empty(t, rec.ErrorMessage)

	fb := lab.FeedbackSnapshot(101)
	require.Zero(t, fb.ErrorRate, "client disconnect must not penalize provider EWMA error rate on %s", route.slug)
	require.Zero(t, fb.ErrorSamples, "client disconnect must not record provider EWMA error samples on %s", route.slug)
	for _, entry := range opsRec.Entries() {
		require.NotEqual(t, "upstream", entry.ErrorOwner, "client disconnect logged false upstream Ops error: %+v", entry)
	}
}

// runTransportClaudeJSONOutputCell runs Claude Code with --output-format json
// against converted upstreams to verify single-JSON CLI output parsing, zero
// gateway 5xx responses, and settled usage parity.
func runTransportClaudeJSONOutputCell(t *testing.T, labRoot string, route clientLabRoute) {
	t.Helper()
	token := generateClientLabMarker(t, clientLabModeScripted, route.slug, clientLabScenarioClaudeJSONOutput)
	replySSE := buildUpstreamTextSSE(route.provider.upstreamProtocol, route.provider.upstreamModel, "cjson_1", "JSON output ok: "+token)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "clientlab_claude_json",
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
		"Acknowledge JSON output mode.", clientLabInvocationOptions{
			claudeOutputFmt: "json",
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, gen200, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed, "stdout=%s", res.stdout)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.finalText, token)
	require.Equal(t, gen200, len(lab.UsageLogs()))
}

// runTransportCodexWSToolCell drives real Codex CLI over the Responses
// WebSocket HTTP bridge (supports_websockets=true) for single or parallel shell
// tool execution against function-only Responses providers.
func runTransportCodexWSToolCell(t *testing.T, labRoot string, provSpec labProviderKindSpec, parallel bool) {
	t.Helper()
	prof := findClientLabProfile("codex")
	slug := "codex_ws_" + provSpec.kind
	if parallel {
		slug += "_parallel"
	}
	token := generateClientLabMarker(t, clientLabModeScripted, slug, clientLabScenarioCodexWSExtended)
	doneToken := "WS_TOOL_DONE_" + token

	var turn1SSE string
	wantTools := 1
	if parallel {
		wantTools = 2
		argsA := prof.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s_a' > ws_a.txt", token))
		argsB := prof.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s_b' > ws_b.txt", token))
		turn1SSE = buildUpstreamParallelToolCallsSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "call_ws_1", "call_ws_2", prof.shellToolName, argsA, argsB)
	} else {
		args := prof.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > ws_result.txt", token))
		turn1SSE = buildUpstreamToolCallSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "call_ws_1", prof.shellToolName, args)
	}
	turn2SSE := buildUpstreamTextSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "ws_t2", "WS complete: "+doneToken)
	bgSSE := buildUpstreamTextSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "ws_bg", "Background")

	zero := 0
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_codex_ws_tool",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &wantTools}, Reply: testkit.Reply{Raw: turn2SSE}},
			},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: provSpec.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, provSpec)},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocationWithOptions(t, labRoot, prof, gwSrv.URL,
		"Run the requested shell command(s) over WebSocket and confirm.", clientLabInvocationOptions{
			useWebSocket: true,
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, _, _ := gwRec.summary()
	require.Empty(t, mockH.Violations(), "upstream violations on %s: %+v", slug, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Equal(t, wantTools, res.toolExecutions)
	require.Contains(t, res.finalText, doneToken)

	if parallel {
		gotA, err := os.ReadFile(filepath.Join(inv.workDir, "ws_a.txt"))
		require.NoError(t, err)
		require.Equal(t, token+"_a", strings.TrimSpace(string(gotA)))
		gotB, err := os.ReadFile(filepath.Join(inv.workDir, "ws_b.txt"))
		require.NoError(t, err)
		require.Equal(t, token+"_b", strings.TrimSpace(string(gotB)))
	} else {
		got, err := os.ReadFile(filepath.Join(inv.workDir, "ws_result.txt"))
		require.NoError(t, err)
		require.Equal(t, token, strings.TrimSpace(string(got)))
	}
	require.Equal(t, len(mockH.Requests()), len(lab.UsageLogs()))
	require.GreaterOrEqual(t, len(lab.UsageLogs()), 2)
}

// runTransportCodexWSReasoningCell runs Codex CLI with reasoning enabled over
// the Responses WebSocket HTTP bridge, verifying Turn 1 reasoning+tool output,
// Turn 2 tool-result continuation, zero carrier leaks, and exact usage parity.
func runTransportCodexWSReasoningCell(t *testing.T, labRoot string, provSpec labProviderKindSpec) {
	t.Helper()
	prof := findClientLabProfile("codex")
	slug := "codex_ws_reasoning_" + provSpec.kind
	token := generateClientLabMarker(t, clientLabModeScripted, slug, clientLabScenarioCodexWSExtended)
	doneToken := "WS_RSN_DONE_" + token

	argsJSON := prof.marshalShellToolArgs(fmt.Sprintf("printf '%%s' '%s' > ws_rsn.txt", token))
	turn1SSE := buildUpstreamReasoningToolCallSSE(provSpec, "call_ws_rsn_1", prof.shellToolName, argsJSON)
	turn2SSE := buildUpstreamTextSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "ws_rsn_2", "WS reasoning ok: "+doneToken)
	bgSSE := buildUpstreamTextSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "ws_rsn_bg", "Background")

	zero, one := 0, 1
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "clientlab_codex_ws_reasoning",
			Turns: []testkit.Turn{
				{Match: testkit.Match{ToolResults: &zero, HasTools: &hasTools}, Reply: testkit.Reply{Raw: turn1SSE}},
				{Match: testkit.Match{ToolResults: &one}, Reply: testkit.Reply{Raw: turn2SSE}},
			},
			Default: testkit.Reply{Raw: bgSSE},
		},
		Validation: provSpec.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, provSpec)},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocationWithOptions(t, labRoot, prof, gwSrv.URL,
		"Think carefully, execute the shell command over WebSocket, and confirm.", clientLabInvocationOptions{
			enableReasoning: true,
			useWebSocket:    true,
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, _, _ := gwRec.summary()
	require.Empty(t, mockH.Violations())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Empty(t, res.toolErrors)
	require.Contains(t, res.finalText, doneToken)

	got, err := os.ReadFile(filepath.Join(inv.workDir, "ws_rsn.txt"))
	require.NoError(t, err)
	require.Equal(t, token, strings.TrimSpace(string(got)))
	require.Equal(t, len(mockH.Requests()), len(lab.UsageLogs()))
}

// runTransportCodexWSFailoverCell tests pre-first-byte HTTP 429 failover across
// two providers behind the Codex Responses WebSocket HTTP bridge, verifying
// Codex succeeds transparently and usage settles to Provider 102.
func runTransportCodexWSFailoverCell(t *testing.T, labRoot string, provSpec labProviderKindSpec) {
	t.Helper()
	prof := findClientLabProfile("codex")
	token := generateClientLabMarker(t, clientLabModeScripted, "codex_ws_failover", clientLabScenarioCodexWSExtended)

	primaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "ws_failover_primary",
			Turns: []testkit.Turn{{
				Fault: &testkit.Fault{
					Status:    http.StatusTooManyRequests,
					ErrorBody: formatUpstreamJSONError(provSpec.upstreamProtocol, http.StatusTooManyRequests, "ws primary rate limited"),
				},
			}},
			Default: testkit.Reply{Raw: formatUpstreamJSONError(provSpec.upstreamProtocol, http.StatusTooManyRequests, "ws primary rate limited")},
		},
		Validation: provSpec.validation,
	})
	secondarySSE := buildUpstreamTextSSE(provSpec.upstreamProtocol, provSpec.upstreamModel, "ws_fo_2", "WS failover ok: "+token)
	secondaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "ws_failover_secondary",
			Default: testkit.Reply{Raw: secondarySSE},
		},
		Validation: provSpec.validation,
	})
	p1Srv := httptest.NewServer(primaryH)
	defer p1Srv.Close()
	p2Srv := httptest.NewServer(secondaryH)
	defer p2Srv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{
			makeLabProviderSpec(101, 0, p1Srv.URL, provSpec),
			makeLabProviderSpec(102, 1, p2Srv.URL, provSpec),
		},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		MaxProviderSwitches: 2,
	})
	gwRec := &clientLabGatewayRecorder{next: lab}
	gwSrv := httptest.NewServer(gwRec)
	defer gwSrv.Close()

	inv := prepareClientLabInvocationWithOptions(t, labRoot, prof, gwSrv.URL,
		"Acknowledge WebSocket failover.", clientLabInvocationOptions{
			useWebSocket: true,
		})
	res := runClientLabSubprocess(t.Context(), inv, clientLabScriptedTimeout)

	gw5xx, _, _ := gwRec.summary()
	require.NotEmpty(t, primaryH.Requests())
	require.NotEmpty(t, secondaryH.Requests())
	require.Zero(t, gw5xx)
	require.Zero(t, res.exitCode, "stderr=%s stdout=%s", res.stderr, res.stdout)
	require.True(t, res.completed)
	require.Empty(t, res.errorMessages)
	require.Contains(t, res.finalText, token)
	logs := lab.UsageLogs()
	require.NotEmpty(t, logs)
	for _, lg := range logs {
		require.Equal(t, int64(102), lg.ProviderID)
	}
}

// buildUpstreamFinishReasonSSE synthesizes a single streaming SSE response
// ending with max_tokens/length or refusal/content_filter in upProto's wire format.
func buildUpstreamFinishReasonSSE(upProto protocol.ProtocolID, upModel, kind, token string) string {
	modelQ, _ := json.Marshal(upModel)
	bodyText := "Truncated output marker: " + token
	if kind == "refusal" {
		bodyText = "Cannot fulfill request: " + token
	}
	textQ, _ := json.Marshal(bodyText)

	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		stopReason := "max_tokens"
		if kind == "refusal" {
			stopReason = "refusal"
		}
		return strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_fin_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":20,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":1}}}`, modelQ),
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
			fmt.Sprintf(`data: {"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":14}}`, stopReason),
			"",
			"event: message_stop",
			`data: {"type":"message_stop"}`,
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIResponses:
		if kind == "refusal" {
			return strings.Join([]string{
				"event: response.created",
				fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_ref_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
				"",
				"event: response.output_item.added",
				`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_ref_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
				"",
				"event: response.content_part.added",
				`data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_ref_1","output_index":0,"content_index":0,"part":{"type":"refusal","refusal":""}}`,
				"",
				"event: response.refusal.delta",
				fmt.Sprintf(`data: {"type":"response.refusal.delta","sequence_number":3,"item_id":"msg_ref_1","output_index":0,"content_index":0,"delta":%s}`, textQ),
				"",
				"event: response.refusal.done",
				fmt.Sprintf(`data: {"type":"response.refusal.done","sequence_number":4,"item_id":"msg_ref_1","output_index":0,"content_index":0,"refusal":%s}`, textQ),
				"",
				"event: response.output_item.done",
				fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"msg_ref_1","type":"message","status":"completed","role":"assistant","content":[{"type":"refusal","refusal":%s}]}}`, textQ),
				"",
				"event: response.completed",
				fmt.Sprintf(`data: {"type":"response.completed","sequence_number":6,"response":{"id":"resp_ref_1","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"msg_ref_1","type":"message","status":"completed","role":"assistant","content":[{"type":"refusal","refusal":%s}]}],"usage":{"input_tokens":20,"output_tokens":14,"total_tokens":34,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelQ, textQ),
				"",
				"",
			}, "\n")
		}
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_len_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_len_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			"",
			"event: response.content_part.added",
			`data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_len_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`,
			"",
			"event: response.output_text.delta",
			fmt.Sprintf(`data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_len_1","output_index":0,"content_index":0,"delta":%s}`, textQ),
			"",
			"event: response.output_text.done",
			fmt.Sprintf(`data: {"type":"response.output_text.done","sequence_number":4,"item_id":"msg_len_1","output_index":0,"content_index":0,"text":%s}`, textQ),
			"",
			"event: response.output_item.done",
			fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"msg_len_1","type":"message","status":"incomplete","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}}`, textQ),
			"",
			"event: response.incomplete",
			fmt.Sprintf(`data: {"type":"response.incomplete","sequence_number":6,"response":{"id":"resp_len_1","object":"response","created_at":1760000000,"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"model":%s,"output":[{"id":"msg_len_1","type":"message","status":"incomplete","role":"assistant","content":[{"type":"output_text","annotations":[],"text":%s}]}],"usage":{"input_tokens":20,"output_tokens":14,"total_tokens":34,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelQ, textQ),
			"",
			"",
		}, "\n")

	case protocol.ProtocolOpenAIChatCompletions:
		finishReason := "length"
		deltaField := fmt.Sprintf(`"content":%s`, textQ)
		if kind == "refusal" {
			finishReason = "content_filter"
			deltaField = fmt.Sprintf(`"refusal":%s`, textQ)
		}
		return strings.Join([]string{
			fmt.Sprintf(`data: {"id":"chatcmpl_fin_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant",%s},"finish_reason":null}]}`, modelQ, deltaField),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_fin_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{},"finish_reason":%q}]}`, modelQ, finishReason),
			"",
			fmt.Sprintf(`data: {"id":"chatcmpl_fin_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":14,"total_tokens":34}}`, modelQ),
			"",
			"data: [DONE]",
			"",
			"",
		}, "\n")

	case protocol.ProtocolGeminiGenerateContent:
		finishReason := "MAX_TOKENS"
		if kind == "refusal" {
			finishReason = "SAFETY"
		}
		return fmt.Sprintf(
			"data: {\"responseId\":\"gem_fin_1\",\"modelVersion\":%s,\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":%s}]},\"finishReason\":%q}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":14,\"totalTokenCount\":34}}\n\n",
			modelQ, textQ, finishReason,
		)

	default:
		panic("unsupported upstream protocol: " + string(upProto))
	}
}

// buildUpstreamPreSemanticErrorSSE synthesizes an HTTP 200 SSE stream that
// emits only non-semantic preamble frames followed by a retryable upstream
// error event so merged stream readers trigger pre-byte failover.
func buildUpstreamPreSemanticErrorSSE(upProto protocol.ProtocolID, upModel string) string {
	modelQ, _ := json.Marshal(upModel)
	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		return strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_presem_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":18,"output_tokens":0}}}`, modelQ),
			"",
			"event: error",
			`data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			"",
			"",
		}, "\n")
	case protocol.ProtocolOpenAIResponses:
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_presem_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
			"",
			"event: response.failed",
			fmt.Sprintf(`data: {"type":"response.failed","sequence_number":1,"response":{"id":"resp_presem_1","object":"response","created_at":1760000000,"status":"failed","model":%s,"error":{"code":"server_error","message":"transient overloaded"}}}`, modelQ),
			"",
			"",
		}, "\n")
	default:
		panic("unsupported pre-semantic SSE error protocol: " + string(upProto))
	}
}

// buildUpstreamPartialChunkSSE synthesizes the opening frames of a streaming
// response (with initial text and early usage where supported) without emitting
// a terminal completion event, allowing client-disconnect tests to cancel mid-stream.
func buildUpstreamPartialChunkSSE(upProto protocol.ProtocolID, upModel string) string {
	modelQ, _ := json.Marshal(upModel)
	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		return strings.Join([]string{
			"event: message_start",
			fmt.Sprintf(`data: {"type":"message_start","message":{"id":"msg_part_1","type":"message","role":"assistant","model":%s,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":32,"output_tokens":1}}}`, modelQ),
			"",
			"event: content_block_start",
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			"",
			"event: content_block_delta",
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Streaming partial content..."}}`,
			"",
			"",
		}, "\n")
	case protocol.ProtocolOpenAIResponses:
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_part_1","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelQ),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_part_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`,
			"",
			"event: response.content_part.added",
			`data: {"type":"response.content_part.added","sequence_number":2,"item_id":"msg_part_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`,
			"",
			"event: response.output_text.delta",
			`data: {"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_part_1","output_index":0,"content_index":0,"delta":"Streaming partial content..."}`,
			"",
			"",
		}, "\n")
	default:
		return fmt.Sprintf(`data: {"id":"chatcmpl_part_1","object":"chat.completion.chunk","created":1760000000,"model":%s,"choices":[{"index":0,"delta":{"role":"assistant","content":"Streaming partial content..."},"finish_reason":null}]}`+"\n\n", modelQ)
	}
}
