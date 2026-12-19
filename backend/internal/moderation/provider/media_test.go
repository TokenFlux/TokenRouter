package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/moderation/contract"
)

// TestContentModerationSnapshotStopsImmediatelyWhenContextCanceled supplies one
// hundred pending images with an already-canceled context. It checks preserved
// result count and a cancellation error status for every entry, without
// asserting elapsed time.
func TestContentModerationSnapshotStopsImmediatelyWhenContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel before dispatch to distinguish rejection of pending references from
	// interruption of an image download that has already started in a worker.
	cancel()
	media := make([]contract.ContentModerationMedia, 100)
	for index := range media {
		media[index] = contract.ContentModerationMedia{OriginalRef: "https://example.com/image.png", SnapshotStatus: "pending"}
	}

	result := SnapshotMediaWithProxy(ctx, media, nil)

	require.Len(t, result, len(media))
	for _, item := range result {
		require.Equal(t, "error", item.SnapshotStatus)
		require.Contains(t, item.SnapshotError, context.Canceled.Error())
	}
}

// TestContentModerationSnapshotTotalByteBudgetIsAtomic makes two serial
// reservations around the total limit. It checks that the rejected second claim
// leaves the counter unchanged; this case does not schedule competing CAS
// operations.
func TestContentModerationSnapshotTotalByteBudgetIsAtomic(t *testing.T) {
	var retained atomic.Int64

	require.True(t, reserveContentModerationSnapshotBytes(&retained, maxContentModerationSnapshotTotalBytes-1))
	require.False(t, reserveContentModerationSnapshotBytes(&retained, 2))
	require.Equal(t, int64(maxContentModerationSnapshotTotalBytes-1), retained.Load())
}

// TestContentModerationDataImageRejectsDecodedPayloadOverLimit supplies a
// base64 payload whose decoded size exceeds the individual image cap. It checks
// that decoding returns an error carrying the size-limit message.
func TestContentModerationDataImageRejectsDecodedPayloadOverLimit(t *testing.T) {
	payload := strings.Repeat("A", base64.StdEncoding.EncodedLen(maxContentModerationSnapshotBytes+1))

	_, _, err := decodeContentModerationDataImage("data:image/png;base64," + payload)

	require.Error(t, err)
	require.Contains(t, err.Error(), "20 MB")
}

// TestContentModerationSnapshotRejectsWrongMIMEAndPrivateRedirect calls MIME
// validation and the client redirect callback directly. It checks rejection of
// text/plain and a loopback redirect before any HTTP redirect exchange is made.
func TestContentModerationSnapshotRejectsWrongMIMEAndPrivateRedirect(t *testing.T) {
	_, err := normalizeContentModerationImageMIME("text/plain")
	require.Error(t, err)

	client := newContentModerationSnapshotClient()
	redirect := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/redirected.png", nil)
	require.Error(t, client.CheckRedirect(redirect, nil))
}

// TestContentModerationRemoteSnapshotRejectsPrivateAddress supplies a loopback
// HTTP image URL. It checks that fetching returns a private-address error
// during initial host validation before the download transport can connect.
func TestContentModerationRemoteSnapshotRejectsPrivateAddress(t *testing.T) {
	_, _, err := fetchContentModerationImage(context.Background(), "http://127.0.0.1/private.png")

	require.Error(t, err)
	require.Contains(t, err.Error(), "private or local image addresses")
}

// TestContentModerationSnapshotBlocksNonPublicRanges checks that CGNAT,
// unspecified, benchmark, reserved, NAT64, 6to4, Teredo, documentation, zoned,
// and IPv4-mapped nonpublic addresses are rejected while public addresses pass.
func TestContentModerationSnapshotBlocksNonPublicRanges(t *testing.T) {
	blocked := []string{
		"0.0.0.0",
		"0.0.0.1",
		"10.0.0.1",
		"100.64.0.1",
		"100.127.255.254",
		"127.0.0.1",
		"169.254.169.254",
		"172.16.0.1",
		"192.0.0.1",
		"192.0.2.1",
		"192.88.99.1",
		"192.168.1.1",
		"198.18.0.1",
		"198.19.255.254",
		"198.51.100.1",
		"203.0.113.1",
		"224.0.0.1",
		"240.0.0.1",
		"255.255.255.255",
		"::",
		"::1",
		"::127.0.0.1",
		"::ffff:127.0.0.1",
		"::ffff:100.64.0.1",
		"::ffff:169.254.169.254",
		"::ffff:0.0.0.1",
		"64:ff9b::1",
		"64:ff9b:1::1",
		"100::1",
		"2001::1",
		"2001:2::1",
		"2001:db8::1",
		"2002::1",
		"fc00::1",
		"fe80::1",
		"fe80::1%eth0",
		"fec0::1",
		"ff02::1",
	}
	for _, raw := range blocked {
		addr, err := netip.ParseAddr(raw)
		require.NoError(t, err, raw)
		require.False(t, isContentModerationPublicAddr(addr), "expected %s blocked", raw)
		if ip := net.ParseIP(raw); ip != nil {
			require.False(t, isContentModerationPublicIP(ip), "expected net.IP %s blocked", raw)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"93.184.216.34",
		"2606:2800:220:1:248:1893:25c8:1946",
	}
	for _, raw := range allowed {
		addr, err := netip.ParseAddr(raw)
		require.NoError(t, err, raw)
		require.True(t, isContentModerationPublicAddr(addr), "expected %s allowed", raw)
		require.True(t, isContentModerationPublicIP(net.ParseIP(raw)), "expected net.IP %s allowed", raw)
	}
	require.False(t, isContentModerationPublicIP(nil))

	for _, u := range []string{"http://100.64.0.1/x.png", "http://[::ffff:127.0.0.1]/x.png", "http://localhost/x.png"} {
		_, _, err := fetchContentModerationImage(context.Background(), u)
		require.Error(t, err, u)
		require.Contains(t, err.Error(), "private or local image addresses", u)
	}
}

// TestContentModerationSnapshotProxyEnforcement verifies remote snapshots route
// through the resolved proxy, reject proxy redirects to nonpublic literals, and
// fail closed when proxy resolution or client creation fails.
func TestContentModerationSnapshotProxyEnforcement(t *testing.T) {
	var pngBuf bytes.Buffer
	require.NoError(t, png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
	pngBytes := pngBuf.Bytes()
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	var proxied atomic.Int64
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer proxySrv.Close()

	// Valid proxy handles remote image without local DNS lookup.
	result := SnapshotMediaWithProxy(context.Background(), []contract.ContentModerationMedia{
		{OriginalRef: "http://moderation-snapshot-test.invalid/pic.png"},
	}, func() (string, error) {
		return proxySrv.URL, nil
	})
	require.Len(t, result, 1)
	require.Equal(t, "ready", result[0].SnapshotStatus)
	require.Equal(t, int64(1), proxied.Load())

	// Proxied client still rejects redirects to CGNAT/private literals.
	proxiedClient, err := getContentModerationProxiedSnapshotClient(proxySrv.URL)
	require.NoError(t, err)
	require.Error(t, proxiedClient.CheckRedirect(httptest.NewRequest(http.MethodGet, "http://100.64.0.1/x.png", nil), nil))

	// Proxy resolution failure fails remote entry closed and still decodes data URL.
	var directHits atomic.Int64
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer directSrv.Close()

	failed := SnapshotMediaWithProxy(context.Background(), []contract.ContentModerationMedia{
		{OriginalRef: directSrv.URL + "/pic.png"},
		{OriginalRef: dataURL},
	}, func() (string, error) {
		return "", errors.New("proxy expired")
	})
	require.Len(t, failed, 2)
	require.Equal(t, "error", failed[0].SnapshotStatus)
	require.Contains(t, failed[0].SnapshotError, "proxy expired")
	require.Nil(t, failed[0].Content)
	require.Equal(t, "ready", failed[1].SnapshotStatus)
	require.Zero(t, directHits.Load())

	// Malformed proxy URL fails client creation instead of dialing directly.
	badProxy := SnapshotMediaWithProxy(context.Background(), []contract.ContentModerationMedia{
		{OriginalRef: "http://moderation-snapshot-test.invalid/pic.png"},
	}, func() (string, error) {
		return "://bad-proxy", nil
	})
	require.Len(t, badProxy, 1)
	require.Equal(t, "error", badProxy[0].SnapshotStatus)
	require.Contains(t, badProxy[0].SnapshotError, "build moderation snapshot proxy client")
}
