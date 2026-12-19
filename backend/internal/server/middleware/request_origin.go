package middleware

import (
	"net"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/pkg/ipmatch"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// request_origin.go captures the public origin using explicit proxy peer trust.
// Social metadata, OAuth callbacks, and HTTPS cookie decisions share one
// captured origin even when no frontend address is configured. Forwarded host
// and scheme are accepted only from peers in the same explicit address list
// used to configure Gin's proxy trust.

// RequestOrigin creates middleware for the configured trusted proxy addresses.
// Invalid lists disable all forwarded-origin handling. Install this before
// frontend serving, and pass nil when proxy trust was not explicitly configured.
func RequestOrigin(trusted []string) gin.HandlerFunc {
	// Match Gin's all-or-nothing trust configuration: a malformed entry must
	// not leave an earlier valid prefix able to supply forwarded origin headers.
	var rules *ipmatch.CompiledIPRules
	if len(trusted) > 0 && len(ipmatch.ValidateIPPatterns(trusted)) == 0 {
		rules = ipmatch.CompileIPRules(trusted)
	}
	return func(c *gin.Context) {
		origin := httpx.DirectRequestOrigin(c.Request)
		https := c.Request != nil && c.Request.TLS != nil
		if c.Request != nil && rules != nil {
			peer := net.ParseIP(ipmatch.NormalizeIP(c.Request.RemoteAddr))
			if ipmatch.MatchesCompiledRules(peer, rules) {
				proto := strings.ToLower(httpx.FirstForwardedToken(c.GetHeader("X-Forwarded-Proto")))
				if proto == "http" || proto == "https" {
					https = proto == "https"
				}
				host := httpx.FirstForwardedToken(c.GetHeader("X-Forwarded-Host"))
				if host == "" || !httpx.ValidOriginHost(host) {
					if httpx.ValidOriginHost(c.Request.Host) {
						host = c.Request.Host
					} else {
						host = ""
					}
				}
				if host != "" {
					scheme := "http"
					if https {
						scheme = "https"
					}
					origin = scheme + "://" + host
				}
			}
		}
		httpx.SetRequestOrigin(c, origin, https)
		c.Next()
	}
}

// GetRequestOrigin returns the captured origin or the direct request origin.
// The fallback never consumes forwarded headers, allowing isolated handlers and
// tests to operate safely without the router's origin-capturing middleware.
func GetRequestOrigin(c *gin.Context) string {
	return httpx.GetRequestOrigin(c)
}
