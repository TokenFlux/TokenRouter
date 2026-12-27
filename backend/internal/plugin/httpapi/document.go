package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/plugin"
	"github.com/TokenFlux/TokenRouter/internal/server/httpx"
	"github.com/TokenFlux/TokenRouter/plugin-sdk/go/manifest"
)

// document.go resolves public independent applications ahead of the embedded
// SPA fallback. Protected documents use the authenticated panel client, since
// top-level browser navigation does not include the panel's bearer token.
// Only the installation's accepted HTML entry is rendered as a document.

// Frontend composes the native SPA with enabled, administrator-trusted entries.
// API and gateway routes have already been matched by Gin and take precedence.
// @project-doc docs/interfaces/plugin_contracts.md#standalone_pages
func (h *PublicHandler) Frontend(next gin.HandlerFunc, backendOnly func(context.Context) bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.FullPath() != "" || (c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead) || !h.options.Runtime.Enabled() {
			next(c)
			return
		}
		raw := c.Request.URL.Path
		clean := path.Clean(raw)
		if clean == "/" || strings.Contains(raw, "\\") || (raw != clean && raw != clean+"/") {
			next(c)
			return
		}
		loaded, route, found := h.options.Runtime.ResolvePage(clean)
		if !found {
			next(c)
			return
		}
		suffix := strings.TrimPrefix(clean, route.Path)
		if route.Path != route.Target || (route.Page.Document != "" && raw == route.Path) {
			target := route.Target + suffix
			if route.Page.Document != "" && (suffix == "" || strings.HasSuffix(raw, "/")) {
				target += "/"
			}
			if query := c.Request.URL.RawQuery; query != "" {
				target += "?" + query
			}
			c.Header("Cache-Control", "no-store")
			c.Redirect(http.StatusTemporaryRedirect, target)
			c.Abort()
			return
		}
		if route.Page.Document == "" || backendOnly(c.Request.Context()) {
			next(c)
			return
		}
		if path.Ext(suffix) != "" {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		if route.Page.Audience != "public" {
			next(c)
			return
		}
		data, err := h.pageHTML(c.Request.Context(), loaded, route)
		if err != nil {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Data(http.StatusOK, "text/html; charset=utf-8", data)
		c.Abort()
	}
}

// Document resolves a protected page only after host authentication and role
// checks. Never trust a cached page description as authority for a later read.
func (h *PublicHandler) Document(c *gin.Context) {
	loaded, ok := h.options.Runtime.Snapshot(c.Param("id"))
	role, _ := authctx.GetUserRoleFromContext(c)
	if ok && loaded.Installation != nil && loaded.Installation.Enabled {
		for _, r := range loaded.Installation.PageRoutes() {
			if r.Path != r.Target || r.Page.ID != c.Param("page") || r.Page.Document == "" || (role == "" && r.Page.Audience != "public") || (r.Page.Audience == "admin" && role != "admin") {
				continue
			}
			if data, err := h.pageHTML(c.Request.Context(), loaded, r); err == nil {
				c.Header("Cache-Control", "private, no-store")
				httpx.Success(c, gin.H{"html": string(data), "route": r.Target})
				return
			}
		}
	}
	httpx.NotFound(c, "Plugin page not found")
}

// pageHTML injects the live entry and versioned asset base before author markup,
// without modifying the verified archive or depending on the current deep link.
func (h *PublicHandler) pageHTML(ctx context.Context, loaded plugin.Loaded, route plugin.PageRoute) ([]byte, error) {
	file, err := h.options.Files.Open(ctx, loaded.Package, route.Page.Document, manifest.MaxDocumentBytes)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Reader.Close() }()
	data, err := io.ReadAll(file.Reader)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if file.Metadata.SHA256 != hex.EncodeToString(sum[:]) {
		return nil, errors.New("invalid plugin entry digest")
	}
	item := loaded.Installation
	base := assetURL(item.PluginID, item.Version, path.Dir(route.Page.Document)+"/")
	header := fmt.Sprintf(`<base href="%s"><meta name="tokenrouter-plugin" content="%s" data-page="%s" data-mount="%s/" data-audience="%s">`, html.EscapeString(base), item.PluginID, route.Page.ID, route.Target, route.Page.Audience)
	offset, err := manifest.DocumentHead(data)
	if err != nil {
		return nil, err
	}
	return append(append(data[:offset:offset], header...), data[offset:]...), nil
}
