package ir_test

import (
	"bytes"
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestEssenceCanonicalHashMatchesTestkit checks that ir.Essence produces the
// exact same canonical JSON SHA-256 schema and format hashes as
// testkit.CanonicalJSONHash across 64-bit integers, exponents, and nested maps.
func TestEssenceCanonicalHashMatchesTestkit(t *testing.T) {
	schemas := []string{
		`{"b":1.000,"a":9007199254740993,"nested":{"z":-0.0,"y":1e21,"x":1e-6}}`,
		`{"type":"object","properties":{"arr":[1,2.0,3e0,true,null,"ok"]},"additionalProperties":false}`,
	}
	for _, raw := range schemas {
		wantHash, err := testkit.CanonicalJSONHash([]byte(raw))
		require.NoError(t, err)

		doc := ir.Essence(&ir.Request{
			Tools: []ir.Tool{{
				Kind:        ir.ToolFunction,
				Name:        "fn",
				InputSchema: jsontext.Value(raw),
			}},
		})
		require.Equal(t, wantHash, doc.Tools[0].SchemaHash)
	}
}

// TestEssenceReconcilesWithTestkitVerifyEssence builds source and target
// ir.Request and ir.Response pairs exercising carrier unpacking, custom tool
// lowering, media relocation, system folding, and loss projection through
// testkit.VerifyEssence and testkit.ApplyLosses.
func TestEssenceReconcilesWithTestkitVerifyEssence(t *testing.T) {
	plainCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemePlain,
		Text:   "Inspect patch target before editing.",
	})
	require.NoError(t, err)

	foreignCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAAABnForeignCipher",
		ProviderID: 101,
	})
	require.NoError(t, err)

	srcReq := &ir.Request{
		Model: "gpt-5",
		System: []ir.Part{
			{Kind: ir.PartText, Text: "x-anthropic-billing-header: cch=abc;"},
			{Kind: ir.PartText, Text: "System base.", Cache: &ir.CacheMark{}},
		},
		Messages: []ir.Message{
			{
				Role:  ir.RoleDeveloper,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Developer addendum."}},
			},
			{
				Role: ir.RoleUser,
				Parts: []ir.Part{
					{Kind: ir.PartText, Text: "Apply the config fix."},
					{
						Kind: ir.PartOpaque,
						Opaque: &ir.OpaqueItem{
							Origin: protocol.ProtocolOpenAIResponses,
							Type:   "compaction",
							Raw:    jsontext.Value(`{"type":"compaction"}`),
						},
					},
				},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.Reasoning{
							// Encrypted-only plain carrier recovered for Chat tool_turns.
							Summary: true,
							Token:   &ir.ReplayToken{Data: plainCarrier},
						},
					},
					{
						Kind: ir.PartReasoning,
						Reasoning: &ir.Reasoning{
							Segments: []string{"Foreign signed step"},
							Token:    &ir.ReplayToken{Data: foreignCarrier},
						},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_patch_1",
							Tool:      ir.ToolRef{Kind: ir.ToolCustom, Name: "apply_patch"},
							Arguments: "*** Begin Patch\n*** End Patch",
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{{
					Kind: ir.PartToolResult,
					Result: &ir.ToolResult{
						CallID: "call_patch_1",
						Content: []ir.Part{
							{Kind: ir.PartText, Text: "patched"},
							{
								Kind: ir.PartMedia,
								Media: &ir.Media{
									Type:   ir.MediaImage,
									MIME:   "image/png",
									Source: ir.MediaSourceBase64,
									Data:   testkit.SyntheticPNGDataBase64,
								},
							},
						},
					},
				}},
			},
		},
		Tools: []ir.Tool{
			{
				Kind: ir.ToolHosted,
				Name: "web_search",
				Hosted: &ir.OpaqueItem{
					Origin: protocol.ProtocolOpenAIResponses,
					Type:   "web_search",
					Raw:    jsontext.Value(`{"type":"web_search"}`),
				},
			},
			{
				Kind:        ir.ToolCustom,
				Name:        "apply_patch",
				Description: "Patch workspace files.",
				Format:      jsontext.Value(`{"type":"grammar","syntax":"lark"}`),
			},
		},
	}

	dstReq := &ir.Request{
		Model: "deepseek-reasoner",
		System: []ir.Part{
			{Kind: ir.PartText, Text: "System base.\nDeveloper addendum."},
		},
		Messages: []ir.Message{
			{
				Role:  ir.RoleUser,
				Parts: []ir.Part{{Kind: ir.PartText, Text: "Apply the config fix."}},
			},
			{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{
					{
						Kind:      ir.PartReasoning,
						Reasoning: &ir.Reasoning{Segments: []string{"Inspect patch target before editing."}},
					},
					{
						Kind:      ir.PartReasoning,
						Reasoning: &ir.Reasoning{Segments: []string{"Foreign signed step"}},
					},
					{
						Kind: ir.PartToolCall,
						Call: &ir.ToolCall{
							CallID:    "call_patch_1",
							Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: "apply_patch"},
							Arguments: `{"input":"*** Begin Patch\n*** End Patch"}`,
						},
					},
				},
			},
			{
				Role: ir.RoleTool,
				Parts: []ir.Part{{
					Kind: ir.PartToolResult,
					Result: &ir.ToolResult{
						CallID:  "call_patch_1",
						Content: []ir.Part{{Kind: ir.PartText, Text: "patched"}},
					},
				}},
			},
			{
				Role: ir.RoleUser,
				Parts: []ir.Part{
					{Kind: ir.PartText, Text: "[Tool output image for call_patch_1]"},
					{
						Kind: ir.PartMedia,
						Media: &ir.Media{
							Type:   ir.MediaImage,
							MIME:   "IMAGE/PNG",
							Source: ir.MediaSourceBase64,
							Data:   testkit.SyntheticPNGDataBase64,
						},
					},
				},
			},
		},
		Tools: []ir.Tool{
			{
				Kind:        ir.ToolFunction,
				Name:        "apply_patch",
				Description: "Patch workspace files.",
				InputSchema: jsontext.Value(`{"type":"object","properties":{"input":{"type":"string"}}}`),
			},
		},
	}

	losses := []ir.Loss{
		{Kind: ir.LossClientMarkerDropped, Path: "system[0]"},
		{Kind: ir.LossCacheMarkDropped, Path: "system[1]"},
		{Kind: ir.LossSystemRelocated, Path: "messages[0]"},
		{Kind: ir.LossOpaqueItemDropped, Path: "messages[1].parts[1]"},
		{Kind: ir.LossReplayTokenDropped, Path: "messages[2].parts[1].reasoning.token"},
		{Kind: ir.LossToolLowered, Path: "messages[2].parts[2]"},
		{Kind: ir.LossToolLowered, Path: "messages[3].parts[0]"},
		{Kind: ir.LossMediaRelocated, Path: "messages[3].parts[0]"},
		{Kind: ir.LossHostedToolDropped, Path: "tools[0]"},
		{Kind: ir.LossToolLowered, Path: "tools[1]"},
	}

	srcEssence := ir.Essence(srcReq)
	dstEssence := ir.Essence(dstReq)
	diffs, err := testkit.VerifyEssence(srcEssence, dstEssence, losses)
	require.NoError(t, err)
	require.Empty(t, diffs, testkit.FormatJSONDiff(diffs))

	projected, err := testkit.ApplyLosses(srcEssence, losses)
	require.NoError(t, err)
	require.Len(t, projected.Tools, 1)

	// Response direction S4 check: upstream bare token vs client sealed trc1 carrier.
	upstreamResp := &ir.Response{
		ID: "r_up",
		Parts: []ir.Part{{
			Kind: ir.PartReasoning,
			Reasoning: &ir.Reasoning{
				Segments: []string{"step 1"},
				Token: &ir.ReplayToken{
					Scheme:     ir.SchemeOpenAI,
					ProviderID: 101,
					Data:       "gAAAAABnStreamToken",
				},
			},
		}},
		Finish: ir.Finish{Reason: ir.FinishStop},
	}
	sealedStr, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAAABnStreamToken",
		ProviderID: 101,
	})
	require.NoError(t, err)
	clientDecodedResp := &ir.Response{
		ID: "r_up",
		Parts: []ir.Part{{
			Kind: ir.PartReasoning,
			Reasoning: &ir.Reasoning{
				Segments: []string{"step 1"},
				Summary:  true,
				Token:    &ir.ReplayToken{Data: sealedStr},
			},
		}},
		Finish: ir.Finish{Reason: ir.FinishStop},
	}
	respDiffs, err := testkit.VerifyEssence(ir.ResponseEssence(upstreamResp), ir.ResponseEssence(clientDecodedResp), nil)
	require.NoError(t, err)
	require.Empty(t, respDiffs, testkit.FormatJSONDiff(respDiffs))
}

// TestCarrierParsesAndRoundTripsEmbeddedWireFixtures scans Batch 0.5c wire
// request fixtures in testkit.DefaultCorpus, verifying that every embedded trc1
// token envelope parses and round-trips byte-for-byte via ir.FormatCarrier
// while legacy bare "gAAAA..." signatures in legacy_history return false.
func TestCarrierParsesAndRoundTripsEmbeddedWireFixtures(t *testing.T) {
	corpus := testkit.DefaultCorpus()
	scenarios := []string{
		"reasoning_token_foreign",
		"reasoning_carrier_roundtrip",
		"reasoning_carrier_native",
		"reasoning_encrypted_only",
	}

	carrierCount := 0
	for _, sc := range scenarios {
		fixtures, err := corpus.QueryFixtures(testkit.FixtureQuery{
			Source:   testkit.SourceWire,
			Kind:     testkit.FixtureRequest,
			Scenario: sc,
		})
		require.NoError(t, err)
		require.NotEmpty(t, fixtures)
		for _, fix := range fixtures {
			for _, candidate := range extractJSONStringsWithPrefix(t, fix.Data, ir.CarrierPrefix) {
				// Skip user prompt prose containing literal "trc1:" explanations.
				if strings.ContainsRune(candidate, ' ') {
					_, ok := ir.ParseCarrier(candidate)
					require.False(t, ok)
					continue
				}
				parsed, ok := ir.ParseCarrier(candidate)
				require.True(t, ok, "fixture %s carrier %q must parse", fix.Path, candidate)
				reformatted, fmtErr := ir.FormatCarrier(parsed)
				require.NoError(t, fmtErr)
				require.Equal(t, candidate, reformatted, "fixture %s carrier must round-trip byte-for-byte", fix.Path)
				carrierCount++
			}
		}
	}
	require.GreaterOrEqual(t, carrierCount, 12)

	// Legacy bare tokens in legacy_history must never parse as trc1 carriers.
	legacyFixtures, err := corpus.QueryFixtures(testkit.FixtureQuery{
		Source:   testkit.SourceWire,
		Kind:     testkit.FixtureRequest,
		Scenario: "legacy_history",
	})
	require.NoError(t, err)
	require.NotEmpty(t, legacyFixtures)
	sawGAAAA := false
	for _, fix := range legacyFixtures {
		for _, str := range extractJSONStringsWithPrefix(t, fix.Data, "gAAAA") {
			sawGAAAA = true
			_, ok := ir.ParseCarrier(str)
			require.False(t, ok, "bare token %q in %s must not parse as carrier", str, fix.Path)
		}
	}
	require.True(t, sawGAAAA)
}

// extractJSONStringsWithPrefix collects all JSON string values in raw starting
// with prefix. Decoding stops at EOF or the first token error and returns the
// matched strings in scan order.
func extractJSONStringsWithPrefix(t *testing.T, raw []byte, prefix string) []string {
	t.Helper()
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	var matches []string
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			break
		}
		if tok.Kind() == '"' && strings.HasPrefix(tok.String(), prefix) {
			matches = append(matches, tok.String())
		}
	}
	return matches
}
