package identityhttp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent/authidentity"
	"github.com/TokenFlux/TokenRouter/ent/redeemcode"
	dbuser "github.com/TokenFlux/TokenRouter/ent/user"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	identityhttp "github.com/TokenFlux/TokenRouter/internal/identity/httpapi"
	identitypostgres "github.com/TokenFlux/TokenRouter/internal/identity/postgres"
	identityprovider "github.com/TokenFlux/TokenRouter/internal/identity/provider"
	"github.com/TokenFlux/TokenRouter/internal/promotion"
)

// Email-backed OAuth callbacks can send a new profile to password and
// invitation completion while an existing active email account receives login
// tokens directly. The cases invoke callbacks with supplied provider profiles
// and inspect SQLite users, pending-session claims, cookie state, and identity
// counts.
//
// Referral and promotion values travel through start cookies and retained
// pending data before registration. Completion supplies a different request
// email to check that the saved resolved email selects the new account, then
// observes its password hash, recorded inviter relationship, and invitation
// owner. The affiliate fixture captures those relationships in memory; the
// callback profile injection supplies no external provider exchange.

// TestEmailOAuthCallbackRequiresPendingRegistrationWhenInvitationEnabled
// supplies a new GitHub profile while invitations are required. Callback
// creates pending choice state and browser cookies, leaves the user absent, and
// redirects without a login token.
func TestEmailOAuthCallbackRequiresPendingRegistrationWhenInvitationEnabled(t *testing.T) {
	handler, client := newOAuthPendingFlowTestHandler(t, true)
	ctx := context.Background()

	state := "github-oauth-state"
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/callback?code=code-1&state="+url.QueryEscape(state), nil)
	req.AddCookie(&http.Cookie{Name: identityhttp.EmailOAuthStateCookieName, Value: identityhttp.EncodeCookieValue(state)})
	req.AddCookie(&http.Cookie{Name: identityhttp.EmailOAuthRedirectCookie, Value: identityhttp.EncodeCookieValue("/dashboard")})
	req.AddCookie(&http.Cookie{Name: identityhttp.EmailOAuthProviderCookie, Value: identityhttp.EncodeCookieValue("github")})
	c.Request = req

	profile := &identityprovider.EmailOAuthProfile{
		Subject:       "github-123",
		Email:         "fresh@example.com",
		EmailVerified: true,
		Username:      "fresh",
		DisplayName:   "Fresh User",
		AvatarURL:     "https://cdn.example/fresh.png",
		Metadata: map[string]any{
			"login": "fresh",
		},
	}
	handler.Email.EmailOAuthCallbackWithProfile(c, "github", identity.EmailOAuthOptions{
		Enabled:             true,
		ClientID:            "github-client",
		ClientSecret:        "github-secret",
		RedirectURL:         "https://app.example/api/v1/auth/oauth/github/callback",
		FrontendRedirectURL: "/auth/oauth/callback",
	}, "/auth/oauth/callback", "/dashboard", profile)

	require.Equal(t, http.StatusFound, recorder.Code)
	location := recorder.Header().Get("Location")
	require.Contains(t, location, "/auth/oauth/callback")
	require.NotContains(t, location, "access_token=")

	userCount, err := client.User.Query().Where(dbuser.EmailEQ("fresh@example.com")).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, userCount)

	session, err := client.PendingAuthSession.Query().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "github", session.ProviderType)
	require.Equal(t, "github", session.ProviderKey)
	require.Equal(t, "github-123", session.ProviderSubject)
	require.Equal(t, "fresh@example.com", session.ResolvedEmail)
	require.Equal(t, "/dashboard", session.RedirectTo)
	require.Nil(t, session.TargetUserID)

	completion, ok := identityhttp.ReadCompletionResponse(session.LocalFlowState)
	require.True(t, ok)
	require.Equal(t, identityhttp.OauthPendingChoiceStep, completion["step"])
	require.Equal(t, "invitation_required", completion["error"])
	require.Equal(t, true, completion["invitation_required"])
	require.Equal(t, "fresh@example.com", completion["email"])
	require.Equal(t, "fresh@example.com", completion["resolved_email"])
	require.Equal(t, true, completion["create_account_allowed"])

	require.NotNil(t, findCookie(recorder.Result().Cookies(), identityhttp.OauthPendingSessionCookieName))
	require.NotNil(t, findCookie(recorder.Result().Cookies(), identityhttp.OauthPendingBrowserCookieName))
}

// TestEmailOAuthCallbackExistingEmailLogsInWhenInvitationEnabled supplies a
// Google profile matching an active account. Callback redirects with a login
// token and escaped local redirect, records one matching identity, and leaves
// no pending row.
func TestEmailOAuthCallbackExistingEmailLogsInWhenInvitationEnabled(t *testing.T) {
	handler, client := newOAuthPendingFlowTestHandler(t, true)
	ctx := context.Background()

	user, err := client.User.Create().
		SetEmail("existing@example.com").
		SetUsername("existing").
		SetPasswordHash("hash").
		SetRole(identity.RoleUser).
		SetStatus(billing.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/google/callback", nil)

	handler.Email.EmailOAuthCallbackWithProfile(c, "google", identity.EmailOAuthOptions{
		Enabled:             true,
		ClientID:            "google-client",
		ClientSecret:        "google-secret",
		RedirectURL:         "https://app.example/api/v1/auth/oauth/google/callback",
		FrontendRedirectURL: "/auth/oauth/callback",
	}, "/auth/oauth/callback", "/dashboard", &identityprovider.EmailOAuthProfile{
		Subject:       "google-123",
		Email:         "existing@example.com",
		EmailVerified: true,
		Username:      "existing",
	})

	require.Equal(t, http.StatusFound, recorder.Code)
	location := recorder.Header().Get("Location")
	require.Contains(t, location, "access_token=")
	require.Contains(t, location, "redirect=%252Fdashboard")

	sessionCount, err := client.PendingAuthSession.Query().Count(ctx)
	require.NoError(t, err)
	require.Zero(t, sessionCount)

	identityCount, err := client.AuthIdentity.Query().Where(
		authidentity.ProviderTypeEQ("google"),
		authidentity.ProviderSubjectEQ("google-123"),
	).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, identityCount)
	_ = user
}

// TestEmailOAuthCallbackCreatesPasswordRegistrationSessionWithAffiliateCode
// supplies a new GitHub profile and padded affiliate cookie. Callback retains
// the trimmed affiliate code in pending registration claims, requires account
// completion, and leaves the user absent.
func TestEmailOAuthCallbackCreatesPasswordRegistrationSessionWithAffiliateCode(t *testing.T) {
	handler, client := newOAuthPendingFlowTestHandler(t, false)
	ctx := context.Background()

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/callback", nil)
	req.AddCookie(&http.Cookie{Name: identityhttp.EmailOAuthAffCookie, Value: identityhttp.EncodeCookieValue(" AFF123 ")})
	c.Request = req

	handler.Email.EmailOAuthCallbackWithProfile(c, "github", identity.EmailOAuthOptions{
		Enabled:             true,
		ClientID:            "github-client",
		ClientSecret:        "github-secret",
		RedirectURL:         "https://app.example/api/v1/auth/oauth/github/callback",
		FrontendRedirectURL: "/auth/oauth/callback",
	}, "/auth/oauth/callback", "/dashboard", &identityprovider.EmailOAuthProfile{
		Subject:       "github-ref-user",
		Email:         "ref-user@example.com",
		EmailVerified: true,
		Username:      "ref-user",
	})

	require.Equal(t, http.StatusFound, recorder.Code)
	require.NotContains(t, recorder.Header().Get("Location"), "access_token=")

	userCount, err := client.User.Query().Where(dbuser.EmailEQ("ref-user@example.com")).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, userCount)

	session, err := client.PendingAuthSession.Query().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "ref-user@example.com", session.ResolvedEmail)
	require.Equal(t, "AFF123", identityhttp.PendingSessionStringValue(session.UpstreamIdentityClaims, "aff_code"))

	completion, ok := identityhttp.ReadCompletionResponse(session.LocalFlowState)
	require.True(t, ok)
	require.Equal(t, identityhttp.OauthPendingChoiceStep, completion["step"])
	require.Equal(t, "registration_completion_required", completion["error"])
	require.Equal(t, false, completion["invitation_required"])
	require.Equal(t, true, completion["create_account_allowed"])
	require.Equal(t, true, completion["force_email_on_signup"])
	require.Equal(t, "ref-user@example.com", completion["resolved_email"])
}

// TestEmailOAuthStartAcceptsAffCodeQueryAlias starts enabled GitHub OAuth with
// the aff_code query alias. The redirect response stores that supplied value in
// the affiliate cookie using the handler's cookie encoding.
func TestEmailOAuthStartAcceptsAffCodeQueryAlias(t *testing.T) {
	handler, _ := newOAuthPendingFlowTestHandlerWithDependencies(t, oauthPendingFlowTestHandlerOptions{
		settingValues: map[string]string{
			identity.SettingKeyGitHubOAuthEnabled:             "true",
			identity.SettingKeyGitHubOAuthClientID:            "github-client",
			identity.SettingKeyGitHubOAuthClientSecret:        "github-secret",
			identity.SettingKeyGitHubOAuthRedirectURL:         "https://api.example/api/v1/auth/oauth/github/callback",
			identity.SettingKeyGitHubOAuthFrontendRedirectURL: "/auth/oauth/callback",
		},
	})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/start?redirect=/dashboard&aff_code=AFFALIAS", nil)

	handler.Email.GitHubOAuthStart(c)

	require.Equal(t, http.StatusFound, recorder.Code)
	affCookie := findCookie(recorder.Result().Cookies(), identityhttp.EmailOAuthAffCookie)
	require.NotNil(t, affCookie)
	require.Equal(t, identityhttp.EncodeCookieValue("AFFALIAS"), affCookie.Value)
}

// TestEmailOAuthStartPreservesPromoCodeInPendingSession forwards the promotion
// cookie from GitHub start into a supplied-profile callback. The resulting
// pending session retains the same promotion code for account completion.
func TestEmailOAuthStartPreservesPromoCodeInPendingSession(t *testing.T) {
	handler, client := newOAuthPendingFlowTestHandlerWithDependencies(t, oauthPendingFlowTestHandlerOptions{
		settingValues: map[string]string{
			identity.SettingKeyGitHubOAuthEnabled:             "true",
			identity.SettingKeyGitHubOAuthClientID:            "github-client",
			identity.SettingKeyGitHubOAuthClientSecret:        "github-secret",
			identity.SettingKeyGitHubOAuthRedirectURL:         "https://api.example/api/v1/auth/oauth/github/callback",
			identity.SettingKeyGitHubOAuthFrontendRedirectURL: "/auth/oauth/callback",
		},
	})
	ctx := context.Background()

	startRecorder := httptest.NewRecorder()
	startCtx, _ := gin.CreateTestContext(startRecorder)
	startCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/start?promo_code=WELCOME2024", nil)

	handler.Email.GitHubOAuthStart(startCtx)

	require.Equal(t, http.StatusFound, startRecorder.Code)
	promoCookie := findCookie(startRecorder.Result().Cookies(), identityhttp.OauthPromoCodeCookieName)
	require.NotNil(t, promoCookie)
	require.Equal(t, "WELCOME2024", decodeCookieValueForTest(t, promoCookie.Value))

	callbackRecorder := httptest.NewRecorder()
	callbackCtx, _ := gin.CreateTestContext(callbackRecorder)
	callbackReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/oauth/github/callback", nil)
	callbackReq.AddCookie(promoCookie)
	callbackCtx.Request = callbackReq

	handler.Email.EmailOAuthCallbackWithProfile(callbackCtx, "github", identity.EmailOAuthOptions{
		Enabled:             true,
		ClientID:            "github-client",
		ClientSecret:        "github-secret",
		RedirectURL:         "https://api.example/api/v1/auth/oauth/github/callback",
		FrontendRedirectURL: "/auth/oauth/callback",
	}, "/auth/oauth/callback", "/dashboard", &identityprovider.EmailOAuthProfile{
		Subject:       "github-promo-user",
		Email:         "promo-user@example.com",
		EmailVerified: true,
		Username:      "promo-user",
	})

	require.Equal(t, http.StatusFound, callbackRecorder.Code)
	session, err := client.PendingAuthSession.Query().Only(ctx)
	require.NoError(t, err)
	require.Equal(t, "WELCOME2024", identityhttp.PendingOAuthPromoCode(identitypostgres.PendingAuthSessionFromEntity(session)))
}

// TestCompleteEmailOAuthRegistrationUsesAffiliateCodeFromPendingSession
// completes seeded Google registration with a different request email. It
// creates the saved-email account with a hashed password, records the
// configured inviter, and assigns invitation usage to that user.
func TestCompleteEmailOAuthRegistrationUsesAffiliateCodeFromPendingSession(t *testing.T) {
	affiliateRepo := newOAuthPendingFlowAffiliateRepo()
	handler, client := newOAuthPendingFlowTestHandlerWithDependencies(t, oauthPendingFlowTestHandlerOptions{
		invitationEnabled: true,
		settingValues: map[string]string{
			promotion.SettingKeyAffiliateEnabled: "true",
		},
		affiliateRepo: affiliateRepo,
	})
	ctx := context.Background()
	inviter, err := client.User.Create().
		SetEmail("inviter@example.com").
		SetUsername("inviter").
		SetPasswordHash("hash").
		SetRole(identity.RoleUser).
		SetStatus(billing.StatusActive).
		Save(ctx)
	require.NoError(t, err)
	affiliateRepo.setCode(t, inviter.ID, "AFF456")
	invitation, err := client.RedeemCode.Create().
		SetCode("INVITE456").
		SetType(billing.RedeemTypeInvitation).
		SetStatus(billing.StatusUnused).
		SetValue(0).
		Save(ctx)
	require.NoError(t, err)

	session, err := client.PendingAuthSession.Create().
		SetSessionToken("email-oauth-ref-session-token").
		SetIntent(identityhttp.OauthIntentLogin).
		SetProviderType("google").
		SetProviderKey("google").
		SetProviderSubject("google-ref-user").
		SetResolvedEmail("pending-ref@example.com").
		SetRedirectTo("/dashboard").
		SetBrowserSessionKey("browser-ref-key").
		SetUpstreamIdentityClaims(map[string]any{
			"email":            "pending-ref@example.com",
			"email_verified":   true,
			"username":         "pending-ref",
			"provider":         "google",
			"provider_key":     "google",
			"provider_subject": "google-ref-user",
			"aff_code":         "AFF456",
		}).
		SetLocalFlowState(map[string]any{
			"step":  identityhttp.OauthPendingChoiceStep,
			"error": "invitation_required",
		}).
		// Seed a future expiry for the following authentication-state request.
		SetExpiresAt(time.Now().UTC().Add(10 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/oauth/google/complete-registration", strings.NewReader(`{"password":"secret-123","invitation_code":"INVITE456","email":"tampered@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: identityhttp.OauthPendingSessionCookieName, Value: identityhttp.EncodeCookieValue(session.SessionToken)})
	req.AddCookie(&http.Cookie{Name: identityhttp.OauthPendingBrowserCookieName, Value: identityhttp.EncodeCookieValue("browser-ref-key")})
	c.Request = req

	handler.Email.CompleteEmailOAuthRegistration(c, "google")

	require.Equal(t, http.StatusOK, recorder.Code)
	user, err := client.User.Query().Where(dbuser.EmailEQ("pending-ref@example.com")).Only(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, user.PasswordHash)
	require.NotEqual(t, "secret-123", user.PasswordHash)
	require.Equal(t, inviter.ID, affiliateRepo.inviterIDFor(t, user.ID))
	require.Equal(t, 1, affiliateRepo.affCountFor(t, inviter.ID))

	tamperedCount, err := client.User.Query().Where(dbuser.EmailEQ("tampered@example.com")).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, tamperedCount)

	storedInvitation, err := client.RedeemCode.Query().Where(redeemcode.IDEQ(invitation.ID)).Only(ctx)
	require.NoError(t, err)
	require.NotNil(t, storedInvitation.UsedBy)
	require.Equal(t, user.ID, *storedInvitation.UsedBy)
}

// TestCompleteEmailOAuthRegistrationRequiresPassword submits an empty password
// for seeded GitHub pending registration. Completion returns HTTP 400 and
// leaves the saved resolved-email account absent from SQLite.
func TestCompleteEmailOAuthRegistrationRequiresPassword(t *testing.T) {
	handler, client := newOAuthPendingFlowTestHandler(t, false)
	ctx := context.Background()

	session, err := client.PendingAuthSession.Create().
		SetSessionToken("email-oauth-password-session-token").
		SetIntent(identityhttp.OauthIntentLogin).
		SetProviderType("github").
		SetProviderKey("github").
		SetProviderSubject("github-password-user").
		SetResolvedEmail("password-user@example.com").
		SetBrowserSessionKey("browser-password-key").
		SetUpstreamIdentityClaims(map[string]any{
			"email":            "password-user@example.com",
			"email_verified":   true,
			"provider":         "github",
			"provider_key":     "github",
			"provider_subject": "github-password-user",
		}).
		SetLocalFlowState(map[string]any{
			"step":  identityhttp.OauthPendingChoiceStep,
			"error": "registration_completion_required",
		}).
		// Seed a future expiry for the following authentication-state request.
		SetExpiresAt(time.Now().UTC().Add(10 * time.Minute)).
		Save(ctx)
	require.NoError(t, err)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/oauth/github/complete-registration", strings.NewReader(`{"password":""}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: identityhttp.OauthPendingSessionCookieName, Value: identityhttp.EncodeCookieValue(session.SessionToken)})
	req.AddCookie(&http.Cookie{Name: identityhttp.OauthPendingBrowserCookieName, Value: identityhttp.EncodeCookieValue("browser-password-key")})
	c.Request = req

	handler.Email.CompleteEmailOAuthRegistration(c, "github")

	require.Equal(t, http.StatusBadRequest, recorder.Code)
	userCount, err := client.User.Query().Where(dbuser.EmailEQ("password-user@example.com")).Count(ctx)
	require.NoError(t, err)
	require.Zero(t, userCount)
}
