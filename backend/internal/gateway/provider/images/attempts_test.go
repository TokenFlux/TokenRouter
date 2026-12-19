package images

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// attempts_test.go verifies Gemini raw HTTP status preservation on failover
// and single-evaluation OAuth error handling.

// TestExecuteGeminiAttemptPreservesRawFailoverStatus ensures 401/403/408/429
// failover errors retain their original status code instead of being raised to
// 502 Bad Gateway.
func TestExecuteGeminiAttemptPreservesRawFailoverStatus(t *testing.T) {
	for _, status := range []int{
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusRequestTimeout,
		http.StatusTooManyRequests,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			transport := &creativeDownloadTransport{
				do: func(*http.Request, string, int64, int) (*http.Response, error) {
					return &http.Response{
						StatusCode: status,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"upstream failure"}}`)),
					}, nil
				},
			}
			deps := &Dependencies{
				Requests:  creativeDownloadRequests{},
				Transport: transport,
			}
			target := gatewayprovider.NewExecutionProvider(&providercore.Record{
				ID:           11,
				Platform:     capability.PlatformGemini,
				Type:         capability.ProviderTypeAPIKey,
				LoadLocation: time.LoadLocation,
				Credentials: map[string]any{
					"api_key":  "gem-test",
					"base_url": "https://generativelanguage.googleapis.com",
				},
			})
			diag := deps.executeGeminiAttempt(context.Background(), target, imageAttempt{
				model:       "gemini-3-pro-image-preview",
				operation:   protocol.ProtocolGeminiGenerateContent,
				contentType: "application/json",
				body:        []byte(`{"contents":[]}`),
			})
			var failoverErr *failover.UpstreamFailoverError
			require.ErrorAs(t, diag.FailoverErr, &failoverErr)
			require.Equal(t, status, failoverErr.StatusCode)
			require.Equal(t, status, diag.StatusCode)
		})
	}
}
