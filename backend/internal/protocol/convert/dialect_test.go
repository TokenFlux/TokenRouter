package convert

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestMessagesDisabledThinkingCapabilityGuard converts Anthropic Messages
// requests that explicitly disable thinking (via thinking.type="disabled" or
// budget_tokens=0) onto OpenAI Responses and Chat Completions across target
// model capability profiles. It verifies that effort="none" is emitted only
// when Dialect.Reasoning explicitly lists "none", non-toggle pure reasoning
// models fall back to "minimal" or their lowest active tier, and non-reasoning,
// toggle-only, or unknown capability targets omit effort while satisfying Law Q4.
func TestMessagesDisabledThinkingCapabilityGuard(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	disabledBody := []byte(`{"model":"claude-sonnet-4-5","max_tokens":512,"temperature":1,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"Hello"}]}`)

	cases := []struct {
		name            string
		reasoning       ReasoningCapabilities
		stripEffort     bool
		dropTemperature bool
		wantEffort      string
	}{
		{
			name: "gpt-5.4 explicitly supports none",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Efforts:       []string{"none", "low", "medium", "high", "xhigh"},
			},
			wantEffort: "none",
		},
		{
			name: "kimi-for-coding explicitly supports none",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Efforts:       []string{"none", "low", "high", "max"},
			},
			dropTemperature: true,
			wantEffort:      "none",
		},
		{
			name: "gpt-5 supports minimal without none",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Efforts:       []string{"minimal", "low", "medium", "high"},
			},
			dropTemperature: true,
			wantEffort:      "minimal",
		},
		{
			name: "o3 and catalogued gpt-5-codex pure reasoning falls back to lowest tier low",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Efforts:       []string{"low", "medium", "high"},
			},
			dropTemperature: true,
			wantEffort:      "low",
		},
		{
			name: "gpt-5.4-pro pure reasoning falls back to lowest tier medium",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Efforts:       []string{"medium", "high", "xhigh"},
			},
			dropTemperature: true,
			wantEffort:      "medium",
		},
		{
			name: "deepseek-v4-pro toggleable model without none omits effort",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        true,
				Efforts:       []string{"low", "high", "max"},
			},
			wantEffort: "",
		},
		{
			name: "kimi-k2.6 toggle-only model without efforts omits effort",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        true,
			},
			dropTemperature: true,
			wantEffort:      "",
		},
		{
			name: "kimi-k2.7-code fixed reasoning model without efforts omits effort",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
			},
			dropTemperature: true,
			wantEffort:      "",
		},
		{
			name: "gpt-4o non-reasoning model omits effort",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(false),
			},
			wantEffort: "",
		},
		{
			name:       "uncatalogued model or zero Dialect ControlsKnown=false omits effort",
			reasoning:  ReasoningCapabilities{ControlsKnown: false},
			wantEffort: "",
		},
		{
			name: "StripEffort suppresses outgoing effort even when none is supported",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Efforts:       []string{"none", "low", "medium", "high"},
			},
			stripEffort: true,
			wantEffort:  "",
		},
	}

	srcIR, err := DecodeRequest(protocol.ProtocolAnthropicMessages, disabledBody)
	require.NoError(t, err)

	for _, tc := range cases {
		t.Run(tc.name+"/responses", func(t *testing.T) {
			dialect := Dialect{
				Name:            "test_responses",
				Reasoning:       tc.reasoning,
				StripEffort:     tc.stripEffort,
				DropTemperature: tc.dropTemperature,
			}
			ex, exErr := NewExchange(disabledBody, Options{
				Route: Route{
					Client:   protocol.ProtocolAnthropicMessages,
					Upstream: protocol.ProtocolOpenAIResponses,
					Dialect:  dialect,
				},
			})
			require.NoError(t, exErr)
			upBytes, upErr := ex.UpstreamRequest()
			require.NoError(t, upErr)

			var wire struct {
				Reasoning *struct {
					Effort  string `json:"effort"`
					Summary string `json:"summary"`
				} `json:"reasoning"`
			}
			require.NoError(t, jsonv2.Unmarshal(upBytes, &wire, jsontext.AllowInvalidUTF8(true)))
			if tc.wantEffort == "" {
				require.Nil(t, wire.Reasoning, "expected reasoning object to be omitted: %s", string(upBytes))
			} else {
				require.NotNil(t, wire.Reasoning, "expected reasoning.effort=%q: %s", tc.wantEffort, string(upBytes))
				require.Equal(t, tc.wantEffort, wire.Reasoning.Effort)
				require.Empty(t, wire.Reasoning.Summary, "disabled thinking must never request reasoning.summary")
			}

			require.Empty(t, testkit.ValidateResponsesRequest(upBytes, testkit.RequestValidationOptions{}))
			dstIR, decErr := DecodeRequest(protocol.ProtocolOpenAIResponses, upBytes)
			require.NoError(t, decErr)
			diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(dstIR), ex.Losses())
			require.NoError(t, q4Err)
			require.Empty(t, diffs)
		})

		t.Run(tc.name+"/chat", func(t *testing.T) {
			dialect := Dialect{
				Name:            "test_chat",
				Reasoning:       tc.reasoning,
				StripEffort:     tc.stripEffort,
				DropTemperature: tc.dropTemperature,
			}
			ex, exErr := NewExchange(disabledBody, Options{
				Route: Route{
					Client:   protocol.ProtocolAnthropicMessages,
					Upstream: protocol.ProtocolOpenAIChatCompletions,
					Dialect:  dialect,
				},
			})
			require.NoError(t, exErr)
			upBytes, upErr := ex.UpstreamRequest()
			require.NoError(t, upErr)

			var root map[string]jsontext.Value
			require.NoError(t, jsonv2.Unmarshal(upBytes, &root, jsontext.AllowInvalidUTF8(true)))
			rawEff, hasEff := root["reasoning_effort"]
			if tc.wantEffort == "" {
				require.False(t, hasEff, "expected reasoning_effort to be omitted: %s", string(upBytes))
			} else {
				require.True(t, hasEff, "expected reasoning_effort=%q: %s", tc.wantEffort, string(upBytes))
				var gotEff string
				require.NoError(t, jsonv2.Unmarshal(rawEff, &gotEff))
				require.Equal(t, tc.wantEffort, gotEff)
			}

			require.Empty(t, testkit.ValidateChatRequest(upBytes, testkit.RequestValidationOptions{}))
			dstIR, decErr := DecodeRequest(protocol.ProtocolOpenAIChatCompletions, upBytes)
			require.NoError(t, decErr)
			diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(dstIR), ex.Losses())
			require.NoError(t, q4Err)
			require.Empty(t, diffs)
		})
	}

	t.Run("zero budget_tokens=0 in IR applies identical capability fallback", func(t *testing.T) {
		zeroBudget := int64(0)
		for _, sub := range []struct {
			label      string
			reasoning  ReasoningCapabilities
			wantEffort string
		}{
			{
				label:      "unknown omits",
				reasoning:  ReasoningCapabilities{ControlsKnown: false},
				wantEffort: "",
			},
			{
				label: "none supported emits none",
				reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Efforts:       []string{"none", "low", "medium", "high"},
				},
				wantEffort: "none",
			},
			{
				label: "minimal supported emits minimal",
				reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Efforts:       []string{"minimal", "low", "medium", "high"},
				},
				wantEffort: "minimal",
			},
			{
				label: "pure reasoning emits low",
				reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Efforts:       []string{"low", "medium", "high"},
				},
				wantEffort: "low",
			},
		} {
			chatReq := &ir.Request{
				Model:     "claude-sonnet-4-5",
				Messages:  []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "ping"}}}},
				Reasoning: &ir.ReasoningConfig{BudgetTokens: &zeroBudget, Effort: "high"},
			}
			require.NoError(t, injectMessagesToChatDefaults(chatReq, Dialect{Reasoning: sub.reasoning}), sub.label)
			require.Equal(t, sub.wantEffort, chatReq.Reasoning.Effort, sub.label)

			respReq := &ir.Request{
				Model:     "claude-sonnet-4-5",
				Messages:  []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "ping"}}}},
				Reasoning: &ir.ReasoningConfig{BudgetTokens: &zeroBudget, Effort: "high", Summary: "auto"},
			}
			require.NoError(t, injectCrossProtocolResponsesDefaults(respReq, protocol.ProtocolAnthropicMessages, Dialect{Reasoning: sub.reasoning}), sub.label)
			require.Equal(t, sub.wantEffort, respReq.Reasoning.Effort, sub.label)
			require.Empty(t, respReq.Reasoning.Summary, sub.label)
		}
	})
}

// TestCrossProtocolGeminiDisabledThinkingCapabilityGuard converts Messages
// (thinking.type="disabled"), Responses (reasoning.effort="none"), and Chat
// (reasoning_effort="none") requests onto Gemini GenerateContent across catalog
// capability profiles. Toggleable and uncatalogued targets emit thinkingBudget=0,
// pure reasoning Gemini models fall back to BudgetMin or their lowest declared
// effort tier without failing with HTTP 400, and every converted request passes
// strict Gemini validation and Law Q4 essence verification.
func TestCrossProtocolGeminiDisabledThinkingCapabilityGuard(t *testing.T) {
	boolPtr := func(v bool) *bool { return &v }
	intPtr := func(v int) *int { return &v }

	clientInputs := []struct {
		slug  string              // client protocol label
		proto protocol.ProtocolID // client wire protocol
		body  []byte              // disabled-thinking client wire JSON
	}{
		{
			slug:  "messages_disabled",
			proto: protocol.ProtocolAnthropicMessages,
			body:  []byte(`{"model":"claude-sonnet-4-5","max_tokens":512,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"Hello"}]}`),
		},
		{
			slug:  "responses_effort_none",
			proto: protocol.ProtocolOpenAIResponses,
			body:  []byte(`{"model":"gpt-5.5","reasoning":{"effort":"none"},"input":[{"role":"user","content":[{"type":"input_text","text":"Hello"}]}]}`),
		},
		{
			slug:  "chat_effort_none",
			proto: protocol.ProtocolOpenAIChatCompletions,
			body:  []byte(`{"model":"gpt-4o","reasoning_effort":"none","messages":[{"role":"user","content":"Hello"}]}`),
		},
	}

	profiles := []struct {
		name        string                // target Gemini capability profile name
		reasoning   ReasoningCapabilities // target model capabilities
		stripEffort bool                  // whether StripEffort is active
		wantConfig  string                // expected serialized thinkingConfig JSON, or "" when omitted
	}{
		{
			name: "gemini-2.5-flash toggleable emits zero budget",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        true,
				Budget:        true,
				BudgetMin:     0,
				BudgetMax:     24576,
			},
			wantConfig: `{"includeThoughts":false,"thinkingBudget":0}`,
		},
		{
			name: "gemini-2.5-pro non-toggle budget model falls back to BudgetMin 128",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Budget:        true,
				BudgetMin:     128,
				BudgetMax:     32768,
			},
			wantConfig: `{"includeThoughts":true,"thinkingBudget":128}`,
		},
		{
			name: "gemini-3-flash non-toggle effort model falls back to minimal",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Efforts:       []string{"minimal", "low", "medium", "high"},
			},
			wantConfig: `{"includeThoughts":true,"thinkingLevel":"minimal"}`,
		},
		{
			name: "gemini-3.1-pro non-toggle effort model falls back to low",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Efforts:       []string{"low", "medium", "high"},
			},
			wantConfig: `{"includeThoughts":true,"thinkingLevel":"low"}`,
		},
		{
			name: "gemini-3-flash with StripEffort omits thinkingConfig",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Efforts:       []string{"minimal", "low", "medium", "high"},
			},
			stripEffort: true,
			wantConfig:  "",
		},
		{
			name: "non-toggle budget model with exhausted OutputLimit padding omits thinkingConfig",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
				Budget:        true,
				BudgetMin:     512,
				BudgetMax:     4096,
				OutputLimit:   intPtr(1024),
				BudgetPadding: 768,
			},
			wantConfig: "",
		},
		{
			name: "fixed reasoning model with no adjustable controls omits thinkingConfig",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(true),
				Toggle:        false,
			},
			wantConfig: "",
		},
		{
			name: "non-reasoning model omits thinkingConfig",
			reasoning: ReasoningCapabilities{
				ControlsKnown: true,
				Supported:     boolPtr(false),
			},
			wantConfig: "",
		},
		{
			name:       "uncatalogued ControlsKnown=false preserves legacy zero budget",
			reasoning:  ReasoningCapabilities{ControlsKnown: false},
			wantConfig: `{"includeThoughts":false,"thinkingBudget":0}`,
		},
	}

	for _, in := range clientInputs {
		srcIR, err := DecodeRequest(in.proto, in.body)
		require.NoError(t, err, in.slug)

		for _, prof := range profiles {
			t.Run(in.slug+"/"+prof.name, func(t *testing.T) {
				ex, exErr := NewExchange(in.body, Options{
					Route: Route{
						Client:   in.proto,
						Upstream: protocol.ProtocolGeminiGenerateContent,
						Dialect: Dialect{
							Name:          "gemini",
							SchemaDialect: SchemaGemini,
							Reasoning:     prof.reasoning,
							StripEffort:   prof.stripEffort,
						},
					},
				})
				require.NoError(t, exErr)
				upBytes, upErr := ex.UpstreamRequest()
				require.NoError(t, upErr)

				var wire struct {
					GenerationConfig *struct {
						ThinkingConfig jsontext.Value `json:"thinkingConfig"` // serialized thinkingConfig payload
					} `json:"generationConfig"` // optional Gemini generation configuration
				}
				require.NoError(t, jsonv2.Unmarshal(upBytes, &wire, jsontext.AllowInvalidUTF8(true)))
				wantCfg := prof.wantConfig
				if prof.stripEffort && !prof.reasoning.ControlsKnown && in.proto != protocol.ProtocolAnthropicMessages {
					wantCfg = ""
				}
				if wantCfg == "" {
					if wire.GenerationConfig != nil {
						require.Empty(t, wire.GenerationConfig.ThinkingConfig, "expected thinkingConfig to be omitted: %s", string(upBytes))
					}
				} else {
					require.NotNil(t, wire.GenerationConfig, "expected thinkingConfig=%s: %s", wantCfg, string(upBytes))
					require.JSONEq(t, wantCfg, string(wire.GenerationConfig.ThinkingConfig))
				}

				require.Empty(t, testkit.ValidateGeminiRequest(upBytes, testkit.RequestValidationOptions{
					DialectRules: []string{"gemini-signature"},
				}))
				dstIR, decErr := DecodeRequest(protocol.ProtocolGeminiGenerateContent, upBytes)
				require.NoError(t, decErr)
				diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(dstIR), ex.Losses())
				require.NoError(t, q4Err)
				require.Empty(t, diffs)
			})
		}
	}
}
