package testkit

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// wire_corpus_scenario_test.go verifies embedded wire fixtures across corpus.go,
// corpus_import.go, request_rules.go, request_rules_messages.go,
// request_rules_responses.go, request_rules_chat.go, request_rules_gemini.go,
// grammar.go, grammar_messages.go, grammar_responses.go, grammar_chat.go,
// grammar_gemini.go, clientsim.go, and jsondiff.go. Every hand-written fixture
// under testdata/wire/ is discovered automatically from DefaultCorpus so newly
// added scenario batches inherit loading, secret scanning, strict request
// validation, SSE grammar checks, and buffered response envelope verification
// without manual test registration.

var (
	// allWireProtocols lists the four text generation wire protocols under
	// testdata/wire/ iterated by scenario batch coverage and replay checks.
	allWireProtocols = []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolGeminiGenerateContent,
	}

	// batch05aFullScenarios lists Batch 0.5a scenarios that provide request,
	// stream, and buffered response fixtures for all four wire protocols.
	batch05aFullScenarios = []string{
		"text_basic",
		"text_unicode_split",
		"system_roles",
		"tool_single",
		"tool_parallel",
		"tool_args_fragmented",
		"tool_args_empty",
	}

	// batch05bFullScenarios lists Batch 0.5b tool-result scenarios that provide
	// request, stream, and buffered response fixtures for all four wire protocols.
	batch05bFullScenarios = []string{
		"tool_result_image",
		"tool_result_error",
	}

	// batch05bResponsesClientToolScenarios lists Responses client-tool scenarios
	// whose requests exist only in OpenAI Responses while all four protocols
	// supply native or lowered upstream stream and buffered response fixtures.
	batch05bResponsesClientToolScenarios = []string{
		"tools_custom",
		"tools_namespace",
		"tools_search",
	}

	// batch05cFullScenarios lists Batch 0.5c reasoning scenarios that populate
	// request, stream, and buffered response fixtures across all four wire protocols.
	batch05cFullScenarios = []string{
		"reasoning_summary",
		"reasoning_tool_replay",
	}

	// batch05cMessagesResponsesClientScenarios lists Batch 0.5c continuity scenarios
	// whose client requests exist on Anthropic Messages and OpenAI Responses while
	// all four wire protocols supply upstream stream and buffered response fixtures.
	batch05cMessagesResponsesClientScenarios = []string{
		"reasoning_carrier_roundtrip",
		"legacy_history",
	}

	// validCarrierSchemes enumerates the six continuity schemes permitted inside
	// trc1:<scheme>:<payload> envelopes under section 3.10.
	validCarrierSchemes = []string{
		ir.SchemeAnthropic,
		ir.SchemeAntigravityClaude,
		ir.SchemeOpenAI,
		ir.SchemeXAI,
		ir.SchemeGemini,
		ir.SchemePlain,
	}

	// expectedClientIngressRequestRules maps pre-conversion client-ingress request
	// wire fixtures carrying legacy empty signatures to the exact strict upstream
	// rule IDs they must trigger before conversion or passback normalization.
	expectedClientIngressRequestRules = map[string][]string{
		"wire/anthropic_messages/request/legacy_history.json": {
			"MSG-THINKING",
		},
	}

	// expectedUpstreamQuirkStreamRules maps intentional upstream-quirk SSE wire
	// fixtures to the exact client-grammar rule codes they must trigger so strict
	// Law S3 validators remain unweakened while envelope errors still fail tests.
	expectedUpstreamQuirkStreamRules = map[string][]string{
		"wire/openai_chat_completions/stream/tool_ids_missing.sse": {
			"empty_tool_name_delta",
			"missing_tool_call_id",
		},
	}
)

// wireReplayPair pairs a wire protocol with a scenario slug for multi-turn SimulateNextTurn checks.
type wireReplayPair struct {
	proto    protocol.ProtocolID // wire protocol under client simulation
	scenario string              // wire scenario slug
}

// decodedTestCarrier holds parsed trc1 envelope fields verified across Batch 0.5c fixtures.
type decodedTestCarrier struct {
	scheme     string // continuity scheme segment
	tokenData  string // raw issuer token payload "d"
	text       string // signed or plain reasoning text "t"
	redacted   bool   // redacted thinking flag "r"
	providerID int64  // account-bound provider ID "p"
}

// TestWireFixturesLoadAndValidate walks every hand-written fixture under
// testdata/wire/ via DefaultCorpus and validates scenario lookup, strict
// request invariants, SSE stream grammar, and buffered response envelopes.
// Newly added wire fixtures in later batches are discovered and checked
// automatically without updating a static scenario allowlist.
func TestWireFixturesLoadAndValidate(t *testing.T) {
	corpus := DefaultCorpus()
	fixtures, err := corpus.QueryFixtures(FixtureQuery{Source: SourceWire})
	require.NoError(t, err)
	require.NotEmpty(t, fixtures, "testdata/wire/ must contain embedded wire fixtures")

	for _, fix := range fixtures {
		t.Run(fix.Path, func(t *testing.T) {
			require.NotEmpty(t, fix.Name)
			require.NotEmpty(t, fix.Scenario)
			require.NotEmpty(t, fix.Protocol)
			require.NotEmpty(t, fix.Data)
			require.LessOrEqual(t, len(fix.Data), MaxCorpusFileBytes)
			require.Empty(t, DetectSecretViolations(fix.Data), "secret pattern in %s", fix.Path)

			matched, queryErr := corpus.QueryFixtures(FixtureQuery{
				Source:   SourceWire,
				Protocol: fix.Protocol,
				Kind:     fix.Kind,
				Scenario: fix.Scenario,
			})
			require.NoError(t, queryErr)
			require.Len(t, matched, 1, "scenario query must resolve a unique wire fixture")
			require.Equal(t, fix.Path, matched[0].Path)

			switch fix.Kind {
			case FixtureRequest:
				violations := ValidateRequestRules(fix.Protocol, fix.Data, RequestValidationOptions{
					StrictTopLevel: true,
				})
				assertWireRequestViolations(t, fix.Path, violations)

			case FixtureStream:
				frames, frameErr := fix.Frames()
				require.NoError(t, frameErr)
				require.NotEmpty(t, frames, "stream fixture must emit at least one SSE frame")
				violations := ValidateStreamGrammar(fix.Protocol, frames, GrammarOptions{})
				assertWireStreamViolations(t, fix.Path, violations)

			case FixtureResponse:
				require.NoError(t, validateBufferedWireResponse(fix.Protocol, fix.Data))

			default:
				t.Fatalf("unexpected wire fixture kind %q", fix.Kind)
			}
		})
	}
}

// TestWireBatch05aScenarioCoverageAndReplay checks that all eight Batch 0.5a
// scenarios populate their expected protocol and framing slots, pass Gemini
// signature and schema dialect rules, and fold cleanly through SimulateNextTurn.
// Chat-only upstream applicability on tool_parallel_interleaved is enforced so
// non-Chat protocols do not carry invalid interleaved stream fixtures.
func TestWireBatch05aScenarioCoverageAndReplay(t *testing.T) {
	corpus := DefaultCorpus()

	for _, scenario := range batch05aFullScenarios {
		for _, proto := range allWireProtocols {
			for _, kind := range []FixtureKind{FixtureRequest, FixtureStream, FixtureResponse} {
				matches, err := corpus.QueryFixtures(FixtureQuery{
					Source:   SourceWire,
					Protocol: proto,
					Kind:     kind,
					Scenario: scenario,
				})
				require.NoError(t, err)
				require.Len(t, matches, 1, "missing %s/%s/%s", proto, kind, scenario)
			}
		}
	}

	// tool_parallel_interleaved supplies client requests across all protocols while
	// restricting upstream stream and buffered response fixtures to Chat Completions.
	for _, proto := range allWireProtocols {
		reqs, err := corpus.QueryFixtures(FixtureQuery{
			Source:   SourceWire,
			Protocol: proto,
			Kind:     FixtureRequest,
			Scenario: "tool_parallel_interleaved",
		})
		require.NoError(t, err)
		require.Len(t, reqs, 1, "missing request fixture for %s/tool_parallel_interleaved", proto)

		streams, err := corpus.QueryFixtures(FixtureQuery{
			Source:   SourceWire,
			Protocol: proto,
			Kind:     FixtureStream,
			Scenario: "tool_parallel_interleaved",
		})
		require.NoError(t, err)
		resps, err := corpus.QueryFixtures(FixtureQuery{
			Source:   SourceWire,
			Protocol: proto,
			Kind:     FixtureResponse,
			Scenario: "tool_parallel_interleaved",
		})
		require.NoError(t, err)

		if proto == protocol.ProtocolOpenAIChatCompletions {
			require.Len(t, streams, 1)
			require.Len(t, resps, 1)
		} else {
			require.Empty(t, streams, "non-Chat protocol %s must not define interleaved stream", proto)
			require.Empty(t, resps, "non-Chat protocol %s must not define interleaved response", proto)
		}
	}

	// Verify Batch 0.5a Gemini request fixtures also satisfy strict step signature and schema dialects.
	batch05aAll := append(slices.Clone(batch05aFullScenarios), "tool_parallel_interleaved")
	for _, scenario := range batch05aAll {
		req := mustSingleWireFixture(t, corpus, protocol.ProtocolGeminiGenerateContent, FixtureRequest, scenario)
		v := ValidateGeminiRequest(req.Data, RequestValidationOptions{
			DialectRules: []string{"gemini-signature", "antigravity-schema"},
		})
		require.Empty(t, v, "gemini dialect violations in %s: %v", req.Path, v)
	}

	// Verify multi-turn client simulation succeeds from both streamed and buffered
	// replies on standard single-turn and multi-turn Batch 0.5a scenarios.
	replayScenarios := []string{
		"text_basic",
		"text_unicode_split",
		"system_roles",
		"tool_single",
		"tool_parallel",
		"tool_args_fragmented",
	}
	for _, scenario := range replayScenarios {
		for _, proto := range allWireProtocols {
			t.Run(fmt.Sprintf("replay/%s/%s", proto, scenario), func(t *testing.T) {
				reqFix := mustSingleWireFixture(t, corpus, proto, FixtureRequest, scenario)
				streamFix := mustSingleWireFixture(t, corpus, proto, FixtureStream, scenario)
				respFix := mustSingleWireFixture(t, corpus, proto, FixtureResponse, scenario)

				frames, frameErr := streamFix.Frames()
				require.NoError(t, frameErr)

				nextFromStream, simErr := SimulateNextTurn(proto, TurnInput{
					PrevRequest:              reqFix.Data,
					ResponseFrames:           frames,
					SynthesizeMissingOutputs: true,
					FollowUpUserText:         "Continue.",
				})
				require.NoError(t, simErr)
				require.Empty(t, ValidateRequestRules(proto, nextFromStream, RequestValidationOptions{
					StrictTopLevel: true,
				}))

				nextFromResp, simErr := SimulateNextTurn(proto, TurnInput{
					PrevRequest:              reqFix.Data,
					ResponseBody:             respFix.Data,
					SynthesizeMissingOutputs: true,
					FollowUpUserText:         "Continue.",
				})
				require.NoError(t, simErr)
				require.Empty(t, ValidateRequestRules(proto, nextFromResp, RequestValidationOptions{
					StrictTopLevel: true,
				}))
			})
		}
	}
}

// TestWireBatch05bScenarioCoverageAndReplay verifies protocol slot presence,
// dialect rule activation, synthetic PNG media invariants, 64-byte flattened
// namespace names, and SimulateNextTurn replay across all seven Batch 0.5b
// tool-result and special-tool scenarios. Protocol-specific client capabilities
// (custom, namespace, tool_search, and hosted web search) and upstream ID quirks
// enforce both populated slots and omitted inapplicable slots.
func TestWireBatch05bScenarioCoverageAndReplay(t *testing.T) {
	corpus := DefaultCorpus()

	// tool_result_image and tool_result_error populate request, stream, and
	// buffered response slots across all four wire protocols.
	for _, scenario := range batch05bFullScenarios {
		for _, proto := range allWireProtocols {
			for _, kind := range []FixtureKind{FixtureRequest, FixtureStream, FixtureResponse} {
				_ = mustSingleWireFixture(t, corpus, proto, kind, scenario)
			}
		}
	}

	// Verify tool_result_image request fixtures use SyntheticPNGDataBase64 across all protocols.
	for _, proto := range allWireProtocols {
		req := mustSingleWireFixture(t, corpus, proto, FixtureRequest, "tool_result_image")
		require.True(t, bytes.Contains(req.Data, []byte(SyntheticPNGDataBase64)), "%s must embed SyntheticPNGDataBase64", req.Path)
	}

	// tool_ids_missing supplies client requests for all four protocols while
	// restricting upstream stream and response fixtures to Chat and Gemini.
	for _, proto := range allWireProtocols {
		_ = mustSingleWireFixture(t, corpus, proto, FixtureRequest, "tool_ids_missing")
		if proto == protocol.ProtocolOpenAIChatCompletions || proto == protocol.ProtocolGeminiGenerateContent {
			_ = mustSingleWireFixture(t, corpus, proto, FixtureStream, "tool_ids_missing")
			_ = mustSingleWireFixture(t, corpus, proto, FixtureResponse, "tool_ids_missing")
		} else {
			assertNoWireFixture(t, corpus, proto, FixtureStream, "tool_ids_missing")
			assertNoWireFixture(t, corpus, proto, FixtureResponse, "tool_ids_missing")
		}
	}

	// tools_custom, tools_namespace, and tools_search define client requests only
	// on OpenAI Responses while supplying native or lowered upstream streams and
	// buffered responses across all four wire protocols.
	for _, scenario := range batch05bResponsesClientToolScenarios {
		for _, proto := range allWireProtocols {
			if proto == protocol.ProtocolOpenAIResponses {
				_ = mustSingleWireFixture(t, corpus, proto, FixtureRequest, scenario)
			} else {
				assertNoWireFixture(t, corpus, proto, FixtureRequest, scenario)
			}
			_ = mustSingleWireFixture(t, corpus, proto, FixtureStream, scenario)
			_ = mustSingleWireFixture(t, corpus, proto, FixtureResponse, scenario)
		}

		// Confirm the Responses request exercises RSP-DIALECT-FUNCTION-ONLY when unlowered.
		rspReq := mustSingleWireFixture(t, corpus, protocol.ProtocolOpenAIResponses, FixtureRequest, scenario)
		dialectViolations := ValidateResponsesRequest(rspReq.Data, RequestValidationOptions{
			DialectRules: []string{"function-only"},
		})
		require.NotEmpty(t, dialectViolations, "%s must trigger function-only dialect rules before lowering", rspReq.Path)
		for _, v := range dialectViolations {
			require.Equal(t, "RSP-DIALECT-FUNCTION-ONLY", v.RuleID, "unexpected rule in %s: %v", rspReq.Path, v)
		}
	}

	// Verify tools_namespace lowered upstream fixtures carry the 64-byte hash-shortened name.
	const wantFlattened64 = "enterprise_observability_telemetry_connector__query_di__5375327d"
	require.Len(t, wantFlattened64, 64)
	for _, proto := range []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolGeminiGenerateContent,
	} {
		for _, kind := range []FixtureKind{FixtureStream, FixtureResponse} {
			fix := mustSingleWireFixture(t, corpus, proto, kind, "tools_namespace")
			require.True(t, bytes.Contains(fix.Data, []byte(wantFlattened64)), "%s must contain 64-byte flattened tool name", fix.Path)
		}
	}

	// tools_hosted_search applies to Messages, Responses, and Gemini while
	// omitting Chat Completions, which has no hosted web search tool declaration or result block.
	for _, proto := range allWireProtocols {
		for _, kind := range []FixtureKind{FixtureRequest, FixtureStream, FixtureResponse} {
			if proto == protocol.ProtocolOpenAIChatCompletions {
				assertNoWireFixture(t, corpus, proto, kind, "tools_hosted_search")
			} else {
				_ = mustSingleWireFixture(t, corpus, proto, kind, "tools_hosted_search")
			}
		}
	}

	// Verify all Batch 0.5b Gemini request fixtures satisfy strict step signature and schema dialects.
	for _, scenario := range []string{"tool_result_image", "tool_result_error", "tool_ids_missing", "tools_hosted_search"} {
		req := mustSingleWireFixture(t, corpus, protocol.ProtocolGeminiGenerateContent, FixtureRequest, scenario)
		v := ValidateGeminiRequest(req.Data, RequestValidationOptions{
			DialectRules: []string{"gemini-signature", "antigravity-schema"},
		})
		require.Empty(t, v, "gemini dialect violations in %s: %v", req.Path, v)
	}

	var replayPairs []wireReplayPair
	for _, scenario := range batch05bFullScenarios {
		for _, proto := range allWireProtocols {
			replayPairs = append(replayPairs, wireReplayPair{proto: proto, scenario: scenario})
		}
	}
	replayPairs = append(replayPairs, wireReplayPair{
		proto:    protocol.ProtocolGeminiGenerateContent,
		scenario: "tool_ids_missing",
	})
	for _, scenario := range batch05bResponsesClientToolScenarios {
		replayPairs = append(replayPairs, wireReplayPair{
			proto:    protocol.ProtocolOpenAIResponses,
			scenario: scenario,
		})
	}
	for _, proto := range []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolGeminiGenerateContent,
	} {
		replayPairs = append(replayPairs, wireReplayPair{
			proto:    proto,
			scenario: "tools_hosted_search",
		})
	}

	for _, pair := range replayPairs {
		t.Run(fmt.Sprintf("replay/%s/%s", pair.proto, pair.scenario), func(t *testing.T) {
			assertWireNextTurnReplay(t, corpus, pair.proto, pair.scenario)
		})
	}
}

// TestWireBatch05cScenarioCoverageAndReplay verifies protocol slot presence,
// trc1 carrier envelope formatting across all six schemes, DeepSeek and
// passback dialect rules, stream-versus-buffered folding equivalence, and
// SimulateNextTurn multi-turn replay across all seven Batch 0.5c reasoning and
// continuity scenarios. Pre-conversion client ingress fixtures carrying legacy
// empty signatures or carrier envelopes are checked without weakening strict
// upstream request rules.
func TestWireBatch05cScenarioCoverageAndReplay(t *testing.T) {
	corpus := DefaultCorpus()

	// reasoning_summary and reasoning_tool_replay populate request, stream, and
	// buffered response slots across all four wire protocols.
	for _, scenario := range batch05cFullScenarios {
		for _, proto := range allWireProtocols {
			for _, kind := range []FixtureKind{FixtureRequest, FixtureStream, FixtureResponse} {
				_ = mustSingleWireFixture(t, corpus, proto, kind, scenario)
			}
		}
	}

	// reasoning_token_foreign populates client requests on protocols carrying wire
	// replay tokens (Messages, Responses, Gemini), omits Chat requests, and
	// provides upstream stream and buffered response fixtures on all four protocols.
	for _, proto := range allWireProtocols {
		if proto == protocol.ProtocolOpenAIChatCompletions {
			assertNoWireFixture(t, corpus, proto, FixtureRequest, "reasoning_token_foreign")
		} else {
			_ = mustSingleWireFixture(t, corpus, proto, FixtureRequest, "reasoning_token_foreign")
		}
		_ = mustSingleWireFixture(t, corpus, proto, FixtureStream, "reasoning_token_foreign")
		_ = mustSingleWireFixture(t, corpus, proto, FixtureResponse, "reasoning_token_foreign")
	}

	// reasoning_carrier_roundtrip and legacy_history populate client requests on
	// Anthropic Messages and OpenAI Responses while supplying upstream stream and
	// buffered response fixtures on all four wire protocols.
	for _, scenario := range batch05cMessagesResponsesClientScenarios {
		for _, proto := range allWireProtocols {
			if proto == protocol.ProtocolAnthropicMessages || proto == protocol.ProtocolOpenAIResponses {
				_ = mustSingleWireFixture(t, corpus, proto, FixtureRequest, scenario)
			} else {
				assertNoWireFixture(t, corpus, proto, FixtureRequest, scenario)
			}
			_ = mustSingleWireFixture(t, corpus, proto, FixtureStream, scenario)
			_ = mustSingleWireFixture(t, corpus, proto, FixtureResponse, scenario)
		}
	}

	// reasoning_carrier_native scopes request, stream, and response fixtures to
	// native Anthropic Messages and OpenAI Responses paths that run PrepareNativeReplay.
	for _, proto := range allWireProtocols {
		for _, kind := range []FixtureKind{FixtureRequest, FixtureStream, FixtureResponse} {
			if proto == protocol.ProtocolAnthropicMessages || proto == protocol.ProtocolOpenAIResponses {
				_ = mustSingleWireFixture(t, corpus, proto, kind, "reasoning_carrier_native")
			} else {
				assertNoWireFixture(t, corpus, proto, kind, "reasoning_carrier_native")
			}
		}
	}

	// reasoning_encrypted_only defines client requests exclusively on OpenAI
	// Responses while providing upstream stream and buffered response fixtures on
	// all four wire protocols.
	for _, proto := range allWireProtocols {
		if proto == protocol.ProtocolOpenAIResponses {
			_ = mustSingleWireFixture(t, corpus, proto, FixtureRequest, "reasoning_encrypted_only")
		} else {
			assertNoWireFixture(t, corpus, proto, FixtureRequest, "reasoning_encrypted_only")
		}
		_ = mustSingleWireFixture(t, corpus, proto, FixtureStream, "reasoning_encrypted_only")
		_ = mustSingleWireFixture(t, corpus, proto, FixtureResponse, "reasoning_encrypted_only")
	}

	assertBatch05cCarrierEnvelopes(t, corpus)

	// Verify Chat reasoning_tool_replay satisfies deepseek-thinking when preserving
	// reasoning_content and fails deepseek-thinking when client simulation drops it.
	chatReplayReq := mustSingleWireFixture(t, corpus, protocol.ProtocolOpenAIChatCompletions, FixtureRequest, "reasoning_tool_replay")
	require.Empty(t, ValidateChatRequest(chatReplayReq.Data, RequestValidationOptions{
		DialectRules: []string{"deepseek-thinking"},
	}))
	chatReplayResp := mustSingleWireFixture(t, corpus, protocol.ProtocolOpenAIChatCompletions, FixtureResponse, "reasoning_tool_replay")
	chatDroppedNext, err := SimulateNextTurn(protocol.ProtocolOpenAIChatCompletions, TurnInput{
		PrevRequest:              chatReplayReq.Data,
		ResponseBody:             chatReplayResp.Data,
		SynthesizeMissingOutputs: true,
		Variant:                  SimVariantChatDropUnknown,
	})
	require.NoError(t, err)
	deepseekViolations := ValidateChatRequest(chatDroppedNext, RequestValidationOptions{
		DialectRules: []string{"deepseek-thinking"},
	})
	require.NotEmpty(t, deepseekViolations, "dropping reasoning_content must trigger CHAT-DEEPSEEK-THINKING")
	require.Equal(t, "CHAT-DEEPSEEK-THINKING", deepseekViolations[0].RuleID)

	// Verify Gemini Batch 0.5c request fixtures satisfy step signature and schema dialects.
	for _, scenario := range []string{"reasoning_summary", "reasoning_tool_replay", "reasoning_token_foreign"} {
		req := mustSingleWireFixture(t, corpus, protocol.ProtocolGeminiGenerateContent, FixtureRequest, scenario)
		v := ValidateGeminiRequest(req.Data, RequestValidationOptions{
			DialectRules: []string{"gemini-signature", "antigravity-schema"},
		})
		require.Empty(t, v, "gemini dialect violations in %s: %v", req.Path, v)
	}

	// Verify legacy_history carries bare non-carrier tokens and that Messages
	// legacy_history passes passback validation while failing strict MSG-THINKING.
	msgLegacyReq := mustSingleWireFixture(t, corpus, protocol.ProtocolAnthropicMessages, FixtureRequest, "legacy_history")
	msgLegacyTokens := collectWireTokenStrings(t, protocol.ProtocolAnthropicMessages, msgLegacyReq.Data)
	require.Equal(t, []string{
		"gAAAAABnLegacyBareEncryptedContentFromPreUpgradeTurn1",
		"",
	}, msgLegacyTokens)
	require.Empty(t, ValidateMessagesRequest(msgLegacyReq.Data, RequestValidationOptions{
		StrictTopLevel: true,
		DialectRules:   []string{"passback"},
	}))

	rspLegacyReq := mustSingleWireFixture(t, corpus, protocol.ProtocolOpenAIResponses, FixtureRequest, "legacy_history")
	rspLegacyTokens := collectWireTokenStrings(t, protocol.ProtocolOpenAIResponses, rspLegacyReq.Data)
	require.Equal(t, []string{
		"gAAAAABnLegacyBareResponsesEncFromPreUpgrade01",
		"enc_legacy_redis_reasoning_history_opaque_02",
	}, rspLegacyTokens)

	// Verify multi-turn client simulation and stream/response equivalence across
	// all Batch 0.5c protocol-scenario pairs that populate request, stream, and response.
	var replayPairs []wireReplayPair
	for _, scenario := range batch05cFullScenarios {
		for _, proto := range allWireProtocols {
			replayPairs = append(replayPairs, wireReplayPair{proto: proto, scenario: scenario})
		}
	}
	for _, proto := range []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolGeminiGenerateContent,
	} {
		replayPairs = append(replayPairs, wireReplayPair{proto: proto, scenario: "reasoning_token_foreign"})
	}
	for _, scenario := range []string{"reasoning_carrier_roundtrip", "reasoning_carrier_native"} {
		replayPairs = append(replayPairs,
			wireReplayPair{proto: protocol.ProtocolAnthropicMessages, scenario: scenario},
			wireReplayPair{proto: protocol.ProtocolOpenAIResponses, scenario: scenario},
		)
	}
	replayPairs = append(replayPairs,
		wireReplayPair{proto: protocol.ProtocolOpenAIResponses, scenario: "reasoning_encrypted_only"},
		wireReplayPair{proto: protocol.ProtocolOpenAIResponses, scenario: "legacy_history"},
		wireReplayPair{proto: protocol.ProtocolAnthropicMessages, scenario: "legacy_history"},
	)

	for _, pair := range replayPairs {
		t.Run(fmt.Sprintf("replay/%s/%s", pair.proto, pair.scenario), func(t *testing.T) {
			assertBatch05cNextTurnReplay(t, corpus, pair.proto, pair.scenario)
		})
	}
}

// assertWireRequestViolations checks ValidateRequestRules output for the wire
// request fixture at fixturePath. Ordinary request fixtures must report zero
// violations, whereas client-ingress fixtures registered in
// expectedClientIngressRequestRules must trigger every listed rule ID and no other violation.
func assertWireRequestViolations(t *testing.T, fixturePath string, violations []RuleViolation) {
	t.Helper()
	wantRules, isIngressQuirk := expectedClientIngressRequestRules[fixturePath]
	if !isIngressQuirk {
		require.Empty(t, violations, "strict request violations: %v", violations)
		return
	}
	require.NotEmpty(t, violations, "client-ingress fixture %s must trigger expected strict upstream rules", fixturePath)
	seen := make(map[string]bool, len(violations))
	for _, v := range violations {
		require.Contains(t, wantRules, v.RuleID, "unexpected request rule violation in %s: %s", fixturePath, v.String())
		seen[v.RuleID] = true
	}
	for _, want := range wantRules {
		require.True(t, seen[want], "client-ingress fixture %s did not trigger expected rule %q", fixturePath, want)
	}
}

// assertWireStreamViolations verifies ValidateStreamGrammar results for the
// SSE wire fixture at fixturePath. Ordinary streams must produce zero
// violations, whereas entries registered in expectedUpstreamQuirkStreamRules
// must trigger every listed rule code and no other grammar violation.
func assertWireStreamViolations(t *testing.T, fixturePath string, violations []Violation) {
	t.Helper()
	wantRules, isQuirk := expectedUpstreamQuirkStreamRules[fixturePath]
	if !isQuirk {
		require.Empty(t, violations, "stream grammar violations: %v", violations)
		return
	}
	require.NotEmpty(t, violations, "upstream-quirk stream %s must trigger expected client grammar rules", fixturePath)
	seen := make(map[string]bool, len(violations))
	for _, v := range violations {
		require.Contains(t, wantRules, v.Rule, "unexpected grammar violation in %s: %s", fixturePath, v.String())
		seen[v.Rule] = true
	}
	for _, want := range wantRules {
		require.True(t, seen[want], "upstream-quirk stream %s did not trigger expected rule %q", fixturePath, want)
	}
}

// assertNoWireFixture verifies that corpus defines no wire fixture for an
// inapplicable protocol, kind, and scenario slot.
func assertNoWireFixture(t *testing.T, corpus *Corpus, proto protocol.ProtocolID, kind FixtureKind, scenario string) {
	t.Helper()
	matches, err := corpus.QueryFixtures(FixtureQuery{
		Source:   SourceWire,
		Protocol: proto,
		Kind:     kind,
		Scenario: scenario,
	})
	require.NoError(t, err)
	require.Empty(t, matches, "inapplicable wire slot %s/%s/%s must remain empty", proto, kind, scenario)
}

// assertWireNextTurnReplay simulates the next client request from both the
// streamed and buffered wire replies for proto and scenario. Resulting next-turn
// requests must pass strict top-level request validation, plus gemini-signature
// and antigravity-schema dialect rules when proto is Gemini GenerateContent.
func assertWireNextTurnReplay(t *testing.T, corpus *Corpus, proto protocol.ProtocolID, scenario string) {
	t.Helper()
	reqFix := mustSingleWireFixture(t, corpus, proto, FixtureRequest, scenario)
	streamFix := mustSingleWireFixture(t, corpus, proto, FixtureStream, scenario)
	respFix := mustSingleWireFixture(t, corpus, proto, FixtureResponse, scenario)

	frames, frameErr := streamFix.Frames()
	require.NoError(t, frameErr)

	opts := RequestValidationOptions{StrictTopLevel: true}
	if proto == protocol.ProtocolGeminiGenerateContent {
		opts.DialectRules = []string{"gemini-signature", "antigravity-schema"}
	}

	nextFromStream, simErr := SimulateNextTurn(proto, TurnInput{
		PrevRequest:              reqFix.Data,
		ResponseFrames:           frames,
		SynthesizeMissingOutputs: true,
		FollowUpUserText:         "Continue.",
	})
	require.NoError(t, simErr)
	require.Empty(t, ValidateRequestRules(proto, nextFromStream, opts))

	nextFromResp, simErr := SimulateNextTurn(proto, TurnInput{
		PrevRequest:              reqFix.Data,
		ResponseBody:             respFix.Data,
		SynthesizeMissingOutputs: true,
		FollowUpUserText:         "Continue.",
	})
	require.NoError(t, simErr)
	require.Empty(t, ValidateRequestRules(proto, nextFromResp, opts))
}

// assertBatch05cCarrierEnvelopes validates every trc1:<scheme>:<payload> token
// across Batch 0.5c client request fixtures against section 3.10 scheme,
// unpadded base64url, and payload field rules. Upstream stream and buffered
// response fixtures must emit native bare tokens rather than gateway envelopes.
func assertBatch05cCarrierEnvelopes(t *testing.T, corpus *Corpus) {
	t.Helper()
	carrierRequests := []wireReplayPair{
		{proto: protocol.ProtocolAnthropicMessages, scenario: "reasoning_token_foreign"},
		{proto: protocol.ProtocolOpenAIResponses, scenario: "reasoning_token_foreign"},
		{proto: protocol.ProtocolGeminiGenerateContent, scenario: "reasoning_token_foreign"},
		{proto: protocol.ProtocolAnthropicMessages, scenario: "reasoning_carrier_roundtrip"},
		{proto: protocol.ProtocolOpenAIResponses, scenario: "reasoning_carrier_roundtrip"},
		{proto: protocol.ProtocolAnthropicMessages, scenario: "reasoning_carrier_native"},
		{proto: protocol.ProtocolOpenAIResponses, scenario: "reasoning_carrier_native"},
		{proto: protocol.ProtocolOpenAIResponses, scenario: "reasoning_encrypted_only"},
	}

	seenSchemes := make(map[string]bool, len(validCarrierSchemes))
	for _, pair := range carrierRequests {
		fix := mustSingleWireFixture(t, corpus, pair.proto, FixtureRequest, pair.scenario)
		tokens := collectWireTokenStrings(t, pair.proto, fix.Data)
		require.NotEmpty(t, tokens, "%s must contain at least one replay token", fix.Path)
		for _, tok := range tokens {
			parsed := parseTestCarrierEnvelope(t, fix.Path, tok)
			seenSchemes[parsed.scheme] = true
		}
	}
	for _, wantScheme := range validCarrierSchemes {
		require.True(t, seenSchemes[wantScheme], "Batch 0.5c carrier fixtures must exercise scheme %q", wantScheme)
	}

	// Verify reasoning_carrier_native also embeds literal "trc1:" inside user text
	// so PrepareNativeReplay path-scoped scanning can verify non-token text preservation.
	msgNative := mustSingleWireFixture(t, corpus, protocol.ProtocolAnthropicMessages, FixtureRequest, "reasoning_carrier_native")
	require.True(t, bytes.Contains(msgNative.Data, []byte("trc1:plain:example")), "%s must include literal trc1 text in user turn", msgNative.Path)
	rspNative := mustSingleWireFixture(t, corpus, protocol.ProtocolOpenAIResponses, FixtureRequest, "reasoning_carrier_native")
	require.True(t, bytes.Contains(rspNative.Data, []byte("trc1:openai:demo")), "%s must include literal trc1 text in user turn", rspNative.Path)

	// Verify reasoning_encrypted_only carries an empty-summary reasoning item with a plain carrier.
	encOnlyFix := mustSingleWireFixture(t, corpus, protocol.ProtocolOpenAIResponses, FixtureRequest, "reasoning_encrypted_only")
	encRoot, err := parseRequestJSONObject(encOnlyFix.Data)
	require.NoError(t, err)
	inArr, hasIn, okIn := nodeArrayField(encRoot, "input")
	require.True(t, hasIn && okIn && len(inArr) >= 2)
	rsObj := inArr[1].objVal
	sumArr, hasSum, okSum := nodeArrayField(rsObj, "summary")
	require.True(t, hasSum && okSum && len(sumArr) == 0, "reasoning_encrypted_only must have empty summary array")
	_, hasContent := rsObj["content"]
	require.False(t, hasContent, "reasoning_encrypted_only must omit visible content array")
	encStr, _, _ := nodeStringField(rsObj, "encrypted_content")
	parsedPlain := parseTestCarrierEnvelope(t, encOnlyFix.Path, encStr)
	require.Equal(t, ir.SchemePlain, parsedPlain.scheme)
	require.NotEmpty(t, parsedPlain.text)

	// Verify Batch 0.5c upstream stream and buffered response fixtures carry bare
	// provider tokens rather than pre-sealed gateway trc1 envelopes.
	allBatch05cScenarios := []string{
		"reasoning_summary",
		"reasoning_tool_replay",
		"reasoning_token_foreign",
		"reasoning_carrier_roundtrip",
		"reasoning_carrier_native",
		"reasoning_encrypted_only",
		"legacy_history",
	}
	for _, scenario := range allBatch05cScenarios {
		for _, kind := range []FixtureKind{FixtureStream, FixtureResponse} {
			items, qErr := corpus.QueryFixtures(FixtureQuery{
				Source:   SourceWire,
				Kind:     kind,
				Scenario: scenario,
			})
			require.NoError(t, qErr)
			for _, item := range items {
				require.False(t, bytes.Contains(item.Data, []byte("trc1:")), "upstream %s must emit native bare tokens without trc1 carrier prefix", item.Path)
			}
		}
	}
}

// assertBatch05cNextTurnReplay folds both streamed and buffered replies for
// proto and scenario through SimulateNextTurn and asserts semantic JSON
// equality between the two folded next-turn requests. Protocol-specific dialect
// rules and client simulation variants are applied before strict request validation.
func assertBatch05cNextTurnReplay(t *testing.T, corpus *Corpus, proto protocol.ProtocolID, scenario string) {
	t.Helper()
	reqFix := mustSingleWireFixture(t, corpus, proto, FixtureRequest, scenario)
	streamFix := mustSingleWireFixture(t, corpus, proto, FixtureStream, scenario)
	respFix := mustSingleWireFixture(t, corpus, proto, FixtureResponse, scenario)

	frames, frameErr := streamFix.Frames()
	require.NoError(t, frameErr)

	variant := ClientSimVariant("")
	if proto == protocol.ProtocolOpenAIResponses && scenario == "reasoning_encrypted_only" {
		variant = SimVariantResponsesEncryptedOnly
	}

	nextFromStream, simErr := SimulateNextTurn(proto, TurnInput{
		PrevRequest:              reqFix.Data,
		ResponseFrames:           frames,
		SynthesizeMissingOutputs: true,
		FollowUpUserText:         "Continue.",
		Variant:                  variant,
	})
	require.NoError(t, simErr)

	nextFromResp, simErr := SimulateNextTurn(proto, TurnInput{
		PrevRequest:              reqFix.Data,
		ResponseBody:             respFix.Data,
		SynthesizeMissingOutputs: true,
		FollowUpUserText:         "Continue.",
		Variant:                  variant,
	})
	require.NoError(t, simErr)

	diffs, diffErr := JSONDiff(nextFromStream, nextFromResp)
	require.NoError(t, diffErr)
	require.Empty(t, diffs, "streamed and buffered replies for %s/%s must fold to identical next-turn JSON", proto, scenario)

	opts := RequestValidationOptions{StrictTopLevel: true}
	switch {
	case proto == protocol.ProtocolGeminiGenerateContent:
		opts.DialectRules = []string{"gemini-signature", "antigravity-schema"}
	case proto == protocol.ProtocolOpenAIChatCompletions && scenario == "reasoning_tool_replay":
		opts.DialectRules = []string{"deepseek-thinking"}
	case proto == protocol.ProtocolAnthropicMessages && scenario == "legacy_history":
		strictViolations := ValidateMessagesRequest(nextFromStream, opts)
		assertWireRequestViolations(t, reqFix.Path, strictViolations)
		opts.DialectRules = []string{"passback"}
	}

	require.Empty(t, ValidateRequestRules(proto, nextFromStream, opts))
	require.Empty(t, ValidateRequestRules(proto, nextFromResp, opts))
}

// collectWireTokenStrings extracts protocol continuity token strings in scan
// order from assistant or model history items inside a wire request JSON payload.
// Chat Completions requests carry no opaque replay token fields and return nil.
func collectWireTokenStrings(t *testing.T, proto protocol.ProtocolID, body []byte) []string {
	t.Helper()
	root, err := parseRequestJSONObject(body)
	require.NoError(t, err)

	var tokens []string
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		msgs, hasMsgs, okMsgs := nodeArrayField(root, "messages")
		require.True(t, hasMsgs && okMsgs)
		for _, mNode := range msgs {
			if mNode.kind != nodeObject {
				continue
			}
			role, _, _ := nodeStringField(mNode.objVal, "role")
			if role != "assistant" {
				continue
			}
			blocks, hasBlocks, okBlocks := nodeArrayField(mNode.objVal, "content")
			if !hasBlocks || !okBlocks {
				continue
			}
			for _, bNode := range blocks {
				if bNode.kind != nodeObject {
					continue
				}
				bType, _, _ := nodeStringField(bNode.objVal, "type")
				switch bType {
				case "thinking":
					sig, _, _ := nodeStringField(bNode.objVal, "signature")
					tokens = append(tokens, sig)
				case "redacted_thinking":
					dataStr, _, _ := nodeStringField(bNode.objVal, "data")
					tokens = append(tokens, dataStr)
				}
			}
		}

	case protocol.ProtocolOpenAIResponses:
		items, hasIn, okIn := nodeArrayField(root, "input")
		require.True(t, hasIn && okIn)
		for _, iNode := range items {
			if iNode.kind != nodeObject {
				continue
			}
			iType, _, _ := nodeStringField(iNode.objVal, "type")
			if iType != "reasoning" {
				continue
			}
			if enc, hasEnc, okEnc := nodeStringField(iNode.objVal, "encrypted_content"); hasEnc && okEnc {
				tokens = append(tokens, enc)
			}
		}

	case protocol.ProtocolGeminiGenerateContent:
		turns, hasC, okC := nodeArrayField(root, "contents")
		require.True(t, hasC && okC)
		for _, cNode := range turns {
			if cNode.kind != nodeObject {
				continue
			}
			role, _, _ := nodeStringField(cNode.objVal, "role")
			if role != "model" {
				continue
			}
			parts, hasP, okP := nodeArrayField(cNode.objVal, "parts")
			if !hasP || !okP {
				continue
			}
			for _, pNode := range parts {
				if pNode.kind != nodeObject {
					continue
				}
				if sig, hasSig, okSig := nodeStringField(pNode.objVal, "thoughtSignature"); hasSig && okSig {
					tokens = append(tokens, sig)
				}
			}
		}
	}
	return tokens
}

// parseTestCarrierEnvelope parses one trc1:<scheme>:<payload> carrier string
// using unpadded base64url JSON decoding without duplicate object keys.
// Scheme-specific rules from section 3.10 govern required issuer tokens,
// verbatim reasoning text, redaction flags, and positive provider IDs.
func parseTestCarrierEnvelope(t *testing.T, fixturePath, raw string) decodedTestCarrier {
	t.Helper()
	parts := strings.Split(raw, ":")
	require.Len(t, parts, 3, "carrier in %s must have three colon-separated parts: %q", fixturePath, raw)
	require.Equal(t, "trc1", parts[0], "carrier in %s must start with trc1 prefix", fixturePath)

	scheme := parts[1]
	require.Contains(t, validCarrierSchemes, scheme, "invalid carrier scheme %q in %s", scheme, fixturePath)

	payloadB64 := parts[2]
	require.NotEmpty(t, payloadB64, "empty carrier payload in %s", fixturePath)
	require.False(t, strings.ContainsRune(payloadB64, '='), "carrier payload in %s must use unpadded base64url", fixturePath)

	decodedBytes, err := base64.RawURLEncoding.DecodeString(payloadB64)
	require.NoError(t, err, "invalid base64url payload in %s", fixturePath)
	require.Equal(t, payloadB64, base64.RawURLEncoding.EncodeToString(decodedBytes), "non-canonical base64url payload in %s", fixturePath)

	obj, err := parseFrameJSONObject(decodedBytes)
	require.NoError(t, err, "carrier payload in %s must be a JSON object without duplicate keys", fixturePath)

	for k := range obj {
		require.Contains(t, []string{"d", "t", "r", "p"}, k, "unexpected carrier JSON key %q in %s", k, fixturePath)
	}

	var out decodedTestCarrier
	out.scheme = scheme
	if dStr, hasD, okD := nodeStringField(obj, "d"); hasD {
		require.True(t, okD, "carrier d must be a string in %s", fixturePath)
		out.tokenData = dStr
	}
	if tStr, hasT, okT := nodeStringField(obj, "t"); hasT {
		require.True(t, okT, "carrier t must be a string in %s", fixturePath)
		out.text = tStr
	}
	if rVal, hasR := obj["r"]; hasR {
		require.Equal(t, nodeBool, rVal.kind, "carrier r must be a boolean in %s", fixturePath)
		out.redacted = rVal.boolVal
	}
	if pVal, hasP, okP := nodeIntField(obj, "p"); hasP {
		require.True(t, okP && pVal > 0, "carrier p must be a positive integer in %s", fixturePath)
		out.providerID = pVal
	}

	switch scheme {
	case ir.SchemePlain:
		require.Empty(t, out.tokenData, "plain carrier in %s must omit issuer token d", fixturePath)
		require.NotEmpty(t, out.text, "plain carrier in %s requires non-empty reasoning text t", fixturePath)
		require.False(t, out.redacted, "plain carrier in %s must not set r", fixturePath)
		require.Zero(t, out.providerID, "plain carrier in %s must omit provider ID p", fixturePath)

	case ir.SchemeAnthropic, ir.SchemeAntigravityClaude:
		require.NotEmpty(t, out.tokenData, "%s carrier in %s requires issuer token d", scheme, fixturePath)
		require.Zero(t, out.providerID, "%s carrier in %s must omit provider ID p", scheme, fixturePath)
		if out.redacted {
			require.Empty(t, out.text, "redacted %s carrier in %s must omit reasoning text t", scheme, fixturePath)
		} else {
			require.NotEmpty(t, out.text, "thinking %s carrier in %s requires verbatim text t", scheme, fixturePath)
		}

	case ir.SchemeOpenAI, ir.SchemeXAI:
		require.NotEmpty(t, out.tokenData, "%s carrier in %s requires issuer token d", scheme, fixturePath)
		require.Empty(t, out.text, "%s carrier in %s must omit reasoning text t", scheme, fixturePath)
		require.Positive(t, out.providerID, "account-bound %s carrier in %s requires positive p", scheme, fixturePath)

	case ir.SchemeGemini:
		require.NotEmpty(t, out.tokenData, "gemini carrier in %s requires issuer token d", fixturePath)
		require.Empty(t, out.text, "gemini carrier in %s must omit reasoning text t", fixturePath)
		require.False(t, out.redacted, "gemini carrier in %s must not set r", fixturePath)
		require.Zero(t, out.providerID, "gemini carrier in %s must omit provider ID p", fixturePath)
	}

	return out
}

// mustSingleWireFixture queries corpus for a single wire fixture matching
// proto, kind, and scenario. Missing or duplicate fixtures fail t immediately
// before returning the resolved Fixture.
func mustSingleWireFixture(t *testing.T, corpus *Corpus, proto protocol.ProtocolID, kind FixtureKind, scenario string) Fixture {
	t.Helper()
	items, err := corpus.QueryFixtures(FixtureQuery{
		Source:   SourceWire,
		Protocol: proto,
		Kind:     kind,
		Scenario: scenario,
	})
	require.NoError(t, err)
	require.Len(t, items, 1)
	return items[0]
}

// validateBufferedWireResponse checks required envelope, content, finish, and
// usage fields on a non-streaming wire response JSON payload for proto.
// Duplicate JSON object keys and invalid UTF-8 sequences are rejected through
// parseFrameJSONObject to match strict response decoding invariants.
func validateBufferedWireResponse(proto protocol.ProtocolID, data []byte) error {
	obj, err := parseFrameJSONObject(data)
	if err != nil {
		return err
	}
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		return validateBufferedMessagesResponse(obj)
	case protocol.ProtocolOpenAIResponses:
		return validateBufferedResponsesResponse(obj)
	case protocol.ProtocolOpenAIChatCompletions:
		return validateBufferedChatResponse(obj)
	case protocol.ProtocolGeminiGenerateContent:
		return validateBufferedGeminiResponse(obj)
	default:
		return fmt.Errorf("unsupported response wire protocol %q", proto)
	}
}

// validateBufferedMessagesResponse checks non-streaming Anthropic Messages envelope fields.
func validateBufferedMessagesResponse(obj map[string]jsonNode) error {
	if id, _, _ := nodeStringField(obj, "id"); id == "" {
		return fmt.Errorf("messages response missing non-empty id")
	}
	if typ, _, _ := nodeStringField(obj, "type"); typ != "message" {
		return fmt.Errorf("messages response type = %q, want \"message\"", typ)
	}
	if role, _, _ := nodeStringField(obj, "role"); role != "assistant" {
		return fmt.Errorf("messages response role = %q, want \"assistant\"", role)
	}
	if model, _, _ := nodeStringField(obj, "model"); model == "" {
		return fmt.Errorf("messages response missing non-empty model")
	}
	if _, hasContent, okContent := nodeArrayField(obj, "content"); !hasContent || !okContent {
		return fmt.Errorf("messages response missing content array")
	}
	if sr, _, _ := nodeStringField(obj, "stop_reason"); sr == "" {
		return fmt.Errorf("messages response missing non-empty stop_reason")
	}
	usageObj, hasUsage, okUsage := nodeObjectField(obj, "usage")
	if !hasUsage || !okUsage {
		return fmt.Errorf("messages response missing usage object")
	}
	if inTok, hasIn, okIn := nodeIntField(usageObj, "input_tokens"); !hasIn || !okIn || inTok < 0 {
		return fmt.Errorf("messages response usage.input_tokens must be a non-negative integer")
	}
	if outTok, hasOut, okOut := nodeIntField(usageObj, "output_tokens"); !hasOut || !okOut || outTok < 0 {
		return fmt.Errorf("messages response usage.output_tokens must be a non-negative integer")
	}
	return nil
}

// validateBufferedResponsesResponse checks non-streaming OpenAI Responses envelope fields.
func validateBufferedResponsesResponse(obj map[string]jsonNode) error {
	var violations []Violation
	validateResponsesEnvelope(0, "response", map[string]jsonNode{
		"response": {kind: nodeObject, objVal: obj},
	}, true, func(idx int, event, rule, path, msg string) {
		violations = append(violations, Violation{
			Protocol:   protocol.ProtocolOpenAIResponses,
			Rule:       rule,
			FrameIndex: idx,
			Event:      event,
			Path:       path,
			Message:    msg,
		})
	})
	if len(violations) > 0 {
		return fmt.Errorf("responses envelope violation: %s", violations[0].String())
	}
	return nil
}

// validateBufferedChatResponse checks non-streaming OpenAI Chat Completions envelope fields.
func validateBufferedChatResponse(obj map[string]jsonNode) error {
	if id, _, _ := nodeStringField(obj, "id"); id == "" {
		return fmt.Errorf("chat response missing non-empty id")
	}
	if tag, _, _ := nodeStringField(obj, "object"); tag != "chat.completion" {
		return fmt.Errorf("chat response object = %q, want \"chat.completion\"", tag)
	}
	if created, hasC, okC := nodeIntField(obj, "created"); !hasC || !okC || created < 0 {
		return fmt.Errorf("chat response created must be a non-negative integer")
	}
	if model, _, _ := nodeStringField(obj, "model"); model == "" {
		return fmt.Errorf("chat response missing non-empty model")
	}
	choices, hasChoices, okChoices := nodeArrayField(obj, "choices")
	if !hasChoices || !okChoices || len(choices) == 0 || choices[0].kind != nodeObject {
		return fmt.Errorf("chat response requires non-empty choices array")
	}
	cObj := choices[0].objVal
	if _, hasMsg, okMsg := nodeObjectField(cObj, "message"); !hasMsg || !okMsg {
		return fmt.Errorf("chat response choices[0] missing message object")
	}
	if fr, _, _ := nodeStringField(cObj, "finish_reason"); !isValidChatFinishReason(fr) {
		return fmt.Errorf("chat response choices[0].finish_reason = %q is invalid", fr)
	}
	usageObj, hasUsage, okUsage := nodeObjectField(obj, "usage")
	if !hasUsage || !okUsage {
		return fmt.Errorf("chat response missing usage object")
	}
	for _, field := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if v, has, ok := nodeIntField(usageObj, field); !has || !ok || v < 0 {
			return fmt.Errorf("chat response usage.%s must be a non-negative integer", field)
		}
	}
	return nil
}

// validateBufferedGeminiResponse checks non-streaming Gemini GenerateContent envelope fields.
func validateBufferedGeminiResponse(obj map[string]jsonNode) error {
	cands, hasCands, okCands := nodeArrayField(obj, "candidates")
	if !hasCands || !okCands || len(cands) == 0 || cands[0].kind != nodeObject {
		return fmt.Errorf("gemini response requires non-empty candidates array")
	}
	candObj := cands[0].objVal
	if fr, _, _ := nodeStringField(candObj, "finishReason"); !isValidGeminiFinishReason(fr) {
		return fmt.Errorf("gemini response candidates[0].finishReason = %q is invalid", fr)
	}
	if contentObj, hasCnt, okCnt := nodeObjectField(candObj, "content"); hasCnt {
		if !okCnt {
			return fmt.Errorf("gemini response candidates[0].content must be an object")
		}
		if role, hasR, okR := nodeStringField(contentObj, "role"); hasR && (!okR || role != "model") {
			return fmt.Errorf("gemini response content.role = %q, want \"model\"", role)
		}
		parts, hasP, okP := nodeArrayField(contentObj, "parts")
		if hasP && !okP {
			return fmt.Errorf("gemini response content.parts must be an array")
		}
		var partViolations []Violation
		for idx, pNode := range parts {
			validateGeminiResponsePart(0, "", idx, pNode, func(fi int, ev, rule, path, msg string) {
				partViolations = append(partViolations, Violation{
					Protocol:   protocol.ProtocolGeminiGenerateContent,
					Rule:       rule,
					FrameIndex: fi,
					Event:      ev,
					Path:       path,
					Message:    msg,
				})
			})
		}
		if len(partViolations) > 0 {
			return fmt.Errorf("gemini response part violation: %s", partViolations[0].String())
		}
	}
	if _, hasUsage, okUsage := nodeObjectField(obj, "usageMetadata"); !hasUsage || !okUsage {
		return fmt.Errorf("gemini response missing usageMetadata object")
	}
	return nil
}
