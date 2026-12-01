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

	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
)

// deepseek_tools_forward_test.go verifies DeepSeek standalone Search and Fetch route
// metadata, composite-key rejection, forwarder HTTP status classification, and
// Grok-only native search counter binding on Responses options.

// deepSeekToolStubTransport satisfies httpclient.UpstreamTransport for unit
// testing DeepSeekToolsExecutor.Forward without real network IO.
type deepSeekToolStubTransport struct {
	do func(req *http.Request) (*http.Response, error)
}

// Do invokes the configured response stub.
func (s deepSeekToolStubTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return s.do(req)
}

// DoWithTLS invokes the configured response stub.
func (s deepSeekToolStubTransport) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.do(req)
}

// TestDeepSeekToolsRouteAndCompositeGuards checks endpoint normalization,
// extended protocol route lookup, and composite-key rejection for /v1/tools/*.
func TestDeepSeekToolsRouteAndCompositeGuards(t *testing.T) {
	require.Equal(t, EndpointDeepSeekSearch, NormalizeInboundEndpoint("/v1/tools/search"))
	require.Equal(t, EndpointDeepSeekSearch, NormalizeInboundEndpoint("/tools/search"))
	require.Equal(t, EndpointDeepSeekFetch, NormalizeInboundEndpoint("/v1/tools/fetch"))
	require.Equal(t, EndpointDeepSeekFetch, NormalizeInboundEndpoint("/tools/fetch"))

	protoID, ok := ProtocolForRoute(http.MethodPost, "/tools/search")
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolDeepSeekSearch, protoID)

	protoID, ok = ProtocolForRoute(http.MethodPost, "/tools/fetch")
	require.True(t, ok)
	require.Equal(t, protocol.ProtocolDeepSeekFetch, protoID)

	for _, path := range []string{"/v1/tools/search", "/tools/search", "/v1/tools/fetch", "/tools/fetch"} {
		require.True(t, IsCompositeKeyUnsupportedEndpoint(http.MethodPost, path, path))
		require.True(t, IsOpenAICompositeEndpoint(path))
	}
}

// TestDeepSeekToolsExecutorForwardPolicies verifies HTTP 200 delivery, terminal
// 403/404 client passthrough without failover, and 429/402 failover behavior.
func TestDeepSeekToolsExecutorForwardPolicies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	execProvider := &gatewayprovider.ExecutionProvider{
		Record: provider.Record{
			ID:          42,
			Name:        "deepseek-main",
			Platform:    provider.PlatformDeepseek,
			Type:        provider.ProviderTypeAPIKey,
			Concurrency: 10,
			Credentials: map[string]any{
				"api_key":                     "sk-deepseek-key",
				"base_url":                    "https://api.deepseek.com",
				provider.UpstreamProtocolsKey: []string{"deepseek_search", "deepseek_fetch"},
			},
		},
	}

	t.Run("200 billable search response", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		exec := &DeepSeekToolsExecutor{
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
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolSearch, []byte(`{"query":"hello"}`))
		require.NoError(t, err)
		require.True(t, res.Served)
		require.Equal(t, 1, res.SearchCount)
		require.Equal(t, http.StatusOK, rec.Code)
	})

	t.Run("404 target-site fetch error passes through without failover", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/fetch", nil)

		exec := &DeepSeekToolsExecutor{
			Transport: deepSeekToolStubTransport{
				do: func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusNotFound,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"page not found"}}`)),
					}, nil
				},
			},
		}
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolFetch, []byte(`{"url":"https://missing.example"}`))
		require.Error(t, err)
		require.False(t, res.Served)
		var failoverErr *forward.UpstreamFailoverError
		require.False(t, errorAsFailover(err, &failoverErr))
		require.Equal(t, http.StatusNotFound, rec.Code)
	})

	t.Run("429 triggers failover without committing output", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		exec := &DeepSeekToolsExecutor{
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
		res, err := exec.Forward(context.Background(), c, execProvider, deepseek.ToolSearch, []byte(`{"query":"hello"}`))
		require.Error(t, err)
		require.False(t, res.Served)
		var failoverErr *forward.UpstreamFailoverError
		require.True(t, errorAsFailover(err, &failoverErr))
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.False(t, c.Writer.Written())
	})

	t.Run("missing api_key fails locally before calling upstream transport", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		called := false
		exec := &DeepSeekToolsExecutor{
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
				Platform: provider.PlatformDeepseek,
				Type:     provider.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"base_url":                    "https://api.deepseek.com",
					provider.UpstreamProtocolsKey: []string{"deepseek_search"},
				},
			},
		}
		res, err := exec.Forward(context.Background(), c, emptyKeyProvider, deepseek.ToolSearch, []byte(`{"query":"hello"}`))
		require.Error(t, err)
		require.False(t, res.Served)
		require.False(t, called)
	})

	t.Run("custom error code stop scheduling suppresses same-provider pool retry", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/tools/search", nil)

		exec := &DeepSeekToolsExecutor{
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
				Platform: provider.PlatformDeepseek,
				Type:     provider.ProviderTypeAPIKey,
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
		res, err := exec.Forward(context.Background(), c, customCodeProvider, deepseek.ToolSearch, []byte(`{"query":"hello"}`))
		require.Error(t, err)
		require.False(t, res.Served)
		var failoverErr *forward.UpstreamFailoverError
		require.True(t, errorAsFailover(err, &failoverErr))
		require.False(t, failoverErr.RetryableOnSameProvider)
	})
}

// TestGrokNativeSearchCounterIsolation verifies that Responses stream and
// non-stream options bind Grok's web_search_call counter exclusively for Grok
// providers and leave it nil for DeepSeek providers.
func TestGrokNativeSearchCounterIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	out := &OpenAIResponseOutput{}
	grokProvider := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 1, Platform: provider.PlatformGrok, Type: provider.ProviderTypeAPIKey}}
	deepSeekProvider := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 2, Platform: provider.PlatformDeepseek, Type: provider.ProviderTypeAPIKey}}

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

// errorAsFailover extracts an UpstreamFailoverError pointer from err.
func errorAsFailover(err error, target **forward.UpstreamFailoverError) bool {
	if fe, ok := err.(*forward.UpstreamFailoverError); ok {
		*target = fe
		return true
	}
	return false
}
