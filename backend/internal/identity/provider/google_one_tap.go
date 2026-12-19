package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"google.golang.org/api/idtoken"
	"google.golang.org/api/option"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
)

// google_one_tap.go verifies Google ID tokens and extracts the subject and
// profile claims used for One Tap login.
// Google One Tap credentials need a verified signature and application identity
// claims before they can identify a local login subject. The official validator
// checks the token, then the payload check requires a Google issuer, the selected
// audience, future expiry, and a verified nonempty email with a nonempty subject.

// googleIDTokenMaxResponseBytes bounds Google JWKS/certificate responses to 1 MiB.
const googleIDTokenMaxResponseBytes int64 = 1 << 20

var (
	googleIDTokenValidatorMu sync.Mutex
	googleIDTokenValidator   *idtoken.Validator
)

// limitedBodyRoundTripper caps HTTP response bodies returned by a base transport
// while forwarding CloseIdleConnections when implemented.
type limitedBodyRoundTripper struct {
	base     http.RoundTripper
	maxBytes int64
}

// limitedReadCloser reads at most maxBytes from closer before returning
// httpclient.ErrResponseBodyTooLarge.
type limitedReadCloser struct {
	reader   io.Reader
	closer   io.Closer
	read     int64
	maxBytes int64
}

// GoogleIDTokenClaims aliases the identity fields extracted from a verified Google credential.
type GoogleIDTokenClaims = identity.GoogleIDTokenClaims

// GoogleIDTokenVerifier aliases the identity credential-verification interface used by HTTP login.
type GoogleIDTokenVerifier = identity.GoogleIDTokenVerifier

// GoogleAPIIDTokenVerifier validates signed credentials through Google's ID-token library.
type GoogleAPIIDTokenVerifier struct{}

// Verify checks the signed credential with Google's validator using the supplied
// audience, then applies local payload requirements with the current time. Library
// or claim-validation errors stop before identity claims are returned.
func (GoogleAPIIDTokenVerifier) Verify(ctx context.Context, credential string, audience string) (*GoogleIDTokenClaims, error) {
	validator, err := getGoogleIDTokenValidator()
	if err != nil {
		return nil, err
	}
	payload, err := validator.Validate(ctx, credential, audience)
	if err != nil {
		return nil, err
	}
	return ValidateGoogleIDTokenPayload(payload, audience, time.Now())
}

// getGoogleIDTokenValidator returns a cached idtoken.Validator backed by the
// shared httpclient pool with resolved-IP validation and bounded response reads.
func getGoogleIDTokenValidator() (*idtoken.Validator, error) {
	googleIDTokenValidatorMu.Lock()
	defer googleIDTokenValidatorMu.Unlock()
	if googleIDTokenValidator != nil {
		return googleIDTokenValidator, nil
	}
	baseClient, err := httpclient.GetClient(httpclient.Options{
		Timeout:            10 * time.Second,
		ValidateResolvedIP: true,
	})
	if err != nil {
		return nil, fmt.Errorf("create google id token http client: %w", err)
	}
	cloned := *baseClient
	cloned.Transport = &limitedBodyRoundTripper{
		base:     baseClient.Transport,
		maxBytes: googleIDTokenMaxResponseBytes,
	}
	validator, err := idtoken.NewValidator(context.Background(), option.WithHTTPClient(&cloned))
	if err != nil {
		return nil, fmt.Errorf("create google id token validator: %w", err)
	}
	googleIDTokenValidator = validator
	return validator, nil
}

// RoundTrip delegates to base and wraps any nonnil response body with maxBytes enforcement.
func (t *limitedBodyRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &limitedReadCloser{
		reader:   io.LimitReader(resp.Body, t.maxBytes+1),
		closer:   resp.Body,
		maxBytes: t.maxBytes,
	}
	return resp, nil
}

// CloseIdleConnections forwards idle-connection cleanup to base when supported.
func (t *limitedBodyRoundTripper) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// Read delegates to the bounded reader and returns ErrResponseBodyTooLarge on overflow.
func (r *limitedReadCloser) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += int64(n)
	if r.read > r.maxBytes {
		return 0, fmt.Errorf("%w: limit=%d", httpclient.ErrResponseBodyTooLarge, r.maxBytes)
	}
	return n, err
}

// Close closes the wrapped response body.
func (r *limitedReadCloser) Close() error {
	return r.closer.Close()
}

// ValidateGoogleIDTokenPayload checks application claims in an already
// signature-validated payload and returns trimmed identity profile values. Callers
// perform signature verification first; this helper checks issuer, trimmed
// audience, expiry strictly after now, boolean true email verification, subject,
// and email. Optional non-string profile claims become empty text.
func ValidateGoogleIDTokenPayload(payload *idtoken.Payload, audience string, now time.Time) (*GoogleIDTokenClaims, error) {
	if payload == nil {
		return nil, errors.New("google id token payload is missing")
	}
	if payload.Issuer != "accounts.google.com" && payload.Issuer != "https://accounts.google.com" {
		return nil, errors.New("google id token issuer is invalid")
	}
	if payload.Audience != strings.TrimSpace(audience) {
		return nil, errors.New("google id token audience is invalid")
	}
	// Compare whole Unix seconds; equality is already expired for this local check.
	if payload.Expires <= now.Unix() {
		return nil, errors.New("google id token is expired")
	}

	verified, ok := payload.Claims["email_verified"].(bool)
	if !ok || !verified {
		return nil, errors.New("google verified email is missing")
	}
	claims := &GoogleIDTokenClaims{
		Subject:       strings.TrimSpace(payload.Subject),
		Email:         strings.TrimSpace(GoogleIDTokenStringClaim(payload.Claims, "email")),
		EmailVerified: true,
		Name:          strings.TrimSpace(GoogleIDTokenStringClaim(payload.Claims, "name")),
		GivenName:     strings.TrimSpace(GoogleIDTokenStringClaim(payload.Claims, "given_name")),
		Picture:       strings.TrimSpace(GoogleIDTokenStringClaim(payload.Claims, "picture")),
		Locale:        strings.TrimSpace(GoogleIDTokenStringClaim(payload.Claims, "locale")),
		HostedDomain:  strings.TrimSpace(GoogleIDTokenStringClaim(payload.Claims, "hd")),
	}
	if claims.Subject == "" || claims.Email == "" {
		return nil, errors.New("google id token identity is incomplete")
	}
	return claims, nil
}

// GoogleIDTokenStringClaim reads a string profile claim for identity extraction.
// Absent keys or values of another type yield empty text so optional names, locale,
// and avatar fields can remain unset.
func GoogleIDTokenStringClaim(claims map[string]any, key string) string {
	value, _ := claims[key].(string)
	return value
}
