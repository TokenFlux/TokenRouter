package generatecontent_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayexchange "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi/exchange"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/generatecontent"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

func TestAntigravityClassifiedExchangeFailure(t *testing.T) {
	const limited = `{"error":{"code":429,"message":"busy","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","metadata":{"model":"claude-opus-4-6"},"reason":"RATE_LIMIT_EXCEEDED"},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"30s"}]}}`
	for _, tc := range []string{"transport", "dial", "ambiguous", "canceled", "429", "503"} {
		t.Run(tc, func(t *testing.T) {
			stub := &queuedHTTPUpstreamStub{}
			switch tc {
			case "transport":
				stub.errors = []error{errors.New("dial tcp: connection refused")}
			case "dial":
				stub.errors = []error{&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}}
			case "canceled":
				stub.errors = []error{context.Canceled}
			case "ambiguous":
				stub.errors = []error{io.ErrUnexpectedEOF}
			default:
				status := 429
				body := limited
				if tc == "503" {
					status = 503
					body = `{"error":{"code":503,"message":"busy","status":"UNAVAILABLE"}}`
				}
				stub.responses = []*http.Response{{StatusCode: status, Header: http.Header{"Retry-After": {"30"}}, Body: io.NopCloser(strings.NewReader(body))}}
			}
			svc := newAntigravityCompatibilityFixture(generatecontent.Options{}, stub)
			body := []byte(`{"model":"claude-opus-4-6-thinking","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`)
			c, w := newAntigravityCompatContext(http.MethodPost, "/antigravity/v1/messages", body)
			p := newAntigravityCompatProvider(capability.ProviderTypeOAuth)
			p.Record.Credentials["pool_mode"] = true
			p.Record.Credentials["pool_mode_retry_count"] = 2
			_, e := svc.ForwardConverted(t.Context(), gatewayexchange.NewGoogleBoundary(c, svc.Options, true), p, protocol.ProtocolAnthropicMessages, body)
			var f *failover.UpstreamFailoverError
			require.False(t, c.Writer.Written())
			require.Empty(t, w.Body.String())
			require.Equal(t, 1, stub.callCount)
			if tc == "canceled" {
				require.ErrorIs(t, e, context.Canceled)
				require.NotErrorAs(t, e, &f)
				return
			}
			require.ErrorAs(t, e, &f)
			require.Equal(t, capability.PlatformAntigravity, f.Platform)
			switch tc {
			case "transport", "dial":
				require.Equal(t, 502, f.StatusCode)
				require.True(t, f.ShouldRetryNextProvider())
				require.False(t, f.RetryFailure().RetryableOnSameProvider, "OAuth does not support pool retries")
			case "ambiguous":
				require.False(t, f.ShouldRetryNextProvider())
				require.False(t, f.RetryFailure().RetryableOnSameProvider)
			case "429":
				require.Equal(t, 429, f.StatusCode)
				require.True(t, f.ProviderBlocked)
				require.False(t, f.RetryFailure().RetryableOnSameProvider)
				require.Equal(t, 429, c.GetInt(gatewayhttp.OpsUpstreamStatusCodeKey))
				require.JSONEq(t, limited, string(f.ResponseBody))
				require.Equal(t, "30", http.Header(f.ResponseHeaders).Get("Retry-After"))
				rule := gatewaytestkit.NonFailoverRule(429, "busy", 418, "custom busy")
				rule.Platforms = []string{capability.PlatformAntigravity}
				rule.SkipSLA = true
				rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{rule})
				gatewayhttp.WriteTextFailure(c, protocol.ProtocolAnthropicMessages, rules, f, false)
				require.Equal(t, 418, w.Code)
				require.Contains(t, w.Body.String(), "custom busy")
				require.True(t, c.GetBool(gatewayhttp.OpsSkipSLAPassthroughKey))
				require.Equal(t, "30", w.Header().Get("Retry-After"))
			case "503":
				require.Equal(t, 503, f.StatusCode)
				require.False(t, f.ProviderBlocked)
				require.Equal(t, "30", http.Header(f.ResponseHeaders).Get("Retry-After"))
			}
		})
	}
}

func TestGeminiCredentialFailureDoesNotExposeCause(t *testing.T) {
	tok := newGeminiTokenSourceForTest()
	tok.Options.Vertex = func(context.Context, *provider.Record) (string, error) {
		return "", errors.New("vertex token exchange failed: internal-tenant-identity@review.invalid")
	}
	for _, native := range []bool{true, false} {
		stub := &queuedHTTPUpstreamStub{}
		svc := newGeminiFixture(geminiDependencies{cfg: &generatecontent.Options{}, httpUpstream: stub, tokenProvider: tok})
		p := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 3, Platform: capability.PlatformGemini, Type: capability.ProviderTypeServiceAccount, Credentials: map[string]any{"project_id": "test", "location": "us-central1"}})
		c, rec := newAntigravityCompatContext(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", nil)
		var err error
		if native {
			_, err = svc.ForwardNative(t.Context(), gatewayexchange.NewGoogleBoundary(c, svc.Options, false), p, "gemini-2.5-flash", "generateContent", false, []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`))
		} else {
			c, rec = newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
			_, err = svc.ForwardConverted(t.Context(), gatewayexchange.NewGoogleBoundary(c, svc.Options, false), p, protocol.ProtocolAnthropicMessages, []byte(`{"model":"gemini-2.5-flash","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`))
		}
		var failure *failover.UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.True(t, failure.IsCredentialFailure())
		require.False(t, c.Writer.Written())
		require.Zero(t, stub.callCount)
		source := protocol.ProtocolAnthropicMessages
		if native {
			source = protocol.ProtocolGeminiGenerateContent
		}
		rules := gatewaytestkit.ErrorRules([]*errorpolicy.ErrorPassthroughRule{{Name: "unsafe", Enabled: true, MatchMode: "any", ErrorCodes: []int{502}, PassthroughBody: true, ResponseCode: new(418)}})
		gatewayhttp.WriteTextFailure(c, source, rules, failure, false)
		require.Equal(t, 502, rec.Code)
		require.Contains(t, rec.Body.String(), "Upstream provider is unavailable")
		require.NotContains(t, rec.Body.String(), "internal-tenant-identity")
		require.NotContains(t, err.Error(), "internal-tenant-identity")
	}
}
