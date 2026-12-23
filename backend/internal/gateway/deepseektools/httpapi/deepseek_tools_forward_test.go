package httpapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools_forward_test.go verifies DeepSeek standalone Search, Fetch,
// OCR, TTS, and ASR route metadata, composite-key rejection, and forwarder HTTP
// status classification. Stubbed transports isolate client passthrough errors
// from failover-eligible rate limits and Grok-only search counter bindings.

// deepSeekToolStubTransport satisfies httpclient.UpstreamTransport for unit
// testing Executor.Forward without real network IO.
type deepSeekToolStubTransport struct {
	do func(req *http.Request) (*http.Response, error) // injected round-trip callback
}

// Do invokes the configured response stub while ignoring proxy and concurrency arguments.
func (s deepSeekToolStubTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return s.do(req)
}

// DoWithTLS invokes the configured response stub while ignoring TLS fingerprint profiles.
func (s deepSeekToolStubTransport) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.do(req)
}

// TestDeepSeekToolsRouteAndCompositeGuards exercises inbound path normalization
// and route-to-protocol lookup for all five standalone DeepSeek tool endpoints.
// Every /v1/tools/* and /tools/* route must also reject composite API keys.
func TestDeepSeekToolsRouteAndCompositeGuards(t *testing.T) {
	require.Equal(t, gatewayhttp.EndpointDeepSeekSearch, gatewayhttp.NormalizeInboundEndpoint("/v1/tools/search"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekSearch, gatewayhttp.NormalizeInboundEndpoint("/tools/search"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekFetch, gatewayhttp.NormalizeInboundEndpoint("/v1/tools/fetch"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekFetch, gatewayhttp.NormalizeInboundEndpoint("/tools/fetch"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekOCR, gatewayhttp.NormalizeInboundEndpoint("/v1/tools/ocr"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekOCR, gatewayhttp.NormalizeInboundEndpoint("/tools/ocr"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekTTS, gatewayhttp.NormalizeInboundEndpoint("/v1/tools/tts"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekTTS, gatewayhttp.NormalizeInboundEndpoint("/tools/tts"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekASR, gatewayhttp.NormalizeInboundEndpoint("/v1/tools/asr"))
	require.Equal(t, gatewayhttp.EndpointDeepSeekASR, gatewayhttp.NormalizeInboundEndpoint("/tools/asr"))

	for path, expectedProto := range map[string]protocol.ProtocolID{
		"/tools/search": protocol.ProtocolDeepSeekSearch,
		"/tools/fetch":  protocol.ProtocolDeepSeekFetch,
		"/tools/ocr":    protocol.ProtocolDeepSeekOCR,
		"/tools/tts":    protocol.ProtocolDeepSeekTTS,
		"/tools/asr":    protocol.ProtocolDeepSeekASR,
	} {
		protoID, ok := gatewayhttp.ProtocolForRoute(http.MethodPost, path)
		require.True(t, ok)
		require.Equal(t, expectedProto, protoID)
	}

	for _, path := range []string{
		"/v1/tools/search", "/tools/search",
		"/v1/tools/fetch", "/tools/fetch",
		"/v1/tools/ocr", "/tools/ocr",
		"/v1/tools/tts", "/tools/tts",
		"/v1/tools/asr", "/tools/asr",
	} {
		require.True(t, gatewayhttp.IsCompositeKeyUnsupportedEndpoint(http.MethodPost, path))
		require.True(t, gatewayhttp.IsOpenAICompositeEndpoint(path))
	}
}

// TestExecutorForwardPolicies runs Executor.Forward
// across HTTP 200 JSON and WAV replies, terminal client/media errors, and
// failover-eligible 401/429 responses. Client errors pass through directly,
// whereas 429 and custom stop-scheduling 401 responses return UpstreamFailoverError.
func TestExecutorForwardPolicies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	execProvider := &gatewayprovider.ExecutionProvider{
		Record: provider.Record{
			ID:          42,
			Name:        "deepseek-main",
			Platform:    capability.PlatformDeepseek,
			Type:        capability.ProviderTypeAPIKey,
			Concurrency: 10,
			Credentials: map[string]any{
				"api_key":  "sk-deepseek-key",
				"base_url": "https://api.deepseek.com",
				provider.UpstreamProtocolsKey: []string{
					"deepseek_search", "deepseek_fetch",
					"deepseek_ocr", "deepseek_tts", "deepseek_asr",
				},
			},
		},
	}

	t.Run("200 billable search response", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		exec := &Executor{
			Transport: deepSeekToolStubTransport{
				do: func(req *http.Request) (*http.Response, error) {
					require.Equal(t, "https://api.deepseek.com/v1/tools/search", req.URL.String())
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewBufferString(`{"results":[{"title":"Hit"}]}`)),
					}, nil
				},
			},
		}
		prepared, err := deepseek.PrepareToolRequest(deepseek.ToolSearch, "application/json", []byte(`{"query":"hello"}`))
		require.NoError(t, err)
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolSearch, prepared)
		require.NoError(t, err)
		require.True(t, res.Served)
		require.Equal(t, 1, res.SearchCount)
		require.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("200 billable TTS binary audio response", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/tts", nil)

		exec := &Executor{
			Transport: deepSeekToolStubTransport{
				do: func(req *http.Request) (*http.Response, error) {
					require.Equal(t, "https://api.deepseek.com/v1/tools/tts", req.URL.String())
					require.Equal(t, "*/*", req.Header.Get("Accept"))
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"audio/wav"}},
						Body:       io.NopCloser(bytes.NewBufferString("RIFF....WAVE")),
					}, nil
				},
			},
		}
		prepared, err := deepseek.PrepareToolRequest(deepseek.ToolTTS, "application/json", []byte(`{"text":"你好世界","voice_id":"stella"}`))
		require.NoError(t, err)
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolTTS, prepared)
		require.NoError(t, err)
		require.True(t, res.Served)
		require.Equal(t, 4, res.TTSChars)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, "audio/wav", rec.Header().Get("Content-Type"))
	})

	t.Run("404 target-site fetch and 415 media error pass through without failover", func(t *testing.T) {
		for _, status := range []int{http.StatusNotFound, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity} {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", nil)

			exec := &Executor{
				Transport: deepSeekToolStubTransport{
					do: func(_ *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: status,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"client input error"}}`)),
						}, nil
					},
				},
			}
			prepared, err := deepseek.PrepareToolRequest(deepseek.ToolFetch, "application/json", []byte(`{"url":"https://missing.example"}`))
			require.NoError(t, err)
			res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolFetch, prepared)
			require.Error(t, err)
			require.False(t, res.Served)
			var failoverErr *failover.UpstreamFailoverError
			require.False(t, errorAsFailover(err, &failoverErr))
			require.Equal(t, status, rec.Code)
		}
	})

	t.Run("404 on OCR fails over without committing output", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/ocr", nil)

		exec := &Executor{
			Transport: deepSeekToolStubTransport{
				do: func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"not found"}}`)),
					}, nil
				},
			},
		}
		var buf bytes.Buffer
		mw := io.MultiWriter(&buf)
		_ = mw
		ocrPrepared := deepseek.PreparedToolRequest{
			Body:        []byte("--b--"),
			ContentType: "multipart/form-data; boundary=b",
			Accept:      "application/json",
		}
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolOCR, ocrPrepared)
		require.Error(t, err)
		require.False(t, res.Served)
		var failoverErr *failover.UpstreamFailoverError
		require.True(t, errorAsFailover(err, &failoverErr))
		require.Equal(t, http.StatusNotFound, failoverErr.StatusCode)
		require.False(t, c.Writer.Written())
	})

	t.Run("429 triggers failover without committing output", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		exec := &Executor{
			Transport: deepSeekToolStubTransport{
				do: func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusTooManyRequests,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"tool qps limit"}}`)),
					}, nil
				},
			},
		}
		prepared, err := deepseek.PrepareToolRequest(deepseek.ToolSearch, "application/json", []byte(`{"query":"hello"}`))
		require.NoError(t, err)
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolSearch, prepared)
		require.Error(t, err)
		require.False(t, res.Served)
		var failoverErr *failover.UpstreamFailoverError
		require.True(t, errorAsFailover(err, &failoverErr))
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.False(t, c.Writer.Written())
	})

	t.Run("missing api_key fails locally before calling upstream transport", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		called := false
		exec := &Executor{
			Transport: deepSeekToolStubTransport{
				do: func(_ *http.Request) (*http.Response, error) {
					called = true
					return nil, nil
				},
			},
		}
		emptyKeyProvider := &gatewayprovider.ExecutionProvider{
			Record: provider.Record{
				ID:       43,
				Name:     "deepseek-no-key",
				Platform: capability.PlatformDeepseek,
				Type:     capability.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"base_url":                    "https://api.deepseek.com",
					provider.UpstreamProtocolsKey: []string{"deepseek_search"},
				},
			},
		}
		prepared, err := deepseek.PrepareToolRequest(deepseek.ToolSearch, "application/json", []byte(`{"query":"hello"}`))
		require.NoError(t, err)
		res, err := exec.Forward(context.Background(), c, emptyKeyProvider, deepseek.ToolSearch, prepared)
		require.Error(t, err)
		require.False(t, res.Served)
		require.False(t, called)
	})

	t.Run("custom error code stop scheduling suppresses same-provider pool retry", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		exec := &Executor{
			Transport: deepSeekToolStubTransport{
				do: func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusUnauthorized,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"invalid api key"}}`)),
					}, nil
				},
			},
		}
		customCodeProvider := &gatewayprovider.ExecutionProvider{
			Record: provider.Record{
				ID:       44,
				Name:     "deepseek-pool-custom",
				Platform: capability.PlatformDeepseek,
				Type:     capability.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":                     "sk-deepseek-key",
					"base_url":                    "https://api.deepseek.com",
					provider.UpstreamProtocolsKey: []string{"deepseek_search"},
				},
				Extra: map[string]any{
					"pool_mode":                  true,
					"pool_mode_retry_statuses":   []int{http.StatusUnauthorized, http.StatusTooManyRequests},
					"custom_error_codes_enabled": true,
					"custom_error_codes":         []int{http.StatusUnauthorized},
				},
			},
		}
		prepared, err := deepseek.PrepareToolRequest(deepseek.ToolSearch, "application/json", []byte(`{"query":"hello"}`))
		require.NoError(t, err)
		res, err := exec.Forward(context.Background(), c, customCodeProvider, deepseek.ToolSearch, prepared)
		require.Error(t, err)
		require.False(t, res.Served)
		var failoverErr *failover.UpstreamFailoverError
		require.True(t, errorAsFailover(err, &failoverErr))
		require.False(t, failoverErr.RetryableOnSameProvider)
	})
}

// TestGrokNativeSearchCounterIsolation inspects Responses stream and non-stream
// option builders across Grok and DeepSeek providers. Only Grok providers bind
// the xAI web_search_call counter, leaving DeepSeek Responses counters nil.
func TestGrokNativeSearchCounterIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	out := &gatewayexchange.OpenAIResponseOutput{}
	grokProvider := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 1, Platform: capability.PlatformGrok, Type: capability.ProviderTypeAPIKey}}
	deepSeekProvider := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 2, Platform: capability.PlatformDeepseek, Type: capability.ProviderTypeAPIKey}}

	grokStreamOpts := out.StreamOptions(context.Background(), c, grokProvider, "")
	require.NotNil(t, grokStreamOpts.CountSearch)

	deepSeekStreamOpts := out.StreamOptions(context.Background(), c, deepSeekProvider, "")
	require.Nil(t, deepSeekStreamOpts.CountSearch)

	grokNonStreamOpts := out.NonStreamOptions(context.Background(), c, grokProvider)
	require.NotNil(t, grokNonStreamOpts.CountJSONSearch)
	require.NotNil(t, grokNonStreamOpts.CountSSESearch)

	deepSeekNonStreamOpts := out.NonStreamOptions(context.Background(), c, deepSeekProvider)
	require.Nil(t, deepSeekNonStreamOpts.CountJSONSearch)
	require.Nil(t, deepSeekNonStreamOpts.CountSSESearch)
}

// errorAsFailover extracts an UpstreamFailoverError pointer from err and
// reports whether the concrete type matched.
func errorAsFailover(err error, target **failover.UpstreamFailoverError) bool {
	if fe, ok := err.(*failover.UpstreamFailoverError); ok {
		*target = fe
		return true
	}
	return false
}
