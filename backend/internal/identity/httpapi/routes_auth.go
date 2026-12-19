package httpapi

import (
	"time"

	"github.com/gin-gonic/gin"
)

// routes_auth.go registers public authentication endpoints and protected panel
// session endpoints with their request guards.
// Public login routes and protected session routes use different guard
// sequences. Registration installs backend-mode and audit middleware on the
// public group, then adds per-action rate limits; authenticated account
// operations first validate JWT identity before backend-user and panel checks.
//
// OAuth providers share anonymous start, callback, and pending-continuation
// routes. Current-user bind starts set their intent before entering the same
// provider start handler, which performs target authentication. Payment OAuth
// is registered by a supplied callback on the public auth group. The caller
// supplies initialized handlers and middleware, including the rate-limit
// factory, before the router serves requests.

// AuthRouteMiddleware supplies the guards and rate-limit factory used during
// identity route registration.
type AuthRouteMiddleware struct {
	// JWT validates panel tokens; Audit records authentication actions;
	// BackendAuth filters public auth paths; BackendUser checks authenticated
	// self-service; Panel applies panel request limits. RegisterSessionRoutes
	// installs JWT before BackendUser and Panel, while public authentication
	// installs BackendAuth before Audit.
	JWT, Audit, BackendAuth, BackendUser, Panel gin.HandlerFunc
	// Limit constructs middleware for a named per-action count and duration.
	// Supply a nonnil factory; the production Redis limiter rejects requests when
	// its store is unavailable.
	Limit func(string, int, time.Duration) gin.HandlerFunc
}

// RegisterAuthenticationRoutes installs public identity routes and invokes the
// supplied payment OAuth registrar on the auth group. Supply an initialized
// AuthenticationHandler, PasskeyHandler, guards, and a nonnil payment
// registrar before serving requests.
//
// Backend-mode filtering and auditing run before endpoint-specific rate
// limits. Both GET and POST provider starts reach the same handlers, which
// select redirect or JSON responses and enforce enabled action CAPTCHA.
// Current-user bind-start callbacks set bind_current_user in the query before
// calling provider starts, so those handlers resolve the authenticated target
// instead of beginning anonymous login.
func RegisterAuthenticationRoutes(v1 *gin.RouterGroup, endpoints *AuthenticationHandler, passkeys *PasskeyHandler, guards AuthRouteMiddleware, registerPaymentAuth func(*gin.RouterGroup)) {
	// Public authentication endpoints.
	auth := v1.Group("/auth")
	auth.Use(guards.BackendAuth)
	// Audit login, registration, two-factor authentication, and token-refresh
	// events.
	auth.Use(guards.Audit)
	{
		// Authentication, refresh, verification-mail, code-preview, reset, Passkey,
		// and pending-continuation requests each use a named per-action minute window.
		// The production limiter rejects excess requests or unavailable Redis reads
		// before the endpoint changes credentials or continuation state.
		auth.POST("/register", guards.Limit("auth-register", 5, time.Minute), endpoints.Session.Register)
		auth.POST("/login", guards.Limit("auth-login", 20, time.Minute), endpoints.Session.Login)
		auth.POST("/login/2fa", guards.Limit("auth-login-2fa", 20, time.Minute), endpoints.Session.Login2FA)
		auth.POST("/passkey/login/begin", guards.Limit("passkey-login-begin", 20, time.Minute), passkeys.BeginLogin)
		auth.POST("/passkey/login/finish", guards.Limit("passkey-login-finish", 20, time.Minute), passkeys.FinishLogin)
		auth.POST("/send-verify-code", guards.Limit("auth-send-verify-code", 5, time.Minute), endpoints.Session.SendVerifyCode)
		auth.POST("/refresh", guards.Limit("refresh-token", 30, time.Minute), endpoints.Session.RefreshToken)
		// Logout is public so clients can revoke a refresh token without an access
		// token.
		auth.POST("/logout", guards.Limit("auth-logout", 30, time.Minute), endpoints.Session.Logout)
		auth.POST("/validate-promo-code", guards.Limit("validate-promo", 10, time.Minute), endpoints.Session.ValidatePromoCode)
		auth.POST("/validate-invitation-code", guards.Limit("validate-invitation", 10, time.Minute), endpoints.Session.ValidateInvitationCode)
		auth.POST("/forgot-password", guards.Limit("forgot-password", 5, time.Minute), endpoints.Session.ForgotPassword)
		auth.POST("/reset-password", guards.Limit("reset-password", 10, time.Minute), endpoints.Session.ResetPassword)

		bindStart := func(start gin.HandlerFunc) gin.HandlerFunc {
			return func(c *gin.Context) {
				// Bind-start routes select current-user intent before provider
				// dispatch, so the start handler authenticates the binding target and
				// skips anonymous-login CAPTCHA.
				query := c.Request.URL.Query()
				query.Set("intent", "bind_current_user")
				c.Request.URL.RawQuery = query.Encode()
				start(c)
			}
		}
		// Canonical and legacy pending-continuation routes share the same buckets
		// and thresholds so callers cannot multiply budgets across alias paths.
		limitPendingCreate := func() gin.HandlerFunc { return guards.Limit("oauth-pending-create-account", 10, time.Minute) }
		limitPendingBind := func() gin.HandlerFunc { return guards.Limit("oauth-pending-bind-login", 10, time.Minute) }

		auth.GET("/oauth/linuxdo/start", guards.Limit("oauth-linuxdo-start", 20, time.Minute), endpoints.LinuxDo.LinuxDoOAuthStart)
		auth.POST("/oauth/linuxdo/start", guards.Limit("oauth-linuxdo-start", 20, time.Minute), endpoints.LinuxDo.LinuxDoOAuthStart)
		auth.GET("/oauth/linuxdo/bind/start", guards.Limit("oauth-linuxdo-start", 20, time.Minute), bindStart(endpoints.LinuxDo.LinuxDoOAuthStart))
		auth.GET("/oauth/linuxdo/callback", guards.Limit("oauth-linuxdo-callback", 30, time.Minute), endpoints.LinuxDo.LinuxDoOAuthCallback)
		auth.GET("/oauth/wechat/start", guards.Limit("oauth-wechat-start", 20, time.Minute), endpoints.WeChat.WeChatOAuthStart)
		auth.POST("/oauth/wechat/start", guards.Limit("oauth-wechat-start", 20, time.Minute), endpoints.WeChat.WeChatOAuthStart)
		auth.GET("/oauth/wechat/bind/start", guards.Limit("oauth-wechat-start", 20, time.Minute), bindStart(endpoints.WeChat.WeChatOAuthStart))
		auth.GET("/oauth/wechat/callback", guards.Limit("oauth-wechat-callback", 30, time.Minute), endpoints.WeChat.WeChatOAuthCallback)
		registerPaymentAuth(auth)
		auth.POST("/oauth/pending/exchange",
			guards.Limit("oauth-pending-exchange", 20, time.Minute),
			endpoints.Pending.ExchangePendingOAuthCompletion,
		)
		auth.POST("/oauth/pending/send-verify-code",
			guards.Limit("oauth-pending-send-verify-code", 5, time.Minute),
			endpoints.Pending.SendPendingOAuthVerifyCode,
		)
		auth.POST("/oauth/pending/create-account",
			limitPendingCreate(),
			endpoints.Pending.CreatePendingOAuthAccount,
		)
		auth.POST("/oauth/pending/bind-login",
			limitPendingBind(),
			endpoints.Pending.BindPendingOAuthLogin,
		)
		auth.POST("/oauth/linuxdo/complete-registration",
			limitPendingCreate(),
			endpoints.LinuxDo.CompleteLinuxDoOAuthRegistration,
		)
		auth.POST("/oauth/linuxdo/bind-login",
			limitPendingBind(),
			endpoints.Pending.BindLinuxDoOAuthLogin,
		)
		auth.POST("/oauth/linuxdo/create-account",
			limitPendingCreate(),
			endpoints.Pending.CreateLinuxDoOAuthAccount,
		)
		auth.POST("/oauth/wechat/complete-registration",
			limitPendingCreate(),
			endpoints.WeChat.CompleteWeChatOAuthRegistration,
		)
		auth.POST("/oauth/wechat/bind-login",
			limitPendingBind(),
			endpoints.Pending.BindWeChatOAuthLogin,
		)
		auth.POST("/oauth/wechat/create-account",
			limitPendingCreate(),
			endpoints.Pending.CreateWeChatOAuthAccount,
		)
		auth.GET("/oauth/oidc/start", guards.Limit("oauth-oidc-start", 20, time.Minute), endpoints.OIDC.OIDCOAuthStart)
		auth.POST("/oauth/oidc/start", guards.Limit("oauth-oidc-start", 20, time.Minute), endpoints.OIDC.OIDCOAuthStart)
		auth.GET("/oauth/oidc/bind/start", guards.Limit("oauth-oidc-start", 20, time.Minute), bindStart(endpoints.OIDC.OIDCOAuthStart))
		auth.GET("/oauth/oidc/callback", guards.Limit("oauth-oidc-callback", 30, time.Minute), endpoints.OIDC.OIDCOAuthCallback)
		auth.POST("/oauth/oidc/complete-registration",
			limitPendingCreate(),
			endpoints.OIDC.CompleteOIDCOAuthRegistration,
		)
		auth.GET("/oauth/github/start", guards.Limit("oauth-github-start", 20, time.Minute), endpoints.Email.GitHubOAuthStart)
		auth.POST("/oauth/github/start", guards.Limit("oauth-github-start", 20, time.Minute), endpoints.Email.GitHubOAuthStart)
		auth.GET("/oauth/github/callback", guards.Limit("oauth-github-callback", 30, time.Minute), endpoints.Email.GitHubOAuthCallback)
		auth.POST("/oauth/github/complete-registration",
			limitPendingCreate(),
			endpoints.Email.CompleteGitHubOAuthRegistration,
		)
		auth.GET("/oauth/google/start", guards.Limit("oauth-google-start", 20, time.Minute), endpoints.Email.GoogleOAuthStart)
		auth.POST("/oauth/google/start", guards.Limit("oauth-google-start", 20, time.Minute), endpoints.Email.GoogleOAuthStart)
		auth.GET("/oauth/google/callback", guards.Limit("oauth-google-callback", 30, time.Minute), endpoints.Email.GoogleOAuthCallback)
		auth.POST("/oauth/google/one-tap", guards.Limit("oauth-google-one-tap", 20, time.Minute), endpoints.Google.GoogleOneTap)
		auth.POST("/oauth/google/complete-registration",
			limitPendingCreate(),
			endpoints.Email.CompleteGoogleOAuthRegistration,
		)
		auth.POST("/oauth/oidc/bind-login",
			limitPendingBind(),
			endpoints.Pending.BindOIDCOAuthLogin,
		)
		auth.POST("/oauth/oidc/create-account",
			limitPendingCreate(),
			endpoints.Pending.CreateOIDCOAuthAccount,
		)
		auth.GET("/oauth/dingtalk/start", guards.Limit("oauth-dingtalk-start", 20, time.Minute), endpoints.DingTalk.DingTalkOAuthStart)
		auth.POST("/oauth/dingtalk/start", guards.Limit("oauth-dingtalk-start", 20, time.Minute), endpoints.DingTalk.DingTalkOAuthStart)
		auth.GET("/oauth/dingtalk/bind/start", guards.Limit("oauth-dingtalk-start", 20, time.Minute), bindStart(endpoints.DingTalk.DingTalkOAuthStart))
		auth.GET("/oauth/dingtalk/callback", guards.Limit("oauth-dingtalk-callback", 30, time.Minute), endpoints.DingTalk.DingTalkOAuthCallback)
		auth.POST("/oauth/dingtalk/complete-registration",
			limitPendingCreate(),
			endpoints.DingTalk.CompleteDingTalkOAuthRegistration,
		)
		auth.POST("/oauth/dingtalk/bind-login",
			limitPendingBind(),
			endpoints.DingTalk.BindDingTalkOAuthLogin,
		)
		auth.POST("/oauth/dingtalk/create-account",
			limitPendingCreate(),
			endpoints.DingTalk.CreateDingTalkOAuthAccount,
		)
	}
}

// RegisterSessionRoutes installs current-user, session-revocation, and OAuth
// bind-cookie endpoints behind authentication. JWT runs before backend-user
// and panel guards so those checks can read the resolved account and role.
func RegisterSessionRoutes(v1 *gin.RouterGroup, endpoints *AuthenticationHandler, guards AuthRouteMiddleware) {
	authenticated := v1.Group("")
	authenticated.Use(guards.JWT)
	authenticated.Use(guards.BackendUser)
	authenticated.Use(guards.Panel)
	authenticated.Use(guards.Audit)
	authenticated.GET("/auth/me", endpoints.Session.GetCurrentUser)
	authenticated.POST("/auth/revoke-all-sessions", endpoints.Session.RevokeAllSessions)
	authenticated.POST("/auth/oauth/bind-token", endpoints.Bind.PrepareOAuthBindAccessTokenCookie)
}
