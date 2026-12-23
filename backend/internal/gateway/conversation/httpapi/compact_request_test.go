package httpapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/conversation"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// Remote compaction chooses its HTTP route from the bare Responses path,
// stream flag, and body trigger. These cases distinguish native streaming from
// unary promotion, keep session and negotiation markers at the intended stage,
// and verify the Compact codec's retained payload fields.

// newCompactBodySignalTestContext creates a JSON request for compaction path detection.
func newCompactBodySignalTestContext(t *testing.T, path string, body []byte) *gin.Context {
	t.Helper()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c
}

// TestNormalizeOpenAIResponsesCompactRequest_RemoteV2StaysOnResponses declares a
// streaming body trigger on ordinary Responses. Normalization must retain its
// route and payload, install the native marker, and avoid unary session and output markers.
func TestNormalizeOpenAIResponsesCompactRequest_RemoteV2StaysOnResponses(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{
		"model":"gpt-5.6-sol",
		"stream":true,
		"store":true,
		"prompt_cache_key":"pck-signal-1",
		"reasoning":{"effort":"max","context":"all_turns"},
		"input":[
			{"type":"message","role":"user","content":"hello"},
			{"type":"compaction_trigger"}
		]
	}`)
	c := newCompactBodySignalTestContext(t, "/v1/responses", body)

	normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)

	require.Equal(t, "/v1/responses", c.Request.URL.Path)
	require.False(t, gatewayhttp.IsOpenAIResponsesCompactPath(c))
	require.True(t, IsBareOpenAIResponsesPath(c))
	require.True(t, IsOpenAIRemoteCompactionV2Request(normalized))
	require.Equal(t, providercore.OpenAIEndpointCapabilityRemoteCompactionV2,
		conversation.RequiredResponsesCapability(false, true, false, capability.PlatformOpenAI))
	require.Equal(t, body, normalized)
	require.True(t, gjson.GetBytes(normalized, "stream").Bool())
	require.True(t, gjson.GetBytes(normalized, "store").Bool())
	require.Equal(t, "pck-signal-1", gjson.GetBytes(normalized, "prompt_cache_key").String())
	require.Equal(t, "max", gjson.GetBytes(normalized, "reasoning.effort").String())
	require.Equal(t, "all_turns", gjson.GetBytes(normalized, "reasoning.context").String())

	reqStream, streamOK := gatewayhttp.ParseOpenAICompatibleStream(normalized)
	require.True(t, streamOK)
	require.True(t, reqStream)

	_, seedExists := c.Get(gatewayhttp.OpenAICompactSessionSeedKey)
	require.False(t, seedExists)
	_, streamMarkerExists := c.Get("openai_compact_client_stream")
	require.False(t, streamMarkerExists)
	// Check the saved recognition marker in addition to the body and path.
	// This fixture protects negotiation state publication but does not construct outbound headers.
	require.True(t, c.GetBool("openai_native_compaction_v2"))
}

// TestNormalizeOpenAIResponsesCompactRequest_RemoteV2DoesNotRequireBetaHeader varies
// the negotiation header around a streaming body trigger. Native recognition
// and the Responses route must remain the same regardless of those header values.
func TestNormalizeOpenAIResponsesCompactRequest_RemoteV2DoesNotRequireBetaHeader(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.6-sol","stream":true,"input":[{"type":"compaction_trigger"}]}`)

	for _, betaHeader := range []string{"", "responses_websockets_v2", "REMOTE_COMPACTION_V2", "remote_compaction_v2"} {
		t.Run(betaHeader, func(t *testing.T) {
			c := newCompactBodySignalTestContext(t, "/v1/responses", body)
			if betaHeader != "" {
				c.Request.Header.Set("x-codex-beta-features", betaHeader)
			}

			normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
			require.True(t, ok)
			require.Equal(t, "/v1/responses", c.Request.URL.Path)
			require.True(t, IsOpenAIRemoteCompactionV2Request(normalized))
		})
	}
}

// TestNormalizeOpenAIResponsesCompactRequest_RemoteV2PathAliasesStayOnResponses
// supplies supported Responses aliases and a trailing slash. Native recognition
// must retain each supplied route and the unchanged body across those endpoint spellings.
func TestNormalizeOpenAIResponsesCompactRequest_RemoteV2PathAliasesStayOnResponses(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.6-sol","stream":true,"input":[{"type":"compaction_trigger"}]}`)
	for _, path := range []string{"/v1/responses/", "/responses", "/backend-api/codex/responses"} {
		t.Run(path, func(t *testing.T) {
			c := newCompactBodySignalTestContext(t, path, body)

			normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
			require.True(t, ok)
			require.Equal(t, path, c.Request.URL.Path)
			require.Equal(t, body, normalized)
			require.True(t, IsBareOpenAIResponsesPath(c))
			require.True(t, IsOpenAIRemoteCompactionV2Request(normalized))
		})
	}
}

// TestIsBareOpenAIResponsesPath compares supported roots with response-resource
// subpaths, Compact, and unrelated prefixes. Recognition must accept the roots
// while leaving those other paths outside body-triggered promotion.
func TestIsBareOpenAIResponsesPath(t *testing.T) {
	for _, tt := range []struct {
		path string // endpoint path candidate
		want bool   // expected bare-path recognition
	}{
		{path: "/v1/responses", want: true},
		{path: "/openai/v1/responses", want: false},
		{path: "/responses", want: true},
		{path: "/backend-api/codex/responses", want: true},
		{path: "/v1/responses/resp_123/responses", want: false},
		{path: "/v1/responses/compact", want: false},
		{path: "/other/responses", want: false},
	} {
		t.Run(tt.path, func(t *testing.T) {
			c := newCompactBodySignalTestContext(t, tt.path, nil)
			require.Equal(t, tt.want, IsBareOpenAIResponsesPath(c))
		})
	}
}

// TestNormalizeOpenAIResponsesCompactRequest_BodySignalTrailingSlashPromoted supplies
// a unary body trigger on a Responses root ending in a slash. Promotion
// must select the single Compact suffix on the normalized root.
func TestNormalizeOpenAIResponsesCompactRequest_BodySignalTrailingSlashPromoted(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.5","input":[{"type":"compaction_trigger"}]}`)
	c := newCompactBodySignalTestContext(t, "/v1/responses/", body)

	_, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)
	require.Equal(t, "/v1/responses/compact", c.Request.URL.Path)
}

// TestNormalizeOpenAIResponsesCompactRequest_CodexDirectAliasPromoted supplies a
// unary body trigger on the Codex Responses alias. Promotion must append
// Compact beneath that alias so its subsequent request construction uses the correct endpoint.
func TestNormalizeOpenAIResponsesCompactRequest_CodexDirectAliasPromoted(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.5","input":[{"type":"compaction_trigger"}]}`)
	c := newCompactBodySignalTestContext(t, "/backend-api/codex/responses", body)

	_, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)
	require.Equal(t, "/backend-api/codex/responses/compact", c.Request.URL.Path)
}

// TestNormalizeOpenAIResponsesCompactRequest_NonRemoteV2BodySignalPromoted varies
// missing or false stream flags and declared beta features. All fixtures
// must promote to unary Compact, remove stream, and leave the client-stream marker absent.
func TestNormalizeOpenAIResponsesCompactRequest_NonRemoteV2BodySignalPromoted(t *testing.T) {
	h := &TextHandler{}
	tests := []struct {
		name string // unary promotion scenario
		body []byte // triggered request JSON
		// betaHeader is installed when nonempty. Native detection still follows
		// body stream intent, so even a V2 feature header cannot make these fixtures streaming.
		betaHeader string
		wantMarked bool // expected stream-marker presence
	}{
		{
			name: "stream_false_headerless",
			body: []byte(`{"model":"gpt-5.5","stream":false,"input":[{"type":"compaction_trigger"}]}`),
		},
		{
			name: "stream_absent_headerless",
			body: []byte(`{"model":"gpt-5.5","input":[{"type":"compaction_trigger"}]}`),
		},
		{
			name:       "stream_false_declared_header",
			body:       []byte(`{"model":"gpt-5.5","stream":false,"input":[{"type":"compaction_trigger"}]}`),
			betaHeader: "remote_compaction_v2",
		},
		{
			name:       "stream_absent_wrong_case_header",
			body:       []byte(`{"model":"gpt-5.5","input":[{"type":"compaction_trigger"}]}`),
			betaHeader: "REMOTE_COMPACTION_V2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newCompactBodySignalTestContext(t, "/v1/responses", tt.body)
			if tt.betaHeader != "" {
				c.Request.Header.Set("x-codex-beta-features", tt.betaHeader)
			}

			normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), tt.body)
			require.True(t, ok)
			require.Equal(t, "/v1/responses/compact", c.Request.URL.Path)
			require.False(t, gjson.GetBytes(normalized, "stream").Exists())

			marked, exists := c.Get("openai_compact_client_stream")
			require.Equal(t, tt.wantMarked, exists)
			if tt.wantMarked {
				require.Equal(t, true, marked)
			}
		})
	}
}

// TestNormalizeOpenAIResponsesCompactRequest_NoTriggerUntouched supplies an ordinary
// streaming message with no compaction trigger. Normalization must keep the
// Responses route, original bytes, and stream intent without identifying a Compact request.
func TestNormalizeOpenAIResponsesCompactRequest_NoTriggerUntouched(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.5","stream":true,"input":[{"type":"message","role":"user","content":"hello"}]}`)
	c := newCompactBodySignalTestContext(t, "/v1/responses", body)

	normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)
	require.Equal(t, "/v1/responses", c.Request.URL.Path)
	require.False(t, gatewayhttp.IsOpenAIResponsesCompactPath(c))
	require.Equal(t, body, normalized)
	require.True(t, gjson.GetBytes(normalized, "stream").Bool())
}

// TestNormalizeOpenAIResponsesCompactRequest_PathBasedNoDoubleSuffix starts on the
// explicit Compact endpoint with stream and store fields. Normalization must
// retain one Compact suffix and remove those fields from its unary payload.
func TestNormalizeOpenAIResponsesCompactRequest_PathBasedNoDoubleSuffix(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.5","stream":true,"store":true,"input":[{"type":"message","role":"user","content":"hello"}]}`)
	c := newCompactBodySignalTestContext(t, "/v1/responses/compact", body)

	normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)
	require.Equal(t, "/v1/responses/compact", c.Request.URL.Path)
	require.False(t, gjson.GetBytes(normalized, "stream").Exists())
	require.False(t, gjson.GetBytes(normalized, "store").Exists())
}

// TestNormalizeOpenAIResponsesCompactRequest_SubpathNotPromoted places a trigger on
// an existing response cancellation path. Normalization must leave both path
// and body unchanged because resource subpaths are outside bare-root promotion.
func TestNormalizeOpenAIResponsesCompactRequest_SubpathNotPromoted(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.5","input":[{"type":"compaction_trigger"}]}`)
	c := newCompactBodySignalTestContext(t, "/v1/responses/resp_123/cancel", body)

	normalized, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)
	require.Equal(t, "/v1/responses/resp_123/cancel", c.Request.URL.Path)
	require.Equal(t, body, normalized)
}

// TestNormalizeOpenAIResponsesCompactRequest_PathBasedStreamTrueNotMarked normalizes
// an explicit Compact path containing stream:true. Its client-stream marker
// must remain absent, distinguishing path-based compaction from body promotion
// that saves streaming intent for the response bridge.
func TestNormalizeOpenAIResponsesCompactRequest_PathBasedStreamTrueNotMarked(t *testing.T) {
	h := &TextHandler{}
	body := []byte(`{"model":"gpt-5.5","stream":true,"input":[{"type":"message","role":"user","content":"hello"}]}`)
	c := newCompactBodySignalTestContext(t, "/v1/responses/compact", body)

	_, ok := h.normalizeOpenAIResponsesCompactRequest(c, zap.NewNop(), body)
	require.True(t, ok)
	_, exists := c.Get("openai_compact_client_stream")
	require.False(t, exists)
}
