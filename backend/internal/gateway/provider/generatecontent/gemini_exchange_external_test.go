package generatecontent_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// TestOpenCodeGeminiRetriesUseOuterBudget returns quota failures on repeated
// gateway attempts. Each invocation sends once and carries the provider identity
// and a capped Retry-After delay back to the caller's bounded retry loop, while
// the provider cooldown keeps the full thirty-second deadline.
func TestOpenCodeGeminiRetriesUseOuterBudget(t *testing.T) {
	for _, pool := range []bool{false, true} {
		value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
			ID: 17, Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey,
			Credentials: map[string]any{"api_key": "key", "pool_mode": pool, providercore.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"gemini-2.5-flash": "gemini_generate_content"}}},
		}}
		stub := &geminiCompatHTTPUpstreamStub{}
		repo := &rateLimit429ProviderRepoStub{}
		health := newUpstreamHealthForTest(repo, &generatecontent.Options{}, nil, providercore.HealthOptions{}, nil)
		svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &generatecontent.Options{}, providerRepo: repo, healthObserver: health})
		for attempt := 1; attempt <= 2; attempt++ {
			stub.response = &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`))}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
			_, err := svc.ForwardNative(context.Background(), gatewayexchange.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
			var failure *failover.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, attempt, stub.calls)
			require.Equal(t, capability.PlatformOpenCode, failure.Platform)
			require.Equal(t, 30*time.Second, failure.RetryFailure().SameProviderRetryDelay)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			if pool {
				require.Zero(t, repo.rateLimitCalls)
			} else {
				require.Equal(t, attempt, repo.rateLimitCalls)
				require.WithinDuration(t, time.Now().Add(30*time.Second), repo.lastRateLimitReset, time.Second)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		_, err := svc.ForwardNative(ctx, gatewayexchange.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
		require.True(t, errors.Is(err, context.Canceled))
		require.Equal(t, 2, stub.calls)
	}
}

// TestOpenCodeGeminiErrorRulesUseExplicitProvider passes no selection telemetry
// to direct and exhausted error output. Platform-scoped OpenCode rules must
// match the retained provider identity rather than the Gemini wire format.
func TestOpenCodeGeminiErrorRulesUseExplicitProvider(t *testing.T) {
	rule := newNonFailoverPassthroughRule(422, "invalid schema", 418, "OpenCode rule")
	rule.Platforms = []string{capability.PlatformOpenCode}
	rules := newErrorRulesTestService([]*errorpolicy.ErrorPassthroughRule{rule})
	body := []byte(`{"error":{"message":"invalid schema"}}`)
	for _, exhausted := range []bool{false, true} {
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		gatewayhttp.BindErrorPassthroughService(c, rules)
		if exhausted {
			gatewayhttp.WriteTextFailure(c, protocol.ProtocolGeminiGenerateContent, rules, &failover.UpstreamFailoverError{Platform: capability.PlatformOpenCode, StatusCode: 422, ResponseBody: body, ResponseHeaders: http.Header{"Retry-After": {"30"}}}, false)
		} else {
			svc := newGeminiFixture(geminiDependencies{})
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{Platform: capability.PlatformOpenCode}}
			require.Error(t, gatewayexchange.NewGoogleBoundary(c, svc.Options, false).GeminiMappedError(value, 422, "", body))
		}
		require.Equal(t, 418, writer.Code)
		require.Contains(t, writer.Body.String(), "OpenCode rule")
		if exhausted {
			require.Equal(t, "30", writer.Header().Get("Retry-After"))
		}
	}
}

// TestOpenCodeGeminiCompatibleRetriesUseOuterBudget exercises each converted
// client protocol with the same quota response. Messages, Responses and Chat
// must return one provider attempt with its Retry-After wait preserved for retry eligibility.
func TestOpenCodeGeminiCompatibleRetriesUseOuterBudget(t *testing.T) {
	for _, client := range []string{"messages", "responses", "chat"} {
		t.Run(client, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 19, Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey,
				Credentials: map[string]any{"api_key": "key", "pool_mode": true, providercore.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"gemini-2.5-flash": "gemini_generate_content"}}},
			}}
			stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"30"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`))}}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &generatecontent.Options{}})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			output := gatewayexchange.NewGoogleBoundary(c, svc.Options, false)
			var err error
			switch client {
			case "messages":
				_, err = svc.ForwardConverted(context.Background(), output, value, protocol.ProtocolAnthropicMessages, []byte(`{"model":"gemini-2.5-flash","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
			case "responses":
				_, err = svc.ForwardConverted(context.Background(), output, value, protocol.ProtocolOpenAIResponses, []byte(`{"model":"gemini-2.5-flash","input":"hi"}`))
			case "chat":
				_, err = svc.ForwardConverted(context.Background(), output, value, protocol.ProtocolOpenAIChatCompletions, []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`))
			}
			var failure *failover.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, capability.PlatformOpenCode, failure.Platform)
			require.Equal(t, 30*time.Second, failure.RetryFailure().SameProviderRetryDelay)
			require.True(t, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
		})
	}
}

// TestOpenCodeGeminiTransportFailureUsesProviderPolicy returns a transport error
// before response headers. Ordinary and pool providers both dispatch once,
// while only a pool configured for 502 receives an outer same-provider retry.
func TestOpenCodeGeminiTransportFailureUsesProviderPolicy(t *testing.T) {
	for _, pool := range []bool{false, true} {
		value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
			ID: 21, Platform: capability.PlatformOpenCode, Type: capability.ProviderTypeAPIKey,
			Credentials: map[string]any{"api_key": "key", "pool_mode": pool, "pool_mode_retry_status_codes": []any{float64(http.StatusBadGateway)}, providercore.OpenCodeModelProtocolsKey: map[string]any{"payg": map[string]any{"gemini-2.5-flash": "gemini_generate_content"}}},
		}}
		stub := &geminiCompatHTTPUpstreamStub{err: io.ErrUnexpectedEOF}
		svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &generatecontent.Options{}})
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		_, err := svc.ForwardNative(context.Background(), gatewayexchange.NewGoogleBoundary(c, svc.Options, false), value, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
		var failure *failover.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, 1, stub.calls)
		require.Equal(t, capability.PlatformOpenCode, failure.Platform)
		require.Equal(t, pool, failure.RetryableOnSameProvider)
		require.Zero(t, writer.Body.Len())
	}
}

// TestThirdPartyGeminiAPIKeyUsesExternalRetry exercises a Gemini API Key marked
// provider_type=third_party across quota 429 and transport errors with pool
// mode disabled and enabled. Both native and converted paths must dispatch once
// via ExternalRetry, return UpstreamFailoverError with a capped Retry-After
// delay, and retain GeminiErrorObserver's third-party cooldown when pool mode
// is off.
func TestThirdPartyGeminiAPIKeyUsesExternalRetry(t *testing.T) {
	for _, pool := range []bool{false, true} {
		poolLabel := map[bool]string{false: "off", true: "on"}[pool]
		t.Run("converted_429_pool_"+poolLabel, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 3752, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "key",
					"base_url": "https://relay.example.com",
					providercore.GeminiProviderTypeCredentialKey: providercore.GeminiProviderTypeThirdParty,
					"pool_mode": pool,
				},
			}}
			stub := &geminiCompatHTTPUpstreamStub{
				response: &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"30"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`)),
				},
			}
			repo := &rateLimit429ProviderRepoStub{}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &generatecontent.Options{}, providerRepo: repo})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			_, err := svc.ForwardConverted(
				context.Background(),
				gatewayexchange.NewGoogleBoundary(c, svc.Options, false),
				value,
				protocol.ProtocolOpenAIChatCompletions,
				[]byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`),
			)

			var failure *failover.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, capability.PlatformGemini, failure.Platform)
			require.Equal(t, 30*time.Second, failure.RetryFailure().SameProviderRetryDelay)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
			if pool {
				require.Zero(t, repo.rateLimitCalls)
			} else {
				require.Equal(t, 1, repo.rateLimitCalls)
			}
		})

		t.Run("native_429_pool_"+poolLabel, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 3754, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "key",
					"base_url": "https://relay.example.com",
					providercore.GeminiProviderTypeCredentialKey: providercore.GeminiProviderTypeThirdParty,
					"pool_mode": pool,
				},
			}}
			stub := &geminiCompatHTTPUpstreamStub{
				response: &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"30"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"busy"}}`)),
				},
			}
			repo := &rateLimit429ProviderRepoStub{}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &generatecontent.Options{}, providerRepo: repo})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)

			_, err := svc.ForwardNative(
				context.Background(),
				gatewayexchange.NewGoogleBoundary(c, svc.Options, false),
				value,
				"gemini-2.5-flash",
				"generateContent",
				false,
				[]byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`),
			)

			var failure *failover.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, capability.PlatformGemini, failure.Platform)
			require.Equal(t, 30*time.Second, failure.RetryFailure().SameProviderRetryDelay)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
			if pool {
				require.Zero(t, repo.rateLimitCalls)
			} else {
				require.Equal(t, 1, repo.rateLimitCalls)
			}
		})

		t.Run("transport_error_pool_"+poolLabel, func(t *testing.T) {
			value := &gatewayprovider.ExecutionProvider{Record: providercore.Record{
				ID: 3753, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "key",
					"base_url": "https://relay.example.com",
					providercore.GeminiProviderTypeCredentialKey: providercore.GeminiProviderTypeThirdParty,
					"pool_mode":                    pool,
					"pool_mode_retry_status_codes": []any{float64(http.StatusBadGateway)},
				},
			}}
			stub := &geminiCompatHTTPUpstreamStub{err: io.ErrUnexpectedEOF}
			svc := newGeminiFixture(geminiDependencies{httpUpstream: stub, cfg: &generatecontent.Options{}})
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

			_, err := svc.ForwardConverted(
				context.Background(),
				gatewayexchange.NewGoogleBoundary(c, svc.Options, false),
				value,
				protocol.ProtocolOpenAIChatCompletions,
				[]byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`),
			)

			var failure *failover.UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, stub.calls)
			require.Equal(t, capability.PlatformGemini, failure.Platform)
			require.Equal(t, pool, failure.RetryableOnSameProvider)
			require.Zero(t, writer.Body.Len())
		})
	}
}
