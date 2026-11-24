package googleforward_test

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	settingscore "github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// antigravity_converted_external_test.go verifies Antigravity.ForwardConverted
// and UnifiedTextExecutor Antigravity dispatch behind UseIRConversion across
// Anthropic Messages, OpenAI Responses, and OpenAI Chat Completions. Scenarios
// cover claude-* and gemini-* dialect and CallMemory isolation, single-hop
// Cursor input Chat, lossless legacy Responses ingress, scheduler-neutral 400
// and 403 rejections, pre-committed SSE terminal errors, and sticky failover.

// capturedAntigravityEnvelope decodes a v1internal wrapped Antigravity request
// in external tests without gjson or map[string]any.
type capturedAntigravityEnvelope struct {
	Project     string                `json:"project"`     // GCP project identifier
	RequestID   string                `json:"requestId"`   // generated agent request identifier
	UserAgent   string                `json:"userAgent"`   // fixed protocol userAgent
	RequestType string                `json:"requestType"` // v1internal requestType
	Model       string                `json:"model"`       // mapped upstream model
	Request     capturedGeminiRequest `json:"request"`     // inner GenerateContent payload
}

// capturedGeminiRequest decodes top-level Gemini GenerateContent fields for assertions.
type capturedGeminiRequest struct {
	SystemInstruction capturedGeminiContent `json:"systemInstruction"` // systemInstruction container
	Contents          []capturedGeminiTurn  `json:"contents"`          // ordered conversation turns
	Tools             []capturedGeminiTools `json:"tools"`             // tool declaration groups
	GenerationConfig  jsontext.Value        `json:"generationConfig"`  // raw generationConfig JSON
}

// capturedGeminiContent holds parts inside systemInstruction.
type capturedGeminiContent struct {
	Role  string               `json:"role"`  // optional role field
	Parts []capturedGeminiPart `json:"parts"` // ordered instruction parts
}

// capturedGeminiTurn holds one role-annotated Gemini turn.
type capturedGeminiTurn struct {
	Role  string               `json:"role"`  // "user" or "model"
	Parts []capturedGeminiPart `json:"parts"` // turn parts
}

// capturedGeminiPart decodes text, thought, signature, and tool fields of a Gemini part.
type capturedGeminiPart struct {
	Text             string                      `json:"text"`             // text or thought text
	Thought          bool                        `json:"thought"`          // reasoning indicator
	ThoughtSignature string                      `json:"thoughtSignature"` // replay signature
	FunctionCall     *capturedGeminiFunctionCall `json:"functionCall"`     // model tool call
	FunctionResponse *capturedGeminiFuncResp     `json:"functionResponse"` // user tool result
}

// capturedGeminiFunctionCall decodes a Gemini functionCall payload.
type capturedGeminiFunctionCall struct {
	ID   string         `json:"id"`   // optional call ID
	Name string         `json:"name"` // tool function name
	Args jsontext.Value `json:"args"` // raw JSON arguments
}

// capturedGeminiFuncResp decodes a Gemini functionResponse payload.
type capturedGeminiFuncResp struct {
	ID       string         `json:"id"`       // optional call ID
	Name     string         `json:"name"`     // tool function name
	Response jsontext.Value `json:"response"` // raw response object
}

// capturedGeminiTools decodes one Gemini tool entry.
type capturedGeminiTools struct {
	FunctionDeclarations []capturedGeminiFuncDecl `json:"functionDeclarations"` // declared functions
}

// capturedGeminiFuncDecl decodes one Gemini function declaration.
type capturedGeminiFuncDecl struct {
	Name        string         `json:"name"`        // function name
	Description string         `json:"description"` // function description
	Parameters  jsontext.Value `json:"parameters"`  // cleaned schema JSON
}

// antigravityCustomPromptSettingStub overrides SettingKeyIdentityPatchPrompt
// while delegating all other keys to antigravitySettingRepoStub.
type antigravityCustomPromptSettingStub struct {
	antigravitySettingRepoStub        // fallback missing-setting repository
	prompt                     string // configured identity_patch_prompt value
}

// TestAntigravityForwardConverted_AllProtocolsAndModelFamilies exercises
// Anthropic Messages, OpenAI Responses, and OpenAI Chat Completions across
// claude-* and gemini-* targets through UnifiedTextExecutor with UseIRConversion
// enabled. Every route must emit a wrapped v1internal Gemini payload with the
// Antigravity identity patch, CleanAntigravitySchema transformations, and
// family-scoped CallMemory replay without cross-family token leakage.
func TestAntigravityForwardConverted_AllProtocolsAndModelFamilies(t *testing.T) {
	claudeCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeAntigravityClaude,
		Data:   "sig-claude-turn1",
		Text:   "claude prior reasoning",
	})
	require.NoError(t, err)
	geminiCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeGemini,
		Data:   "sig-gemini-turn1",
	})
	require.NoError(t, err)

	models := []struct {
		model    string // target Antigravity model name
		isClaude bool   // whether model uses antigravity_claude replay rules
	}{
		{model: "claude-opus-4-6-thinking", isClaude: true},
		{model: "gemini-3.1-pro-high", isClaude: false},
	}
	sources := []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
	}

	for _, m := range models {
		for _, source := range sources {
			t.Run(string(source)+"/"+m.model, func(t *testing.T) {
				upstreamStub := &queuedHTTPUpstreamStub{
					responses: []*http.Response{antigravityCompatSuccessResponse()},
				}
				svc := newAntigravityCompatibilityFixture(
					googleforward.Options{
						MaxLineSize:     500 * 1024 * 1024,
						UseIRConversion: true,
					},
					upstreamStub,
				)
				unified := &gatewayhttp.UnifiedTextExecutor{
					Antigravity:     &gatewayhttp.AntigravityExecutor{Runtime: svc},
					UseIRConversion: true,
				}
				prov := newAntigravityCompatProvider(capability.ProviderTypeOAuth)

				// Pre-populate CallMemory with one signed call whose UpstreamID differs
				// from the client ID and one known-unsigned parallel sibling call, plus
				// a foreign-scheme call that must not leak across model families.
				scope := session.GeminiToolScope{
					APIKeyID:   77,
					ProviderID: prov.Record.ID,
					Model:      m.model,
				}
				scheme := ir.SchemeGemini
				foreignScheme := ir.SchemeAntigravityClaude
				if m.isClaude {
					scheme = ir.SchemeAntigravityClaude
					foreignScheme = ir.SchemeGemini
				}
				mem := svc.CallMemory(scope)
				require.NotNil(t, mem)
				mem.Remember("call_signed", convert.CallBinding{
					UpstreamID: "up_call_signed",
					Token:      &ir.ReplayToken{Scheme: scheme, Data: "call-sig-1"},
				})
				mem.Remember("call_unsigned_sibling", convert.CallBinding{
					UpstreamID: "up_call_unsigned",
					Token:      nil,
				})
				mem.Remember("call_foreign", convert.CallBinding{
					UpstreamID: "up_foreign_should_not_apply",
					Token:      &ir.ReplayToken{Scheme: foreignScheme, Data: "foreign-sig"},
				})

				reqBody := buildAntigravityMultiTurnFixtureBody(source, m.model, m.isClaude, claudeCarrier, geminiCarrier)
				path := antigravityPathForProtocol(source)
				c, rec := newAntigravityCompatContext(http.MethodPost, path, reqBody)
				c.Set("api_key", &apikey.APIKey{ID: 77})

				var res *forwardcore.OpenAIResult
				var execErr error
				switch source {
				case protocol.ProtocolAnthropicMessages:
					res, execErr = unified.Messages(t.Context(), c, prov, reqBody, "", m.model)
				case protocol.ProtocolOpenAIResponses:
					res, execErr = unified.Responses(t.Context(), c, prov, reqBody)
				default:
					res, execErr = unified.Chat(t.Context(), c, prov, reqBody, "", m.model)
				}
				require.NoError(t, execErr)
				require.NotNil(t, res)
				require.Equal(t, gatewayhttp.EndpointAntigravityGenerateContent, res.UpstreamEndpoint)
				require.Equal(t, m.model, res.Model)
				require.Equal(t, m.model, res.UpstreamModel)
				require.Equal(t, http.StatusOK, rec.Code)

				require.Len(t, upstreamStub.requestBodies, 1)
				sent := decodeCapturedAntigravityEnvelope(t, upstreamStub.requestBodies[0])
				require.Equal(t, "project-3757", sent.Project)
				require.Equal(t, "antigravity", sent.UserAgent)
				require.Equal(t, "agent", sent.RequestType)
				require.Equal(t, m.model, sent.Model)
				require.True(t, strings.HasPrefix(sent.RequestID, "agent-"))

				require.NotEmpty(t, sent.Request.SystemInstruction.Parts)
				require.Contains(t, sent.Request.SystemInstruction.Parts[0].Text, "You are Antigravity")

				// Verify CleanAntigravitySchema injected placeholder reason onto empty
				// object schema and migrated minLength into description.
				require.Len(t, sent.Request.Tools, 1)
				require.Len(t, sent.Request.Tools[0].FunctionDeclarations, 2)
				pingDecl := sent.Request.Tools[0].FunctionDeclarations[0]
				require.Equal(t, "ping", pingDecl.Name)
				require.Contains(t, string(pingDecl.Parameters), `"reason"`)
				lookupDecl := sent.Request.Tools[0].FunctionDeclarations[1]
				require.Equal(t, "lookup", lookupDecl.Name)
				require.Contains(t, string(lookupDecl.Parameters), "[Constraint: minLen: 2]")

				// Inspect model turn parts for CallMemory ID/signature restoration and
				// family-specific unsigned sibling handling.
				var modelParts []capturedGeminiPart
				var userFuncRespParts []capturedGeminiPart
				for _, content := range sent.Request.Contents {
					if content.Role == "model" {
						modelParts = append(modelParts, content.Parts...)
					}
					for _, p := range content.Parts {
						if p.FunctionResponse != nil {
							userFuncRespParts = append(userFuncRespParts, p)
						}
					}
				}
				require.NotEmpty(t, modelParts)

				var calls []capturedGeminiPart
				for _, p := range modelParts {
					if p.FunctionCall != nil {
						calls = append(calls, p)
					}
				}
				require.Len(t, calls, 3)
				require.Equal(t, "up_call_signed", calls[0].FunctionCall.ID)
				require.Equal(t, "call-sig-1", calls[0].ThoughtSignature)

				require.Equal(t, "up_call_unsigned", calls[1].FunctionCall.ID)
				require.Empty(t, calls[1].ThoughtSignature, "known-unsigned sibling must not receive dummy signature")

				// Foreign-scheme CallMemory entry must be ignored, preserving client ID.
				require.Equal(t, "call_foreign", calls[2].FunctionCall.ID)
				if m.isClaude {
					require.Empty(t, calls[2].ThoughtSignature, "claude-* must never receive dummy thoughtSignature")
				} else {
					require.Equal(t, "skip_thought_signature_validator", calls[2].ThoughtSignature, "unknown unsigned call on gemini-* receives placeholder")
				}

				require.Len(t, userFuncRespParts, 3)
				require.Equal(t, "up_call_signed", userFuncRespParts[0].FunctionResponse.ID)
				require.Equal(t, "up_call_unsigned", userFuncRespParts[1].FunctionResponse.ID)
				require.Equal(t, "call_foreign", userFuncRespParts[2].FunctionResponse.ID)
				require.Contains(t, string(userFuncRespParts[0].FunctionResponse.Response), `"result":"pong"`)
			})
		}
	}
}

// TestAntigravityForwardConverted_CursorInputChatAndLegacyResponsesIngress
// submits a Cursor /v1/chat/completions payload lacking messages with top-level
// input, a legacy /v1/responses payload carrying messages, and a Chat tool named
// sessions_lookup. Single-hop conversion must preserve Cursor stream usage and
// reasoning effort, normalize legacy Responses messages, and retain raw tool names.
func TestAntigravityForwardConverted_CursorInputChatAndLegacyResponsesIngress(t *testing.T) {
	t.Run("cursor_input_chat_single_hop", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{antigravityCompatSuccessResponse()},
		}
		svc := newAntigravityCompatibilityFixture(
			googleforward.Options{MaxLineSize: 500 * 1024 * 1024, UseIRConversion: true},
			upstreamStub,
		)
		cursorBody := []byte(`{
			"model":"gemini-3.1-pro-high",
			"stream":true,
			"stream_options":{"include_usage":true},
			"reasoning_effort":"high",
			"stop":"END_NOW",
			"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Cursor input payload"}]}]
		}`)
		c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", cursorBody)

		res, err := svc.ForwardAsChatCompletions(
			t.Context(),
			gatewayhttp.NewGoogleBoundary(c, svc.Options, true),
			newAntigravityCompatProvider(capability.ProviderTypeOAuth),
			cursorBody,
			nil,
		)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, res.Stream)
		require.NotNil(t, res.ReasoningEffort)
		require.Equal(t, "high", *res.ReasoningEffort)
		require.Contains(t, rec.Body.String(), `"usage":`)
		require.Contains(t, rec.Body.String(), "data: [DONE]")

		require.Len(t, upstreamStub.requestBodies, 1)
		sent := decodeCapturedAntigravityEnvelope(t, upstreamStub.requestBodies[0])
		require.Len(t, sent.Request.Contents, 1)
		require.Equal(t, "Cursor input payload", sent.Request.Contents[0].Parts[0].Text)
	})

	t.Run("legacy_responses_messages_ingress", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{antigravityCompatSuccessResponse()},
		}
		svc := newAntigravityCompatibilityFixture(
			googleforward.Options{MaxLineSize: 500 * 1024 * 1024, UseIRConversion: true},
			upstreamStub,
		)
		legacyBody := []byte(`{
			"model":"claude-sonnet-4-5",
			"messages":[{"role":"user","content":"Legacy messages on /v1/responses"}]
		}`)
		c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/responses", legacyBody)

		res, err := svc.ForwardAsResponses(
			t.Context(),
			gatewayhttp.NewGoogleBoundary(c, svc.Options, true),
			newAntigravityCompatProvider(capability.ProviderTypeOAuth),
			legacyBody,
			nil,
		)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Len(t, upstreamStub.requestBodies, 1)
		sent := decodeCapturedAntigravityEnvelope(t, upstreamStub.requestBodies[0])
		require.Equal(t, "claude-sonnet-4-5", sent.Model)
		require.Equal(t, "Legacy messages on /v1/responses", sent.Request.Contents[0].Parts[0].Text)
	})

	t.Run("sessions_tool_preserved_without_oauth_obfuscation", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{antigravityCompatSuccessResponse()},
		}
		svc := newAntigravityCompatibilityFixture(
			googleforward.Options{MaxLineSize: 500 * 1024 * 1024, UseIRConversion: true},
			upstreamStub,
		)
		chatBody := []byte(`{
			"model":"gemini-3.1-pro-high",
			"messages":[{"role":"user","content":"Check session"}],
			"tools":[{"type":"function","function":{"name":"sessions_lookup","description":"Lookup session","parameters":{"type":"object","properties":{}}}}]
		}`)
		c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", chatBody)

		res, err := svc.ForwardAsChatCompletions(
			t.Context(),
			gatewayhttp.NewGoogleBoundary(c, svc.Options, true),
			newAntigravityCompatProvider(capability.ProviderTypeOAuth),
			chatBody,
			nil,
		)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Len(t, upstreamStub.requestBodies, 1)
		sent := decodeCapturedAntigravityEnvelope(t, upstreamStub.requestBodies[0])
		require.Len(t, sent.Request.Tools, 1)
		require.Len(t, sent.Request.Tools[0].FunctionDeclarations, 1)
		require.Equal(t, "sessions_lookup", sent.Request.Tools[0].FunctionDeclarations[0].Name)
	})
}

// TestAntigravityForwardConverted_ClientValidationAndWhitelistSkipSchedulerPenalty
// submits malformed JSON, blank models, "ultra" reasoning effort, non-OAuth
// providers, and base-only model whitelists across uncommitted JSON and
// pre-committed SSE modes. Every local rejection must emit a protocol-formatted
// 400 or 403 error and return MODEL_CAPABILITY_UNSUPPORTED only when UseIRConversion is enabled.
func TestAntigravityForwardConverted_ClientValidationAndWhitelistSkipSchedulerPenalty(t *testing.T) {
	cases := []struct {
		name           string              // subtest name
		source         protocol.ProtocolID // inbound client protocol
		body           []byte              // inbound request payload
		providerType   string              // provider type override
		whitelist      []string            // optional provider model_whitelist
		wantHTTPStatus int                 // expected uncommitted HTTP status
		wantSubstr     string              // expected client error message substring
	}{
		{
			name:           "invalid_json_messages",
			source:         protocol.ProtocolAnthropicMessages,
			body:           []byte(`{"model":`),
			providerType:   capability.ProviderTypeOAuth,
			wantHTTPStatus: http.StatusBadRequest,
			wantSubstr:     "Failed to parse request body",
		},
		{
			name:           "blank_model_responses",
			source:         protocol.ProtocolOpenAIResponses,
			body:           []byte(`{"model":"   ","input":"hi"}`),
			providerType:   capability.ProviderTypeOAuth,
			wantHTTPStatus: http.StatusBadRequest,
			wantSubstr:     "model is required",
		},
		{
			name:           "ultra_effort_messages",
			source:         protocol.ProtocolAnthropicMessages,
			body:           []byte(`{"model":"claude-opus-4-6-thinking","max_tokens":64,"output_config":{"effort":"ultra"},"messages":[{"role":"user","content":"hi"}]}`),
			providerType:   capability.ProviderTypeOAuth,
			wantHTTPStatus: http.StatusBadRequest,
			wantSubstr:     "is not supported; use",
		},
		{
			name:           "ultra_effort_responses",
			source:         protocol.ProtocolOpenAIResponses,
			body:           []byte(`{"model":"gemini-3.1-pro-high","reasoning":{"effort":"ultra"},"input":"hi"}`),
			providerType:   capability.ProviderTypeOAuth,
			wantHTTPStatus: http.StatusBadRequest,
			wantSubstr:     "is not supported; use",
		},
		{
			name:           "ultra_effort_chat",
			source:         protocol.ProtocolOpenAIChatCompletions,
			body:           []byte(`{"model":"gemini-3.1-pro-high","reasoning_effort":"ultra","messages":[{"role":"user","content":"hi"}]}`),
			providerType:   capability.ProviderTypeOAuth,
			wantHTTPStatus: http.StatusBadRequest,
			wantSubstr:     "is not supported; use",
		},
		{
			name:           "non_oauth_provider_rejected",
			source:         protocol.ProtocolOpenAIChatCompletions,
			body:           []byte(`{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hi"}]}`),
			providerType:   capability.ProviderTypeSetupToken,
			wantHTTPStatus: http.StatusBadRequest,
			wantSubstr:     "native OAuth provider required",
		},
		{
			name:           "thinking_suffix_denied_by_base_only_whitelist",
			source:         protocol.ProtocolAnthropicMessages,
			body:           []byte(`{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":512},"messages":[{"role":"user","content":"hi"}]}`),
			providerType:   capability.ProviderTypeOAuth,
			whitelist:      []string{"claude-sonnet-4-5"},
			wantHTTPStatus: http.StatusForbidden,
			wantSubstr:     "not in whitelist",
		},
	}

	for _, tc := range cases {
		for _, committedSSE := range []bool{false, true} {
			mode := "json"
			if committedSSE {
				mode = "committed_sse"
			}
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				upstreamStub := &queuedHTTPUpstreamStub{}
				svc := newAntigravityCompatibilityFixture(
					googleforward.Options{UseIRConversion: true},
					upstreamStub,
				)
				prov := newAntigravityCompatProvider(tc.providerType)
				if len(tc.whitelist) > 0 {
					prov.Record.Credentials["model_whitelist"] = tc.whitelist
				}

				path := antigravityPathForProtocol(tc.source)
				c, rec := newAntigravityCompatContext(http.MethodPost, path, tc.body)
				if committedSSE {
					c.Header("Content-Type", "text/event-stream")
					c.Status(http.StatusOK)
					c.Writer.WriteHeaderNow()
				}

				boundary := gatewayhttp.NewGoogleBoundary(c, svc.Options, true)
				var res *forwardcore.MessagesResult
				var err error
				switch tc.source {
				case protocol.ProtocolAnthropicMessages:
					res, err = svc.Forward(t.Context(), boundary, prov, tc.body, false)
				case protocol.ProtocolOpenAIResponses:
					res, err = svc.ForwardAsResponses(t.Context(), boundary, prov, tc.body, nil)
				default:
					res, err = svc.ForwardAsChatCompletions(t.Context(), boundary, prov, tc.body, nil)
				}

				require.Nil(t, res)
				require.Error(t, err)
				require.Equal(t, "MODEL_CAPABILITY_UNSUPPORTED", apperror.Reason(err))
				require.True(t, routing.IsModelAttributeError(err))
				require.Empty(t, upstreamStub.requestBodies, "local validation failure must not contact upstream")

				out := rec.Body.String()
				require.Contains(t, out, tc.wantSubstr)
				if committedSSE {
					require.Equal(t, http.StatusOK, rec.Code)
					if tc.source == protocol.ProtocolOpenAIResponses {
						require.Contains(t, out, "event: response.failed")
					} else {
						require.Contains(t, out, "event: error")
					}
				} else {
					require.Equal(t, tc.wantHTTPStatus, rec.Code)
				}
			})
		}
	}

	// Verify UseIRConversion == false preserves legacy error classification
	// (plain error without MODEL_CAPABILITY_UNSUPPORTED) and ForwardGemini native passthrough.
	t.Run("legacy_mode_and_native_gemini_invariance", func(t *testing.T) {
		legacySvc := newAntigravityCompatibilityFixture(googleforward.Options{UseIRConversion: false}, &queuedHTTPUpstreamStub{})
		prov := newAntigravityCompatProvider(capability.ProviderTypeOAuth)
		c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", []byte(`{"model":""}`))
		_, err := legacySvc.Forward(t.Context(), gatewayhttp.NewGoogleBoundary(c, legacySvc.Options, true), prov, []byte(`{"model":""}`), false)
		require.Error(t, err)
		require.False(t, routing.IsModelAttributeError(err))
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})
}

// TestAntigravityForwardConverted_UpstreamErrorsStickyFailoverAndStripEffort
// exercises Messages PromptTooLongError, Google project-config retryable 400
// failover, OpenAI 401 credential rejection, sticky rate-limit failover,
// pre-committed SSE passthrough rules, custom identity_patch_prompt settings,
// and StripEffort under UseIRConversion. Upstream error classification,
// runtime settings, and billing attribution must match Antigravity platform rules.
func TestAntigravityForwardConverted_UpstreamErrorsStickyFailoverAndStripEffort(t *testing.T) {
	t.Run("messages_prompt_too_long", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"X-Request-Id": {"req-ptl-42"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Prompt is too long: 250000 tokens"}}`)),
			}},
		}
		svc := newAntigravityCompatibilityFixture(googleforward.Options{UseIRConversion: true}, upstreamStub)
		body := []byte(`{"model":"claude-opus-4-6-thinking","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`)
		c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)

		res, err := svc.Forward(t.Context(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), newAntigravityCompatProvider(capability.ProviderTypeOAuth), body, false)
		require.Nil(t, res)
		var promptErr *antigravity.PromptTooLongError
		require.ErrorAs(t, err, &promptErr)
		require.Equal(t, http.StatusBadRequest, promptErr.StatusCode)
		require.Equal(t, "req-ptl-42", promptErr.RequestID)

		rawEvents, exists := c.Get(gatewayhttp.OpsUpstreamErrorsKey)
		require.True(t, exists)
		events, ok := rawEvents.([]*ops.OpsUpstreamErrorEvent)
		require.True(t, ok)
		require.Len(t, events, 1)
		require.Equal(t, "prompt_too_long", events[0].Kind)
	})

	t.Run("google_project_config_400_failover", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"X-Request-Id": {"req-cfg-400"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Invalid project resource name projects/bad-proj"}}`)),
			}},
		}
		svc := newAntigravityCompatibilityFixture(googleforward.Options{UseIRConversion: true}, upstreamStub)
		body := []byte(`{"model":"gemini-3.1-pro-high","input":"hello"}`)
		c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)

		res, err := svc.ForwardAsResponses(t.Context(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), newAntigravityCompatProvider(capability.ProviderTypeOAuth), body, nil)
		require.Nil(t, res)
		var failoverErr *forwardcore.UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.True(t, failoverErr.RetryableOnSameProvider)
	})

	t.Run("openai_401_credential_rejected", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{"X-Request-Id": {"req-auth-401"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Invalid authentication credentials"}}`)),
			}},
		}
		svc := newAntigravityCompatibilityFixture(googleforward.Options{UseIRConversion: true}, upstreamStub)
		body := []byte(`{"model":"gemini-3.1-pro-high","messages":[{"role":"user","content":"hello"}]}`)
		c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)

		res, err := svc.ForwardAsChatCompletions(t.Context(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), newAntigravityCompatProvider(capability.ProviderTypeOAuth), body, nil)
		require.Nil(t, res)
		var failoverErr *forwardcore.UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, forwardcore.GatewayFailureStageProviderAuth, failoverErr.Stage)
		require.Equal(t, forwardcore.AntigravityCredentialRejectedReason, failoverErr.Reason)
		require.Equal(t, forwardcore.NextProviderRetry, failoverErr.NextProviderAction)
		require.Empty(t, rec.Body.String())
	})

	t.Run("sticky_model_cooldown_sets_force_cache_billing", func(t *testing.T) {
		svc := newAntigravityCompatibilityFixture(googleforward.Options{UseIRConversion: true}, &queuedHTTPUpstreamStub{})
		prov := newAntigravityCompatProvider(capability.ProviderTypeOAuth)
		prov.Record.Extra = map[string]any{
			"model_rate_limits": map[string]any{
				"claude-opus-4-6-thinking": map[string]any{
					"rate_limit_reset_at": time.Now().Add(30 * time.Second).Format(time.RFC3339),
				},
			},
		}
		body := []byte(`{"model":"claude-opus-4-6-thinking","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)
		c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
		ctx := requeststate.WithPrefetchedStickySession(t.Context(), prov.Record.ID, 1)

		unified := &gatewayhttp.UnifiedTextExecutor{
			Antigravity:     &gatewayhttp.AntigravityExecutor{Runtime: svc},
			UseIRConversion: true,
		}
		res, err := unified.Messages(ctx, c, prov, body, "", "claude-opus-4-6-thinking")
		require.Nil(t, res)
		var failoverErr *forwardcore.UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
		require.True(t, failoverErr.ForceCacheBilling)
	})

	t.Run("committed_sse_upstream_400_writes_terminal_event", func(t *testing.T) {
		for _, source := range []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses} {
			upstreamStub := &queuedHTTPUpstreamStub{
				responses: []*http.Response{{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"X-Request-Id": {"req-400-sse"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"invalid tool parameter"}}`)),
				}},
			}
			svc := newAntigravityCompatibilityFixture(googleforward.Options{UseIRConversion: true}, upstreamStub)
			body := []byte(`{"model":"gemini-3.1-pro-high","stream":true,"input":"hello"}`)
			if source == protocol.ProtocolAnthropicMessages {
				body = []byte(`{"model":"gemini-3.1-pro-high","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			}
			c, rec := newAntigravityCompatContext(http.MethodPost, antigravityPathForProtocol(source), body)
			c.Header("Content-Type", "text/event-stream")
			c.Status(http.StatusOK)
			c.Writer.WriteHeaderNow()

			_, err := svc.ForwardConverted(t.Context(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), newAntigravityCompatProvider(capability.ProviderTypeOAuth), source, body, false)
			require.Error(t, err)
			if source == protocol.ProtocolOpenAIResponses {
				require.Contains(t, rec.Body.String(), "event: response.failed")
			} else {
				require.Contains(t, rec.Body.String(), "event: error")
			}
		}
	})

	t.Run("strip_effort_maps_alias_and_keeps_billing_effort", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{antigravityCompatSuccessResponse()},
		}
		svc := newAntigravityCompatibilityFixture(
			googleforward.Options{MaxLineSize: 500 * 1024 * 1024, UseIRConversion: true},
			upstreamStub,
		)
		prov := newAntigravityCompatProvider(capability.ProviderTypeOAuth)
		prov.Record.Credentials[providercore.EffortModelMappingCredentialKey] = map[string]any{
			"gemini-tier-alias": map[string]any{"high": "gemini-3-flash"},
		}
		prov.Record.Credentials[providercore.EffortModelMappingStripEffortCredentialKey] = true

		body := []byte(`{"model":"gemini-tier-alias","max_tokens":64,"output_config":{"effort":"high"},"messages":[{"role":"user","content":"strip check"}]}`)
		c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)

		res, err := svc.Forward(t.Context(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), prov, body, false)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.Equal(t, "gemini-tier-alias", res.Model)
		require.Equal(t, "gemini-3-flash", res.UpstreamModel)
		require.NotNil(t, res.ReasoningEffort)
		require.Equal(t, "high", *res.ReasoningEffort)

		require.Len(t, upstreamStub.requestBodies, 1)
		sent := decodeCapturedAntigravityEnvelope(t, upstreamStub.requestBodies[0])
		require.Equal(t, "gemini-3-flash", sent.Model)
		require.NotContains(t, string(sent.Request.GenerationConfig), "thinkingLevel")
	})

	t.Run("custom_identity_patch_prompt_honored_across_families", func(t *testing.T) {
		for _, model := range []string{"claude-sonnet-4-5", "gemini-2.5-flash"} {
			upstreamStub := &queuedHTTPUpstreamStub{
				responses: []*http.Response{antigravityCompatSuccessResponse()},
			}
			tokenProvider := newAntigravityTokenSourceForTest(&antigravityCompatTokenCache{token: "fresh-oauth-token"})
			svc := newAntigravityFixture(antigravityDependencies{
				tokenProvider: tokenProvider,
				httpUpstream:  upstreamStub,
				settingService: newExecutionReadersFixture(&antigravityCustomPromptSettingStub{
					prompt: "Custom operator Antigravity identity prompt.",
				}),
				options: fixtureOptions(&googleforward.Options{
					MaxLineSize:     500 * 1024 * 1024,
					UseIRConversion: true,
				}),
			})
			prov := newAntigravityCompatProvider(capability.ProviderTypeOAuth)
			body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hello"}]}`)
			c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/chat/completions", body)

			res, err := svc.ForwardAsChatCompletions(t.Context(), gatewayhttp.NewGoogleBoundary(c, svc.Options, true), prov, body, nil)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Len(t, upstreamStub.requestBodies, 1)
			sent := decodeCapturedAntigravityEnvelope(t, upstreamStub.requestBodies[0])
			require.NotEmpty(t, sent.Request.SystemInstruction.Parts)
			require.Equal(t, "Custom operator Antigravity identity prompt.", sent.Request.SystemInstruction.Parts[0].Text)
		}
	})

	t.Run("committed_sse_messages_applies_passthrough_rule_and_error_detail", func(t *testing.T) {
		upstreamStub := &queuedHTTPUpstreamStub{
			responses: []*http.Response{{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"X-Request-Id": {"req-pt-rule"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"vendor_specific_quota_gate: blocked"}}`)),
			}},
		}
		svc := newAntigravityCompatibilityFixture(
			googleforward.Options{
				UseIRConversion:      true,
				LogErrorBody:         true,
				LogErrorBodyMaxBytes: 512,
			},
			upstreamStub,
		)
		body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
		c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/messages", body)
		respCode := http.StatusTooManyRequests
		customMsg := "Mapped by administrator passthrough rule"
		gatewayhttp.BindErrorPassthroughService(c, gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{{
			ID:             11,
			Name:           "antigravity-gate-rule",
			Enabled:        true,
			Platforms:      []string{capability.PlatformAntigravity},
			MatchMode:      errorpolicy.MatchModeAll,
			ErrorCodes:     []int{http.StatusBadRequest},
			Keywords:       []string{"vendor_specific_quota_gate"},
			ResponseCode:   &respCode,
			CustomMessage:  &customMsg,
			SkipMonitoring: true,
		}}))
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		c.Writer.WriteHeaderNow()

		_, err := svc.ForwardConverted(
			t.Context(),
			gatewayhttp.NewGoogleBoundary(c, svc.Options, true),
			newAntigravityCompatProvider(capability.ProviderTypeOAuth),
			protocol.ProtocolAnthropicMessages,
			body,
			false,
		)
		require.Error(t, err)
		out := rec.Body.String()
		require.Contains(t, out, "event: error")
		require.Contains(t, out, `"type":"upstream_error"`)
		require.Contains(t, out, `"message":"Mapped by administrator passthrough rule"`)

		streamErr, hasStreamErr := gatewayhttp.GetOpsStreamError(c)
		require.True(t, hasStreamErr)
		require.Equal(t, http.StatusTooManyRequests, streamErr.IntendedStatus)
		require.True(t, streamErr.SkipMonitoring)

		rawEvents, exists := c.Get(gatewayhttp.OpsUpstreamErrorsKey)
		require.True(t, exists)
		events, ok := rawEvents.([]*ops.OpsUpstreamErrorEvent)
		require.True(t, ok)
		require.Len(t, events, 1)
		require.Equal(t, "http_error", events[0].Kind)
		require.Contains(t, events[0].Detail, "vendor_specific_quota_gate")
	})
}

// GetValue returns s.prompt for SettingKeyIdentityPatchPrompt and ErrSettingNotFound otherwise.
func (s *antigravityCustomPromptSettingStub) GetValue(_ context.Context, key string) (string, error) {
	if key == gateway.SettingKeyIdentityPatchPrompt {
		return s.prompt, nil
	}
	return "", settingscore.ErrSettingNotFound
}

// decodeCapturedAntigravityEnvelope parses raw v1internal JSON bytes into a
// typed capturedAntigravityEnvelope using encoding/json/v2.
func decodeCapturedAntigravityEnvelope(t *testing.T, raw []byte) capturedAntigravityEnvelope {
	t.Helper()
	var env capturedAntigravityEnvelope
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	require.NoError(t, json.UnmarshalDecode(dec, &env))
	return env
}

// antigravityPathForProtocol returns the canonical gateway HTTP path for source.
func antigravityPathForProtocol(source protocol.ProtocolID) string {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		return "/v1/messages"
	case protocol.ProtocolOpenAIResponses:
		return "/v1/responses"
	default:
		return "/v1/chat/completions"
	}
}

// buildAntigravityMultiTurnFixtureBody constructs a multi-turn client request
// containing system text, empty-object and constrained-string tool schemas,
// prior reasoning carrier, three parallel tool calls, and three corresponding
// tool results for source. Claude models select claudeCarrier while Gemini
// models select geminiCarrier so matching-scheme replay unpacking is exercised.
func buildAntigravityMultiTurnFixtureBody(
	source protocol.ProtocolID,
	model string,
	isClaude bool,
	claudeCarrier, geminiCarrier string,
) []byte {
	carrier := geminiCarrier
	if isClaude {
		carrier = claudeCarrier
	}
	switch source {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"` + model + `",
			"max_tokens":2048,
			"system":[{"type":"text","text":"Follow repo instructions."}],
			"thinking":{"type":"adaptive"},
			"tools":[
				{"name":"ping","description":"Ping host","input_schema":{"type":"object","properties":{}}},
				{"name":"lookup","description":"Lookup item","input_schema":{"type":"object","properties":{"q":{"type":"string","minLength":2}},"required":["q"]}}
			],
			"messages":[
				{"role":"user","content":"Check all three"},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"prior reasoning","signature":"` + carrier + `"},
					{"type":"tool_use","id":"call_signed","name":"ping","input":{}},
					{"type":"tool_use","id":"call_unsigned_sibling","name":"lookup","input":{"q":"go"}},
					{"type":"tool_use","id":"call_foreign","name":"lookup","input":{"q":"ir"}}
				]},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"call_signed","content":"pong"},
					{"type":"tool_result","tool_use_id":"call_unsigned_sibling","content":"found go"},
					{"type":"tool_result","tool_use_id":"call_foreign","content":"found ir"}
				]}
			]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"` + model + `",
			"instructions":"Follow repo instructions.",
			"reasoning":{"effort":"high"},
			"tools":[
				{"type":"function","name":"ping","description":"Ping host","parameters":{"type":"object","properties":{}}},
				{"type":"function","name":"lookup","description":"Lookup item","parameters":{"type":"object","properties":{"q":{"type":"string","minLength":2}},"required":["q"]}}
			],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Check all three"}]},
				{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"prior reasoning"}],"encrypted_content":"` + carrier + `"},
				{"type":"function_call","call_id":"call_signed","name":"ping","arguments":"{}"},
				{"type":"function_call","call_id":"call_unsigned_sibling","name":"lookup","arguments":"{\"q\":\"go\"}"},
				{"type":"function_call","call_id":"call_foreign","name":"lookup","arguments":"{\"q\":\"ir\"}"},
				{"type":"function_call_output","call_id":"call_signed","output":"pong"},
				{"type":"function_call_output","call_id":"call_unsigned_sibling","output":"found go"},
				{"type":"function_call_output","call_id":"call_foreign","output":"found ir"}
			]
		}`)
	default:
		return []byte(`{
			"model":"` + model + `",
			"reasoning_effort":"high",
			"tools":[
				{"type":"function","function":{"name":"ping","description":"Ping host","parameters":{"type":"object","properties":{}}}},
				{"type":"function","function":{"name":"lookup","description":"Lookup item","parameters":{"type":"object","properties":{"q":{"type":"string","minLength":2}},"required":["q"]}}}
			],
			"messages":[
				{"role":"system","content":"Follow repo instructions."},
				{"role":"user","content":"Check all three"},
				{"role":"assistant","reasoning_content":"prior reasoning","tool_calls":[
					{"id":"call_signed","type":"function","function":{"name":"ping","arguments":"{}"}},
					{"id":"call_unsigned_sibling","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"go\"}"}},
					{"id":"call_foreign","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"ir\"}"}}
				]},
				{"role":"tool","tool_call_id":"call_signed","content":"pong"},
				{"role":"tool","tool_call_id":"call_unsigned_sibling","content":"found go"},
				{"role":"tool","tool_call_id":"call_foreign","content":"found ir"}
			]
		}`)
	}
}
