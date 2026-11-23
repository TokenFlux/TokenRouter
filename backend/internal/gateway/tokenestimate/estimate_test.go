package tokenestimate

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// TestEstimateOpenAIInputTokens_RequestSamples covers plain message input,
// instructions with a tool schema, and parts with tool output. Their exact
// local totals protect framing and text-counting choices.
func TestEstimateOpenAIInputTokens_RequestSamples(t *testing.T) {
	cases := []struct {
		name string  // descriptive request case label
		req  Request // supplied local estimation request
		want int     // expected input token estimate
	}{
		{
			name: "simple text input",
			req: Request{
				Model: "gpt-5",
				Input: json.RawMessage(`[{"role":"user","content":"hello world"}]`),
			},
			want: 6,
		},
		{
			name: "instructions plus tool schema",
			req: Request{
				Model:        "gpt-5",
				Instructions: "You are helpful.",
				Input:        json.RawMessage(`[{"role":"user","content":"lookup weather in shanghai"}]`),
				Tools: []protocolopenai.ResponsesTool{
					{
						Type:        "function",
						Name:        "lookup_weather",
						Description: "Look up current weather",
						Parameters:  json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
					},
				},
			},
			want: 50,
		},
		{
			name: "input parts and tool output",
			req: Request{
				Model: "gpt-4.1",
				Input: json.RawMessage(`[
					{"role":"user","content":[{"type":"input_text","text":"first line"},{"type":"input_text","text":"second line"}]},
					{"type":"function_call_output","call_id":"call_123","output":"{\"ok\":true}"}
				]`),
			},
			want: 24,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Responses(tt.req)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestEstimateGrokCountTokens_AnthropicRequests exercises text, system blocks,
// tools, and an empty Anthropic conversation for Grok. Accepted converted
// requests must receive a positive local input estimate.
func TestEstimateGrokCountTokens_AnthropicRequests(t *testing.T) {
	cases := []struct {
		name string // descriptive request case label
		body string // Anthropic JSON request bytes
	}{
		{
			name: "simple message",
			body: `{"model":"grok-4","messages":[{"role":"user","content":"hello world"}]}`,
		},
		{
			name: "system blocks and tools",
			body: `{
				"model":"grok-4",
				"system":[{"type":"text","text":"You are helpful."}],
				"messages":[{"role":"user","content":[{"type":"text","text":"look up the weather"}]}],
				"tools":[{"name":"lookup_weather","description":"Look up weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}],
				"tool_choice":{"type":"auto"}
			}`,
		},
		{
			name: "empty conversation uses positive minimum",
			body: `{"model":"grok-4","messages":[]}`,
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Anthropic([]byte(tt.body))
			require.NoError(t, err)
			require.Positive(t, got)
		})
	}
}

// TestEstimateGrokCountTokens_RejectsInvalidRequests supplies malformed JSON,
// a missing model, and unsupported message content. Each input must return an
// estimation error instead of an accepted token count.
func TestEstimateGrokCountTokens_RejectsInvalidRequests(t *testing.T) {
	for _, body := range []string{
		`{`,
		`{"messages":[{"role":"user","content":"hello"}]}`,
		`{"model":"grok-4","messages":[{"role":"user","content":{"unexpected":true}}]}`,
	} {
		_, err := Anthropic([]byte(body))
		require.Error(t, err, "body=%s", body)
	}
}

// TestOpenAIInputTokensEncodingForModel checks recent GPT names and older
// GPT-4 or GPT-3.5 prefixes. Each name must select the expected local
// tokenizer encoding.
func TestOpenAIInputTokensEncodingForModel(t *testing.T) {
	cases := []struct {
		model string // supplied tokenizer model name
		want  string // expected tokenizer encoding label
	}{
		{model: "gpt-5", want: "o200k_base"},
		{model: "gpt-5.3-codex", want: "o200k_base"},
		{model: "gpt-4o-mini", want: "o200k_base"},
		{model: "gpt-4.1", want: "o200k_base"},
		{model: "gpt-4-turbo", want: "cl100k_base"},
		{model: "gpt-3.5-turbo", want: "cl100k_base"},
	}

	for _, tt := range cases {
		t.Run(tt.model, func(t *testing.T) {
			require.Equal(t, tt.want, string(EncodingForModel(tt.model)))
		})
	}
}

// TestCountingPayloadAndResponsesBytes_LosslessProjectionAndExactParity supplies
// modeled Responses inputs alongside custom Lark grammars, 64-bit integer
// bounds, invalid UTF-8 string bytes, and duplicate JSON object keys.
// ProjectCountingPayload, MarshalCountingPayload, and ResponsesBytes must match
// legacy Responses counts on modeled shapes while preserving raw schemas,
// replacing invalid UTF-8 with U+FFFD during serialization, and rejecting
// duplicate keys.
func TestCountingPayloadAndResponsesBytes_LosslessProjectionAndExactParity(t *testing.T) {
	rawSamples := []struct {
		name string // test scenario label
		body string // raw Responses JSON payload
		want int    // expected local token estimate
	}{
		{
			name: "simple_message_array",
			body: `{"model":"gpt-5","store":false,"nonce":9007199254740993,"input":[{"role":"user","content":"hello world"}]}`,
			want: 6,
		},
		{
			name: "instructions_plus_tool_schema",
			body: `{"model":"gpt-5","instructions":"You are helpful.","input":[{"role":"user","content":"lookup weather in shanghai"}],"tools":[{"type":"function","name":"lookup_weather","description":"Look up current weather","parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}]}`,
			want: 50,
		},
		{
			name: "parts_image_data_header_and_structured_output",
			body: `{"model":"gpt-4.1","input":[{"role":"user","content":[{"type":"input_text","text":"first line"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg=="}]},{"type":"function_call_output","call_id":"call_123","output":[{"type":"input_text","text":"ok"}]}]}`,
			want: 34,
		},
	}

	for _, tc := range rawSamples {
		t.Run(tc.name, func(t *testing.T) {
			gotIR, err := ResponsesBytes([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, tc.want, gotIR)

			var legacyReq Request
			require.NoError(t, json.Unmarshal([]byte(tc.body), &legacyReq))
			gotLegacy, err := Responses(legacyReq)
			require.NoError(t, err)
			require.Equal(t, gotLegacy, gotIR)
		})
	}

	t.Run("projects_five_fields_and_preserves_custom_tool_and_uint64_bounds", func(t *testing.T) {
		raw := []byte(`{"model":"gpt-5.4","store":false,"max_output_tokens":512,"instructions":"Use patch.","input":"edit file","tools":[{"type":"custom","name":"apply_patch","format":{"type":"grammar","syntax":"lark","definition":"start: \"ok\""}},{"type":"function","name":"query","parameters":{"type":"object","properties":{"id":{"type":"integer","minimum":9007199254740993}}}}],"tool_choice":{"type":"custom","name":"apply_patch"}}`)
		projected, err := ProjectCountingPayload(raw)
		require.NoError(t, err)
		require.False(t, projected.IsZero())

		marshaled, err := MarshalCountingPayload(projected)
		require.NoError(t, err)
		text := string(marshaled)
		require.True(t, strings.HasPrefix(text, `{"model":"gpt-5.4","instructions":"Use patch.","input":"edit file","tools":[`))
		require.Contains(t, text, `"minimum":9007199254740993`, text)
		require.Contains(t, text, `"syntax":"lark"`, text)
		require.NotContains(t, text, `"store"`)
		require.NotContains(t, text, `"max_output_tokens"`)

		cnt, err := EstimateCountingPayload(projected)
		require.NoError(t, err)
		require.Positive(t, cnt)
	})

	t.Run("tolerates_invalid_utf8_and_rejects_duplicate_keys", func(t *testing.T) {
		invalidUTF8 := append([]byte(`{"model":"gpt-5","input":"prefix `), 0xff, '"', '}')
		cnt, err := ResponsesBytes(invalidUTF8)
		require.NoError(t, err)
		require.Positive(t, cnt)

		projSimple, err := ProjectCountingPayload(invalidUTF8)
		require.NoError(t, err)
		marshaledSimple, err := MarshalCountingPayload(projSimple)
		require.NoError(t, err)
		require.True(t, utf8.Valid(marshaledSimple))
		require.Contains(t, string(marshaledSimple), "prefix \ufffd")

		fullInvalid := slices.Concat(
			[]byte(`{"model":"gpt-5","instructions":"inst `),
			[]byte{0xff},
			[]byte(`","input":[{"role":"user","content":"msg `),
			[]byte{0xfe},
			[]byte(`"}],"tools":[{"type":"function","name":"fn","description":"desc `),
			[]byte{0xff},
			[]byte(`","parameters":{"type":"object"}}],"tool_choice":{"type":"function","name":"fn","note":"`),
			[]byte{0xff},
			[]byte(`"}}`),
		)

		projFull, err := ProjectCountingPayload(fullInvalid)
		require.NoError(t, err)
		marshaledFull, err := MarshalCountingPayload(projFull)
		require.NoError(t, err)
		require.True(t, utf8.Valid(marshaledFull))
		require.Equal(t, 4, strings.Count(string(marshaledFull), "\ufffd"))
		cntFull, err := EstimateCountingPayload(projFull)
		require.NoError(t, err)
		require.Positive(t, cntFull)

		_, err = ProjectCountingPayload([]byte(`{"model":"gpt-5","model":"gpt-4o","input":"hi"}`))
		require.Error(t, err)
		_, err = AnthropicIR([]byte(`{"model":"claude-sonnet-4-5","model":"claude-opus-4-1","messages":[{"role":"user","content":"hi"}]}`))
		require.Error(t, err)
	})
}

// TestAnthropicIRAndResponsesBytes_CorpusDifferential compares legacy Anthropic
// and Responses estimators against AnthropicIR and ResponsesBytes across every
// wire and recorded client request fixture in DefaultCorpus. Every fixture must
// match its projected EstimateCountingPayload value and reconcile against legacy
// counts with zero unexplained differences outside Section 6.2.4 categories.
func TestAnthropicIRAndResponsesBytes_CorpusDifferential(t *testing.T) {
	corpus := testkit.DefaultCorpus()

	t.Run("openai_responses_wire_and_client_corpus", func(t *testing.T) {
		var allFixtures []testkit.Fixture
		for _, src := range []testkit.FixtureSource{testkit.SourceWire, testkit.SourceCorpusClient} {
			matched, err := corpus.QueryFixtures(testkit.FixtureQuery{
				Source:   src,
				Protocol: protocol.ProtocolOpenAIResponses,
				Kind:     testkit.FixtureRequest,
			})
			require.NoError(t, err)
			allFixtures = append(allFixtures, matched...)
		}
		require.NotEmpty(t, allFixtures)

		for _, f := range allFixtures {
			t.Run(f.Path, func(t *testing.T) {
				gotIR, err := ResponsesBytes(f.Data)
				require.NoError(t, err)
				require.GreaterOrEqual(t, gotIR, 0)

				compactedInput, err := compactCountingRawValue(f.Data)
				require.NoError(t, err)
				gotIRCompacted, err := ResponsesBytes(compactedInput)
				require.NoError(t, err)
				require.Equal(t, gotIRCompacted, gotIR, "ResponsesBytes must be invariant to insignificant JSON whitespace on %s", f.Path)

				irPayload, err := ProjectCountingPayload(compactedInput)
				require.NoError(t, err)
				var legacyReq Request
				require.NoError(t, json.Unmarshal(compactedInput, &legacyReq))
				gotLegacy, err := Responses(legacyReq)
				require.NoError(t, err)

				// Non-tool counting fields {model, instructions, input, tool_choice}
				// must produce identical token estimates on every Responses fixture.
				irNoTools, err := EstimateCountingPayload(CountingPayload{
					Model:        irPayload.Model,
					Instructions: irPayload.Instructions,
					Input:        irPayload.Input,
					ToolChoice:   irPayload.ToolChoice,
				})
				require.NoError(t, err)
				legNoTools, err := Responses(Request{
					Model:        legacyReq.Model,
					Instructions: legacyReq.Instructions,
					Input:        legacyReq.Input,
					ToolChoice:   legacyReq.ToolChoice,
				})
				require.NoError(t, err)
				require.Equal(t, legNoTools, irNoTools, "four-field Responses estimate mismatch on %s", f.Path)

				// Lossless raw tool projection retains custom tool grammars,
				// tool_search declarations, and unmodeled schema keywords dropped
				// by protocolopenai.ResponsesTool (D2), so gotIR >= gotLegacy when
				// tools exist and equals gotLegacy on toolless fixtures.
				if len(irPayload.Tools) == 0 {
					require.Equal(t, gotLegacy, gotIR, "toolless Responses count mismatch on %s", f.Path)
				} else {
					require.GreaterOrEqual(t, gotIR, gotLegacy, "ResponsesBytes dropped tool tokens relative to legacy on %s", f.Path)
				}
			})
		}
	})

	t.Run("anthropic_messages_wire_and_client_corpus", func(t *testing.T) {
		var allFixtures []testkit.Fixture
		for _, src := range []testkit.FixtureSource{testkit.SourceWire, testkit.SourceCorpusClient} {
			matched, err := corpus.QueryFixtures(testkit.FixtureQuery{
				Source:   src,
				Protocol: protocol.ProtocolAnthropicMessages,
				Kind:     testkit.FixtureRequest,
			})
			require.NoError(t, err)
			allFixtures = append(allFixtures, matched...)
		}
		require.NotEmpty(t, allFixtures)

		for _, f := range allFixtures {
			t.Run(f.Path, func(t *testing.T) {
				gotIR, irErr := AnthropicIR(f.Data)
				require.NoError(t, irErr, "AnthropicIR failed on %s", f.Path)
				require.Positive(t, gotIR)

				irPayload := buildAnthropicIRCountingPayloadForTest(t, f.Data)
				wantFromPayload, pErr := EstimateCountingPayload(irPayload)
				require.NoError(t, pErr)
				if wantFromPayload < openAIInputTokensFallbackMinimum {
					wantFromPayload = openAIInputTokensFallbackMinimum
				}
				require.Equal(t, wantFromPayload, gotIR, "AnthropicIR diverged from EstimateCountingPayload on %s", f.Path)

				gotLegacy, legErr := Anthropic(f.Data)
				require.NoError(t, legErr, "legacy Anthropic failed on %s", f.Path)
				require.Positive(t, gotLegacy)

				reconcileAnthropicEstimateFixture(t, f, irPayload, gotLegacy, gotIR)
			})
		}
	})

	t.Run("anthropic_ir_unpacks_openai_carrier_and_strips_foreign_carriers", func(t *testing.T) {
		oaCarrier, err := ir.FormatCarrier(ir.Carrier{
			Scheme: ir.SchemeOpenAI,
			Data:   "gAAAA_tokenestimate_unpacked_ciphertext",
		})
		require.NoError(t, err)
		anthCarrier, err := ir.FormatCarrier(ir.Carrier{
			Scheme: ir.SchemeAnthropic,
			Data:   "EqQBForeignAnthropicSig",
			Text:   "Foreign Anthropic thought dropped for OpenAI counting.",
		})
		require.NoError(t, err)

		withOpenAI := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"` + oaCarrier + `"},{"type":"text","text":"a"}]},{"role":"user","content":"next"}]}`)
		withForeign := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"q"},{"role":"assistant","content":[{"type":"thinking","thinking":"stub","signature":"` + anthCarrier + `"},{"type":"text","text":"a"}]},{"role":"user","content":"next"}]}`)

		cntOpenAI, err := AnthropicIR(withOpenAI)
		require.NoError(t, err)
		cntForeign, err := AnthropicIR(withForeign)
		require.NoError(t, err)
		// Same-scheme OpenAI carrier retains reasoning item overhead, whereas foreign Anthropic carrier is stripped.
		require.Greater(t, cntOpenAI, cntForeign)
	})
}

// buildAnthropicIRCountingPayloadForTest converts body using AnthropicIR's
// counting dialect and returns the projected CountingPayload with Model set to
// the original client model string. Any conversion or projection failure aborts
// t immediately so callers receive a validated CountingPayload.
func buildAnthropicIRCountingPayloadForTest(t *testing.T, body []byte) CountingPayload {
	t.Helper()
	ex, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   protocol.ProtocolAnthropicMessages,
			Upstream: protocol.ProtocolOpenAIResponses,
			Dialect: convert.Dialect{
				Name:             "openai",
				Tools:            convert.ToolSupportFunction | convert.ToolSupportHostedWebSearch,
				ToolNameMaxBytes: defaultCountingToolNameMaxBytes,
				ReplayScheme:     ir.SchemeOpenAI,
			},
		},
	})
	require.NoError(t, err)
	convBytes, err := ex.UpstreamRequest()
	require.NoError(t, err)
	payload, err := ProjectCountingPayload(convBytes)
	require.NoError(t, err)
	payload.Model = ex.Info().Model
	return payload
}

// buildLegacyAnthropicCountingPayloadForTest converts body through legacy
// bridge.AnthropicToResponses and projects a CountingPayload from the marshaled
// Request. Decode, bridge conversion, or projection failures abort t
// immediately before returning.
func buildLegacyAnthropicCountingPayloadForTest(t *testing.T, body []byte) CountingPayload {
	t.Helper()
	var anthropicReq protocolanthropic.AnthropicRequest
	require.NoError(t, json.Unmarshal(body, &anthropicReq))
	responsesReq, err := bridge.AnthropicToResponses(&anthropicReq, bridge.RequestOptions{SupportsMaxEffort: true})
	require.NoError(t, err)
	raw, err := wirejson.Marshal(Request{
		Model:        anthropicReq.Model,
		Instructions: responsesReq.Instructions,
		Input:        responsesReq.Input,
		Tools:        responsesReq.Tools,
		ToolChoice:   responsesReq.ToolChoice,
	})
	require.NoError(t, err)
	payload, err := ProjectCountingPayload(raw)
	require.NoError(t, err)
	return payload
}

// reconcileAnthropicEstimateFixture reconciles gotLegacy and gotIR for every
// Anthropic Messages fixture in DefaultCorpus against Section 6.2.4 categories
// (D1, D2, D3, D4, D5, D7, D8) and canonical JSON key ordering. Any unmatched
// JSON difference or unexplained count delta fails t immediately.
func reconcileAnthropicEstimateFixture(
	t *testing.T,
	f testkit.Fixture,
	irPayload CountingPayload,
	gotLegacy int,
	gotIR int,
) {
	t.Helper()
	legPayload := buildLegacyAnthropicCountingPayloadForTest(t, f.Data)
	legNorm := normalizeCountingPayloadForDiff(t, legPayload)
	irNorm := normalizeCountingPayloadForDiff(t, irPayload)

	diffs, err := testkit.JSONDiff(legNorm, irNorm, testkit.WithAllowInvalidUTF8(true))
	require.NoError(t, err)

	switch f.Scenario {
	case "text_basic", "text_unicode_split", "stop_sequence", "max_tokens",
		"structured_output", "refusal", "empty_response", "stream_truncated",
		"stream_error_event", "upstream_sse_quirks", "system_roles", "usage_cache":
		require.Empty(t, diffs, "unexpected counting JSON diff on %s:\n%s", f.Path, testkit.FormatJSONDiff(diffs))
		require.Equal(t, gotLegacy, gotIR, "unexpected AnthropicIR token delta on %s", f.Path)

	case "document_input":
		// D2: AnthropicIR retains the base64 PDF input_file block dropped by legacy AnthropicToResponses.
		require.NotEmpty(t, diffs)
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input[0].content")
		})
		require.Greater(t, gotIR, gotLegacy)

	case "image_input":
		// D2: AnthropicIR preserves remote HTTPS image URLs inside input_image parts dropped by legacy.
		require.NotEmpty(t, diffs)
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input[")
		})
		require.Greater(t, gotIR, gotLegacy)

	case "tool_result_error":
		// D2: AnthropicIR wraps is_error=true tool results in {"error":...,"is_error":true}.
		require.NotEmpty(t, diffs)
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input[2].output") || isDeterministicResponsesCallItemIDDiff(it)
		})
		require.Greater(t, gotIR, gotLegacy)

	case "tool_result_image":
		// D1: AnthropicIR keeps image output inside function_call_output.output instead of splitting a trailing user message.
		require.NotEmpty(t, diffs)
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input")
		})

	case "legacy_history", "reasoning_summary", "reasoning_tool_replay",
		"reasoning_carrier_native", "reasoning_carrier_roundtrip", "reasoning_token_foreign":
		// D3 (RSP-REASONING-FOLLOWER) and D7 (trc1 carrier selection and bare-signature drop) operate strictly on $.input.
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input")
		})
		if f.Scenario == "legacy_history" || f.Scenario == "reasoning_token_foreign" || f.Scenario == "reasoning_tool_replay" {
			require.LessOrEqual(t, gotIR, gotLegacy)
		}

	case "tool_ids_missing":
		// D4: Deterministic content-derived call_id and item id synthesis on missing tool IDs.
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input")
		})

	default:
		// Remaining wire tool scenarios (tool_single, tool_parallel, tool_parallel_interleaved,
		// tool_args_empty, tool_args_fragmented, tools_hosted_search) and all recorded
		// Claude Code and pi_messages client corpus fixtures must have zero unexplained
		// semantic JSON differences outside D4 item IDs or D8 tool-name sanitization.
		assertAllCountingDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return isDeterministicResponsesCallItemIDDiff(it) || isToolSchemaOrSanitizedNameDiff(it)
		})
		if len(diffs) == 0 {
			// When normalized counting payloads are semantically identical, any
			// BPE count difference can come only from deterministic JSON key
			// ordering inside serialized tool schemas; canonicalizing key order
			// on both payloads must produce the exact same token count.
			canonLeg := canonicalizeCountingPayloadTools(t, legPayload)
			canonIR := canonicalizeCountingPayloadTools(t, irPayload)
			cntLegCanon, err := EstimateCountingPayload(canonLeg)
			require.NoError(t, err)
			cntIRCanon, err := EstimateCountingPayload(canonIR)
			require.NoError(t, err)
			require.Equal(t, max(cntLegCanon, 1), max(cntIRCanon, 1),
				"canonicalized counting payload estimate mismatch on %s (raw leg=%d, raw ir=%d)", f.Path, gotLegacy, gotIR)
		}
	}
}

// normalizeCountingPayloadForDiff serializes p and expands Responses message
// string shorthand alongside function_call.arguments JSON whitespace. The
// returned deterministic JSON bytes let JSONDiff isolate semantic conversion
// differences from wire shorthand aliases.
func normalizeCountingPayloadForDiff(t *testing.T, p CountingPayload) []byte {
	t.Helper()
	raw, err := MarshalCountingPayload(p)
	require.NoError(t, err)

	var root map[string]jsontext.Value
	require.NoError(t, jsonv2.Unmarshal(raw, &root, jsontext.AllowInvalidUTF8(true)))
	if rawInput, ok := root["input"]; ok {
		var items []map[string]jsontext.Value
		if jsonv2.Unmarshal(rawInput, &items, jsontext.AllowInvalidUTF8(true)) == nil {
			for i := range items {
				normalizeCountingInputItemAliasForTest(items[i])
			}
			enc, mErr := jsonv2.Marshal(items, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
			require.NoError(t, mErr)
			root["input"] = enc
		}
	}
	out, err := jsonv2.Marshal(root, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, err)
	return out
}

// normalizeCountingInputItemAliasForTest mutates item in place by expanding
// plain-string message content into typed text part arrays and canonicalizing
// JSON whitespace inside function_call.arguments. Non-message and non-JSON
// argument strings remain untouched.
func normalizeCountingInputItemAliasForTest(item map[string]jsontext.Value) {
	var typ, role string
	if rawT, ok := item["type"]; ok {
		_ = jsonv2.Unmarshal(rawT, &typ, jsontext.AllowInvalidUTF8(true))
	}
	if rawR, ok := item["role"]; ok {
		_ = jsonv2.Unmarshal(rawR, &role, jsontext.AllowInvalidUTF8(true))
	}
	if typ == "" && role != "" {
		item["type"] = jsontext.Value(`"message"`)
		typ = "message"
	}
	if typ == "message" {
		if rawCnt, ok := item["content"]; ok {
			var s string
			if jsonv2.Unmarshal(rawCnt, &s, jsontext.AllowInvalidUTF8(true)) == nil {
				partType := "input_text"
				if role == "assistant" {
					partType = "output_text"
				}
				if enc, err := jsonv2.Marshal([]map[string]string{{"type": partType, "text": s}}, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
					item["content"] = enc
				}
			}
		}
	}
	if typ == "function_call" {
		if rawArgs, ok := item["arguments"]; ok {
			var argStr string
			if jsonv2.Unmarshal(rawArgs, &argStr, jsontext.AllowInvalidUTF8(true)) == nil {
				if canon, err := testkit.CanonicalJSON([]byte(argStr)); err == nil {
					if reEnc, mErr := jsonv2.Marshal(string(canon), jsontext.AllowInvalidUTF8(true)); mErr == nil {
						item["arguments"] = reEnc
					}
				}
			}
		}
	}
}

// canonicalizeCountingPayloadTools returns an independent CountingPayload copy
// with Tools and ToolChoice canonicalized via testkit.CanonicalJSON and Input
// message shorthand expanded. Comparing EstimateCountingPayload on the returned
// copies isolates semantic differences from struct versus sorted JSON key order.
func canonicalizeCountingPayloadTools(t *testing.T, p CountingPayload) CountingPayload {
	t.Helper()
	normBytes := normalizeCountingPayloadForDiff(t, p)
	proj, err := ProjectCountingPayload(normBytes)
	require.NoError(t, err)
	for i, tool := range proj.Tools {
		canon, cErr := testkit.CanonicalJSON(tool)
		require.NoError(t, cErr)
		proj.Tools[i] = canon
	}
	if len(proj.ToolChoice) > 0 {
		canon, cErr := testkit.CanonicalJSON(proj.ToolChoice)
		require.NoError(t, cErr)
		proj.ToolChoice = canon
	}
	return proj
}

// isDeterministicResponsesCallItemIDDiff reports whether it is a D4 item id
// difference on a converted Responses function_call item.
func isDeterministicResponsesCallItemIDDiff(it testkit.JSONDiffItem) bool {
	return strings.HasPrefix(it.Path, "$.input[") && strings.HasSuffix(it.Path, "].id")
}

// isToolSchemaOrSanitizedNameDiff reports whether it is a D2 preserved JSON
// Schema keyword inside $.tools or a D8 sanitized tool name difference.
func isToolSchemaOrSanitizedNameDiff(it testkit.JSONDiffItem) bool {
	if strings.HasPrefix(it.Path, "$.tools[") {
		return true
	}
	return strings.HasPrefix(it.Path, "$.input[") && strings.HasSuffix(it.Path, "].name")
}

// assertAllCountingDiffsMatch verifies that every JSONDiffItem in diffs
// satisfies allow for the supplied fixturePath. Any unmatched item fails t
// immediately with the formatted JSON path diff output.
func assertAllCountingDiffsMatch(t *testing.T, fixturePath string, diffs []testkit.JSONDiffItem, allow func(testkit.JSONDiffItem) bool) {
	t.Helper()
	var unexplained []testkit.JSONDiffItem
	for _, it := range diffs {
		if !allow(it) {
			unexplained = append(unexplained, it)
		}
	}
	require.Empty(t, unexplained, "unexplained counting diff on %s:\n%s", fixturePath, testkit.FormatJSONDiff(unexplained))
}
