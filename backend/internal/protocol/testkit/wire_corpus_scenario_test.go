package testkit

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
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
	// testdata/wire/ iterated by Batch 0.5a coverage and replay checks.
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
)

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
				require.Empty(t, violations, "strict request violations: %v", violations)

			case FixtureStream:
				frames, frameErr := fix.Frames()
				require.NoError(t, frameErr)
				require.NotEmpty(t, frames, "stream fixture must emit at least one SSE frame")
				violations := ValidateStreamGrammar(fix.Protocol, frames, GrammarOptions{})
				require.Empty(t, violations, "stream grammar violations: %v", violations)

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
