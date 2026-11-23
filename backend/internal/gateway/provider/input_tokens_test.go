package provider

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestPrepareAnthropicInputTokensIR_FiveFieldProjectionAndCarrierUnpacking
// verifies that PrepareAnthropicInputTokensIR retains untrimmed ingress model
// names, projects only the five official /v1/responses/input_tokens fields,
// unpacks matching trc1:openai: carriers, and strips foreign or cross-account
// envelopes and bare non-carrier signatures.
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

// TestPrepareNativeInputTokensIRAndEstimateLocally checks native Responses
// counting preparation, store=false cross-account carrier stripping, blank-model
// and duplicate-key rejection, and EstimateInputTokensLocally host rules.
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
				switch f.Scenario {
				case "text_basic", "text_unicode_split", "stop_sequence", "max_tokens", "structured_output", "refusal", "empty_response", "stream_truncated", "stream_error_event", "upstream_sse_quirks":
					diffs, diffErr := testkit.JSONDiff(legBytes, irBytes)
					require.NoError(t, diffErr)
					require.Empty(t, diffs, "unexpected JSON diff on %s: %v", f.Path, diffs)
				case "document_input":
					// D2: IR preserves PDF input_file block dropped by legacy AnthropicToResponses.
					require.Contains(t, string(irBytes), `"input_file"`)
					require.NotContains(t, string(legBytes), `"input_file"`)
				case "tool_result_error":
					// D2: IR preserves structured {"error":...,"is_error":true} tool output envelope.
					require.Contains(t, string(irBytes), `is_error`)
				case "legacy_history":
					// D7: IR drops bare non-carrier thinking signatures instead of writing invalid encrypted_content.
					require.NotContains(t, string(irBytes), `"encrypted_content"`)
				}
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

				// Native fixtures without trc1 carriers and without tools match legacy byte projection;
				// reasoning_carrier_native exercises D10 carrier unpacking/stripping.
				if f.Scenario != "reasoning_carrier_native" && len(legPrep.Request.Tools) == 0 {
					legBytes, mErr := legPrep.MarshalBody()
					require.NoError(t, mErr)
					diffs, diffErr := testkit.JSONDiff(legBytes, irBytes)
					require.NoError(t, diffErr)
					require.Empty(t, diffs, "unexpected toolless native input_tokens diff on %s: %v", f.Path, diffs)
				}
			})
		}
	})
}

// assertOnlyCountingTopLevelFields verifies that body is a single JSON object
// containing only a subset of {model, instructions, input, tools, tool_choice}.
func assertOnlyCountingTopLevelFields(t *testing.T, body []byte) {
	t.Helper()
	allowed := []string{"model", "instructions", "input", "tools", "tool_choice"}
	var top map[string]jsontext.Value
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, jsonv2.UnmarshalDecode(dec, &top))
	for k := range top {
		require.True(t, slices.Contains(allowed, k), "unexpected field %q in projected counting payload %s", k, string(body))
	}
}
