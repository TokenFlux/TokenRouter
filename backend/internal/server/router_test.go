package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestSetupRouterInstallsFrontendOnNoRouteAndModelsOnly verifies that
// SetupRouter routes registered endpoints without invoking the frontend
// handler, invokes it on /models for shared marketplace negotiation, and sends
// unmatched requests to NoRoute.
func TestSetupRouterInstallsFrontendOnNoRouteAndModelsOnly(t *testing.T) {
	frontendCalls := 0
	serveMarketplace := false
	router, err := SetupRouter(gin.New(), &RouterRuntime{
		Frontend: func(c *gin.Context) {
			frontendCalls++
			if c.Request.URL.Path == "/models" && serveMarketplace {
				c.Data(http.StatusOK, "text/html; charset=utf-8", []byte("<html>models</html>"))
				c.Abort()
				return
			}
			if c.FullPath() != "" {
				c.Next()
				return
			}
			if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
				c.String(http.StatusNotFound, "404 page not found")
				c.Abort()
				return
			}
			c.Data(http.StatusOK, "text/html; charset=utf-8", []byte("<html>spa</html>"))
			c.Abort()
		},
		Register: []func(*gin.Engine) error{
			func(r *gin.Engine) error {
				r.POST("/chat/completions", func(c *gin.Context) {
					c.JSON(http.StatusOK, gin.H{"ok": true})
				})
				r.GET("/models", func(c *gin.Context) {
					c.JSON(http.StatusOK, gin.H{"object": "list"})
				})
				return nil
			},
		},
	})
	require.NoError(t, err)

	// Registered non-/models routes bypass runtime.Frontend entirely.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chat/completions", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 0, frontendCalls)

	// Matched GET /models invokes frontend once and falls through to API JSON when declined.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/models?format=codex", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.JSONEq(t, `{"object":"list"}`, rec.Body.String())
	require.Equal(t, 1, frontendCalls)

	// Matched GET /models serves HTML when frontend claims the browser marketplace request.
	serveMarketplace = true
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/models", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "<html>models</html>", rec.Body.String())
	require.Equal(t, 2, frontendCalls)

	// Unmatched GET /dashboard hits NoRoute once and serves SPA HTML.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "<html>spa</html>", rec.Body.String())
	require.Equal(t, 3, frontendCalls)

	// Unmatched POST hits NoRoute once and returns 404.
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/missing", nil))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Equal(t, 4, frontendCalls)
}

// TestSetupRouterReturnsRegistrationError verifies SetupRouter aborts and
// returns the first failing Register callback error without invoking later ones.
func TestSetupRouterReturnsRegistrationError(t *testing.T) {
	boom := errors.New("register failed")
	secondCalled := false
	router, err := SetupRouter(gin.New(), &RouterRuntime{
		Register: []func(*gin.Engine) error{
			func(*gin.Engine) error { return boom },
			func(*gin.Engine) error { secondCalled = true; return nil },
		},
	})
	require.ErrorIs(t, err, boom)
	require.Nil(t, router)
	require.False(t, secondCalled)
}
