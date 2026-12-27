package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/plugin"
)

// document_test.go exercises the native fallback and public and authenticated metadata boundaries.

// TestApplicationDocuments verifies deep links, aliases, versioned assets and access checks.
func TestApplicationDocuments(t *testing.T) {
	engine, h, runtime, files, _ := publicFixture(t)
	view := runtime.loaded["test.http"]
	page := &view.Installation.Manifest.Frontend.Pages[0]
	page.Audience = "public"
	page.Mount = "/garden"
	page.Document = "frontend/site/index.html"
	view.Installation.PageLocations = map[string]plugin.PageLocation{"home": {Aliases: []string{"/farm"}}}
	data := []byte("<!doctype html><html><head><title>sample</title></head><body>example</body></html>")
	files.content[view.Package.Directory+":"+page.Document] = data
	view.Package.Files[page.Document] = plugin.Asset{Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	engine.NoRoute(h.Frontend(func(c *gin.Context) { c.String(200, "host") }, func(context.Context) bool { return false }))
	request := func(uri, role string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, uri, nil)
		if role != "" {
			req.Header.Set("Authorization", "Bearer "+role)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}
	res := request("/garden/orders", "")
	require.Equal(t, 200, res.Code)
	require.Contains(t, res.Body.String(), `<base href="/api/v1/plugins/test.http/assets/1.0.0/frontend/site/">`)
	require.Contains(t, res.Body.String(), `data-mount="/garden/"`)
	require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
	require.Equal(t, "/garden/orders?lang=zh", request("/farm/orders?lang=zh", "").Header().Get("Location"))
	require.Equal(t, "host", request("/gardeners", "").Body.String())
	require.Equal(t, 404, request("/garden/no.js", "").Code)
	guest := request("/api/v1/plugins/public-ui", "").Body.String()
	require.Contains(t, guest, "/garden")
	require.NotContains(t, guest, "settings")
	require.Equal(t, 404, request("/api/v1/plugins/test.http/assets/1.0.0/frontend/site/index.html", "").Code)
	page.Audience = "admin"
	require.Equal(t, "host", request("/garden/orders", "").Body.String())
	require.Equal(t, 404, request("/api/v1/plugins/test.http/public-document/home", "").Code)
	require.Equal(t, 401, request("/api/v1/plugins/test.http/document/home", "").Code)
	require.Equal(t, 404, request("/api/v1/plugins/test.http/document/home", "user").Code)
	require.Equal(t, 200, request("/api/v1/plugins/test.http/document/home", "admin").Code)
	view.Installation.Enabled = false
	require.Equal(t, "host", request("/garden/orders", "").Body.String())
}
