package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/site"
)

// favicon_test.go exercises the public icon and root redirect without authentication.

type faviconSource struct {
	calendarPublicSource
	values map[string]string
	err    error
}

// LoadSiteFavicon returns the current test snapshot or a simulated read error.
func (s *faviconSource) LoadSiteFavicon(context.Context) (map[string]string, error) {
	return s.values, s.err
}

// TestFaviconRoutes checks stable-address validation across publication and read failures.
func TestFaviconRoutes(t *testing.T) {
	source := &faviconSource{}
	handler := NewPublicHandler(site.NewPublicService(source, timezone.NewCalendar(time.UTC), "UTC"), "test")
	router := gin.New()
	group := router.Group("/api/v1/settings", func(c *gin.Context) {
		c.Header("X-Test-Settings-Group", "yes")
	})
	RegisterPublicRoutes(router, group, handler)
	const path = "/api/v1/settings/favicon"
	read := func(method, url, etag string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, url, nil)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, request)
		return w
	}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		alias := read(method, "/favicon.ico", "")
		require.Equal(t, 302, alias.Code)
		require.Equal(t, path, alias.Header().Get("Location"))
		require.Equal(t, "no-store", alias.Header().Get("Cache-Control"))
		require.Empty(t, alias.Header().Get("X-Test-Settings-Group"))
	}
	icon := read(http.MethodGet, path, "")
	require.Equal(t, 200, icon.Code)
	require.Equal(t, "yes", icon.Header().Get("X-Test-Settings-Group"))
	require.Equal(t, "image/png", icon.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", icon.Header().Get("X-Content-Type-Options"))
	require.Equal(t, "public, no-cache", icon.Header().Get("Cache-Control"))
	builtin, err := png.Decode(icon.Body)
	require.NoError(t, err)
	require.Equal(t, image.Rect(0, 0, 192, 192), builtin.Bounds())
	etag := icon.Header().Get("ETag")
	require.NotEmpty(t, etag)
	require.Equal(t, 304, read(http.MethodGet, path, etag).Code)
	source.values = map[string]string{site.SettingKeySiteLogo: "/brand.svg"}
	missing := read(http.MethodGet, path, etag)
	require.Equal(t, 404, missing.Code)
	require.Equal(t, "no-store", missing.Header().Get("Cache-Control"))

	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(builtin.Bounds())))
	raw, err := json.Marshal("data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()))
	require.NoError(t, err)
	prepared, err := site.SettingsParticipant().Prepare(t.Context(), map[string]json.RawMessage{
		site.SettingKeySiteLogo:    json.RawMessage(`"/brand.svg"`),
		site.SettingKeySiteFavicon: raw,
	}, source.values)
	require.NoError(t, err)
	source.values = prepared.Values
	updated := read(http.MethodGet, path, etag)
	require.Equal(t, 200, updated.Code)
	require.Equal(t, buf.Bytes(), updated.Body.Bytes())
	require.NotEqual(t, etag, updated.Header().Get("ETag"))
	head := read(http.MethodHead, path, "")
	require.Equal(t, 200, head.Code)
	require.Equal(t, updated.Header().Get("Content-Length"), head.Header().Get("Content-Length"))
	require.Empty(t, head.Body.Bytes())
	require.Equal(t, 304, read(http.MethodHead, path, updated.Header().Get("ETag")).Code)
	source.err = errors.New("unavailable")
	failed := read(http.MethodGet, path, "")
	require.Equal(t, 500, failed.Code)
	require.Equal(t, "no-store", failed.Header().Get("Cache-Control"))
}

// TestSetupFavicons checks that the unconfigured server needs no settings provider.
func TestSetupFavicons(t *testing.T) {
	router := gin.New()
	RegisterSetupFavicons(router)
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		alias := httptest.NewRecorder()
		router.ServeHTTP(alias, httptest.NewRequest(method, "/favicon.ico", nil))
		require.Equal(t, http.StatusFound, alias.Code)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, alias.Header().Get("Location"), nil))
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "image/png", w.Header().Get("Content-Type"))
		if method == http.MethodHead {
			require.Empty(t, w.Body.Bytes())
		} else {
			require.Equal(t, defaultFavicon, w.Body.Bytes())
		}
	}
}
