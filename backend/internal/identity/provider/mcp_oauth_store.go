package provider

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/identity"
)

// mcp_oauth_store.go implements HMAC credential signing, redirect matching, and
// sanitized session persistence for MCP OAuth 2.1 exchanges. Issued authorization
// codes, access tokens, and refresh tokens retain the existing prefixed
// HMAC-SHA512/256 wire format and JSON payload structure so active database
// sessions remain valid across upgrades without migrating stored credential rows.
//
// Credential records bind each opaque signature to a stable application grant and
// rotating family while omitting raw tokens, PKCE verifiers, and client secrets.
// Exchange lookups require active deadlines, matching origin and audience values,
// and live administrator admission, whereas client revocation loads ownership
// directly so disabled grants or demoted owners can still invalidate credentials.

const (
	// Credential prefixes and lifespans bound token validity while preserving
	// wire compatibility with previously issued HMAC-SHA512/256 OAuth handles.
	oauthCodePrefix    = "ory_ac_"
	oauthAccessPrefix  = "ory_at_"
	oauthRefreshPrefix = "ory_rt_"
	oauthCodeTTL       = 5 * time.Minute
	oauthAccessTTL     = 15 * time.Minute
	oauthRefreshTTL    = 30 * 24 * time.Hour

	// Session payload expiry keys match the persisted JSON map entries used by
	// authorization codes, access tokens, and rotating refresh credentials.
	oauthExpireCode    = "authorize_code"
	oauthExpireAccess  = "access_token"
	oauthExpireRefresh = "refresh_token"

	// Entropy and PKCE bounds enforce RFC 6819 state minimums and RFC 7636 verifier lengths.
	oauthMinStateLength    = 8
	oauthMinVerifierLength = 43
	oauthMaxVerifierLength = 128
)

// oauthProtocolError carries an RFC 6749 error code, HTTP status, and storage failure flag.
type oauthProtocolError struct {
	status  int    // HTTP status returned by direct JSON error responses
	code    string // RFC 6749 error field sent in JSON or callback queries
	storage bool   // marks persistence failures that prevent retry-unsafe success
}

// oauthClientRef records the owning client identifier inside sanitized session payloads.
type oauthClientRef struct {
	ID string `json:"id"` // exact registered or discovered client identifier
}

// oauthSession binds protocol expiration timestamps to one canonical application grant.
type oauthSession struct {
	ExpiresAt map[string]time.Time `json:"expires_at"`         // per-credential-kind expiration timestamps
	Username  string               `json:"username,omitempty"` // optional legacy session username field
	Subject   string               `json:"subject"`            // decimal administrator account identifier
	GrantID   int64                `json:"grant_id"`           // stable application grant identifier
	Issuer    string               `json:"issuer"`             // exact frontend origin at issuance
	Resource  string               `json:"resource"`           // canonical protected MCP endpoint
}

// oauthStoredRequest persists sanitized OAuth exchange parameters and grant bindings.
type oauthStoredRequest struct {
	ID                string         `json:"id"`                // shared credential family identifier
	RequestedAt       time.Time      `json:"requestedAt"`       // UTC timestamp when exchange state was created
	Client            oauthClientRef `json:"client"`            // owning OAuth client identifier wrapper
	RequestedScope    []string       `json:"scopes"`            // requested OAuth scope tokens
	GrantedScope      []string       `json:"grantedScopes"`     // granted OAuth scope tokens
	Form              url.Values     `json:"form"`              // sanitized request parameters needed for verification
	Session           oauthSession   `json:"session"`           // application grant and audience bindings
	RequestedAudience []string       `json:"requestedAudience"` // requested protected resource identifiers
	GrantedAudience   []string       `json:"grantedAudience"`   // granted protected resource identifiers
}

// oauthLoadedSession pairs a persisted session record with its decoded protocol state.
type oauthLoadedSession struct {
	record  *identity.MCPOAuthSession // raw database session row
	request *oauthStoredRequest       // validated deserialized protocol payload
	replay  bool                      // true when an owned code or refresh token was already consumed
}

// Error returns the RFC 6749 error code carried by this protocol failure.
func (e *oauthProtocolError) Error() string {
	return e.code
}

// newOAuthError constructs a client-visible RFC 6749 protocol failure with its HTTP status.
func newOAuthError(status int, code string) *oauthProtocolError {
	return &oauthProtocolError{
		status: status,
		code:   code,
	}
}

// newOAuthStorageError marks a repository failure so callers can distinguish unavailable storage from invalid grants.
func newOAuthStorageError(status int, code string) *oauthProtocolError {
	return &oauthProtocolError{
		status:  status,
		code:    code,
		storage: true,
	}
}

// generateCredential creates a prefixed 32-byte random token signed with HMAC-SHA512/256.
// The returned signature is the base64url digest stored in persistence, while the
// full token combines prefix, random key, and signature for the OAuth client.
func (s *MCPOAuthServer) generateCredential(prefix string) (string, string, error) {
	if len(s.secret) < 32 {
		return "", "", errors.New("OAuth signing secret is shorter than 32 bytes")
	}
	rawKey := make([]byte, 32)
	if _, err := rand.Read(rawKey); err != nil {
		return "", "", err
	}
	mac := hmac.New(sha512.New512_256, s.secret[:32])
	_, _ = mac.Write(rawKey)
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	encodedKey := base64.RawURLEncoding.EncodeToString(rawKey)
	return prefix + encodedKey + "." + signature, signature, nil
}

// verifyCredentialHMAC checks that token carries prefix and a valid HMAC-SHA512/256 signature.
// Callers supply the expected credential prefix so refresh handles cannot pass access checks;
// malformed encodings, short keys, or mismatched digests return false in constant time.
func (s *MCPOAuthServer) verifyCredentialHMAC(prefix, token string) bool {
	if len(s.secret) < 32 {
		return false
	}
	trimmed, ok := strings.CutPrefix(token, prefix)
	if !ok {
		return false
	}
	encodedKey, encodedSig, ok := strings.Cut(trimmed, ".")
	if !ok || encodedKey == "" || encodedSig == "" || strings.Contains(encodedSig, ".") {
		return false
	}
	rawKey, keyErr := base64.RawURLEncoding.DecodeString(encodedKey)
	rawSig, sigErr := base64.RawURLEncoding.DecodeString(encodedSig)
	if keyErr != nil || sigErr != nil || len(rawKey) < 32 {
		return false
	}
	mac := hmac.New(sha512.New512_256, s.secret[:32])
	_, _ = mac.Write(rawKey)
	return hmac.Equal(mac.Sum(nil), rawSig)
}

// credentialSignature extracts the trailing signature segment from a two-part dotted token handle.
func credentialSignature(token string) string {
	left, right, ok := strings.Cut(token, ".")
	if !ok || left == "" || right == "" || strings.Contains(right, ".") {
		return ""
	}
	return right
}

// saveSession serializes sanitized request metadata and writes an active credential row.
// Raw tokens, secrets, and verifiers are stripped from Form before JSON encoding so
// database snapshots never contain replayable bearer values or confidential secrets.
func (s *MCPOAuthServer) saveSession(ctx context.Context, kind, signature string, stored *oauthStoredRequest, expiresAt time.Time) error {
	allowedKeys := []string{"grant_type", "response_type", "scope", "client_id"}
	if kind == "code" {
		allowedKeys = append(allowedKeys, "redirect_uri", "code_challenge", "code_challenge_method")
	}
	sanitizedForm := url.Values{}
	for _, key := range allowedKeys {
		if values, exists := stored.Form[key]; exists {
			sanitizedForm[key] = slices.Clone(values)
		}
	}
	clean := *stored
	clean.Client = oauthClientRef{ID: stored.Client.ID}
	clean.Form = sanitizedForm
	payload, err := json.Marshal(&clean)
	if err != nil {
		return err
	}
	return s.repo.PutSession(ctx, &identity.MCPOAuthSession{
		Kind:      kind,
		Signature: signature,
		FamilyID:  clean.ID,
		GrantID:   clean.Session.GrantID,
		Payload:   payload,
		ExpiresAt: expiresAt,
		Active:    true,
	})
}

// loadSession reads a stored credential record and enforces issuer, resource, and ownership bindings.
// During token exchanges and introspection, active status, expiration deadlines, and
// live administrator grant eligibility are checked; consumed code or refresh rows
// owned by the authenticated client return replay=true so callers can revoke the family.
//
// When revocation is true, grant and account eligibility checks are skipped after
// verifying issuer, resource, and payload integrity, allowing clients to revoke
// expired or consumed credentials even while their grant or owner is disabled.
func (s *MCPOAuthServer) loadSession(ctx context.Context, kind, signature, clientID string, revocation bool) (*oauthLoadedSession, *oauthProtocolError) {
	record, err := s.repo.GetSession(ctx, kind, signature)
	if errors.Is(err, identity.ErrMCPTokenNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	stored := new(oauthStoredRequest)
	if err := json.Unmarshal(record.Payload, stored); err != nil {
		return nil, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	if stored.Client.ID == "" || stored.Session.GrantID != record.GrantID || stored.ID != record.FamilyID {
		return nil, newOAuthStorageError(http.StatusInternalServerError, "server_error")
	}
	if stored.Session.Issuer != s.issuer || stored.Session.Resource != s.Resource() {
		return nil, nil
	}
	if clientID != "" && stored.Client.ID != clientID {
		return nil, nil
	}
	if revocation {
		return &oauthLoadedSession{
			record:  record,
			request: stored,
		}, nil
	}
	if !record.Active {
		if kind == "code" || kind == "refresh" {
			return &oauthLoadedSession{
				record:  record,
				request: stored,
				replay:  true,
			}, nil
		}
		return nil, nil
	}
	now := time.Now().UTC()
	if !now.Before(record.ExpiresAt) {
		return nil, nil
	}
	if exp, ok := stored.Session.ExpiresAt[sessionExpiryKey(kind)]; ok && !exp.IsZero() && !now.Before(exp) {
		return nil, nil
	}
	if _, err := s.AuthorizeGrant(ctx, record.GrantID); err != nil {
		return nil, nil
	}
	return &oauthLoadedSession{
		record:  record,
		request: stored,
	}, nil
}

// sessionExpiryKey maps a database session kind to its serialized ExpiresAt map key.
func sessionExpiryKey(kind string) string {
	switch kind {
	case "code":
		return oauthExpireCode
	case "refresh":
		return oauthExpireRefresh
	default:
		return oauthExpireAccess
	}
}

// matchRedirectURI resolves an authorization request's callback against registered client URIs.
// Clients with a single registered URI may omit redirect_uri; explicit loopback HTTP
// IP callbacks allow dynamic ports under RFC 8252 while all other URIs match verbatim.
func matchRedirectURI(rawRedirect string, registered []string) (*url.URL, bool) {
	if rawRedirect == "" {
		if len(registered) != 1 {
			return nil, false
		}
		parsed, err := url.Parse(registered[0])
		if err != nil || !validRedirectURI(parsed) {
			return nil, false
		}
		return parsed, true
	}
	requested, err := url.Parse(rawRedirect)
	if err != nil || !validRedirectURI(requested) {
		return nil, false
	}
	for _, candidate := range registered {
		if candidate == rawRedirect {
			return requested, true
		}
		// RFC 8252 Section 7.3 allows native desktop clients on loopback IP
		// literals to bind an ephemeral port without re-registering each run.
		if matchesLoopbackRedirect(requested, candidate) {
			return requested, true
		}
	}
	return nil, false
}

// matchesLoopbackRedirect reports whether requested matches candidate on an IPv4 or IPv6 loopback literal ignoring port.
func matchesLoopbackRedirect(requested *url.URL, candidate string) bool {
	registered, err := url.Parse(candidate)
	if err != nil || requested.Scheme != "http" || registered.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(requested.Hostname())
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	return registered.Hostname() == requested.Hostname() &&
		registered.Path == requested.Path &&
		registered.RawQuery == requested.RawQuery
}

// validRedirectURI enforces HTTPS or loopback HTTP absolute callback addresses without fragments or credentials.
func validRedirectURI(target *url.URL) bool {
	if target == nil || target.Host == "" || target.User != nil || target.Fragment != "" || strings.Contains(target.Host, "*") {
		return false
	}
	host := target.Hostname()
	ip := net.ParseIP(host)
	loopback := host == "localhost" || strings.HasSuffix(host, ".localhost") || (ip != nil && ip.IsLoopback())
	return target.Scheme == "https" || (target.Scheme == "http" && loopback)
}

// validPKCEVerifier checks RFC 7636 length and unreserved ASCII character rules for a code_verifier.
func validPKCEVerifier(verifier string) bool {
	if len(verifier) < oauthMinVerifierLength || len(verifier) > oauthMaxVerifierLength {
		return false
	}
	for i := range len(verifier) {
		ch := verifier[i]
		alpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		digit := ch >= '0' && ch <= '9'
		symbol := ch == '-' || ch == '.' || ch == '_' || ch == '~'
		if !alpha && !digit && !symbol {
			return false
		}
	}
	return true
}

// oauthFields splits space-delimited OAuth scope or response_type lists while preserving first-seen order.
func oauthFields(raw string) []string {
	var items []string
	for part := range strings.SplitSeq(raw, " ") {
		if part != "" && !slices.Contains(items, part) {
			items = append(items, part)
		}
	}
	return items
}
