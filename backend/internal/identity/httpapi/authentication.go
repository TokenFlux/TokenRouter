package httpapi

// authentication.go groups the assembled session, pending, binding, and
// provider handlers used by authentication route registration. Public
// authentication routes and protected session routes share one assembled set
// of child handlers so route registration binds directly to each child
// handler's validation, cookie, and response logic.

// AuthenticationHandler groups the assembled login handlers registered by
// identity authentication and session routes.
type AuthenticationHandler struct {
	// Each handler is retained across requests. Application assembly initializes
	// the child for every registered route before serving; route registration
	// binds child methods directly and does not supply replacements.
	Session  *SessionHandler      // password and session HTTP operations
	Pending  *PendingHandler      // browser pending identity operations
	Bind     *OAuthBindHandler    // temporary current-user binding cookies
	LinuxDo  *LinuxDoHandler      // LinuxDo OAuth HTTP operations
	OIDC     *OIDCHandler         // OIDC OAuth HTTP operations
	Email    *EmailOAuthHandler   // GitHub and Google email OAuth
	Google   *GoogleOneTapHandler // Google One Tap HTTP operations
	WeChat   *WeChatHandler       // WeChat OAuth HTTP operations
	DingTalk *DingTalkHandler     // DingTalk OAuth HTTP operations
}
