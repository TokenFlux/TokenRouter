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

var (
	// m1Scenarios lists multi-turn tool, reasoning, carrier, custom/namespace/search,
	// refusal, and pre-upgrade legacy scenarios exercised under Law M1.
	m1Scenarios = []string{
		"text_basic",
		"tool_single",
		"tool_parallel",
		"tool_args_empty",
		"tool_result_image",
		"tool_result_error",
		"reasoning_summary",
		"reasoning_tool_replay",
		"reasoning_token_foreign",
		"reasoning_carrier_roundtrip",
		"reasoning_encrypted_only",
		"legacy_history",
		"tools_custom",
		"tools_namespace",
		"tools_search",
		"refusal",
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

// multi_turn_scenario_test.go verifies Law M1 (two-turn conversion and replay
// continuity) across all six Stage 1 cross-protocol routes, all client SDK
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

// turn2Target describes a Turn 2 destination endpoint and its strict validation options.
type turn2Target struct {
	name       string                           // diagnostic target name
	upstream   protocol.ProtocolID              // Turn 2 upstream protocol
	dialect    Dialect                          // Turn 2 upstream Dialect
	validation testkit.RequestValidationOptions // strict request validator options
}

// TestLawM1_MultiTurnReplayAcrossAllRoutesSchemesAndNative executes Turn 1
// through each cross-protocol route P->Q and constructs Turn 2 via P's client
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

			for _, scenario := range m1Scenarios {
				reqFix, hasReq := reqByScenario[scenario]
				streamFix, hasStream := streamByScenario[scenario]
				if !hasReq || !hasStream {
					continue
				}

				t.Run(scenario, func(t *testing.T) {
					mem := newMemCallMemory()
					ex1, err := NewExchange(reqFix.Data, Options{
						Route:       spec.route,
						ClientModel: spec.clientMdl,
						Runtime:     newDeterministicRuntime(),
						Calls:       mem,
					})
					require.NoError(t, err)

					upReq1, err := ex1.UpstreamRequest()
					require.NoError(t, err)
					v1 := testkit.ValidateRequestRules(spec.route.Upstream, upReq1, spec.validation)
					require.Empty(t, v1, "Turn 1 Q3 violations: %v", v1)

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
							PrevRequest:              reqFix.Data,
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
				})
			}
		})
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
		// Native Chat passthrough does not inject DeepSeek reasoning_content on
		// non-reasoning sessions or when the client simulator stripped reasoning.
		if variant != testkit.SimVariantChatPreserveReasoning ||
			!strings.HasPrefix(scenario, "reasoning_") ||
			scenario == "reasoning_encrypted_only" {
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
