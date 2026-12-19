package httpx

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// request_origin.go stores and reads the validated public request origin and
// transport security state captured by server middleware.
// Sharing this storage helper in httpx avoids an import cycle between
// server/middleware and domain httpapi packages while keeping forwarded-header
// trust strictly confined to middleware.RequestOrigin.

// requestOriginKey carries the captured origin independently from optional
// legacy client-IP compatibility, which can trust raw headers from any peer.
const requestOriginKey = "tokenrouter.request_origin"

// requestOriginSnapshot holds the validated origin and HTTPS flag captured for
// one incoming request.
type requestOriginSnapshot struct {
	origin string // validated scheme://host origin, or empty when host is unusable
	https  bool   // whether the effective client-facing scheme is HTTPS
}

// SetRequestOrigin records the captured origin and HTTPS state on c.
// Callers supply an already validated origin string (or empty) and the resolved
// HTTPS flag from trusted-proxy middleware. Nil contexts are ignored.
func SetRequestOrigin(c *gin.Context, origin string, https bool) {
	if c == nil {
		return
	}
	c.Set(requestOriginKey, requestOriginSnapshot{
		origin: origin,
		https:  https,
	})
}

// GetRequestOrigin returns the captured origin or the direct request origin.
// The fallback never consumes forwarded headers, allowing isolated handlers and
// tests to operate safely without the router's origin-capturing middleware.
func GetRequestOrigin(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if raw, ok := c.Get(requestOriginKey); ok {
		if snap, ok := raw.(requestOriginSnapshot); ok {
			return snap.origin
		}
	}
	return DirectRequestOrigin(c.Request)
}

// IsRequestHTTPS reports whether the captured request origin uses HTTPS, or
// whether the direct request arrived over TLS when no snapshot is installed.
// The fallback never reads raw forwarded headers.
func IsRequestHTTPS(c *gin.Context) bool {
	if c == nil {
		return false
	}
	if raw, ok := c.Get(requestOriginKey); ok {
		if snap, ok := raw.(requestOriginSnapshot); ok {
			return snap.https
		}
	}
	return c.Request != nil && c.Request.TLS != nil
}

// DirectRequestOrigin derives an HTTP origin from TLS and a validated Host.
// Nil requests or invalid host text return an empty origin, preventing injection
// and avoiding fabricated absolute links when the request has no usable authority.
func DirectRequestOrigin(r *http.Request) string {
	if r == nil || !ValidOriginHost(r.Host) {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// ValidOriginHost rejects authorities containing credentials, paths, whitespace,
// backslashes, or invalid URL syntax.
func ValidOriginHost(host string) bool {
	parsed, err := url.Parse("http://" + host)
	return err == nil && parsed.Host != "" && parsed.Host == host && parsed.User == nil && parsed.Path == "" && parsed.RawQuery == "" && parsed.Fragment == "" && !strings.ContainsAny(host, "\\ \t\r\n")
}

// FirstForwardedToken returns the trimmed first comma-separated entry from a
// forwarded header value.
func FirstForwardedToken(value string) string {
	first, _, _ := strings.Cut(value, ",")
	return strings.TrimSpace(first)
}
