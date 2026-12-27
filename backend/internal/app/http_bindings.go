package app

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	audithttp "github.com/TokenFlux/TokenRouter/internal/audit/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	gatewayhttpapi "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	identityhttp "github.com/TokenFlux/TokenRouter/internal/identity/httpapi"
	redisinfra "github.com/TokenFlux/TokenRouter/internal/infra/redis"
	mcphttp "github.com/TokenFlux/TokenRouter/internal/mcp/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/notification"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/plugin"
	pluginhttp "github.com/TokenFlux/TokenRouter/internal/plugin/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/requestlog"
	routinghttpapi "github.com/TokenFlux/TokenRouter/internal/routing/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/server"
	"github.com/TokenFlux/TokenRouter/internal/server/middleware"
	"github.com/TokenFlux/TokenRouter/internal/server/runtimeconfig"
	"github.com/TokenFlux/TokenRouter/internal/settings"
	"github.com/TokenFlux/TokenRouter/internal/site"
	sitehttp "github.com/TokenFlux/TokenRouter/internal/site/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/web"
)

// http_bindings.go assembles router middleware, publishes HTTP settings, and
// binds application route registration. HTTP middleware reads published locale
// and CSP frame origins while settings updates refresh those values. Failed
// refreshes retain the last successful state, and embedded frontend builds add
// cache invalidation to the same notification that reloads frame origins.

// httpRouteMount registers application route families with their shared
// security middleware.
type httpRouteMount func(*gin.Engine, httpRouteSecurity, gin.HandlerFunc, func(*gin.RouterGroup))

// provideRouterRuntime constructs middleware and route registration, and
// registers settings shutdown hooks before lifecycle startup. It reads the
// default locale during construction, initializes frame origins during startup,
// and retains prior values when either settings refresh fails. Embedded
// frontend construction can return an error after hooks have been registered;
// the application rollback owns their cleanup.
func provideRouterRuntime(requests *requestlog.Service, public *site.PublicService, pages *sitehttp.PageHandler, backendMode *admission.BackendMode, store *settings.Store, redisClient *redis.Client, manager *lifecycle.Manager, cfg *config.Config, mount httpRouteMount, panelSettings *runtimeconfig.PanelSettings, opsService *ops.OpsService, jwtAuth identityhttp.JWTAuthMiddleware, adminAuth identityhttp.AdminAuthMiddleware, auditLog audithttp.AuditLogMiddleware, stepUpAuth identityhttp.StepUpAuthMiddleware, mcpHandler *mcphttp.Handler, pluginPages *pluginhttp.PublicHandler, pluginManager *plugin.Manager,
) (*server.RouterRuntime, error) {
	// Seal update admission before waiting for HTTP handlers, then wait for
	// accepted settings work so later settings subscribers and shared stores can close safely.
	manager.Register(lifecycle.Hook{Name: "SettingsUpdateAdmission", StopOrder: 14, Stop: func(context.Context) error { store.Updates().Seal(); return nil }})
	manager.Register(lifecycle.Hook{Name: "SettingsUpdates", StopOrder: 17, Stop: store.Updates().Stop})

	var defaultLanguage atomic.Value
	defaultLanguage.Store("en")
	refreshLanguage := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		// A failed locale read leaves the last published value available. The
		// initial English value therefore remains usable when construction cannot load this setting.
		if value, err := store.GetValue(ctx, "default_locale"); err == nil {
			defaultLanguage.Store(value)
		}
	}
	refreshLanguage()
	unsubscribeLanguage := store.Subscribe(refreshLanguage)
	var origins atomic.Pointer[[]string]
	empty := []string{}
	origins.Store(&empty)
	refresh := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		next, err := public.GetFrameSrcOrigins(ctx)
		// Replace origins after a successful read so CSP readers use a complete
		// slice; failures retain the previously published origins, including the initial empty slice.
		if err == nil {
			origins.Store(&next)
		}
	}
	middleware.SetIngressRejectRecorder(opsService)
	rt := &server.RouterRuntime{Middleware: []gin.HandlerFunc{
		middleware.RequestLogger(requests.Observe),
		middleware.Locale(func() string { value, _ := defaultLanguage.Load().(string); return value }),
		identityhttp.SessionBindingContext(func() identityhttp.ForwardedIPSettings {
			value := cfg.ForwardedClientIPSettings()
			return identityhttp.ForwardedIPSettings{TrustForwardedIP: value.TrustForwardedIP, Headers: value.Headers}
		}), middleware.Logger(), middleware.CORS(cfg.Security.CORS),
		middleware.SecurityHeaders(cfg.Security.CSP, func() []string { return *origins.Load() }), middleware.ServerTiming(cfg.Server.EnableServerTiming),
	}}
	endpoints := make(map[protocol.ProtocolID]string)
	for _, entry := range gatewayhttpapi.ProtocolEndpoints() {
		endpoints[entry.ID] = entry.Endpoint
	}
	protocolCatalog := routinghttpapi.NewProtocolCatalogHandler(endpoints)
	notify := refresh
	if web.HasEmbeddedFrontend() {
		frontend, err := web.NewFrontendServer(public)
		if err != nil {
			return nil, err
		}
		frontend.SetOverrideDir(filepath.Join(config.ResolveDataDir(cfg.Storage.Dir), "public"))
		rt.Frontend = pluginPages.Frontend(frontend.Middleware(), backendMode.Enabled)
		// One settings notification invalidates rendered public data before loading
		// frame origins, so later HTML generation and CSP reads can consume the refreshed inputs.
		notify = func() { frontend.InvalidateCache(); refresh() }
	}
	manager.Register(lifecycle.Hook{Name: "HTTPSettingsInitialization", StartOrder: 182, StopOrder: shutdownStageSettings, Start: func(context.Context) error {
		refresh()
		return nil
	}})

	// Retain both unsubscribe callbacks until the late cleanup hook; settings
	// notifications remain available while earlier producer and request phases are still draining.
	unsubscribe := store.Subscribe(notify)
	manager.Register(lifecycle.Hook{Name: "SettingsHTTPNotification", StopOrder: shutdownStageSettings, Stop: func(context.Context) error {
		unsubscribeLanguage()
		unsubscribe()
		return nil
	}})

	// Periodically purge expired notification_email_delivery:* tracking rows from
	// the settings table so the table does not grow without bound.
	cleanupCtx, cancelCleanup := context.WithCancel(context.Background())
	cleanupDone := make(chan struct{})
	var cleanupStarted atomic.Bool
	manager.Register(lifecycle.Hook{
		Name: "NotificationDeliveryCleanup", StartOrder: 980, StopOrder: shutdownStageProducers,
		Start: func(context.Context) error {
			cleanupStarted.Store(true)
			go func() {
				defer close(cleanupDone)
				notification.RunDeliveryCleanupLoop(cleanupCtx, store, notification.DefaultDeliveryCleanupInterval, notification.DefaultDeliveryRetention, notification.DefaultDeliveryCleanupBatchSize)
			}()
			return nil
		},
		Stop: func(ctx context.Context) error {
			cancelCleanup()
			if !cleanupStarted.Load() {
				return nil
			}
			select {
			case <-cleanupDone:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	})

	counter := redisinfra.NewFixedWindowLimiter(redisClient, "rate_limit:")
	authLimiter := middleware.NewRateLimiter(counter)
	var panelCounter *middleware.RateLimiter
	if redisClient != nil {
		panelCounter = middleware.NewRateLimiter(counter)
	}
	panelLimiter := middleware.NewPanelRateLimiter(panelCounter, panelSettings)
	security := httpRouteSecurity{
		JWT:         gin.HandlerFunc(jwtAuth),
		Admin:       gin.HandlerFunc(adminAuth),
		Audit:       gin.HandlerFunc(auditLog),
		StepUp:      gin.HandlerFunc(stepUpAuth),
		BackendAuth: identityhttp.BackendModeAuthGuard(backendMode),
		BackendUser: identityhttp.BackendModeUserGuard(backendMode),
		Panel:       panelLimiter,
		AuthLimiter: authLimiter,
	}
	pageGuards := sitehttp.PageRouteMiddleware{
		JWT:           security.JWT,
		BackendUser:   security.BackendUser,
		Admin:         security.Admin,
		PanelGlobal:   panelLimiter.Global(),
		PanelPublicIP: panelLimiter.PublicIP(),
		Audit:         security.Audit,
	}
	mcpExtra := []gin.HandlerFunc{panelLimiter.Global(), middleware.ProviderTerminology()}
	mountAll := func(r *gin.Engine) {
		mount(r, security, protocolCatalog, func(v1 *gin.RouterGroup) {
			pages.Register(v1, pageGuards)
			registerRequestLogRoutes(v1, requests, security.Admin, security.Audit, panelLimiter.Heavy())
		})
	}
	rt.Register = []func(*gin.Engine) error{func(r *gin.Engine) error {
		mountAll(r)
		if mcpHandler != nil {
			if err := mcpHandler.Mount(r, security.Admin, security.Audit, mcpExtra...); err != nil {
				return fmt.Errorf("mount MCP routes: %w", err)
			}
		}
		var reserved []string
		for _, route := range r.Routes() {
			reserved = append(reserved, route.Path)
		}
		pluginManager.ReserveSitePaths(reserved)
		return nil
	}}

	return rt, nil
}

// provideHTTPOptions copies listener options from required startup
// configuration. A nonpositive server body limit uses the gateway limit, and
// trusted proxies are copied while H2C settings and timeout values are passed
// to server.Options.
func provideHTTPOptions(cfg *config.Config) server.Options {
	maxBody := cfg.Server.MaxRequestBodyBytes
	if maxBody <= 0 {
		maxBody = cfg.Gateway.MaxRequestBodyBytes
	}
	h := cfg.Server.H2C
	return server.Options{
		Address: cfg.Server.Address(), Mode: cfg.Server.Mode, TrustedProxies: append([]string(nil), cfg.Server.ClientIP.TrustedProxies...), TrustedProxiesConfigured: cfg.Server.ClientIP.TrustedProxiesConfigured,
		ReadHeaderTimeout: cfg.Server.ReadHeaderTimeoutSeconds, IdleTimeout: cfg.Server.IdleTimeoutSeconds, MaxHeaderBytes: cfg.Server.MaxHeaderBytes, MaxRequestBodySize: maxBody,
		H2C: server.H2COptions{Enabled: h.Enabled, MaxConcurrentStreams: h.MaxConcurrentStreams, IdleTimeout: h.IdleTimeoutSeconds, MaxReadFrameSize: h.MaxReadFrameBytes, MaxUploadBufferPerConnection: h.MaxUploadBufferPerConnectionBytes, MaxUploadBufferPerStream: h.MaxUploadBufferPerStreamBytes},
	}
}
