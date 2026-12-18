package app

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	routinghttp "github.com/TokenFlux/TokenRouter/internal/routing/httpapi"
)

// execution_matrix_scenario_test.go joins protocol_routes.go, protocol_catalog.go
// and capability/route.go. A single enabled target isolates each conversion
// from native preference and from earlier automatic fallback choices.

// executionEvidence describes observable boundaries, independently of package layout.
type executionEvidence struct {
	operation, wire, recovery, completion, test string
}

func TestGatewayExecutionMatrix(t *testing.T) {
	contracts := executionContracts()
	entries := gatewayhttp.ProtocolEndpoints()
	require.Len(t, entries, len(contracts))
	var out strings.Builder
	fmt.Fprint(&out, "# protocol\tendpoint\toperation\tinput/output\trecovery boundary\tcompletion and meter\tscenario\n")
	for _, entry := range entries {
		spec, ok := contracts[entry.ID]
		require.True(t, ok, "missing contract for %s", entry.ID)
		require.NotEmpty(t, spec.test)
		op := capability.PlanExecution(entry.ID, entry.ID, protocol.ImageIntent{}).Operation
		require.Equal(t, spec.operation, string(op))
		require.NotEmpty(t, op.Lifecycle())
		fmt.Fprintf(&out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", entry.ID, entry.Endpoint, spec.operation, spec.wire, spec.recovery, spec.completion, spec.test)
		for _, route := range entry.Routes {
			got, matched := gatewayhttp.ProtocolForRoute(route.Method, route.Path)
			require.True(t, matched)
			require.Equal(t, entry.ID, got)
		}
	}
	fmt.Fprint(&out, "\n# auxiliary\towner\tauthorization\n")
	for _, aux := range routinghttp.AuxiliaryOperations() {
		if aux.Protocol != "" {
			require.Contains(t, contracts, aux.Protocol)
		}
		fmt.Fprintf(&out, "%s\t%s\t%s\n", aux.Operation, aux.Protocol, aux.Authorization)
	}
	fmt.Fprint(&out, "\n# enabled target in isolation. Unlisted combinations must reject.\n# platform\ttype\tmode\tclient\toperation\ttarget\tpath\n")
	catalog := capability.ProtocolCatalog()
	require.Len(t, catalog, len(contracts))
	for _, platform := range capability.ProviderPlatforms() {
		for _, kind := range registeredProviderTypes() {
			modes := []string{""}
			if platform == capability.PlatformOpenAI && kind == capability.ProviderTypeOAuth {
				modes = append(modes, capability.OpenAIAuthModePersonalAccessToken, capability.OpenAIAuthModeAgentIdentity)
			}
			for _, mode := range modes {
				p := capability.ProviderProtocols{Platform: platform, Type: kind, AuthMode: mode}
				for _, source := range catalog {
					require.Contains(t, contracts, source.ID)
					if source.UpstreamOnly {
						continue
					}
					checkExecutionTargets(t, &out, p, source.ID, contracts[source.ID].operation, protocol.ImageIntent{})
					if source.ID == protocol.ProtocolGeminiGenerateContent {
						checkExecutionTargets(t, &out, p, source.ID, "generate", protocol.ImageIntent{Explicit: true, Count: 1})
						checkExecutionTargets(t, &out, p, source.ID, "edit", protocol.ImageIntent{Explicit: true, Edit: true, References: 1, Count: 1})
					}
				}
			}
		}
	}
	testkit.Golden(t, "execution_matrix.tsv", []byte(out.String()))
}

func checkExecutionTargets(t *testing.T, out *strings.Builder, p capability.ProviderProtocols, source protocol.ProtocolID, operation string, intent protocol.ImageIntent) {
	t.Helper()
	native := capability.NativeProtocolOptions(p.Platform, p.Type, p.AuthMode)
	for _, target := range capability.ProtocolCatalog() {
		p.Enabled = []protocol.ProtocolID{target.ID}
		onlyNative := map[protocol.ProtocolID][]protocol.ProtocolID{source: {}}
		got, allowed := capability.ResolveRouteForIntent(p, source, onlyNative, intent)
		if allowed != (source == target.ID && slices.Contains(native, source)) || allowed && got != source {
			t.Fatalf("native-only resolution %v %s: %s %v", p, source, got, allowed)
		}
		got, allowed = capability.ResolveRouteForIntent(p, source, nil, intent)
		if !allowed {
			continue
		}
		plan := capability.PlanExecution(source, got, intent)
		require.Equal(t, operation, string(plan.Operation))
		require.Equal(t, target.ID, plan.UpstreamProtocol)
		require.Contains(t, native, got)
		path := "native"
		if source != got {
			path = "converted"
			require.True(t, capability.SupportsProtocolConversion(p.Platform, p.Type, p.AuthMode, source, got))
		}
		route := executionRoute{p.Platform, p.Type, p.AuthMode, plan}
		t.Run(route.name(), func(t *testing.T) { route.execute(t) })
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Platform, p.Type, p.AuthMode, source, operation, got, path)
	}
}

func executionContracts() map[protocol.ProtocolID]executionEvidence {
	return map[protocol.ProtocolID]executionEvidence{
		protocol.ProtocolAnthropicMessages:     {"conversation", "JSON/JSON,SSE", "before semantic output", "request: disjoint tokens and tools", "TestProtocolLabIRMessagesUpstreamMatrix"},
		protocol.ProtocolOpenAIResponses:       {"conversation", "JSON/JSON,SSE", "continuation affinity, before output", "request: tokens and tools", "TestProtocolLabIRResponsesUpstreamMatrix"},
		protocol.ProtocolOpenAIChatCompletions: {"conversation", "JSON/JSON,SSE", "before semantic output", "request: tokens and tools", "TestProtocolLabIRChatUpstreamMatrix"},
		protocol.ProtocolGeminiGenerateContent: {"conversation", "JSON/JSON,SSE", "before output or image receipt", "request: tokens or images", "TestProtocolLabIRGeminiUpstreamMatrix"},
		protocol.ProtocolQoderChat:             {"conversation", "COSY/SSE", "credential repair before output", "request: observed usage", "TestProtocolLabIRQoderUpstreamMatrix"},
		protocol.ProtocolImagesGenerations:     {"generate", "JSON/JSON,SSE", "stop at first final image", "request: images, frames or tokens", "TestProtocolLabImageRetryBoundary"},
		protocol.ProtocolImagesEdits:           {"edit", "JSON,multipart/JSON,SSE", "stop at first final image", "request: inputs and outputs", "TestProtocolLabImageEditIngress"},
		protocol.ProtocolVideosGenerations:     {"video-generation", "JSON/task", "bind at creation", "task: done with URL, seconds", "TestVideoTasksRedisOwnershipAndCompletion"},
		protocol.ProtocolVideosEdits:           {"video-edit", "JSON/task", "original provider for lookup", "task: done with URL, seconds", "TestGatewayRoutesVideosFollowProtocolAndResourceRules"},
		protocol.ProtocolVideosExtensions:      {"video-extension", "JSON/task", "original provider for lookup", "task: done with URL, seconds", "TestVideoStatusUsesActualLongDurationAndSavedResolution"},
		protocol.ProtocolTTS:                   {"synthesis", "JSON/audio", "voice retry budget", "request: characters", "TestVoiceExecuteLocalHTTP"},
		protocol.ProtocolSTT:                   {"recognition", "multipart/JSON", "voice retry budget", "request: duration", "TestVoiceRetryUsesOriginalFourAttemptBudget"},
		protocol.ProtocolCustomVoices:          {"voice-resource", "resource/JSON,audio", "resource permission", "no inference units", "TestVoiceExecuteLocalHTTP"},
		protocol.ProtocolVoiceRealtime:         {"realtime", "WS/WS", "before upgrade", "session: elapsed if audio", "TestRealtimeAdmissionKeepsUpstreamBeforeAcceptAndReleaseOrder"},
		protocol.ProtocolResponsesWebSocket:    {"responses-session", "WS/WS", "turn, before output", "turn: tokens, warmup excluded", "TestWSRuntimeAcrossTurns"},
		protocol.ProtocolLive:                  {"live", "HTTP/session", "session lease", "zero charge", "TestLiveAssemblyKeepsPermissionAndStopBeforeRead"},
		protocol.ProtocolResponsesCompact:      {"compact", "JSON/JSON,SSE", "same provider repair", "request: reported tokens", "TestRunHTTPNonStreamCompactRecoveryAndTerminalClassification"},
		protocol.ProtocolAlphaSearch:           {"alpha-search", "JSON/JSON", "before output", "request: search and fetch", "TestAlphaSearchOutputFailureAndUnbillableResponse"},
		protocol.ProtocolWebSearch:             {"web-search", "JSON/JSON", "before output", "request: searches", "TestGrokSearchExecutorPreservesRequestAndRelease"},
		protocol.ProtocolXSearch:               {"x-search", "JSON/JSON", "before output", "request: searches", "TestStandaloneNativeBodiesRetainToolOptions"},
		protocol.ProtocolDeepSeekSearch:        {"search", "JSON/JSON", "classified failure", "request: nonempty results", "TestCountToolBillableOperations"},
		protocol.ProtocolDeepSeekFetch:         {"fetch", "JSON/JSON", "exclude target refusal", "request: nonempty content", "TestClassifyToolHTTPError"},
		protocol.ProtocolDeepSeekOCR:           {"ocr", "multipart/JSON", "classified failure", "request: positive pages", "TestCountToolBillableOperations"},
		protocol.ProtocolDeepSeekTTS:           {"synthesis", "JSON/WAV", "classified failure", "request: characters if nonempty WAV", "TestPrepareToolRequestMultipartAndTTS"},
		protocol.ProtocolDeepSeekASR:           {"recognition", "multipart/JSON", "classified failure", "request: duration_ms", "TestCountToolBillableOperations"},
		protocol.ProtocolSystemOne:             {"decision", "JSON,multipart/JSON", "before output", "request: valid tokens only", "TestSystemOneMissingUsageRetainsSuccessfulRequest"},
		protocol.ProtocolEmbeddings:            {"embedding", "JSON/JSON", "before output", "request: tokens", "TestEmbeddingsOutputClosesRetryWindow"},
	}
}
