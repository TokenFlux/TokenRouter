package provider

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// mcp_oauth.go issues application-bound credentials through the authorization-code
// and refresh flows. This service validates OAuth 2.1 PKCE requests and rotating
// HMAC credentials directly while owning canonical resource binding, administrator
// eligibility, browser consent, and transaction publication. The account's panel JWT
// is used only to approve a request and is never returned to an OAuth client.
//
// A decision consumes its browser ticket, updates the stable application grant,
// invalidates earlier families, and creates a code in one SQL transaction.
// Token responses are written after commit. Replay detection is the exceptional
// error that commits revocation, while other failed exchanges roll back all
// mutations and return no usable credentials to the caller.

// MCPOAuthServer connects protocol validation to administrator grants and durable storage.
// @project-doc docs/interfaces/mcp_management.md#oauth_authorization
type MCPOAuthServer struct {
	repo   identity.MCPOAuthRepository // durable OAuth exchange repository
	users  identity.MCPUserReader      // current administrator account reader
	issuer string                      // canonical frontend origin for this request
	// frontend belongs to the root service; request instances clear it after
	// binding an origin so nested storage calls retain the same configuration.
	frontend   MCPOAuthFrontend
	secret     []byte       // independent persisted signing secret
	clientHTTP *http.Client // bounded SSRF-protected metadata client
}

// MCPOAuthReview contains browser-safe request details and session-bound decision proof.
type MCPOAuthReview struct {
	Request *identity.MCPOAuthPending `json:"request"` // pending browser authorization request
	Nonce   string                    `json:"nonce"`   // session-bound one-time decision proof
	Grant   *identity.MCPOAuthGrant   `json:"grant"`   // previous live application authorization
}

// oauthAuthorizeValidation holds the resolved client, callback, and scopes of an authorization query.
type oauthAuthorizeValidation struct {
	client      *identity.MCPOAuthClient // verified registered or discovered client
	redirectURI *url.URL                 // validated effective callback destination
	scopes      []string                 // deduplicated requested OAuth scopes
}

// NewMCPOAuthServer binds the frontend address reader and persistent OAuth credentials.
// Current resolves an immutable protocol instance for each incoming request.
// The address reader must remain available throughout the server lifetime;
// failed reads deny OAuth access while grant management remains available.
func NewMCPOAuthServer(repo identity.MCPOAuthRepository, users identity.MCPUserReader, frontend MCPOAuthFrontend, secret []byte) *MCPOAuthServer {
	return &MCPOAuthServer{
		repo:       repo,
		users:      users,
		frontend:   frontend,
		secret:     append([]byte(nil), secret...),
		clientHTTP: newCIMDHTTPClient(),
	}
}

// Enabled reports whether this instance is bound to a validated origin and 32-byte signing key.
func (s *MCPOAuthServer) Enabled() bool {
	return s != nil && s.issuer != "" && len(s.secret) == 32
}

// Issuer returns the resolved frontend origin used for discovery and callbacks.
func (s *MCPOAuthServer) Issuer() string { return s.issuer }

// Resource returns the canonical MCP audience bound to every OAuth credential.
func (s *MCPOAuthServer) Resource() string { return s.issuer + "/mcp" }

// ListGrants reads application authorizations for a current administrator owner.
// This remains available when the frontend address is missing or invalid so
// administrators can inspect and revoke previously established application connections.
func (s *MCPOAuthServer) ListGrants(ctx context.Context, userID int64) ([]identity.MCPOAuthGrant, error) {
	if err := s.administrator(ctx, userID); err != nil {
		return nil, err
	}
	return s.repo.ListGrants(ctx, userID)
}

// UpdateGrant validates and conditionally replaces an administrator's application permissions.
// Callers validate operation identifiers against their mounted catalogue. An observed
// configuration version is required, and permanent revocation cannot be undone here.
func (s *MCPOAuthServer) UpdateGrant(ctx context.Context, userID, id int64, input identity.MCPTokenInput) (*identity.MCPOAuthGrant, error) {
	if err := s.administrator(ctx, userID); err != nil {
		return nil, err
	}
	if err := identity.ValidateMCPGrantInput(input); err != nil {
		return nil, err
	}
	if input.ExpectedUpdatedAt == nil {
		return nil, apperror.BadRequest("MCP_OAUTH_VERSION_REQUIRED", "Reload the application before saving")
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Permissions == nil {
		input.Permissions = []string{}
	}
	return s.repo.UpdateGrant(ctx, userID, id, input)
}

// RevokeGrant permanently disables an application owned by the current administrator.
// Existing access and refresh families are revoked together. An unavailable
// frontend URL does not prevent this owner-authorized management action.
func (s *MCPOAuthServer) RevokeGrant(ctx context.Context, userID, id int64) error {
	if err := s.administrator(ctx, userID); err != nil {
		return err
	}
	return s.repo.RevokeGrant(ctx, userID, id)
}

// Metadata returns the enabled flows and public endpoints advertised to OAuth clients.
func (s *MCPOAuthServer) Metadata() map[string]any {
	return map[string]any{
		"issuer":                   s.issuer,
		"authorization_endpoint":   s.issuer + "/mcp/oauth/authorize",
		"token_endpoint":           s.issuer + "/mcp/oauth/token",
		"registration_endpoint":    s.issuer + "/mcp/oauth/register",
		"revocation_endpoint":      s.issuer + "/mcp/oauth/revoke",
		"response_types_supported": []string{"code"},
		"response_modes_supported": []string{"query"},
		"grant_types_supported": []string{
			"authorization_code",
			"refresh_token",
		},
		"code_challenge_methods_supported": []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{
			"none",
			"client_secret_basic",
			"client_secret_post",
		},
		"scopes_supported": []string{
			"mcp",
			"offline_access",
		},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	}
}

// Start validates client parameters before saving a ticket and navigating to consent.
// Invalid redirect URIs receive a local protocol error. A validated callback can
// receive an OAuth error with state and issuer, never arbitrary request headers.
//
// The stored form retains the original PKCE challenge, resource, redirect, and
// state across the administrator login. Only the fields needed to reconstruct
// that validated request are persisted; unrelated query members cannot become
// credentials or change the later browser decision. The effective callback is
// stored separately so an omitted redirect parameter keeps its token-exchange
// meaning while the browser still sees the address selected during validation.
func (s *MCPOAuthServer) Start(w http.ResponseWriter, r *http.Request) {
	form, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !singleOAuthValues(form) {
		s.authorizeError(w, r, nil, "", newOAuthError(http.StatusBadRequest, "invalid_request"))
		return
	}
	if form.Get("scope") == "" {
		form.Set("scope", "mcp")
	}
	state := form.Get("state")
	validated, authErr := s.validateAuthorize(r.Context(), form)
	if authErr != nil {
		var redirectTarget *url.URL
		if validated != nil {
			redirectTarget = validated.redirectURI
		}
		s.authorizeError(w, r, redirectTarget, state, authErr)
		return
	}
	id, err := oauthRandom()
	if err != nil {
		s.authorizeError(w, r, validated.redirectURI, state, newOAuthError(http.StatusInternalServerError, "server_error"))
		return
	}
	// Retain only the validated authorization fields. An attacker cannot smuggle
	// credential-shaped query values into persistent payloads or later browser responses.
	clean := url.Values{}
	for _, key := range []string{"client_id", "redirect_uri", "response_type", "scope", "state", "code_challenge", "code_challenge_method", "resource"} {
		if value := form.Get(key); value != "" {
			clean.Set(key, value)
		}
	}
	pending := &identity.MCPOAuthPending{
		ID:          id,
		Form:        clean,
		RedirectURI: validated.redirectURI.String(),
		Client:      *validated.client,
		ExpiresAt:   time.Now().UTC().Add(10 * time.Minute),
	}
	if err := s.repo.PutPending(r.Context(), pending); err != nil {
		s.authorizeError(w, r, validated.redirectURI, state, newOAuthError(http.StatusInternalServerError, "server_error"))
		return
	}
	http.Redirect(w, r, s.issuer+"/admin/mcp/authorize?request="+url.QueryEscape(id), http.StatusFound)
}

// validateAuthorize checks client registration, callback ownership, scopes, state, resource, and S256 PKCE.
// Redirect URI ownership is verified immediately after resolving the client; failures
// before that point return a nil validation result so callers respond locally on the
// authorization server instead of redirecting to an unverified callback address.
//
// Once both client identity and callback ownership succeed, later parameter or scope
// rejections still return the validated callback so authorizeError can report the
// RFC 6749 error, state, and configured issuer back to the registered client.
func (s *MCPOAuthServer) validateAuthorize(ctx context.Context, form url.Values) (*oauthAuthorizeValidation, *oauthProtocolError) {
	clientID := form.Get("client_id")
	if clientID == "" {
		return nil, newOAuthError(http.StatusUnauthorized, "invalid_client")
	}
	client, err := s.client(ctx, clientID)
	if err != nil {
		return nil, newOAuthError(http.StatusUnauthorized, "invalid_client")
	}
	redirectTarget, ok := matchRedirectURI(form.Get("redirect_uri"), client.RedirectURIs)
	if !ok {
		return nil, newOAuthError(http.StatusBadRequest, "invalid_request")
	}
	result := &oauthAuthorizeValidation{
		client:      client,
		redirectURI: redirectTarget,
		scopes:      oauthFields(form.Get("scope")),
	}
	if mode := form.Get("response_mode"); mode != "" && mode != "query" {
		return result, newOAuthError(http.StatusBadRequest, "unsupported_response_mode")
	}
	for _, scope := range result.scopes {
		if scope != "mcp" && scope != "offline_access" {
			return result, newOAuthError(http.StatusBadRequest, "invalid_scope")
		}
	}
	if !slices.Contains(result.scopes, "mcp") {
		return result, newOAuthError(http.StatusBadRequest, "invalid_request")
	}
	if form.Get("registration") != "" {
		return result, newOAuthError(http.StatusBadRequest, "registration_not_supported")
	}
	responseTypes := oauthFields(form.Get("response_type"))
	if len(responseTypes) != 1 || responseTypes[0] != "code" {
		return result, newOAuthError(http.StatusBadRequest, "unsupported_response_type")
	}
	if !slices.Contains(client.GrantTypes, "authorization_code") {
		return result, newOAuthError(http.StatusBadRequest, "unauthorized_client")
	}
	if len(form.Get("state")) < oauthMinStateLength {
		return result, newOAuthError(http.StatusBadRequest, "invalid_state")
	}
	challenge, decodeErr := base64.RawURLEncoding.DecodeString(form.Get("code_challenge"))
	invalidPKCE := form.Get("code_challenge_method") != "S256" || decodeErr != nil || len(challenge) != 32
	if form.Get("resource") != s.Resource() || invalidPKCE || form.Get("request") != "" || form.Get("request_uri") != "" {
		return result, newOAuthError(http.StatusBadRequest, "invalid_request")
	}
	return result, nil
}

// authorizeError sends a protocol error only to a previously validated callback.
// Invalid client or redirect inputs stay on the authorization server. Query
// encoding preserves the registered callback's existing parameters while adding
// the request state and the exact configured issuer identifier.
func (s *MCPOAuthServer) authorizeError(w http.ResponseWriter, r *http.Request, redirectURI *url.URL, state string, err *oauthProtocolError) {
	if redirectURI == nil {
		WriteOAuthJSON(w, err.status, map[string]string{"error": err.code})
		return
	}
	target := *redirectURI
	query := target.Query()
	query.Set("error", err.code)
	query.Set("state", state)
	query.Set("iss", s.issuer)
	target.RawQuery = query.Encode()
	http.Redirect(w, r, target.String(), http.StatusFound)
}

// Review binds a pending request to the authenticated administrator's browser session.
// Repeated reads in the same session return the same nonce and current grants.
// Account switching or a different browser cannot claim an already bound request.
// Reconnecting after a site address change shows the same client's existing
// permissions; only a new decision can bind them to the current resource.
func (s *MCPOAuthServer) Review(ctx context.Context, id string, userID int64, sessionID string) (*MCPOAuthReview, error) {
	if err := s.administrator(ctx, userID); err != nil {
		return nil, err
	}
	if sessionID == "" {
		return nil, identity.ErrMCPTokenInvalid
	}
	request, err := s.repo.BindPending(ctx, id, userID, sessionID)
	if err != nil {
		return nil, err
	}
	if request.Form.Get("resource") != s.Resource() {
		return nil, apperror.BadRequest("MCP_OAUTH_REQUEST_INVALID", "Site address changed; reconnect")
	}
	grants, err := s.repo.ListGrants(ctx, userID)
	if err != nil {
		return nil, err
	}
	review := &MCPOAuthReview{
		Request: request,
		Nonce:   s.nonce(id, userID, sessionID),
	}
	for _, grant := range grants {
		if grant.ClientID == request.Client.ID && grant.RevokedAt == nil {
			review.Grant = &grant
			break
		}
	}
	return review, nil
}

// Decide consumes browser consent and returns a validated client callback.
// The HTTP adapter validates selected operation IDs and recent TOTP beforehand.
// The administrator and nonce are checked before entering the decision transaction.
//
// Inside that transaction, consuming the ticket, updating the application grant,
// revoking earlier families, and storing the new code succeed together. Callback
// publication follows commit, so a persistence error cannot disclose a code for
// an incomplete grant. Denial consumes the same ticket and returns access_denied
// without creating an application authorization. Revalidation uses the callback
// selected at request creation, while code storage retains whether the client
// supplied redirect_uri so omission remains valid at the token endpoint.
func (s *MCPOAuthServer) Decide(ctx context.Context, id string, userID int64, sessionID, nonce string, approve bool, permissions []string) (string, error) {
	if err := s.administrator(ctx, userID); err != nil {
		return "", err
	}
	if sessionID == "" || !hmac.Equal([]byte(nonce), []byte(s.nonce(id, userID, sessionID))) {
		return "", apperror.BadRequest("MCP_OAUTH_NONCE_INVALID", "Authorization request changed; reload before approving")
	}
	var callback string
	err := s.repo.Transaction(ctx, func(ctx context.Context) error {
		pending, err := s.repo.ConsumePending(ctx, id, userID, sessionID)
		if err != nil {
			return err
		}
		if pending.Form.Get("resource") != s.Resource() {
			return apperror.BadRequest("MCP_OAUTH_REQUEST_INVALID", "Site address changed; reconnect")
		}
		// Pin the previously selected callback while checking current client metadata.
		// A changed sole registered callback must not silently replace the consent destination.
		revalidatedForm := maps.Clone(pending.Form)
		if revalidatedForm.Get("scope") == "" {
			revalidatedForm.Set("scope", "mcp")
		}
		revalidatedForm.Set("redirect_uri", pending.RedirectURI)
		validated, authErr := s.validateAuthorize(ctx, revalidatedForm)
		if authErr != nil {
			return apperror.BadRequest("MCP_OAUTH_REQUEST_INVALID", "Application configuration changed; reconnect")
		}
		target := *validated.redirectURI
		query := target.Query()
		query.Set("iss", s.issuer)
		query.Set("state", pending.Form.Get("state"))
		if !approve {
			query.Set("error", "access_denied")
		} else {
			grant, err := s.repo.SaveGrant(ctx, userID, &pending.Client, s.Resource(), permissions)
			if err != nil {
				return err
			}
			code, signature, err := s.generateCredential(oauthCodePrefix)
			if err != nil {
				return err
			}
			familyID, err := oauthRandom()
			if err != nil {
				return err
			}
			// Preserve whether redirect_uri was omitted on the original authorization
			// request so clients that omitted a sole callback can omit it during redemption.
			storedForm := maps.Clone(pending.Form)
			if storedForm.Get("scope") == "" {
				storedForm.Set("scope", "mcp")
			}
			now := time.Now().UTC()
			codeExpires := now.Add(oauthCodeTTL)
			stored := &oauthStoredRequest{
				ID:             familyID,
				RequestedAt:    now,
				Client:         oauthClientRef{ID: validated.client.ID},
				RequestedScope: validated.scopes,
				GrantedScope:   validated.scopes,
				Form:           storedForm,
				Session: oauthSession{
					ExpiresAt: map[string]time.Time{oauthExpireCode: codeExpires},
					Subject:   strconv.FormatInt(userID, 10),
					GrantID:   grant.ID,
					Issuer:    s.issuer,
					Resource:  s.Resource(),
				},
				GrantedAudience: []string{s.Resource()},
			}
			// The consumed ticket, new grant, and authorization code share this
			// transaction. Publishing the callback happens only after all three commit.
			if err := s.saveSession(ctx, "code", signature, stored, codeExpires); err != nil {
				return err
			}
			query.Set("code", code)
			query.Set("scope", strings.Join(validated.scopes, " "))
		}
		target.RawQuery = query.Encode()
		callback = target.String()
		return nil
	})
	return callback, err
}

// nonce derives browser decision proof from the request, administrator, and session.
// The separators keep those inputs distinct, and the independent OAuth secret
// prevents another browser from constructing proof for a session it does not own.
func (s *MCPOAuthServer) nonce(id string, userID int64, session string) string {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(id + "\x00" + strconv.FormatInt(userID, 10) + "\x00" + session))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Token exchanges a code or refresh credential and publishes its response after commit.
// Normal protocol errors roll back mutations. Storage failures override a prepared
// successful response, and no access or refresh credential is returned before the
// exchange transaction commits.
//
// Storage serializes the application and family before credentials are consumed.
// An inactive code or refresh token marks a replay outcome; only a verified replay
// commits its family revocation despite returning an invalid_grant error. Other
// failures retain the transaction callback's rollback behavior.
func (s *MCPOAuthServer) Token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	// Refresh requests may omit resource because their stored family already binds
	// the canonical audience. An explicit resource still has to match this deployment.
	err := r.ParseForm()
	grantType := r.PostForm.Get("grant_type")
	resource := r.PostForm.Get("resource")
	resourceOK := resource == s.Resource() || (grantType == "refresh_token" && resource == "")
	if err != nil || len(r.PostForm) == 0 || !singleOAuthValues(r.Form) || !resourceOK || grantType == "" {
		WriteOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	if grantType != "authorization_code" && grantType != "refresh_token" {
		WriteOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}

	var response map[string]any
	var protocolErr *oauthProtocolError
	var replayCommitted bool
	txErr := s.repo.Transaction(r.Context(), func(ctx context.Context) error {
		client, authErr := s.authenticateClient(ctx, r, r.PostForm)
		if authErr != nil {
			protocolErr = newOAuthError(http.StatusUnauthorized, "invalid_client")
			if authErr.status == http.StatusBadRequest {
				protocolErr = authErr
			}
			return protocolErr
		}
		if !slices.Contains(client.GrantTypes, grantType) {
			protocolErr = newOAuthError(http.StatusBadRequest, "unauthorized_client")
			return protocolErr
		}
		if grantType == "authorization_code" {
			response, replayCommitted, protocolErr = s.exchangeAuthorizationCode(ctx, client, r.PostForm)
		} else {
			response, replayCommitted, protocolErr = s.exchangeRefreshToken(ctx, client, r.PostForm)
		}
		// Commit family revocation when a previously consumed code or refresh
		// token is replayed, while still returning invalid_grant to the caller.
		if replayCommitted {
			return nil
		}
		if protocolErr != nil {
			return protocolErr
		}
		return nil
	})
	if txErr != nil {
		if protocolErr != nil {
			WriteOAuthJSON(w, protocolErr.status, map[string]string{"error": protocolErr.code})
			return
		}
		WriteOAuthJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	if replayCommitted {
		WriteOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
		return
	}
	WriteOAuthJSON(w, http.StatusOK, response)
}

// exchangeAuthorizationCode validates a single-use code and PKCE verifier before issuing credentials.
// Call inside the token-endpoint repository transaction with an authenticated client.
// Failed redirect or PKCE verifier checks return errors before invalidating the code
// record so transaction rollback leaves an unconsumed authorization code intact for retry.
//
// When the loaded code belongs to this client and resource but was already consumed,
// its entire credential family is revoked and the boolean commit flag is returned so
// the outer transaction persists revocation before responding with invalid_grant.
func (s *MCPOAuthServer) exchangeAuthorizationCode(ctx context.Context, client *identity.MCPOAuthClient, form url.Values) (map[string]any, bool, *oauthProtocolError) {
	code := form.Get("code")
	signature := credentialSignature(code)
	if signature == "" {
		return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}
	loaded, loadErr := s.loadSession(ctx, "code", signature, client.ID, false)
	if loadErr != nil {
		return nil, false, loadErr
	}
	if loaded == nil || !s.verifyCredentialHMAC(oauthCodePrefix, code) {
		return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}
	if loaded.replay {
		if err := s.repo.RevokeFamily(ctx, loaded.record.FamilyID); err != nil {
			return nil, false, newOAuthStorageError(http.StatusInternalServerError, "server_error")
		}
		return nil, true, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}

	expectedRedirect := loaded.request.Form.Get("redirect_uri")
	submittedRedirect := form.Get("redirect_uri")
	if expectedRedirect != "" {
		if submittedRedirect != expectedRedirect {
			return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
		}
	} else if submittedRedirect != "" {
		if _, ok := matchRedirectURI(submittedRedirect, client.RedirectURIs); !ok {
			return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
		}
	}

	verifier := form.Get("code_verifier")
	challenge := loaded.request.Form.Get("code_challenge")
	if !validPKCEVerifier(verifier) || loaded.request.Form.Get("code_challenge_method") != "S256" || challenge == "" {
		return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}
	digest := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(digest[:])
	if !hmac.Equal([]byte(computed), []byte(challenge)) {
		return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}

	if err := s.repo.InvalidateSession(ctx, "code", signature); err != nil {
		return nil, false, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	// Mark any legacy companion PKCE record inactive when redeeming codes created before upgrade.
	if err := s.repo.InvalidateSession(ctx, "pkce", signature); err != nil {
		return nil, false, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	issueRefresh := slices.Contains(client.GrantTypes, "refresh_token")
	result, issueErr := s.issueTokenPair(ctx, client.ID, loaded.request, loaded.request.GrantedScope, form, issueRefresh)
	if issueErr != nil {
		return nil, false, issueErr
	}
	return result, false, nil
}

// exchangeRefreshToken rotates an active refresh credential within its locked family.
// Call inside the token-endpoint repository transaction with an authenticated client.
// Consuming the predecessor precedes replacement access and refresh session writes so
// concurrent expiration cleanup waiting on the family lock preserves replay history.
//
// Reusing a previously consumed refresh token revokes every credential in the family
// and returns the boolean commit flag so the outer transaction commits that revocation
// before returning an invalid_grant protocol error to the caller.
func (s *MCPOAuthServer) exchangeRefreshToken(ctx context.Context, client *identity.MCPOAuthClient, form url.Values) (map[string]any, bool, *oauthProtocolError) {
	refresh := form.Get("refresh_token")
	signature := credentialSignature(refresh)
	if signature == "" {
		return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}
	loaded, loadErr := s.loadSession(ctx, "refresh", signature, client.ID, false)
	if loadErr != nil {
		return nil, false, loadErr
	}
	if loaded == nil || !s.verifyCredentialHMAC(oauthRefreshPrefix, refresh) {
		return nil, false, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}
	if loaded.replay {
		if err := s.repo.InvalidateSession(ctx, "refresh", signature); err != nil {
			return nil, false, newOAuthStorageError(http.StatusInternalServerError, "server_error")
		}
		if err := s.repo.RevokeFamily(ctx, loaded.record.FamilyID); err != nil {
			return nil, false, newOAuthStorageError(http.StatusInternalServerError, "server_error")
		}
		return nil, true, newOAuthError(http.StatusBadRequest, "invalid_grant")
	}

	grantedScopes := slices.Clone(loaded.request.GrantedScope)
	if requested := form.Get("scope"); requested != "" {
		narrowed := oauthFields(requested)
		if len(narrowed) == 0 || !slices.Contains(narrowed, "mcp") {
			return nil, false, newOAuthError(http.StatusBadRequest, "invalid_scope")
		}
		for _, scope := range narrowed {
			if !slices.Contains(loaded.request.GrantedScope, scope) {
				return nil, false, newOAuthError(http.StatusBadRequest, "invalid_scope")
			}
		}
		grantedScopes = narrowed
	}

	// Consume the old refresh record before inserting replacements so concurrent
	// expiration cleanup waiting on the family lock preserves replay history.
	if err := s.repo.InvalidateSession(ctx, "refresh", signature); err != nil {
		return nil, false, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	result, issueErr := s.issueTokenPair(ctx, client.ID, loaded.request, grantedScopes, form, true)
	if issueErr != nil {
		return nil, false, issueErr
	}
	return result, false, nil
}

// issueTokenPair generates and persists new access and optional refresh sessions for an existing family.
// Refresh credentials are emitted only when includeRefresh is true, and the returned
// expires_in field clamps remaining access-token lifetime to non-negative whole seconds.
func (s *MCPOAuthServer) issueTokenPair(ctx context.Context, clientID string, base *oauthStoredRequest, grantedScopes []string, form url.Values, includeRefresh bool) (map[string]any, *oauthProtocolError) {
	accessToken, accessSig, err := s.generateCredential(oauthAccessPrefix)
	if err != nil {
		return nil, newOAuthError(http.StatusInternalServerError, "server_error")
	}
	var refreshToken string
	var refreshSig string
	if includeRefresh {
		refreshToken, refreshSig, err = s.generateCredential(oauthRefreshPrefix)
		if err != nil {
			return nil, newOAuthError(http.StatusInternalServerError, "server_error")
		}
	}

	now := time.Now().UTC()
	accessExpires := now.Add(oauthAccessTTL).Round(time.Second)
	refreshExpires := now.Add(oauthRefreshTTL).Round(time.Second)
	expiresMap := map[string]time.Time{oauthExpireAccess: accessExpires}
	if includeRefresh {
		expiresMap[oauthExpireRefresh] = refreshExpires
	}
	stored := &oauthStoredRequest{
		ID:             base.ID,
		RequestedAt:    now,
		Client:         oauthClientRef{ID: clientID},
		RequestedScope: slices.Clone(base.RequestedScope),
		GrantedScope:   slices.Clone(grantedScopes),
		Form: url.Values{
			"grant_type": {form.Get("grant_type")},
			"client_id":  {clientID},
			"scope":      {strings.Join(grantedScopes, " ")},
		},
		Session: oauthSession{
			ExpiresAt: expiresMap,
			Username:  base.Session.Username,
			Subject:   base.Session.Subject,
			GrantID:   base.Session.GrantID,
			Issuer:    base.Session.Issuer,
			Resource:  base.Session.Resource,
		},
		RequestedAudience: slices.Clone(base.RequestedAudience),
		GrantedAudience:   []string{s.Resource()},
	}
	if err := s.saveSession(ctx, "access", accessSig, stored, accessExpires); err != nil {
		return nil, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	if includeRefresh {
		if err := s.saveSession(ctx, "refresh", refreshSig, stored, refreshExpires); err != nil {
			return nil, newOAuthStorageError(http.StatusInternalServerError, "server_error")
		}
	}
	expiresIn := max(int64(time.Until(accessExpires)/time.Second), 0)
	response := map[string]any{
		"access_token": accessToken,
		"token_type":   "bearer",
		"expires_in":   expiresIn,
		"scope":        strings.Join(grantedScopes, " "),
	}
	if includeRefresh {
		response["refresh_token"] = refreshToken
	}
	return response, nil
}

// Revoke validates client ownership and atomically invalidates the submitted credential family.
// Unknown or foreign-owned credentials retain RFC 7009's HTTP 200 revocation response,
// while persistence failures abort the transaction without masking failed initial lookups.
//
// Client authentication precedes credential discovery, and revocation does not
// require current application or administrator admission. Callback failures roll back
// mutations; storage failures receive OAuth 503, including failures before the callback
// or during commit. Responses are published only after the transaction returns so
// clients can retry revocation when the database did not confirm the final outcome.
func (s *MCPOAuthServer) Revoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	if err := r.ParseForm(); err != nil || len(r.PostForm) == 0 || !singleOAuthValues(r.Form) {
		WriteOAuthJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}

	var protocolErr *oauthProtocolError
	txErr := s.repo.Transaction(r.Context(), func(ctx context.Context) error {
		client, authErr := s.authenticateClient(ctx, r, r.PostForm)
		if authErr != nil {
			protocolErr = authErr
			return authErr
		}
		signature := credentialSignature(r.PostForm.Get("token"))
		if signature == "" {
			return nil
		}
		kinds := []string{"refresh", "access"}
		if r.PostForm.Get("token_type_hint") == "access_token" {
			kinds = []string{"access", "refresh"}
		}
		var matched *oauthLoadedSession
		for _, kind := range kinds {
			loaded, loadErr := s.loadSession(ctx, kind, signature, "", true)
			// Abort immediately on a persistence or decode error so a fallback
			// lookup on the alternate token kind cannot hide an unhealthy store.
			if loadErr != nil {
				protocolErr = loadErr
				return loadErr
			}
			if loaded != nil {
				matched = loaded
				break
			}
		}
		if matched == nil || matched.request.Client.ID != client.ID {
			return nil
		}
		if err := s.repo.RevokeFamily(ctx, matched.record.FamilyID); err != nil {
			protocolErr = newOAuthStorageError(http.StatusServiceUnavailable, "temporarily_unavailable")
			return protocolErr
		}
		return nil
	})
	if txErr != nil {
		if protocolErr != nil && !protocolErr.storage && errors.Is(txErr, protocolErr) {
			WriteOAuthJSON(w, protocolErr.status, map[string]string{"error": protocolErr.code})
			return
		}
		WriteOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily_unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(http.StatusOK)
}

// Authenticate verifies an access credential and resolves its current application permissions.
// HMAC integrity, issuer, and resource are checked before granting access, and
// refresh tokens or authorization codes cannot authenticate MCP requests.
func (s *MCPOAuthServer) Authenticate(ctx context.Context, credential string) (*identity.MCPToken, error) {
	// Reject foreign credential formats before database lookup; the bounded length
	// also prevents oversized invalid Bearer values from reaching the protocol store.
	if len(credential) > 512 || !strings.HasPrefix(credential, oauthAccessPrefix) {
		return nil, identity.ErrMCPTokenInvalid
	}
	current, err := s.Current(ctx)
	if err != nil {
		return nil, identity.ErrMCPTokenInvalid
	}
	s = current
	if !s.verifyCredentialHMAC(oauthAccessPrefix, credential) {
		return nil, identity.ErrMCPTokenInvalid
	}
	signature := credentialSignature(credential)
	loaded, loadErr := s.loadSession(ctx, "access", signature, "", false)
	if loadErr != nil || loaded == nil || !slices.Contains(loaded.request.GrantedScope, "mcp") {
		return nil, identity.ErrMCPTokenInvalid
	}
	token, err := s.AuthorizeGrant(ctx, loaded.request.Session.GrantID)
	if err != nil {
		return nil, err
	}
	// Usage recording is observational; a failed timestamp write does not replace
	// successful credential validation or alter the configuration version used by confirmations.
	_ = s.repo.TouchGrant(ctx, loaded.request.Session.GrantID)
	return token, nil
}

// AuthorizeGrant reloads application permissions and the current administrator account.
// Disabled, expired, revoked, or demoted owners cannot authorize later requests.
// Reading a stable grant does not require a particular rotating access credential.
// The account eligibility read uses the repository transaction context, allowing
// credential exchanges to complete using their already-held database connection.
func (s *MCPOAuthServer) AuthorizeGrant(ctx context.Context, id int64) (*identity.MCPToken, error) {
	current, err := s.Current(ctx)
	if err != nil {
		return nil, identity.ErrMCPTokenInvalid
	}
	s = current
	grant, err := s.repo.GetGrant(ctx, id)
	if err != nil || grant.Resource != s.Resource() || !grant.Enabled || grant.RevokedAt != nil || grant.ExpiresAt != nil && !time.Now().Before(*grant.ExpiresAt) {
		return nil, identity.ErrMCPTokenInvalid
	}
	allowed, err := s.repo.IsAdministrator(ctx, grant.UserID)
	if err != nil || !allowed {
		return nil, identity.ErrMCPTokenInvalid
	}
	return &grant.MCPToken, nil
}

// administrator rejects unavailable, disabled, deleted, or nonadministrator account owners.
func (s *MCPOAuthServer) administrator(ctx context.Context, id int64) error {
	user, err := s.users.GetByID(ctx, id)
	if err != nil || user == nil || !user.IsActive() || !user.IsAdmin() {
		return identity.ErrMCPTokenInvalid
	}
	return nil
}

// oauthRandom produces a URL-safe high-entropy request or registration credential.
func oauthRandom() (string, error) {
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

// singleOAuthValues rejects ambiguous duplicate parameters and oversized parameter collections.
func singleOAuthValues(values url.Values) bool {
	if len(values) > 24 {
		return false
	}
	for _, items := range values {
		if len(items) != 1 || len(items[0]) > 4096 {
			return false
		}
	}
	return true
}

// WriteOAuthJSON writes a noncacheable OAuth response outside the management envelope.
func WriteOAuthJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	// Headers have already been sent, so a broken connection cannot safely
	// receive a replacement response or another registration attempt from this handler.
	_ = json.NewEncoder(w).Encode(value)
}
