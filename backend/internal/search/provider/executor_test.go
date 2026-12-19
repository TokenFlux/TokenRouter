package provider

import (
	"context"
	"fmt"
	"net"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/search/contract"
)

// TestIsProxyError_Classification verifies that only proxy-layer failures return
// true, while ordinary upstream network/TLS/API errors and cancellation allow
// failover to continue.
func TestIsProxyError_Classification(t *testing.T) {
	require.False(t, isProxyError(nil))
	require.False(t, isProxyError(context.Canceled))
	require.False(t, isProxyError(context.DeadlineExceeded))
	require.False(t, isProxyError(fmt.Errorf("dial tcp: connection refused")))
	require.False(t, isProxyError(fmt.Errorf("tls handshake timeout")))
	require.False(t, isProxyError(fmt.Errorf("net/http: timeout awaiting response headers")))
	require.False(t, isProxyError(fmt.Errorf("x509: certificate has expired")))
	require.False(t, isProxyError(fmt.Errorf("API rate limit exceeded")))
	require.False(t, isProxyError(&net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("connection refused")}))

	require.True(t, isProxyError(fmt.Errorf("proxyconnect tcp: dial tcp 10.0.0.1:8080: i/o timeout")))
	require.True(t, isProxyError(fmt.Errorf("i/o timeout while connecting to proxy")))
	require.True(t, isProxyError(fmt.Errorf("socks connect failed")))
	require.True(t, isProxyError(fmt.Errorf("Proxy Authentication Required")))
	require.True(t, isProxyError(fmt.Errorf("invalid proxy URL: bad scheme")))
}

// TestExecutor_BuildProviderRejectsUnknownType verifies that unknown supplier
// types return an error instead of silently falling back to Brave.
func TestExecutor_BuildProviderRejectsUnknownType(t *testing.T) {
	exec := NewExecutor()
	_, err := exec.buildProvider(contract.ProviderConfig{Type: "unknown"}, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown provider type")
}

// TestGetSearchHTTPClient verifies shared-pool retrieval and proxy validation.
func TestGetSearchHTTPClient(t *testing.T) {
	c1, err := getSearchHTTPClient("")
	require.NoError(t, err)
	require.NotNil(t, c1)
	c2, err := getSearchHTTPClient("")
	require.NoError(t, err)
	require.Same(t, c1, c2)

	_, err = getSearchHTTPClient("://bad-url")
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid proxy URL")

	cHTTP, err := getSearchHTTPClient("http://proxy.example.com:8080")
	require.NoError(t, err)
	require.NotNil(t, cHTTP)

	cSOCKS, err := getSearchHTTPClient("socks5://proxy.example.com:1080")
	require.NoError(t, err)
	require.NotNil(t, cSOCKS)
}
