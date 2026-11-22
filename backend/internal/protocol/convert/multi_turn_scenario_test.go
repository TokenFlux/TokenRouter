package convert

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// multi_turn_scenario_test.go verifies Law M1 (two-turn conversion and replay
// continuity) across all six Stage 1 cross-protocol routes over every
// applicable wire scenario and recorded client corpus fixture, all client SDK
// replay variants, cross-scheme and cross-account provider switches, pre-upgrade
// legacy_history sessions, and Turn 2 native PrepareNativeReplay passthrough
// covering:
//   - exchange.go
//   - stream.go
//   - buffer.go
//   - registry.go
//   - dialect.go
//   - tools_lower.go
//   - tools_raise.go
//   - tools_map.go
//   - tools_responses.go
//   - carriers.go
//   - native_replay.go
//   - markers.go
//   - output_meaning.go

var (
	// m1ExcludedWireScenarios lists single-turn abnormal or native-only wire
	// fixtures excluded from normal two-turn Law M1 continuation loops.
	m1ExcludedWireScenarios = map[string]bool{
		"empty_response":           true,
		"stream_truncated":         true,
		"stream_error_event":       true,
		"reasoning_carrier_native": true,
	}

	// turn2Targets enumerates all Turn 2 upstream dialects, covering same-scheme,
	// cross-account, foreign-scheme, passback, function-only, and DeepSeek targets.
	turn2Targets = []turn2Target{
		{
			name:     "anthropic_strict",
			upstream: protocol.ProtocolAnthropicMessages,
			dialect: Dialect{
				Name:         "anthropic",
				Tools:        ToolSupportFunction | ToolSupportHostedWebSearch,
				ReplayScheme: ir.SchemeAnthropic,
			},
			validation: testkit.RequestValidationOptions{StrictTopLevel: true},
		},
		{
			name:     "anthropic_passback",
			upstream: protocol.ProtocolAnthropicMessages,
			dialect: Dialect{
				Name:             "deepseek-messages",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
			},
			validation: testkit.RequestValidationOptions{
				StrictTopLevel: true,
				DialectRules:   []string{"passback"},
			},
		},
		{
			name:     "responses_openai_acct101",
			upstream: protocol.ProtocolOpenAIResponses,
			dialect: Dialect{
				Name:         "openai-101",
				ProviderID:   101,
				Tools:        ToolSupportAllResponses,
				ReplayScheme: ir.SchemeOpenAI,
			},
			validation: testkit.RequestValidationOptions{},
		},
		{
			name:     "responses_openai_acct202_switch",
			upstream: protocol.ProtocolOpenAIResponses,
			dialect: Dialect{
				Name:         "openai-202",
				ProviderID:   202,
				Tools:        ToolSupportAllResponses,
				ReplayScheme: ir.SchemeOpenAI,
			},
			validation: testkit.RequestValidationOptions{},
		},
		{
			name:     "responses_xai_fn_only",
			upstream: protocol.ProtocolOpenAIResponses,
			dialect: Dialect{
				Name:                "xai-grok",
				ProviderID:          303,
				Tools:               ToolSupportFunction,
				ReplayScheme:        ir.SchemeXAI,
				OmitStoreAndInclude: true,
			},
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"function-only"},
			},
		},
		{
			name:     "chat_deepseek_thinking",
			upstream: protocol.ProtocolOpenAIChatCompletions,
			dialect: Dialect{
				Name:             "deepseek-chat",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
			},
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"deepseek-thinking"},
			},
		},
	}
)

// turn2Target describes a Turn 2 destination endpoint and its strict validation options.
type turn2Target struct {
	name       string                           // diagnostic target name
	upstream   protocol.ProtocolID              // Turn 2 upstream protocol
	dialect    Dialect                          // Turn 2 upstream Dialect
	validation testkit.RequestValidationOptions // strict request validator options
}

// TestLawM1_MultiTurnReplayAcrossAllRoutesSchemesAndNative executes Turn 1
// through each cross-protocol route P->Q across all applicable T3 wire fixtures
// and T4 recorded client corpus requests, then constructs Turn 2 via P's client
// simulator across all SDK replay variants. Turn 2 must pass strict target
// request validation across all cross-protocol Q' targets and native
// PrepareNativeReplay passthrough routes without leaving residual trc1 tokens.
func TestLawM1_MultiTurnReplayAcrossAllRoutesSchemesAndNative(t *testing.T) {
	for _, spec := range stage1Routes {
		t.Run(spec.slug, func(t *testing.T) {
			clientReqs, err := testkit.WireFixtures(spec.route.Client, testkit.FixtureRequest)
			require.NoError(t, err)
			reqByScenario := make(map[string]testkit.Fixture, len(clientReqs))
			for _, f := range clientReqs {
				reqByScenario[f.Scenario] = f
			}

			upStreams, err := testkit.WireFixtures(spec.route.Upstream, testkit.FixtureStream)
			require.NoError(t, err)
			streamByScenario := make(map[string]testkit.Fixture, len(upStreams))
			for _, f := range upStreams {
				streamByScenario[f.Scenario] = f
			}

			variants := testkit.ClientSimVariants(spec.route.Client)
			require.NotEmpty(t, variants)

			seenScenarios := make(map[string]bool, len(clientReqs)+4)
			for _, reqFix := range clientReqs {
				if m1ExcludedWireScenarios[reqFix.Scenario] {
					continue
				}
				seenScenarios[reqFix.Scenario] = true
				streamFix := selectM1UpstreamStream(t, spec.route.Client, reqFix, streamByScenario)
				t.Run("wire/"+reqFix.Scenario, func(t *testing.T) {
					runLawM1Turn1AndTurn2Matrix(t, spec, reqFix.Scenario, reqFix.Data, streamFix, variants)
				})
			}

			// Also cover normal upstream stream scenarios whose client protocol uses a
			// shared request fixture (such as reasoning_encrypted_only or tools_custom).
			for _, streamFix := range upStreams {
				if m1ExcludedWireScenarios[streamFix.Scenario] || seenScenarios[streamFix.Scenario] {
					continue
				}
				reqBytes := selectClientRequestForStream(spec.route.Client, streamFix.Scenario, fixtureMapBytes(reqByScenario))
				t.Run("stream_only/"+streamFix.Scenario, func(t *testing.T) {
					runLawM1Turn1AndTurn2Matrix(t, spec, streamFix.Scenario, reqBytes, streamFix, variants)
				})
			}

			// T4 recorded client corpus replay across all Stage 1 client corpora.
			corpusReqs, err := testkit.CorpusRequests(spec.route.Client)
			require.NoError(t, err)
			require.NotEmpty(t, corpusReqs)
			for _, cFix := range corpusReqs {
				streamFix := selectM1CorpusStream(t, spec.route.Client, cFix.Data, streamByScenario)
				t.Run("corpus/"+cFix.Path, func(t *testing.T) {
					runLawM1Turn1AndTurn2Matrix(t, spec, "corpus:"+cFix.Path, cFix.Data, streamFix, variants)
				})
			}
		})
	}
}

// fixtureMapBytes extracts raw byte slices keyed by scenario name from byScenario.
func fixtureMapBytes(byScenario map[string]testkit.Fixture) map[string][]byte {
	out := make(map[string][]byte, len(byScenario))
	for k, v := range byScenario {
		out[k] = v.Data
	}
	return out
}

// selectM1UpstreamStream pairs reqFix with its matching upstream stream fixture,
// or falls back to reasoning_tool_replay / reasoning_summary when an upstream
// protocol omits a scenario-specific stream file.
func selectM1UpstreamStream(
	t *testing.T,
	clientProto protocol.ProtocolID,
	reqFix testkit.Fixture,
	streamByScenario map[string]testkit.Fixture,
) testkit.Fixture {
	t.Helper()
	if sf, ok := streamByScenario[reqFix.Scenario]; ok {
		return sf
	}
	return selectM1CorpusStream(t, clientProto, reqFix.Data, streamByScenario)
}

// selectM1CorpusStream pairs a client request with reasoning_tool_replay when
// the request declares tools and reasoning_summary when it declares no tools.
func selectM1CorpusStream(
	t *testing.T,
	clientProto protocol.ProtocolID,
	reqBytes []byte,
	streamByScenario map[string]testkit.Fixture,
) testkit.Fixture {
	t.Helper()
	decoded, err := DecodeRequest(clientProto, reqBytes)
	require.NoError(t, err)
	if len(decoded.Tools) > 0 {
		sf, ok := streamByScenario["reasoning_tool_replay"]
		require.True(t, ok, "missing reasoning_tool_replay upstream stream fixture")
		return sf
	}
	sf, ok := streamByScenario["reasoning_summary"]
	require.True(t, ok, "missing reasoning_summary upstream stream fixture")
	return sf
}

// runLawM1Turn1AndTurn2Matrix runs Turn 1 on spec, simulates Turn 2 across all
// client replay variants, and validates Turn 2 across every cross-protocol and
// native PrepareNativeReplay target.
func runLawM1Turn1AndTurn2Matrix(
	t *testing.T,
	spec routeSpec,
	scenario string,
	reqData []byte,
	streamFix testkit.Fixture,
	variants []testkit.ClientSimVariant,
) {
	t.Helper()
	mem := newMemCallMemory()
	ex1, err := NewExchange(reqData, Options{
		Route:       spec.route,
		ClientModel: spec.clientMdl,
		Runtime:     newDeterministicRuntime(),
		Calls:       mem,
	})
	require.NoError(t, err)

	upReq1, err := ex1.UpstreamRequest()
	require.NoError(t, err)
	v1 := testkit.ValidateRequestRules(spec.route.Upstream, upReq1, spec.validation)
	require.Empty(t, v1, "Turn 1 Q3 violations on %s: %v", scenario, v1)

	rawFrames1, err := streamFix.Frames()
	require.NoError(t, err)
	st1 := ex1.Stream()
	var clientFrames1 []sse.Frame
	for _, f := range rawFrames1 {
		batch, wErr := st1.Write(f)
		require.NoError(t, wErr)
		clientFrames1 = append(clientFrames1, batch...)
	}
	tail1, cErr := st1.Close(nil)
	require.NoError(t, cErr)
	clientFrames1 = append(clientFrames1, tail1...)

	for _, variant := range variants {
		turn2ClientReq, err := testkit.SimulateNextTurn(spec.route.Client, testkit.TurnInput{
			PrevRequest:              reqData,
			ResponseFrames:           clientFrames1,
			SynthesizeMissingOutputs: true,
			FollowUpUserText:         "Proceed with next verification step.",
			Variant:                  variant,
		})
		require.NoError(t, err)

		for _, target := range turn2Targets {
			if target.upstream == spec.route.Client {
				// Same-protocol Turn 2: exercise native passthrough via PrepareNativeReplay
				// (plus AdaptResponsesTools when target is function-only Responses).
				verifyTurn2NativePath(t, spec.route.Client, target, variant, scenario, turn2ClientReq)
				continue
			}

			ex2, err := NewExchange(turn2ClientReq, Options{
				Route: Route{
					Client:   spec.route.Client,
					Upstream: target.upstream,
					Dialect:  target.dialect,
				},
				ClientModel: spec.clientMdl,
				Runtime:     newDeterministicRuntime(),
				Calls:       mem,
			})
			require.NoError(t, err)

			upReq2, err := ex2.UpstreamRequest()
			require.NoError(t, err)

			v2 := testkit.ValidateRequestRules(target.upstream, upReq2, target.validation)
			require.Empty(
				t,
				v2,
				"Law M1 Turn 2 cross-protocol failed (%s -> %s, variant=%s, scenario=%s): %v\nbody=%s",
				spec.slug,
				target.name,
				variant,
				scenario,
				v2,
				string(upReq2),
			)
		}
	}
}

// verifyTurn2NativePath validates Turn 2 when routed to a native same-protocol
// upstream via PrepareNativeReplay (and AdaptResponsesTools on function-only Responses).
func verifyTurn2NativePath(
	t *testing.T,
	clientProto protocol.ProtocolID,
	target turn2Target,
	variant testkit.ClientSimVariant,
	scenario string,
	turn2ClientReq []byte,
) {
	t.Helper()
	nativeBody, losses, err := PrepareNativeReplay(Route{
		Client:   clientProto,
		Upstream: target.upstream,
		Dialect:  target.dialect,
	}, turn2ClientReq)
	require.NoError(t, err)
	for _, l := range losses {
		require.True(t, l.Kind.IsValid())
	}

	if target.upstream == protocol.ProtocolOpenAIResponses &&
		!target.dialect.Tools.Has(ToolSupportCustom) &&
		NeedsResponsesToolAdaptation(target.dialect, nativeBody, nil) {
		nativeBody, _, _, err = AdaptResponsesTools(nativeBody, target.dialect, nil)
		require.NoError(t, err)
	}

	// Confirm no residual trc1: carrier remains on protocol token paths after PrepareNativeReplay.
	if clientProto == protocol.ProtocolAnthropicMessages || clientProto == protocol.ProtocolOpenAIResponses {
		stillHasCarrier, scanErr := scanNativeTokenPaths(target.upstream, nativeBody)
		require.NoError(t, scanErr)
		require.False(t, stillHasCarrier, "residual trc1 carrier remained on token path in %s", string(nativeBody))
	}

	// Pre-upgrade legacy_history on Messages intentionally starts with an empty
	// bare signature in turn 0 that only passback or cross-protocol conversion repairs.
	if scenario == "legacy_history" &&
		clientProto == protocol.ProtocolAnthropicMessages &&
		target.dialect.ReasoningHistory != HistoryToolTurns {
		return
	}

	// SimVariantMessagesDropThinking simulates a client stripping thinking blocks
	// from the active assistant tool turn while leaving top-level thinking enabled;
	// non-carrier native passthrough rightly leaves the unsealed payload untouched,
	// so strict Anthropic rejects it while passback and cross-protocol routes succeed.
	if clientProto == protocol.ProtocolAnthropicMessages &&
		variant == testkit.SimVariantMessagesDropThinking &&
		target.dialect.ReasoningHistory != HistoryToolTurns {
		return
	}

	valOpts := target.validation
	if clientProto == protocol.ProtocolOpenAIChatCompletions {
		// Native Chat passthrough leaves client messages untouched: under DeepSeek
		// thinking mode, clients preserve reasoning_content on active tool_calls
		// turns (SimVariantChatPreserveReasoning) and strip reasoning_content once a
		// non-tool turn completes (SimVariantChatDropUnknown).
		turn1HasToolCalls := strings.Contains(string(nativeBody), `"tool_calls"`)
		validDeepSeekClientVariant := (turn1HasToolCalls &&
			variant == testkit.SimVariantChatPreserveReasoning &&
			strings.HasPrefix(scenario, "reasoning_") &&
			scenario != "reasoning_encrypted_only") ||
			(!turn1HasToolCalls && variant == testkit.SimVariantChatDropUnknown)
		if !validDeepSeekClientVariant {
			valOpts = testkit.RequestValidationOptions{}
		}
	}

	vNative := testkit.ValidateRequestRules(target.upstream, nativeBody, valOpts)
	require.Empty(
		t,
		vNative,
		"Law M1 Turn 2 native PrepareNativeReplay failed (proto=%s, target=%s, variant=%s, scenario=%s): %v\nbody=%s",
		clientProto,
		target.name,
		variant,
		scenario,
		vNative,
		string(nativeBody),
	)
}
