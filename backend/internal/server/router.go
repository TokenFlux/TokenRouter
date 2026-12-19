package server

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// router.go assembles middleware and module routes on a shared Gin engine.
// Public health and setup-status endpoints remain available alongside module
// routes. App supplies one ordered middleware chain and an optional frontend
// handler, then module registration callbacks add their endpoints to the same
// Gin engine after the common routes. Embedded frontend serving runs on
// NoRoute so registered API routes always take precedence, with a single
// negotiation hook on /models for the shared browser model marketplace page.

// RouterRuntime holds app's ordered middleware and module registrations for one engine.
type RouterRuntime struct {
	Middleware []gin.HandlerFunc // global middleware in execution order
	// Frontend serves the embedded SPA and static assets via NoRoute when
	// nonnil, plus content negotiation on the shared /models route.
	Frontend gin.HandlerFunc
	Register []func(*gin.Engine) error // module route registration callbacks
}

// SetupRouter installs middleware, all routes, and optional frontend serving.
// Callers provide a nonnil runtime and engine before serving requests; registration
// callbacks run in slice order after the common endpoints have been registered,
// stopping and returning the first registration error.
func SetupRouter(r *gin.Engine, runtime *RouterRuntime) (*gin.Engine, error) {
	r.Use(runtime.Middleware...)
	if runtime.Frontend != nil {
		// /models serves both the gateway model list API and the public HTML
		// model marketplace page. Intercept only that matched route so every
		// other registered endpoint bypasses the embedded frontend directly.
		r.Use(func(c *gin.Context) {
			if c.Request != nil && c.Request.URL != nil &&
				c.FullPath() == "/models" &&
				strings.TrimSpace(c.Request.URL.Path) == "/models" {
				runtime.Frontend(c)
				return
			}
			c.Next()
		})
	}
	RegisterCommonRoutes(r)
	for _, register := range runtime.Register {
		if err := register(r); err != nil {
			return nil, err
		}
	}
	if runtime.Frontend != nil {
		r.NoRoute(runtime.Frontend)
	}
	return r, nil
}

// RegisterCommonRoutes adds public health, telemetry acknowledgement, and setup status.
// The setup response describes an already configured process; callers register
// these routes once per engine because Gin rejects duplicate method/path pairs.
func RegisterCommonRoutes(r *gin.Engine) {
	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// Acknowledge Claude Code telemetry requests without processing their payload.
	r.POST("/api/event_logging/batch", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	// The frontend uses this completed status to detect the restart after setup.
	r.GET("/setup/status", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"code": 0,
			"data": gin.H{
				"needs_setup": false,
				"step":        "completed",
			},
		})
	})
}
