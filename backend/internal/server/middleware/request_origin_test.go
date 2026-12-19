package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// request_origin_test.go verifies origin capture independently from client IP
// compatibility settings. Forwarding headers affect public metadata only when the
// direct peer belongs to the explicit trusted proxy list; malformed lists fail closed.

// TestRequestOrigin checks trusted, untrusted, malformed, case-folded, and
// comma-separated proxy configurations alongside invalid host rejection.
func TestRequestOrigin(t *testing.T) {
	for _, tc := range []struct {
		name           string   // scenario display name
		peers          []string // trusted peer list
		remoteAddr     string   // direct peer address
		host           string   // raw request Host header
		forwardedHost  string   // X-Forwarded-Host header
		forwardedProto string   // X-Forwarded-Proto header
		wantOrigin     string   // resulting public origin
		wantHTTPS      bool     // resulting HTTPS flag
	}{
		{
			name:           "untrusted",
			peers:          nil,
			remoteAddr:     "127.0.0.1:1234",
			host:           "internal.test",
			forwardedHost:  "public.test",
			forwardedProto: "https",
			wantOrigin:     "http://internal.test",
			wantHTTPS:      false,
		},
		{
			name:           "trusted",
			peers:          []string{"127.0.0.1/32"},
			remoteAddr:     "127.0.0.1:1234",
			host:           "internal.test",
			forwardedHost:  "public.test",
			forwardedProto: "https",
			wantOrigin:     "https://public.test",
			wantHTTPS:      true,
		},
		{
			name:           "invalid list",
			peers:          []string{"127.0.0.1", "invalid"},
			remoteAddr:     "127.0.0.1:1234",
			host:           "internal.test",
			forwardedHost:  "public.test",
			forwardedProto: "https",
			wantOrigin:     "http://internal.test",
			wantHTTPS:      false,
		},
		{
			name:           "trusted uppercase proto and comma chains",
			peers:          []string{"10.0.0.0/8"},
			remoteAddr:     "10.1.2.3:4567",
			host:           "internal.test",
			forwardedHost:  "public.example.com:8443, proxy.internal",
			forwardedProto: "HTTPS, http",
			wantOrigin:     "https://public.example.com:8443",
			wantHTTPS:      true,
		},
		{
			name:           "trusted rejects invalid forwarded host syntax",
			peers:          []string{"127.0.0.1"},
			remoteAddr:     "127.0.0.1:1234",
			host:           "internal.test",
			forwardedHost:  "evil.com/x?a=1#",
			forwardedProto: "https",
			wantOrigin:     "https://internal.test",
			wantHTTPS:      true,
		},
		{
			name:           "trusted hostless request preserves https flag",
			peers:          []string{"127.0.0.1"},
			remoteAddr:     "127.0.0.1:1234",
			host:           "",
			forwardedHost:  "",
			forwardedProto: "https",
			wantOrigin:     "",
			wantHTTPS:      true,
		},
		{
			name:           "trusted peer without port in remote addr",
			peers:          []string{"127.0.0.1"},
			remoteAddr:     "127.0.0.1",
			host:           "internal.test",
			forwardedHost:  "public.test",
			forwardedProto: "https",
			wantOrigin:     "https://public.test",
			wantHTTPS:      true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := gin.New()
			router.Use(RequestOrigin(tc.peers))
			var gotOrigin string
			var gotHTTPS bool
			router.GET("/", func(c *gin.Context) {
				gotOrigin = httpx.GetRequestOrigin(c)
				gotHTTPS = httpx.IsRequestHTTPS(c)
				c.Status(http.StatusOK)
			})
			request := httptest.NewRequest(http.MethodGet, "http://internal.test/", nil)
			request.RemoteAddr = tc.remoteAddr
			request.Host = tc.host
			if tc.forwardedHost != "" {
				request.Header.Set("X-Forwarded-Host", tc.forwardedHost)
			}
			if tc.forwardedProto != "" {
				request.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, request)
			require.Equal(t, tc.wantOrigin, gotOrigin)
			require.Equal(t, tc.wantHTTPS, gotHTTPS)
		})
	}
}
