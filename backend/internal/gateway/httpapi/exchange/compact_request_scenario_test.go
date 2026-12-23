package exchange

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// TestIsOpenAILegacyCompactPath compares ordinary Responses with Compact roots
// and descendants under supported aliases. Recognition must include the legacy
// paths and trailing slash while tolerating nil context and excluding the ordinary root.
func TestIsOpenAILegacyCompactPath(t *testing.T) {
	require.False(t, gatewayhttp.IsOpenAIResponsesCompactPath(nil))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
	require.True(t, gatewayhttp.IsOpenAIResponsesCompactPath(c))

	c.Request = httptest.NewRequest(http.MethodPost, "/responses/compact/", nil)
	require.True(t, gatewayhttp.IsOpenAIResponsesCompactPath(c))

	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact/detail", nil)
	require.True(t, gatewayhttp.IsOpenAIResponsesCompactPath(c))

	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	require.False(t, gatewayhttp.IsOpenAIResponsesCompactPath(c))
}

// TestSupplementCompactionItemFromSSE_Gating checks compact-only supplementation and avoids duplicate compaction items.
// Ordinary paths and already complete output must remain unchanged, while a
// Compact terminal result missing its captured item gains that item's type and encrypted content.
func TestSupplementCompactionItemFromSSE_Gating(t *testing.T) {
	bodyText := `data: {"type":"response.output_item.done","item":{"id":"cmp_g","type":"compaction","encrypted_content":"g"}}` + "\n"

	// Ordinary Responses output bypasses Compact recovery, so a separately seen
	// compaction item must not alter this terminal body on an unmarked route.
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	finalResponse := []byte(`{"id":"r1","output":[{"type":"message"}]}`)
	require.Equal(t, string(finalResponse), string(protocolopenai.SupplementCompactionItemFromSSE(gatewayhttp.IsOpenAIResponsesCompactPath(c), finalResponse, bodyText)))

	// A terminal body already carrying compaction supplies its own result.
	// The captured SSE item must not add a second compaction payload to that body.
	c2, _ := newCompactBridgeTestContext(t, false)
	already := []byte(`{"id":"r2","output":[{"type":"compaction","encrypted_content":"x"}]}`)
	require.Equal(t, string(already), string(protocolopenai.SupplementCompactionItemFromSSE(gatewayhttp.IsOpenAIResponsesCompactPath(c2), already, bodyText)))

	// Supply terminal output that omits the captured compaction item. Supplementation
	// must append it after the message so the saved encrypted result becomes available.
	missing := []byte(`{"id":"r3","output":[{"type":"message"}]}`)
	patched := protocolopenai.SupplementCompactionItemFromSSE(gatewayhttp.IsOpenAIResponsesCompactPath(c2), missing, bodyText)
	items := gjson.GetBytes(patched, "output").Array()
	require.Len(t, items, 2)
	require.Equal(t, "compaction", items[1].Get("type").String())
	require.Equal(t, "g", items[1].Get("encrypted_content").String())
}

// TestNormalizeOpenAICompactRequestBodyPreservesServiceTier supplies priority tier
// with request-scoped fields excluded from Compact. The codec must retain
// model and service_tier while removing prompt_cache_key, store, and stream.
func TestNormalizeOpenAICompactRequestBodyPreservesServiceTier(t *testing.T) {
	body := []byte(`{
		"model":"gpt-5.6-sol",
		"input":[{"type":"message","role":"user","content":"hello"}],
		"service_tier":"priority",
		"prompt_cache_key":"compact-cache-key",
		"store":false,
		"stream":true
	}`)

	normalized, changed, err := openai.NormalizeOpenAICompactRequestBody(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "gpt-5.6-sol", gjson.GetBytes(normalized, "model").String())
	require.Equal(t, "priority", gjson.GetBytes(normalized, "service_tier").String())
	require.False(t, gjson.GetBytes(normalized, "prompt_cache_key").Exists())
	require.False(t, gjson.GetBytes(normalized, "store").Exists())
	require.False(t, gjson.GetBytes(normalized, "stream").Exists())
}

// TestNormalizeOpenAICompactRequestBodyPreservesCurrentCodexPayloadFields exercises
// tools, parallel-call intent, reasoning, text, and previous-response input.
// The codec must keep those asserted fields and model while dropping the
// request-scoped store, stream, and prompt-cache key.
func TestNormalizeOpenAICompactRequestBodyPreservesCurrentCodexPayloadFields(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","input":[{"type":"message","role":"user","content":"compact me"}],"instructions":"compact-test","tools":[{"type":"function","name":"shell"}],"parallel_tool_calls":true,"reasoning":{"effort":"high"},"text":{"verbosity":"low"},"previous_response_id":"resp_123","store":true,"stream":true,"prompt_cache_key":"cache_123"}`)

	normalized, changed, err := openai.NormalizeOpenAICompactRequestBody(body)

	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "gpt-5.5", gjson.GetBytes(normalized, "model").String())
	require.True(t, gjson.GetBytes(normalized, "tools").Exists())
	require.True(t, gjson.GetBytes(normalized, "parallel_tool_calls").Bool())
	require.Equal(t, "high", gjson.GetBytes(normalized, "reasoning.effort").String())
	require.Equal(t, "low", gjson.GetBytes(normalized, "text.verbosity").String())
	require.Equal(t, "resp_123", gjson.GetBytes(normalized, "previous_response_id").String())
	require.False(t, gjson.GetBytes(normalized, "store").Exists())
	require.False(t, gjson.GetBytes(normalized, "stream").Exists())
	require.False(t, gjson.GetBytes(normalized, "prompt_cache_key").Exists())
}

// TestNormalizeOpenAICompactRequestBodyDropsParallelToolCallsWithoutUsableTools varies
// absent, empty, and non-array tools with parallel-call flags. Normalization
// must remove unsupported flags in those cases while retaining false alongside a usable tool array.
func TestNormalizeOpenAICompactRequestBodyDropsParallelToolCallsWithoutUsableTools(t *testing.T) {
	for _, body := range []string{
		`{"model":"gpt-5.5","input":[],"parallel_tool_calls":true}`,
		`{"model":"gpt-5.5","input":[],"tools":[],"parallel_tool_calls":false}`,
		`{"model":"gpt-5.5","input":[],"tools":null,"parallel_tool_calls":true}`,
		`{"model":"gpt-5.5","input":[],"tools":{},"parallel_tool_calls":true}`,
	} {
		normalized, changed, err := openai.NormalizeOpenAICompactRequestBody([]byte(body))
		require.NoError(t, err)
		require.True(t, changed)
		require.False(t, gjson.GetBytes(normalized, "parallel_tool_calls").Exists(), string(normalized))
	}

	withTools := []byte(`{"model":"gpt-5.5","tools":[{"type":"function","name":"lookup"}],"parallel_tool_calls":false}`)
	normalized, _, err := openai.NormalizeOpenAICompactRequestBody(withTools)
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(normalized, "parallel_tool_calls").Exists())
	require.False(t, gjson.GetBytes(normalized, "parallel_tool_calls").Bool())
}

// TestLogOpenAIRemoteCompactOutcome_Succeeded supplies HTTP 200 with model,
// provider, path, and upstream request observations. Logging must emit the
// info success event and retain each asserted field for Compact diagnostics.
func TestLogOpenAIRemoteCompactOutcome_Succeeded(t *testing.T) {
	logSink, restore := captureHandlerStructuredLog(t)
	// Restore removes the shared sink and releases its capture mutex, allowing
	// subsequent logging fixtures to observe their own events after this assertion scope ends.
	defer restore()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/compact", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.125.0")
	c.Set(gatewayhttp.OpsModelKey, "gpt-5.3-codex")
	c.Set(gatewayhttp.OpsProviderIDKey, int64(123))
	c.Header("x-request-id", "rid-compact-ok")
	c.Status(http.StatusOK)

	// Put the start before logging to supply a positive elapsed-time fixture.
	gatewayhttp.LogRemoteCompactOutcome(c, time.Now().Add(-8*time.Millisecond), false)

	require.True(t, logSink.ContainsMessageAtLevel("codex.remote_compact.succeeded", "info"))
	require.True(t, logSink.ContainsFieldValue("compact_outcome", "succeeded"))
	require.True(t, logSink.ContainsFieldValue("status_code", "200"))
	require.True(t, logSink.ContainsFieldValue("path", "/v1/responses/compact"))
	require.True(t, logSink.ContainsFieldValue("request_model", "gpt-5.3-codex"))
	require.True(t, logSink.ContainsFieldValue("provider_id", "123"))
	require.True(t, logSink.ContainsFieldValue("upstream_request_id", "rid-compact-ok"))
}

// TestLogOpenAIRemoteCompactOutcome_Failed supplies a bad-gateway Compact response.
// Logging must emit the warn failure event with failed outcome, the actual
// HTTP status, and the selected Compact path.
func TestLogOpenAIRemoteCompactOutcome_Failed(t *testing.T) {
	logSink, restore := captureHandlerStructuredLog(t)
	// Keep the capture lock through all failure assertions, then remove this
	// sink so another fixture cannot inherit the recorded bad-gateway outcome.
	defer restore()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/responses/compact", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.125.0")
	c.Status(http.StatusBadGateway)

	gatewayhttp.LogRemoteCompactOutcome(c, time.Now(), false)

	require.True(t, logSink.ContainsMessageAtLevel("codex.remote_compact.failed", "warn"))
	require.True(t, logSink.ContainsFieldValue("compact_outcome", "failed"))
	require.True(t, logSink.ContainsFieldValue("status_code", "502"))
	require.True(t, logSink.ContainsFieldValue("path", "/responses/compact"))
}

// TestLogOpenAIRemoteCompactOutcome_NonCompactSkips supplies a successful ordinary
// Responses request. The Compact outcome logger must emit neither success nor
// failure messages because that request did not use the legacy Compact path.
func TestLogOpenAIRemoteCompactOutcome_NonCompactSkips(t *testing.T) {
	logSink, restore := captureHandlerStructuredLog(t)
	// Hold the shared capture through these absence checks. Restore clears the
	// sink and releases the mutex before another fixture installs its own logger.
	defer restore()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Status(http.StatusOK)

	gatewayhttp.LogRemoteCompactOutcome(c, time.Now(), false)

	require.False(t, logSink.ContainsMessageAtLevel("codex.remote_compact.succeeded", "info"))
	require.False(t, logSink.ContainsMessageAtLevel("codex.remote_compact.failed", "warn"))
}
