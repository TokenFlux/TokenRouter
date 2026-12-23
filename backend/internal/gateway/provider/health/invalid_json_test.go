package health

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// invalid_json_test.go checks that NonJSONUpstreamFailure constructs failover
// errors through PoolFailure so Platform, cloned headers, and ProviderBlocked
// veto semantics are preserved, including when provider is nil.

// TestNonJSONUpstreamFailure_UsesPoolFailure verifies Platform, header cloning,
// pool-mode same-provider retryability, and ProviderBlocked veto behavior.
func TestNonJSONUpstreamFailure_UsesPoolFailure(t *testing.T) {
	headers := http.Header{"X-Request-Id": {"req-1"}}
	resp := &http.Response{StatusCode: http.StatusOK, Header: headers}
	body := []byte("<html>bad gateway</html>")
	parseErr := errors.New("invalid character '<'")

	target := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID:       12,
		Name:     "pool-node",
		Platform: capability.PlatformOpenAI,
		Type:     capability.ProviderTypeAPIKey,
		Credentials: map[string]any{
			"pool_mode":                    true,
			"pool_mode_retry_status_codes": []any{float64(http.StatusBadGateway)},
		},
	})

	err := NonJSONUpstreamFailure(context.Background(), nil, resp, target, body, parseErr, "gpt-5")
	var fo *failover.UpstreamFailoverError
	require.ErrorAs(t, err, &fo)
	require.Equal(t, http.StatusBadGateway, fo.StatusCode)
	require.Equal(t, capability.PlatformOpenAI, fo.Platform)
	require.True(t, fo.RetryableOnSameProvider)
	headers.Set("X-Request-Id", "mutated")
	require.Equal(t, "req-1", http.Header(fo.ResponseHeaders).Get("X-Request-Id"))

	obs := &invalidJSONObservation{provider: target, blocked: true}
	blockedErr := obs.Failover(http.StatusBadGateway, http.Header{"X-Test": {"1"}}, body, true)
	require.ErrorAs(t, blockedErr, &fo)
	require.True(t, fo.ProviderBlocked)
	require.False(t, fo.RetryableOnSameProvider, "ProviderBlocked must veto same-provider retry")
	require.Equal(t, capability.PlatformOpenAI, fo.Platform)

	nilErr := NonJSONUpstreamFailure(context.Background(), nil, &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Nil": {"1"}}}, nil, body, parseErr)
	require.ErrorAs(t, nilErr, &fo)
	require.Equal(t, http.StatusBadGateway, fo.StatusCode)
	require.Empty(t, fo.Platform)
}
