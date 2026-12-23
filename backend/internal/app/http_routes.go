package app

import (
	"time"

	"github.com/gin-gonic/gin"

	apikeyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	billinghttp "github.com/TokenFlux/TokenRouter/internal/billing/httpapi"
	creativehttp "github.com/TokenFlux/TokenRouter/internal/creative/httpapi"
	conversationhttp "github.com/TokenFlux/TokenRouter/internal/gateway/conversation/httpapi"
	countinghttp "github.com/TokenFlux/TokenRouter/internal/gateway/counting/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	modelhttp "github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay/httpapi"
	wshttp "github.com/TokenFlux/TokenRouter/internal/gateway/ws/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/idempotency"
	identityhttp "github.com/TokenFlux/TokenRouter/internal/identity/httpapi"
	notificationhttp "github.com/TokenFlux/TokenRouter/internal/notification/httpapi"
	paymenthttp "github.com/TokenFlux/TokenRouter/internal/payment/httpapi"
	promotionhttp "github.com/TokenFlux/TokenRouter/internal/promotion/httpapi"
	routinghttp "github.com/TokenFlux/TokenRouter/internal/routing/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/routing/httpapi/dto"
	servermiddleware "github.com/TokenFlux/TokenRouter/internal/server/middleware"
	sitehttp "github.com/TokenFlux/TokenRouter/internal/site/httpapi"
	teamhttp "github.com/TokenFlux/TokenRouter/internal/team/httpapi"
	usagehttp "github.com/TokenFlux/TokenRouter/internal/usage/httpapi"
)

// http_routes.go mounts each route family with its shared security middleware.
// Public site resources and gateway protocols can use the root router. Panel
// endpoints share the versioned group and select guards within each family.

// httpRouteSecurity carries the assembled guards and limiters used by route
// families.
type httpRouteSecurity struct {
	// JWT, Admin, Audit, StepUp, BackendAuth, and BackendUser are supplied
	// once by router assembly. Each route family chooses the guards and their execution order.
	// JWT: panel bearer authentication.
	// Admin: administrator access authentication.
	// Audit: panel activity recording.
	// StepUp: sensitive action verification.
	// BackendAuth: authentication backend policy.
	// BackendUser: user backend policy.
	JWT, Admin, Audit, StepUp, BackendAuth, BackendUser gin.HandlerFunc
	Panel                                               *servermiddleware.PanelRateLimiter // panel request limits
	AuthLimiter                                         *servermiddleware.RateLimiter      // public authentication limits
}

type (
	// publicRouteMount binds public site resources and versioned panel reads.
	publicRouteMount func(gin.IRoutes, *gin.RouterGroup, httpRouteSecurity)
	// authRouteMount binds authentication and session routes with shared guards.
	authRouteMount func(*gin.RouterGroup, httpRouteSecurity)
	// userRouteMount registers authenticated user resources with shared security middleware.
	userRouteMount func(*gin.RouterGroup, httpRouteSecurity)
	// adminRouteMount registers administrator resources and the supplied protocol catalogue.
	adminRouteMount func(*gin.RouterGroup, httpRouteSecurity, gin.HandlerFunc)
	// gatewayRouteMount registers protocol endpoints directly on the Gin engine.
	gatewayRouteMount func(*gin.Engine)
	// pluginRouteMount registers plugin contributions with shared panel security middleware.
	pluginRouteMount func(*gin.RouterGroup, httpRouteSecurity)
	// paymentRouteMount registers payment routes under the supplied panel group.
	paymentRouteMount func(*gin.RouterGroup, httpRouteSecurity)
)

// provideHTTPRouteMount orders the route families and retains idempotency
// services as Wire construction requirements.
func provideHTTPRouteMount(
	public publicRouteMount,
	auth authRouteMount,
	user userRouteMount,
	admin adminRouteMount,
	gateway gatewayRouteMount,
	payment paymentRouteMount,
	plugins pluginRouteMount,
	_ *idempotency.IdempotencyCoordinator,
	_ *idempotency.IdempotencyCleanupService,
) httpRouteMount {
	return func(r *gin.Engine, security httpRouteSecurity, catalog gin.HandlerFunc, pages func(*gin.RouterGroup)) {
		v1 := r.Group("/api/v1")
		public(r, v1, security)
		auth(v1, security)
		user(v1, security)
		admin(v1, security, catalog)
		plugins(v1, security)
		gateway(r)
		payment(v1, security)
		pages(v1)
	}
}

// providePublicRouteMount shares the public IP limiter across settings,
// email unsubscribe requests and marketplace metrics.
func providePublicRouteMount(
	marketplace *routinghttp.MarketplaceHandler,
	settings *sitehttp.PublicHandler,
	notifications *notificationhttp.Handler,
) publicRouteMount {
	return func(root gin.IRoutes, v1 *gin.RouterGroup, security httpRouteSecurity) {
		limit := security.Panel.PublicIP()
		settingsGroup := v1.Group("/settings", limit)
		sitehttp.RegisterPublicRoutes(root, settingsGroup, settings)
		notificationhttp.RegisterUnsubscribeRoute(settingsGroup, notifications)
		routinghttp.RegisterPublicMarketplaceRoutes(v1, marketplace, limit)
	}
}

// provideAuthRouteMount binds sign-in and session routes. Rate-limited
// authentication endpoints fail closed when their counters are unavailable.
// @project-doc docs/domains/identity_and_tenancy.md#authentication_boundaries
func provideAuthRouteMount(
	passkeys *identityhttp.PasskeyHandler,
	auth *identityhttp.AuthenticationHandler,
	wechat *paymenthttp.WeChatPaymentHandler,
) authRouteMount {
	return func(v1 *gin.RouterGroup, security httpRouteSecurity) {
		guards := identityhttp.AuthRouteMiddleware{
			JWT:         security.JWT,
			Audit:       security.Audit,
			BackendAuth: security.BackendAuth,
			BackendUser: security.BackendUser,
			Panel:       security.Panel.Global(),
			Limit: func(key string, n int, window time.Duration) gin.HandlerFunc {
				return security.AuthLimiter.LimitWithOptions(key, n, window, servermiddleware.RateLimitOptions{
					FailureMode: servermiddleware.RateLimitFailClose,
				})
			},
		}
		identityhttp.RegisterAuthenticationRoutes(v1, auth, passkeys, guards, func(group *gin.RouterGroup) {
			paymenthttp.RegisterWeChatAuthRoutes(group, wechat)
		})
		identityhttp.RegisterSessionRoutes(v1, auth, guards)
	}
}

// provideGatewayRouteMount returns gateway registration with the assembled
// protocol handlers and middleware. Responses WS and public usage method
// callbacks are captured for direct dispatch on the Gin engine.
func provideGatewayRouteMount(eCountTokensHTTP *countinghttp.CountTokensHandler,
	textHTTP *conversationhttp.TextHandler,
	eOpenAITokensHTTP *countinghttp.OpenAITokensHandler,
	eResponsesWSHTTP *wshttp.ResponsesWSHandler,
	eModelsHTTP *modelhttp.Handler,
	operations gatewayhttp.OperationRoutes,
	ePublicUsage *usagehttp.PublicUsageHandler,
	options gatewayhttp.RouteMiddleware,
	rules *errorpolicy.ErrorPassthroughService,
) gatewayRouteMount {
	return func(r *gin.Engine) {
		endpoints := bindGatewayEndpoints(rules, eCountTokensHTTP, textHTTP, eOpenAITokensHTTP, eResponsesWSHTTP.ResponsesWebSocket, eModelsHTTP, operations, ePublicUsage.Usage)
		gatewayhttp.RegisterGatewayRoutes(r, endpoints, options)
	}
}

// bindGatewayEndpoints keeps the public route table independent of handler
// types. Integration fixtures use these same method values and aliases.
// @project-doc docs/architecture/backend_modules.md#gateway_collaboration
func bindGatewayEndpoints(
	rules *errorpolicy.ErrorPassthroughService,
	counts *countinghttp.CountTokensHandler, textHTTP *conversationhttp.TextHandler, tokens *countinghttp.OpenAITokensHandler,
	responsesWS gin.HandlerFunc, models *modelhttp.Handler, operations gatewayhttp.OperationRoutes, usage gin.HandlerFunc,
) gatewayhttp.RouteEndpoints {
	return gatewayhttp.RouteEndpoints{
		Rules: rules, ResponsesWS: responsesWS, PublicUsage: usage,
		Messages:               textHTTP.Messages,
		ChatCompletions:        textHTTP.ChatCompletions,
		Responses:              textHTTP.Responses,
		GeminiV1BetaModels:     textHTTP.GeminiV1BetaModels,
		CountTokens:            counts.CountTokens,
		ResponsesInputTokens:   tokens.ResponsesInputTokens,
		Models:                 models.Models,
		GeminiV1BetaGetModel:   models.GeminiV1BetaGetModel,
		GeminiV1BetaListModels: models.GeminiV1BetaListModels,
		AntigravityModels:      models.AntigravityModels,
		OperationRoutes:        operations,
	}
}

// providePaymentRouteMount binds payment handlers with user, administrator,
// backend-mode, panel, and audit guards. The returned callback passes those
// shared instances to paymenthttp.RegisterRoutes, which applies them to its
// route families.
func providePaymentRouteMount(user *paymenthttp.PaymentHandler, webhook *paymenthttp.PaymentWebhookHandler, admin *paymenthttp.AdminHandler, plans *billinghttp.PlanHandler) paymentRouteMount {
	return func(v1 *gin.RouterGroup, security httpRouteSecurity) {
		paymenthttp.RegisterRoutes(v1, user, webhook, admin, plans, paymenthttp.RouteMiddleware{JWT: security.JWT, BackendMode: security.BackendUser, Panel: security.Panel.Global(), PublicIP: security.Panel.PublicIP(), Admin: security.Admin, Audit: security.Audit})
	}
}

// provideUserRouteMount mounts user resources after JWT, backend-mode, panel,
// and audit middleware. Team routes receive step-up protection, usage plus
// creative registrars receive the heavy-query limiter, and signed usage-export
// downloads mount on /api/v1 under the public-IP limiter.
func provideUserRouteMount(
	eModelMarketplace *routinghttp.MarketplaceHandler,
	eUserPromotion *promotionhttp.UserHandler,
	eSubscription *billinghttp.SubscriptionHandler,
	eAnnouncement *sitehttp.AnnouncementHandler,
	eCreative *creativehttp.CreativeHandler,
	ePasskey *identityhttp.PasskeyHandler,
	eAPIKey *apikeyhttp.APIKeyHandler[dto.Group],
	eRedeem *billinghttp.RedeemHandler,
	eUsage *usagehttp.UsageHandler,
	eTeam *teamhttp.UserHandler,
	eTotp *identityhttp.TotpHandler,
	eUser *identityhttp.UserHandler,
) userRouteMount {
	return func(v1 *gin.RouterGroup, security httpRouteSecurity) {
		authenticated := v1.Group("")
		authenticated.Use(security.JWT)
		authenticated.Use(security.BackendUser)
		// Per-user panel limits bound database load from frequent requests.
		authenticated.Use(security.Panel.Global())
		// Audit user mutations, including TOTP changes, step-up verification, and password changes.
		authenticated.Use(security.Audit)
		identityhttp.RegisterUserRoutes(authenticated, eUser, eTotp, ePasskey)
		promotionhttp.RegisterUserRoutes(authenticated, eUserPromotion)
		apikeyhttp.RegisterUserRoutes(authenticated, eAPIKey)
		routinghttp.RegisterUserMarketplaceRoutes(authenticated, eModelMarketplace)
		teamhttp.RegisterUserRoutes(authenticated, eTeam, security.StepUp)
		usagehttp.RegisterUserRoutes(authenticated, eUsage, security.Panel.Heavy())
		usagehttp.RegisterPublicExportDownloadRoutes(v1, eUsage, security.Panel.PublicIP())
		creativehttp.RegisterUserRoutes(authenticated, eCreative, security.Panel.Heavy())
		sitehttp.RegisterUserRoutes(authenticated, eAnnouncement)
		billinghttp.RegisterUserRoutes(authenticated, eRedeem, eSubscription)
	}
}
