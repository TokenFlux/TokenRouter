package provider

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDownloadRejectsHTTPAndDowngradeRedirects exposes a local TLS redirect to an unencrypted destination.
// Both a direct HTTP URL and a downgrade redirect fail before archive bytes can be accepted.
func TestDownloadRejectsHTTPAndDowngradeRedirects(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.invalid/plugin", http.StatusFound)
	}))
	defer server.Close()
	download, err := newDownloader(DownloadOptions{})
	require.NoError(t, err)
	download.client.Transport = server.Client().Transport
	_, err = download.get(t.Context(), "http://example.invalid/plugin")
	require.Error(t, err)
	_, err = download.get(t.Context(), server.URL)
	require.Error(t, err)
}

// TestDownloadEnforcesURLPolicyAndSupportsSOCKS5H verifies private-host prefixes
// and redirects are rejected, socks5h proxies are accepted, and invalid proxy
// credentials never leak in error messages.
func TestDownloadEnforcesURLPolicyAndSupportsSOCKS5H(t *testing.T) {
	_, err := newDownloader(DownloadOptions{URLPrefix: "https://127.0.0.1/mirror/"})
	require.Error(t, err)

	_, err = newDownloader(DownloadOptions{ProxyURL: "socks5h://proxy.example.com:1080"})
	require.NoError(t, err)

	_, err = newDownloader(DownloadOptions{ProxyURL: "ftp://user:topsecret@proxy.example.com:21"})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "topsecret")

	download, err := newDownloader(DownloadOptions{})
	require.NoError(t, err)
	_, err = download.get(t.Context(), "https://127.0.0.1/plugin.tar.gz")
	require.Error(t, err)

	req, err := http.NewRequest(http.MethodGet, "https://169.254.169.254/latest/meta-data", nil)
	require.NoError(t, err)
	require.Error(t, download.client.CheckRedirect(req, nil))

	_, err = newDownloader(DownloadOptions{URLPrefix: "https://127.0.0.1/mirror/", AllowPrivateHosts: true})
	require.Error(t, err)

	_, err = newDownloader(DownloadOptions{HTTPClient: &http.Client{}})
	require.Error(t, err)

	loopback := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer loopback.Close()
	local, err := newDownloader(DownloadOptions{URLPrefix: loopback.URL + "/mirror/", HTTPClient: loopback.Client(), AllowPrivateHosts: true})
	require.NoError(t, err)
	resp, err := local.get(t.Context(), loopback.URL+"/archive.tar.gz")
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
}
