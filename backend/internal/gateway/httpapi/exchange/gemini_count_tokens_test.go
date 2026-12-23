package exchange

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/messages"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/search"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// gemini_count_tokens_test.go verifies cross-protocol Gemini :countTokens
// dispatch across local token estimation, unsupported 404 boundaries, OpenAI
// /v1/responses/input_tokens with OAuth scope fallback, and Anthropic
// /v1/messages/count_tokens conversion. Both direct GenerateContent bodies and
// wrapped generateContentRequest envelopes must return Google {"totalTokens": N}
// payloads or Google error responses without leaking target wire shapes.

// TestForwardConvertedGeminiCountTokens_LocalAndUnsupportedPlatforms exercises
// Grok, Kimi, Zhipu, DeepSeek, MiniMax, OpenCode, Qoder, and Bedrock providers
// across both wrapped generateContentRequest and direct contents payloads.
// Local-estimate platforms must return 200 {"totalTokens": N} without network
// calls, while Qoder and Bedrock must return 404 NOT_FOUND Google errors.
func TestForwardConvertedGeminiCountTokens_LocalAndUnsupportedPlatforms(t *testing.T) {
	bodies := []struct {
		label string // payload wrapper variant label
		raw   []byte // incoming Gemini countTokens JSON bytes
	}{
		{
			label: "direct_contents",
			raw:   []byte(`{"systemInstruction":{"parts":[{"text":"Be brief"}]},"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}`),
		},
		{
			label: "wrapped_generate_content_request",
			raw:   []byte(`{"generateContentRequest":{"model":"models/gemini-2.5-pro","systemInstruction":{"parts":[{"text":"Be brief"}]},"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}}`),
		},
	}

	targets := []struct {
		name     string // subtest target label
		platform string // provider platform ID
		provType string // provider credential type
		want404  bool   // whether 404 NOT_FOUND is expected
	}{
		{name: "grok", platform: capability.PlatformGrok, provType: "apikey"},
		{name: "kimi", platform: capability.PlatformKimi, provType: "apikey"},
		{name: "zhipu", platform: capability.PlatformZhipu, provType: "apikey"},
		{name: "deepseek", platform: capability.PlatformDeepseek, provType: "apikey"},
		{name: "minimax", platform: capability.PlatformMinimax, provType: "apikey"},
		{name: "opencode", platform: capability.PlatformOpenCode, provType: "apikey"},
		{name: "qoder", platform: capability.PlatformQoder, provType: "apikey", want404: true},
		{name: "bedrock", platform: capability.PlatformAnthropic, provType: "bedrock", want404: true},
	}

	for _, targetCase := range targets {
		for _, bodyCase := range bodies {
			t.Run(targetCase.name+"/"+bodyCase.label, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
				target := gatewayadapter.NewExecutionProvider(&provider.Record{
					ID:       11,
					Platform: targetCase.platform,
					Type:     targetCase.provType,
				})
				transport := &auxiliaryHTTPRecorder{}
				auxiliary := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: transport})

				err := ForwardConvertedGeminiCountTokens(
					context.Background(),
					c,
					target,
					bodyCase.raw,
					"gemini-2.5-pro",
					"public-model",
					nil,
					auxiliary,
				)
				require.NoError(t, err)
				require.Nil(t, transport.lastReq)

				if targetCase.want404 {
					require.Equal(t, http.StatusNotFound, rec.Code)
					require.Equal(t, "NOT_FOUND", gjson.GetBytes(rec.Body.Bytes(), "error.status").String())
				} else {
					require.Equal(t, http.StatusOK, rec.Code)
					require.Positive(t, gjson.GetBytes(rec.Body.Bytes(), "totalTokens").Int())
					require.False(t, gjson.GetBytes(rec.Body.Bytes(), "input_tokens").Exists())
				}
			})
		}
	}
}

// TestForwardConvertedGeminiCountTokens_OpenAIAndAnthropicUpstreams exercises
// converted Gemini countTokens dispatch across OpenAI API-key, OpenAI OAuth,
// OpenCode, custom-relay, and non-Bedrock Anthropic targets. Official OpenAI
// and Anthropic counting must translate upstream input_tokens into Google
// {"totalTokens": N}, while OAuth scope rejections, OpenCode, and custom relays
// estimate locally and transport/HTTP 5xx errors return failover signals.
func TestForwardConvertedGeminiCountTokens_OpenAIAndAnthropicUpstreams(t *testing.T) {
	geminiCountBody := []byte(`{
		"generateContentRequest": {
			"model": "models/gemini-2.5-pro",
			"systemInstruction": {"parts": [{"text": "Count tokens accurately."}]},
			"contents": [
				{"role": "user", "parts": [{"text": "ping"}]},
				{"role": "model", "parts": [
					{"thought": true, "text": "plan", "thoughtSignature": "trc1:anthropic:eyJkIjoic2lnLTEifQ"},
					{"functionCall": {"id": "call_1", "name": "lookup", "args": {"seq": 9007199254740993}}}
				]},
				{"role": "user", "parts": [
					{"functionResponse": {"id": "call_1", "name": "lookup", "response": {"output": "pong"}}}
				]}
			],
			"tools": [{"functionDeclarations": [{"name": "lookup", "parameters": {"type": "object", "properties": {"seq": {"type": "integer", "minimum": 9007199254740993}}}}]}]
		}
	}`)

	t.Run("openai_apikey_translates_input_tokens_to_totalTokens", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		transport := &auxiliaryHTTPRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"object":"response.input_tokens","input_tokens":64}`)),
			},
		}
		auxiliary := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: transport})
		target := gatewayadapter.NewExecutionProvider(&provider.Record{
			ID:       21,
			Platform: capability.PlatformOpenAI,
			Type:     "apikey",
			Credentials: map[string]any{
				"api_key":       "sk-openai-test",
				"model_mapping": map[string]any{"gpt-alias": "gpt-5.4"},
			},
		})

		err := ForwardConvertedGeminiCountTokens(context.Background(), c, target, geminiCountBody, "gemini-2.5-pro", "gpt-alias", nil, auxiliary)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.JSONEq(t, `{"totalTokens":64}`, rec.Body.String())
		require.NotNil(t, transport.lastReq)
		require.Contains(t, transport.lastReq.URL.Path, "/v1/responses/input_tokens")
		require.Equal(t, "gpt-5.4", gjson.GetBytes(transport.lastBody, "model").String())
		require.Contains(t, string(transport.lastBody), "9007199254740993")
	})

	t.Run("openai_oauth_missing_scope_falls_back_to_local_totalTokens", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		transport := &auxiliaryHTTPRecorder{
			resp: &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"missing_scope","message":"Missing scopes: api.responses.write"}}`)),
			},
		}
		auxiliary := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: transport})
		target := gatewayadapter.NewExecutionProvider(&provider.Record{
			ID:          22,
			Platform:    capability.PlatformOpenAI,
			Type:        "oauth",
			Credentials: map[string]any{"access_token": "oauth-tok"},
		})

		err := ForwardConvertedGeminiCountTokens(context.Background(), c, target, geminiCountBody, "gemini-2.5-pro", "gpt-5.4", nil, auxiliary)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Positive(t, gjson.GetBytes(rec.Body.Bytes(), "totalTokens").Int())
	})

	t.Run("anthropic_apikey_converts_to_messages_count_tokens_and_omits_signatures", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		transport := &auxiliaryHTTPRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"input_tokens":83}`)),
			},
		}
		messages := NewMessagesExecutor(messages.NewRuntime(messages.Dependencies{
			Credentials: &provider.MessageCredentialSource{},
			Transport:   transport,
			Search:      search.NewSearchTools(nil, nil),
		}, messages.Options{Configured: true, ResponseReadLimit: 1 << 20}), nil)
		target := gatewayadapter.NewExecutionProvider(&provider.Record{
			ID:       23,
			Platform: capability.PlatformAnthropic,
			Type:     "apikey",
			Credentials: map[string]any{
				"api_key":       "sk-ant-test",
				"model_mapping": map[string]any{"claude-alias": "claude-sonnet-4-5"},
			},
		})

		err := ForwardConvertedGeminiCountTokens(context.Background(), c, target, geminiCountBody, "gemini-2.5-pro", "claude-alias", messages, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, rec.Code)
		require.JSONEq(t, `{"totalTokens":83}`, rec.Body.String())
		require.NotNil(t, transport.lastReq)
		require.Contains(t, transport.lastReq.URL.Path, "/v1/messages/count_tokens")
		require.Equal(t, "claude-sonnet-4-5", gjson.GetBytes(transport.lastBody, "model").String())
		require.NotContains(t, string(transport.lastBody), "sig-1")
		require.NotContains(t, string(transport.lastBody), `"max_tokens"`)
		require.NotContains(t, string(transport.lastBody), `"stream"`)
	})

	t.Run("opencode_and_custom_openai_relay_estimate_locally_while_transport_error_fails_over", func(t *testing.T) {
		// OpenCode Gemini models have no upstream :countTokens URL and must estimate locally.
		recOC := httptest.NewRecorder()
		cOC, _ := gin.CreateTestContext(recOC)
		cOC.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:countTokens", nil)
		ocTarget := gatewayadapter.NewExecutionProvider(&provider.Record{
			ID:       31,
			Platform: capability.PlatformOpenCode,
			Type:     "apikey",
		})
		require.NoError(t, ForwardConvertedGeminiCountTokens(context.Background(), cOC, ocTarget, geminiCountBody, "gemini-2.5-flash", "gemini-2.5-flash", nil, nil))
		require.Equal(t, http.StatusOK, recOC.Code)
		require.Positive(t, gjson.GetBytes(recOC.Body.Bytes(), "totalTokens").Int())

		// Non-official custom base_url OpenAI relays estimate locally without an HTTP call.
		recCustom := httptest.NewRecorder()
		cCustom, _ := gin.CreateTestContext(recCustom)
		cCustom.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		customTransport := &auxiliaryHTTPRecorder{}
		customAux := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: customTransport})
		customOpenAI := gatewayadapter.NewExecutionProvider(&provider.Record{
			ID:       32,
			Platform: capability.PlatformOpenAI,
			Type:     "apikey",
			Credentials: map[string]any{
				"api_key":  "sk-relay",
				"base_url": "https://relay.example.invalid/v1",
			},
		})
		require.NoError(t, ForwardConvertedGeminiCountTokens(context.Background(), cCustom, customOpenAI, geminiCountBody, "gemini-2.5-pro", "gpt-5.4", nil, customAux))
		require.Equal(t, http.StatusOK, recCustom.Code)
		require.Positive(t, gjson.GetBytes(recCustom.Body.Bytes(), "totalTokens").Int())
		require.Nil(t, customTransport.lastReq, "custom base_url relay must estimate locally without calling input_tokens")

		// Official OpenAI transport failures return UpstreamFailoverError unwritten so multi-provider groups fail over.
		recFail := httptest.NewRecorder()
		cFail, _ := gin.CreateTestContext(recFail)
		cFail.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		failAux := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: &auxiliaryHTTPRecorder{err: errors.New("dial timeout")}})
		officialOpenAI := gatewayadapter.NewExecutionProvider(&provider.Record{
			ID:          33,
			Platform:    capability.PlatformOpenAI,
			Type:        "apikey",
			Credentials: map[string]any{"api_key": "sk-official"},
		})
		err := ForwardConvertedGeminiCountTokens(context.Background(), cFail, officialOpenAI, geminiCountBody, "gemini-2.5-pro", "gpt-5.4", nil, failAux)
		var failoverErr *failover.UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, capability.PlatformOpenAI, failoverErr.Platform)
		require.False(t, cFail.Writer.Written())

		// Official OpenAI HTTP 503 failover preserves Platform=openai on UpstreamFailoverError.
		recHTTPFail := httptest.NewRecorder()
		cHTTPFail, _ := gin.CreateTestContext(recHTTPFail)
		cHTTPFail.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-pro:countTokens", nil)
		httpFailAux := newAuxiliaryFixture(auxiliaryFixtureInputs{
			transport: &auxiliaryHTTPRecorder{
				resp: &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"overloaded"}}`)),
				},
			},
		})
		err = ForwardConvertedGeminiCountTokens(context.Background(), cHTTPFail, officialOpenAI, geminiCountBody, "gemini-2.5-pro", "gpt-5.4", nil, httpFailAux)
		var httpFailoverErr *failover.UpstreamFailoverError
		require.ErrorAs(t, err, &httpFailoverErr)
		require.Equal(t, capability.PlatformOpenAI, httpFailoverErr.Platform)
		require.False(t, cHTTPFail.Writer.Written())
	})
}
