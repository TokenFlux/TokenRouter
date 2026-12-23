package httpapi

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
)

// favicon.go serves the current site icon at a stable public address.
// Conventional icon requests redirect there to share validation and cache policy.

// The stable icon URL is also used by the embedded setup document.
const faviconPath = "/api/v1/settings/favicon"

// defaultFavicon is the 192px rendering of frontend/public/logo.svg.
//
//go:embed favicon.png
var defaultFavicon []byte

// RegisterSetupFavicons supplies the built-in icon before site settings exist.
func RegisterSetupFavicons(router gin.IRoutes) {
	registerFaviconRedirect(router)
	router.Match([]string{http.MethodGet, http.MethodHead}, faviconPath, func(c *gin.Context) {
		serveFavicon(c, defaultFavicon)
	})
}

// registerFaviconRedirect keeps root icon requests out of the SPA fallback.
func registerFaviconRedirect(router gin.IRoutes) {
	router.Match([]string{http.MethodGet, http.MethodHead}, "/favicon.ico", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Redirect(http.StatusFound, faviconPath)
	})
}

// GetFavicon revalidates the current PNG when clients reuse its stable URL.
// @project-doc docs/interfaces/http_api.md#site_favicon
func (h *PublicHandler) GetFavicon(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	data, err := h.settingService.GetCustomFavicon(c.Request.Context())
	if err != nil {
		httpx.ErrorFrom(c, err)
		return
	}
	if data == nil {
		data = defaultFavicon
	}
	serveFavicon(c, data)
}

// serveFavicon validates conditional requests against the actual PNG bytes.
func serveFavicon(c *gin.Context, data []byte) {
	c.Header("Content-Type", "image/png")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("ETag", fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
	c.Header("Cache-Control", "public, no-cache")
	http.ServeContent(c.Writer, c.Request, "favicon.png", time.Time{}, bytes.NewReader(data))
}
