package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// TestChatCompletionsCapturesFunctionToolUse verifies that admitted Chat bodies
// carry function-tool use into selection context. Plain text and custom-only
// requests leave that requirement unset for the native route.
func TestChatCompletionsCapturesFunctionToolUse(t *testing.T) {
	tests := []struct {
		name string // ingress fixture label
		body string // admitted Chat request
		want bool   // function-tool requirement
	}{
		{"text", `{"model":"gpt-6.2-astra","messages":[{"role":"user","content":"hello"}]}`, false},
		{"custom", `{"model":"gpt-6.2-astra","tools":[{"type":"custom","custom":{"name":"freeform"}}]}`, false},
		{"function", `{"model":"gpt-6.2-astra","tools":[{"type":"function","function":{"name":"lookup"}}]}`, true},
		{"legacy", `{"model":"gpt-6.2-sol","functions":[{"name":"lookup"}]}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			probe, handler, c, _, _ := newOpenAITextEntryProbe(t, tt.body)
			handler.ChatCompletions(c)
			require.NotNil(t, probe.call)
			require.Equal(t, tt.want, requeststate.ChatFunctionToolsRequired(c.Request.Context()))
		})
	}
}

// TestOpenAITextEntriesRejectDuplicateAndCaseVariantPayloads submits the
// security report's duplicate-model Messages PoC, Unicode-escaped duplicates,
// compact-trigger duplicates, and uppercase protocol variants across Messages,
// Chat, and Responses while preserving 403 protocol-gate precedence.
func TestOpenAITextEntriesRejectDuplicateAndCaseVariantPayloads(t *testing.T) {
	pocMessages := `{"model":"claude-3-5-haiku-20241022","max_tokens":64,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"step"},{"type":"text","text":"ok"}]},{"role":"user","content":"hi"}],"model":"claude-opus-4-8"}`

	for _, payload := range []string{
		pocMessages,
		`{"model":"claude-haiku-4-5","mo\u0064el":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"claude-haiku-4-5","Model":"claude-opus-4-6","messages":[{"role":"user","content":"hi"}]}`,
		"{\"model\":\"claude-haiku-4-5\",\"max_tokens\":1,\"max_to\u212Aens\":999,\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}",
		`{"model":"claude-haiku-4-5","Messages":[{"role":"user","content":"blocked"}]}`,
		"{\"model\":\"claude-haiku-4-5\",\"me\u017F\u017Fages\":[{\"role\":\"user\",\"content\":\"blocked\"}]}",
	} {
		probe, handler, c, w, _ := newOpenAITextEntryProbe(t, payload)
		c.Request.URL.Path = "/v1/messages"
		handler.Messages(c)
		require.Equal(t, http.StatusBadRequest, w.Code, payload)
		require.Contains(t, w.Body.String(), "JSON key", payload)
		require.Nil(t, probe.call)

		chatProbe, chatHandler, chatCtx, chatRec, _ := newOpenAITextEntryProbe(t, payload)
		chatCtx.Request.URL.Path = "/v1/chat/completions"
		chatHandler.ChatCompletions(chatCtx)
		require.Equal(t, http.StatusBadRequest, chatRec.Code, payload)
		require.Contains(t, chatRec.Body.String(), "JSON key", payload)
		require.Nil(t, chatProbe.call)
	}

	extProbe, extHandler, extCtx, extRec, _ := newOpenAITextEntryProbe(t, `{"model":"gpt-6.2-astra","clientinfo":"custom-sdk","messages":[{"role":"user","content":"hello"}]}`)
	extCtx.Request.URL.Path = "/v1/chat/completions"
	extHandler.ChatCompletions(extCtx)
	require.Equal(t, http.StatusOK, extRec.Code)
	require.NotNil(t, extProbe.call)

	for _, payload := range []string{
		`{"model":"gpt-5-mini","input":"hi","model":"gpt-5.4"}`,
		`{"model":"gpt-5-mini","input":[{"type":"compaction_trigger"}],"model":"gpt-5.4"}`,
		`{"model":"gpt-5-mini","Previous_Response_Id":"resp_foreign","input":"hi"}`,
	} {
		probe, handler, c, w, _ := newOpenAITextEntryProbe(t, payload)
		c.Request.URL.Path = "/v1/responses"
		handler.Responses(c)
		require.Equal(t, http.StatusBadRequest, w.Code, payload)
		require.Nil(t, probe.call)
	}

	deniedProbe, deniedHandler, deniedCtx, deniedRec, reader := newOpenAITextEntryProbe(t, pocMessages)
	deniedProbe.key.Group = &routing.Group{}
	deniedCtx.Request.URL.Path = "/v1/messages"
	deniedHandler.Messages(deniedCtx)
	require.Equal(t, http.StatusForbidden, deniedRec.Code)
	require.Zero(t, reader.reads)
	require.Nil(t, deniedProbe.call)
}

// TestOpenAITextEntriesPreserveValidationBoundaryErrors checks empty, single-BOM,
// double-BOM, non-object, trailing-JSON, oversized, and Compact normalization
// inputs across Responses, Messages, and ChatCompletions error envelopes.
func TestOpenAITextEntriesPreserveValidationBoundaryErrors(t *testing.T) {
	cases := []struct {
		name        string // boundary fixture label
		body        string // raw client request body
		wantMessage string // exact error message
	}{
		{name: "empty", body: "", wantMessage: "Request body is empty"},
		{name: "single_bom", body: "\xef\xbb\xbf", wantMessage: "Request body is empty"},
		{name: "double_bom", body: "\xef\xbb\xbf\xef\xbb\xbf{\"model\":\"gpt-5\",\"input\":\"hi\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}", wantMessage: "Failed to parse request body"},
		{name: "array", body: "[]", wantMessage: "Failed to parse request body"},
		{name: "null", body: "null", wantMessage: "Failed to parse request body"},
		{name: "trailing_json", body: `{"model":"gpt-5"}{}`, wantMessage: "Failed to parse request body"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			respProbe, respHandler, respCtx, respRec, _ := newOpenAITextEntryProbe(t, tc.body)
			respCtx.Request.URL.Path = "/v1/responses"
			respHandler.Responses(respCtx)
			require.Equal(t, http.StatusBadRequest, respRec.Code)
			require.Equal(t, "invalid_request_error", gjson.GetBytes(respRec.Body.Bytes(), "error.type").String())
			require.Equal(t, tc.wantMessage, gjson.GetBytes(respRec.Body.Bytes(), "error.message").String())
			require.Empty(t, gjson.GetBytes(respRec.Body.Bytes(), "type").String())
			require.Nil(t, respProbe.call)

			chatProbe, chatHandler, chatCtx, chatRec, _ := newOpenAITextEntryProbe(t, tc.body)
			chatCtx.Request.URL.Path = "/v1/chat/completions"
			chatHandler.ChatCompletions(chatCtx)
			require.Equal(t, http.StatusBadRequest, chatRec.Code)
			require.Equal(t, "invalid_request_error", gjson.GetBytes(chatRec.Body.Bytes(), "error.type").String())
			require.Equal(t, tc.wantMessage, gjson.GetBytes(chatRec.Body.Bytes(), "error.message").String())
			require.Empty(t, gjson.GetBytes(chatRec.Body.Bytes(), "type").String())
			require.Nil(t, chatProbe.call)

			msgProbe, msgHandler, msgCtx, msgRec, _ := newOpenAITextEntryProbe(t, tc.body)
			msgCtx.Request.URL.Path = "/v1/messages"
			msgHandler.Messages(msgCtx)
			require.Equal(t, http.StatusBadRequest, msgRec.Code)
			require.Equal(t, "error", gjson.GetBytes(msgRec.Body.Bytes(), "type").String())
			require.Equal(t, "invalid_request_error", gjson.GetBytes(msgRec.Body.Bytes(), "error.type").String())
			require.Equal(t, tc.wantMessage, gjson.GetBytes(msgRec.Body.Bytes(), "error.message").String())
			require.Nil(t, msgProbe.call)
		})
	}

	t.Run("max_bytes_413", func(t *testing.T) {
		oversized := `{"model":"gpt-5","input":"` + strings.Repeat("x", 128) + `"}`
		_, respHandler, respCtx, respRec, _ := newOpenAITextEntryProbe(t, oversized)
		respCtx.Request.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader(oversized)), 16)
		respHandler.Responses(respCtx)
		require.Equal(t, http.StatusRequestEntityTooLarge, respRec.Code)
		require.Equal(t, gatewayhttp.BodyTooLargeMessage(16), gjson.GetBytes(respRec.Body.Bytes(), "error.message").String())

		_, msgHandler, msgCtx, msgRec, _ := newOpenAITextEntryProbe(t, oversized)
		msgCtx.Request.URL.Path = "/v1/messages"
		msgCtx.Request.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader(oversized)), 16)
		msgHandler.Messages(msgCtx)
		require.Equal(t, http.StatusRequestEntityTooLarge, msgRec.Code)
		require.Equal(t, "error", gjson.GetBytes(msgRec.Body.Bytes(), "type").String())
		require.Equal(t, gatewayhttp.BodyTooLargeMessage(16), gjson.GetBytes(msgRec.Body.Bytes(), "error.message").String())
	})

	t.Run("compact_normalization_error_preserved", func(t *testing.T) {
		probe, handler, c, rec, _ := newOpenAITextEntryProbe(t, `[]`)
		c.Request.URL.Path = "/v1/responses/compact"
		handler.Responses(c)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Equal(t, "Failed to parse request body", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
		require.Nil(t, probe.call)
	})
}
