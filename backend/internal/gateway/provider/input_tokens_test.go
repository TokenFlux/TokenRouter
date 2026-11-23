package provider

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestPrepareAnthropicInputTokensIR_FiveFieldProjectionAndCarrierUnpacking
// supplies an Anthropic Messages count_tokens payload carrying untrimmed model
// whitespace, billing headers, 64-bit integer schema bounds, and mixed
// continuity envelopes. Preparation must preserve ingress model identity,
// project only the five official /v1/responses/input_tokens fields, unpack
// matching trc1:openai: carriers, and strip foreign, cross-account, and bare
// legacy signatures.
func TestPrepareAnthropicInputTokensIR_FiveFieldProjectionAndCarrierUnpacking(t *testing.T) {
	sameAcctCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAA_prep_acct_77",
		ProviderID: 77,
	})
	require.NoError(t, err)
	redactedCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAA_prep_redacted_77",
		Redacted:   true,
		ProviderID: 77,
	})
	require.NoError(t, err)
	crossAcctCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAA_prep_acct_88",
		ProviderID: 88,
	})
	require.NoError(t, err)
	foreignCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeAnthropic,
		Data:   "EqQBForeignClaudeSig",
		Text:   "Foreign Anthropic thought.",
	})
	require.NoError(t, err)

	body := []byte(`{
		"model":"  claude-sonnet-4-5  ",
		"max_tokens":2048,
		"stream":true,
		"temperature":0.4,
		"speed":"fast",
		"system":[
			{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.330"},
			{"type":"text","text":"Count tokens carefully."}
		],
		"messages":[
			{"role":"user","content":"keep literal trc1:openai:demo"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"","signature":"` + sameAcctCarrier + `"},
				{"type":"redacted_thinking","data":"` + redactedCarrier + `"},
				{"type":"thinking","thinking":"","signature":"` + crossAcctCarrier + `"},
				{"type":"thinking","thinking":"stub","signature":"` + foreignCarrier + `"},
				{"type":"thinking","thinking":"legacy","signature":"bare_legacy_sig"},
				{"type":"text","text":"prior answer"}
			]},
			{"role":"user","content":"follow up"}
		],
		"tools":[{"name":"lookup","description":"Find entry","input_schema":{"type":"object","properties":{"id":{"type":"integer","minimum":9007199254740993}}}}],
		"tool_choice":{"type":"tool","name":"lookup"}
	}`)

	prov := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           77,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
			Credentials:  map[string]any{"api_key": "sk-test"},
		},
	}

	prepared, err := PrepareAnthropicInputTokensIR(body, prov, "gpt-5.4")
	require.NoError(t, err)
	require.Equal(t, "  claude-sonnet-4-5  ", prepared.OriginalModel)
	require.Equal(t, "  claude-sonnet-4-5  ", prepared.NormalizedModel)
	require.Equal(t, "gpt-5.4", prepared.BillingModel)
	require.Equal(t, "gpt-5.4", prepared.UpstreamModel)
	require.Equal(t, "gpt-5.4", prepared.Payload.Model)
	require.Equal(t, "gpt-5.4", prepared.Request.Model)

	marshaled, err := prepared.MarshalBody()
	require.NoError(t, err)
	assertOnlyCountingTopLevelFields(t, marshaled)
	require.Contains(t, string(marshaled), `"minimum":9007199254740993`)
	require.Contains(t, string(marshaled), `keep literal trc1:openai:demo`)
	require.NotContains(t, string(marshaled), "x-anthropic-billing-header:")
	require.NotContains(t, string(marshaled), "gAAAA_prep_acct_88")
	require.NotContains(t, string(marshaled), "EqQBForeignClaudeSig")
	require.NotContains(t, string(marshaled), "bare_legacy_sig")
	require.Equal(t, "developer", gjson.GetBytes(marshaled, "input.0.role").String())
	require.Equal(t, "user", gjson.GetBytes(marshaled, "input.1.role").String())
	require.Equal(t, "gAAAA_prep_acct_77", gjson.GetBytes(marshaled, "input.2.encrypted_content").String())
	require.Equal(t, "gAAAA_prep_redacted_77", gjson.GetBytes(marshaled, "input.3.encrypted_content").String())
	require.Equal(t, "message", gjson.GetBytes(marshaled, "input.4.type").String())
	require.Equal(t, "function", gjson.GetBytes(marshaled, "tool_choice.type").String())
	require.Equal(t, "lookup", gjson.GetBytes(marshaled, "tool_choice.name").String())

	localEst, err := prepared.EstimateLocal()
	require.NoError(t, err)
	require.Positive(t, localEst)
}

// TestPrepareNativeInputTokensIRAndEstimateLocally exercises native Responses
// counting preparation across store=false continuity carriers, invalid UTF-8
// string bytes, blank-model and duplicate-key errors, and custom base URLs.
// Prepared bodies must unpack same-account carriers, strip cross-account
// envelopes, serialize invalid UTF-8 bytes as U+FFFD without dropping Request
// tools, and select local estimation for non-official hosts.
func TestPrepareNativeInputTokensIRAndEstimateLocally(t *testing.T) {
	acct7Carrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAA_native_prep_7",
		ProviderID: 7,
	})
	require.NoError(t, err)

	nativeBody := []byte(`{
		"model":"  gpt-5.4  ",
		"store":false,
		"max_output_tokens":512,
		"instructions":"Count concise.",
		"input":[
			{"type":"message","role":"user","content":"literal trc1:plain:demo"},
			{"type":"reasoning","id":"rs_synth","summary":[{"type":"summary_text","text":"summary"}],"encrypted_content":"` + acct7Carrier + `"},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
		],
		"tools":[{"type":"custom","name":"apply_patch","format":{"type":"grammar","syntax":"lark","definition":"start: \"x\""}}]
	}`)

	sameProv := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           7,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
		},
	}
	crossProv := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           8,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
		},
	}

	prepSame, err := PrepareNativeInputTokensIR(nativeBody, sameProv)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.4", prepSame.OriginalModel)
	sameBytes, err := prepSame.MarshalBody()
	require.NoError(t, err)
	assertOnlyCountingTopLevelFields(t, sameBytes)
	require.Equal(t, "gAAAA_native_prep_7", gjson.GetBytes(sameBytes, "input.1.encrypted_content").String())
	require.Contains(t, string(sameBytes), `"syntax":"lark"`)

	prepCross, err := PrepareNativeInputTokensIR(nativeBody, crossProv)
	require.NoError(t, err)
	crossBytes, err := prepCross.MarshalBody()
	require.NoError(t, err)
	assertOnlyCountingTopLevelFields(t, crossBytes)
	require.Equal(t, "summary", gjson.GetBytes(crossBytes, "input.1.summary.0.text").String())
	require.False(t, gjson.GetBytes(crossBytes, "input.1.encrypted_content").Exists())
	require.False(t, gjson.GetBytes(crossBytes, "input.1.id").Exists())

	_, err = PrepareNativeInputTokensIR([]byte(`{"model":"   ","input":"hi"}`), sameProv)
	require.Error(t, err)
	_, err = PrepareNativeInputTokensIR([]byte(`{"model":"gpt-5","model":"gpt-4o","input":"hi"}`), sameProv)
	require.Error(t, err)

	// Invalid UTF-8 bytes inside input, instructions, tools, and tool_choice must
	// marshal cleanly as U+FFFD rather than failing json/v2 strict UTF-8 checks.
	minimalInvalidUTF8 := append([]byte(`{"model":"gpt-5","input":"prefix `), 0xff, '"', '}')
	prepMinUTF8, err := PrepareNativeInputTokensIR(minimalInvalidUTF8, sameProv)
	require.NoError(t, err)
	minUTF8Bytes, err := prepMinUTF8.MarshalBody()
	require.NoError(t, err)
	require.True(t, utf8.Valid(minUTF8Bytes))
	require.Contains(t, string(minUTF8Bytes), "prefix \ufffd")

	richInvalidUTF8 := slices.Concat(
		[]byte(`{"model":"gpt-5","instructions":"inst `),
		[]byte{0xff},
		[]byte(`","input":"body `),
		[]byte{0xfe},
		[]byte(`","tools":[{"type":"function","name":"lookup","description":"desc `),
		[]byte{0xff},
		[]byte(`","parameters":{"type":"object"}}],"tool_choice":"auto"}`),
	)

	prepRichUTF8, err := PrepareNativeInputTokensIR(richInvalidUTF8, sameProv)
	require.NoError(t, err)
	require.Len(t, prepRichUTF8.Request.Tools, 1)
	richUTF8Bytes, err := prepRichUTF8.MarshalBody()
	require.NoError(t, err)
	require.True(t, utf8.Valid(richUTF8Bytes))
	require.Equal(t, 3, strings.Count(string(richUTF8Bytes), "\ufffd"))
	estRichUTF8, err := prepRichUTF8.EstimateLocal()
	require.NoError(t, err)
	require.Positive(t, estRichUTF8)

	anthInvalidUTF8 := append([]byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"anth `), 0xff, '"', '}', ']', '}')
	prepAnthUTF8, err := PrepareAnthropicInputTokensIR(anthInvalidUTF8, sameProv, "gpt-5.4")
	require.NoError(t, err)
	anthUTF8Bytes, err := prepAnthUTF8.MarshalBody()
	require.NoError(t, err)
	require.True(t, utf8.Valid(anthUTF8Bytes))
	require.Contains(t, string(anthUTF8Bytes), "anth \ufffd")

	require.True(t, EstimateInputTokensLocally(nil))
	require.False(t, EstimateInputTokensLocally(&ExecutionProvider{
		Record: providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth},
	}))
	require.False(t, EstimateInputTokensLocally(&ExecutionProvider{
		Record: providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"base_url": "https://api.openai.com/v1"}},
	}))
	require.True(t, EstimateInputTokensLocally(&ExecutionProvider{
		Record: providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example/v1"}},
	}))
	require.True(t, EstimateInputTokensLocally(&ExecutionProvider{
		Record: providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"base_url": "://bad-url"}},
	}))
}

// TestPrepareInputTokensIR_CorpusAndWireDifferential compares legacy and IR
// counting preparation across every Anthropic Messages and OpenAI Responses
// request fixture in DefaultCorpus. All marshaled counting bodies must expose
// only the five counting fields, pass strict Responses request validation, and
// align with legacy outputs up to documented Section 6.2.4 D1/D2/D4/D7 rules.
func TestPrepareInputTokensIR_CorpusAndWireDifferential(t *testing.T) {
	corpus := testkit.DefaultCorpus()
	openAIProv := &ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           101,
			Platform:     capability.PlatformOpenAI,
			Type:         capability.ProviderTypeAPIKey,
			Credentials:  map[string]any{"api_key": "sk-diff"},
		},
	}

	t.Run("anthropic_messages_wire_and_client_corpus", func(t *testing.T) {
		var fixtures []testkit.Fixture
		for _, src := range []testkit.FixtureSource{testkit.SourceWire, testkit.SourceCorpusClient} {
			matched, err := corpus.QueryFixtures(testkit.FixtureQuery{
				Source:   src,
				Protocol: protocol.ProtocolAnthropicMessages,
				Kind:     testkit.FixtureRequest,
			})
			require.NoError(t, err)
			fixtures = append(fixtures, matched...)
		}
		require.NotEmpty(t, fixtures)

		for _, f := range fixtures {
			t.Run(f.Path, func(t *testing.T) {
				legPrep, legErr := PrepareAnthropicInputTokens(f.Data, openAIProv, "gpt-5.4")
				require.NoError(t, legErr)
				irPrep, irErr := PrepareAnthropicInputTokensIR(f.Data, openAIProv, "gpt-5.4")
				require.NoError(t, irErr)

				require.Equal(t, legPrep.OriginalModel, irPrep.OriginalModel)
				require.Equal(t, legPrep.NormalizedModel, irPrep.NormalizedModel)
				require.Equal(t, legPrep.BillingModel, irPrep.BillingModel)
				require.Equal(t, legPrep.UpstreamModel, irPrep.UpstreamModel)

				irBytes, err := irPrep.MarshalBody()
				require.NoError(t, err)
				assertOnlyCountingTopLevelFields(t, irBytes)

				violations := testkit.ValidateRequestRules(
					protocol.ProtocolOpenAIResponses,
					irBytes,
					testkit.RequestValidationOptions{},
				)
				require.Empty(t, violations, "IR input_tokens payload violated Responses rules on %s: %v", f.Path, violations)
				gjson.GetBytes(irBytes, "input").ForEach(func(_, item gjson.Result) bool {
					require.NotContains(t, item.Get("encrypted_content").String(), "trc1:", "trc1 carrier must not leak in encrypted_content on %s", f.Path)
					return true
				})

				legBytes, err := legPrep.MarshalBody()
				require.NoError(t, err)
				reconcileAnthropicPreparedCountingDiff(t, f, legBytes, irBytes)
			})
		}
	})

	t.Run("openai_responses_wire_and_client_corpus", func(t *testing.T) {
		var fixtures []testkit.Fixture
		for _, src := range []testkit.FixtureSource{testkit.SourceWire, testkit.SourceCorpusClient} {
			matched, err := corpus.QueryFixtures(testkit.FixtureQuery{
				Source:   src,
				Protocol: protocol.ProtocolOpenAIResponses,
				Kind:     testkit.FixtureRequest,
			})
			require.NoError(t, err)
			fixtures = append(fixtures, matched...)
		}
		require.NotEmpty(t, fixtures)

		for _, f := range fixtures {
			t.Run(f.Path, func(t *testing.T) {
				legPrep, legErr := PrepareNativeInputTokens(f.Data, openAIProv)
				require.NoError(t, legErr)
				irPrep, irErr := PrepareNativeInputTokensIR(f.Data, openAIProv)
				require.NoError(t, irErr)

				require.Equal(t, legPrep.OriginalModel, irPrep.OriginalModel)
				require.Equal(t, legPrep.BillingModel, irPrep.BillingModel)
				require.Equal(t, legPrep.UpstreamModel, irPrep.UpstreamModel)

				irBytes, err := irPrep.MarshalBody()
				require.NoError(t, err)
				assertOnlyCountingTopLevelFields(t, irBytes)

				legBytes, err := legPrep.MarshalBody()
				require.NoError(t, err)
				reconcileNativePreparedCountingDiff(t, f, legBytes, irBytes)
			})
		}
	})
}

// assertOnlyCountingTopLevelFields decodes body as a single JSON object and
// verifies that every top-level key belongs to {model, instructions, input,
// tools, tool_choice}. Unexpected sibling members or malformed JSON fail t
// immediately.
func assertOnlyCountingTopLevelFields(t *testing.T, body []byte) {
	t.Helper()
	allowed := []string{"model", "instructions", "input", "tools", "tool_choice"}
	var top map[string]jsontext.Value
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, json.UnmarshalDecode(dec, &top))
	for k := range top {
		require.True(t, slices.Contains(allowed, k), "unexpected field %q in projected counting payload %s", k, string(body))
	}
}

// reconcileAnthropicPreparedCountingDiff compares legacy and IR prepared
// Anthropic counting payloads across every wire and recorded client fixture.
// Every observed JSON difference must satisfy the fixture's Section 6.2.4
// category predicate, or t fails immediately.
func reconcileAnthropicPreparedCountingDiff(t *testing.T, f testkit.Fixture, legBytes, irBytes []byte) {
	t.Helper()
	legNorm := normalizeResponsesCountingWireAliasesForTest(t, legBytes)
	irNorm := normalizeResponsesCountingWireAliasesForTest(t, irBytes)

	diffs, err := testkit.JSONDiff(legNorm, irNorm, testkit.WithAllowInvalidUTF8(true))
	require.NoError(t, err)

	switch f.Scenario {
	case "text_basic", "text_unicode_split", "stop_sequence", "max_tokens",
		"structured_output", "refusal", "empty_response", "stream_truncated",
		"stream_error_event", "upstream_sse_quirks", "system_roles", "usage_cache":
		require.Empty(t, diffs, "unexpected JSON diff on %s:\n%s", f.Path, testkit.FormatJSONDiff(diffs))

	case "document_input":
		// D2: IR preserves PDF input_file block dropped by legacy AnthropicToResponses.
		require.Contains(t, string(irBytes), `"input_file"`)
		require.NotContains(t, string(legBytes), `"input_file"`)
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input[0].content")
		})

	case "image_input":
		// D2: IR preserves remote HTTPS image URLs and detail metadata dropped by legacy.
		require.NotEmpty(t, diffs)
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input[")
		})

	case "tool_result_error":
		// D2: IR preserves structured {"error":...,"is_error":true} tool output envelope.
		require.Contains(t, string(irBytes), `is_error`)
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input[2].output") || isPreparedFunctionCallItemIDDiff(it)
		})

	case "tool_result_image":
		// D1: IR keeps image attachments inside function_call_output.output instead of splitting a trailing user message.
		require.NotEmpty(t, diffs)
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input")
		})

	case "legacy_history", "reasoning_summary", "reasoning_tool_replay",
		"reasoning_carrier_native", "reasoning_carrier_roundtrip", "reasoning_token_foreign":
		// D3 (RSP-REASONING-FOLLOWER) and D7 (trc1 carrier selection and bare-signature drop) stay within $.input.
		if f.Scenario == "legacy_history" || f.Scenario == "reasoning_token_foreign" || f.Scenario == "reasoning_tool_replay" {
			require.NotContains(t, string(irBytes), `"encrypted_content"`)
		}
		if f.Scenario == "reasoning_carrier_native" || f.Scenario == "reasoning_carrier_roundtrip" {
			require.Contains(t, string(irBytes), `"encrypted_content"`)
		}
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input")
		})

	case "tool_ids_missing":
		// D4: Deterministic content-derived call_id and item id synthesis when tool IDs are absent.
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return strings.HasPrefix(it.Path, "$.input")
		})

	default:
		// Remaining wire tool scenarios and all recorded Claude Code / pi_messages
		// client fixtures must match identically apart from D4 item IDs, D2
		// preserved tool schema keywords, or D8 tool name sanitization.
		assertAllPreparedDiffsMatch(t, f.Path, diffs, func(it testkit.JSONDiffItem) bool {
			return isPreparedFunctionCallItemIDDiff(it) ||
				strings.HasPrefix(it.Path, "$.tools[") ||
				(strings.HasPrefix(it.Path, "$.input[") && strings.HasSuffix(it.Path, "].name"))
		})
	}
}

// reconcileNativePreparedCountingDiff checks four-field exact equality on all
// non-carrier native Responses fixtures and D10 carrier unpacking or stripping
// on trc1-bearing fixtures. It also verifies that IR preparation preserves
// original source tools losslessly while legacy diffs reflect only dropped
// subset fields.
func reconcileNativePreparedCountingDiff(t *testing.T, f testkit.Fixture, legBytes, irBytes []byte) {
	t.Helper()
	gjson.GetBytes(irBytes, "input").ForEach(func(_, item gjson.Result) bool {
		require.NotContains(t, item.Get("encrypted_content").String(), "trc1:", "trc1 carrier leaked in encrypted_content on %s", f.Path)
		return true
	})

	switch f.Scenario {
	case "reasoning_carrier_native", "reasoning_carrier_roundtrip", "reasoning_encrypted_only", "reasoning_token_foreign":
		// D10: PrepareNativeReplay unpacks matching ProviderID=101 trc1:openai:
		// carriers or strips cross-account and foreign trc1: items inside $.input,
		// while {model, instructions, tool_choice} remain identical.
		legThree := projectSelectedCountingMembersForTest(t, legBytes, "model", "instructions", "tool_choice")
		irThree := projectSelectedCountingMembersForTest(t, irBytes, "model", "instructions", "tool_choice")
		threeDiffs, err := testkit.JSONDiff(legThree, irThree, testkit.WithAllowInvalidUTF8(true))
		require.NoError(t, err)
		require.Empty(t, threeDiffs, "non-input native counting diff on %s:\n%s", f.Path, testkit.FormatJSONDiff(threeDiffs))

		if f.Scenario == "reasoning_carrier_native" {
			require.Contains(t, string(irBytes), "gAAAAABnNativeOpenAISameAcct01")
			require.Contains(t, string(irBytes), "trc1:openai:demo")
		} else {
			require.NotContains(t, string(irBytes), `"encrypted_content"`)
		}

	default:
		// Every non-carrier native Responses wire and client corpus fixture must
		// match legacy {model, instructions, input, tool_choice} with zero JSONDiff.
		legFour := projectSelectedCountingMembersForTest(t, legBytes, "model", "instructions", "input", "tool_choice")
		irFour := projectSelectedCountingMembersForTest(t, irBytes, "model", "instructions", "input", "tool_choice")
		fourDiffs, err := testkit.JSONDiff(legFour, irFour, testkit.WithAllowInvalidUTF8(true))
		require.NoError(t, err)
		require.Empty(t, fourDiffs, "four-field native counting diff on %s:\n%s", f.Path, testkit.FormatJSONDiff(fourDiffs))
	}

	// Verify lossless $.tools projection against the original client fixture and
	// reconcile any legacy ResponsesTool subset drop under D2.
	srcTools := projectSelectedCountingMembersForTest(t, f.Data, "tools")
	irTools := projectSelectedCountingMembersForTest(t, irBytes, "tools")
	srcToolDiffs, err := testkit.JSONDiff(srcTools, irTools, testkit.WithAllowInvalidUTF8(true))
	require.NoError(t, err)
	require.Empty(t, srcToolDiffs, "IR native counting altered source tools on %s:\n%s", f.Path, testkit.FormatJSONDiff(srcToolDiffs))

	legTools := projectSelectedCountingMembersForTest(t, legBytes, "tools")
	legToolDiffs, err := testkit.JSONDiff(legTools, irTools, testkit.WithAllowInvalidUTF8(true))
	require.NoError(t, err)
	assertAllPreparedDiffsMatch(t, f.Path, legToolDiffs, func(it testkit.JSONDiffItem) bool {
		return it.Kind == testkit.DiffAdded && strings.HasPrefix(it.Path, "$.tools[")
	})
}

// projectSelectedCountingMembersForTest extracts only the requested top-level
// keys from raw into deterministic JSON bytes for targeted JSONDiff checks.
// Null members and empty tools arrays are omitted so absent and empty slices
// compare consistently.
func projectSelectedCountingMembersForTest(t *testing.T, raw []byte, keys ...string) []byte {
	t.Helper()
	var src map[string]jsontext.Value
	require.NoError(t, json.Unmarshal(raw, &src, jsontext.AllowInvalidUTF8(true)))
	dst := make(map[string]jsontext.Value, len(keys))
	for _, k := range keys {
		v, ok := src[k]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || (k == "tools" && bytes.Equal(trimmed, []byte("[]"))) {
			continue
		}
		dst[k] = v
	}
	out, err := json.Marshal(dst, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, err)
	return out
}

// normalizeResponsesCountingWireAliasesForTest canonicalizes Responses message
// string shorthand and function_call.arguments JSON whitespace on raw. The
// returned deterministic JSON bytes allow JSONDiff to compare semantic counting
// content rather than equivalent wire shorthand forms.
func normalizeResponsesCountingWireAliasesForTest(t *testing.T, raw []byte) []byte {
	t.Helper()
	var root map[string]jsontext.Value
	require.NoError(t, json.Unmarshal(raw, &root, jsontext.AllowInvalidUTF8(true)))
	if rawInput, ok := root["input"]; ok {
		var items []map[string]jsontext.Value
		if json.Unmarshal(rawInput, &items, jsontext.AllowInvalidUTF8(true)) == nil {
			for i := range items {
				normalizePreparedResponsesInputItemForTest(items[i])
			}
			enc, err := json.Marshal(items, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
			require.NoError(t, err)
			root["input"] = enc
		}
	}
	out, err := json.Marshal(root, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, err)
	return out
}

// normalizePreparedResponsesInputItemForTest mutates item in place by expanding
// string-content message shorthand into typed text part arrays and compacting
// JSON inside function_call.arguments. Other item kinds keep their existing
// members unchanged.
func normalizePreparedResponsesInputItemForTest(item map[string]jsontext.Value) {
	var typ, role string
	if rawT, ok := item["type"]; ok {
		_ = json.Unmarshal(rawT, &typ, jsontext.AllowInvalidUTF8(true))
	}
	if rawR, ok := item["role"]; ok {
		_ = json.Unmarshal(rawR, &role, jsontext.AllowInvalidUTF8(true))
	}
	if typ == "" && role != "" {
		item["type"] = jsontext.Value(`"message"`)
		typ = "message"
	}
	if typ == "message" {
		if rawCnt, ok := item["content"]; ok {
			var s string
			if json.Unmarshal(rawCnt, &s, jsontext.AllowInvalidUTF8(true)) == nil {
				partType := "input_text"
				if role == "assistant" {
					partType = "output_text"
				}
				if enc, err := json.Marshal([]map[string]string{{"type": partType, "text": s}}, json.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
					item["content"] = enc
				}
			}
		}
	}
	if typ == "function_call" {
		if rawArgs, ok := item["arguments"]; ok {
			var argStr string
			if json.Unmarshal(rawArgs, &argStr, jsontext.AllowInvalidUTF8(true)) == nil {
				if canon, err := testkit.CanonicalJSON([]byte(argStr)); err == nil {
					if reEnc, mErr := json.Marshal(string(canon), jsontext.AllowInvalidUTF8(true)); mErr == nil {
						item["arguments"] = reEnc
					}
				}
			}
		}
	}
}

// isPreparedFunctionCallItemIDDiff reports whether it is a D4 item id
// difference on a converted Responses function_call entry.
func isPreparedFunctionCallItemIDDiff(it testkit.JSONDiffItem) bool {
	return strings.HasPrefix(it.Path, "$.input[") && strings.HasSuffix(it.Path, "].id")
}

// assertAllPreparedDiffsMatch verifies that every JSONDiffItem in diffs matches
// allow for the supplied fixturePath. Any unexplained item fails t immediately
// with the formatted JSON path diff output.
func assertAllPreparedDiffsMatch(t *testing.T, fixturePath string, diffs []testkit.JSONDiffItem, allow func(testkit.JSONDiffItem) bool) {
	t.Helper()
	var unexplained []testkit.JSONDiffItem
	for _, it := range diffs {
		if !allow(it) {
			unexplained = append(unexplained, it)
		}
	}
	require.Empty(t, unexplained, "unexplained counting preparation diff on %s:\n%s", fixturePath, testkit.FormatJSONDiff(unexplained))
}
