package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
)

// turnstile_service.go submits Turnstile challenge proofs and decodes
// verification responses for the identity service.
// Turnstile sends challenge decisions as JSON after a form-encoded verification
// request. The adapter returns that decision even when success is false; the
// identity service interprets rejection and secret-key probe results using the
// same transport implementation.

const (
	// turnstileVerifyURL selects the Cloudflare verification endpoint for adapters
	// constructed with the production HTTP client and request settings.
	turnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	// turnstileMaxResponseBytes bounds Turnstile verification response reads to 1 MiB.
	turnstileMaxResponseBytes int64 = 1 << 20
)

// turnstileVerifier carries the HTTP transport and endpoint for Turnstile verification.
type turnstileVerifier struct {
	httpClient *http.Client // HTTP verification request transport
	initErr    error        // retained shared-client initialization error for fail-closed handling
	verifyURL  string       // challenge verification endpoint URL
}

// NewTurnstileVerifier constructs an adapter with a ten-second HTTP budget and
// the Cloudflare verification endpoint backed by the shared httpclient pool.
// Setup failures are retained so VerifyToken fails closed instead of falling
// back to a bare HTTP client.
func NewTurnstileVerifier() identity.TurnstileVerifier {
	sharedClient, err := httpclient.GetClient(httpclient.Options{
		Timeout:            10 * time.Second,
		ValidateResolvedIP: true,
	})
	return &turnstileVerifier{
		httpClient: sharedClient,
		initErr:    err,
		verifyURL:  turnstileVerifyURL,
	}
}

// VerifyToken posts the supplied secret and challenge, adding remoteip when
// nonempty. It decodes the response body regardless of HTTP status and returns
// provider success and error codes for the identity service to interpret.
func (v *turnstileVerifier) VerifyToken(ctx context.Context, secretKey, token, remoteIP string) (*identity.TurnstileVerifyResponse, error) {
	if v == nil {
		return nil, errors.New("turnstile verifier is nil")
	}
	if v.httpClient == nil {
		if v.initErr != nil {
			return nil, fmt.Errorf("turnstile http client unavailable: %w", v.initErr)
		}
		return nil, errors.New("turnstile http client is not initialized")
	}

	formData := url.Values{}
	formData.Set("secret", secretKey)
	formData.Set("response", token)
	if remoteIP != "" {
		formData.Set("remoteip", remoteIP)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.verifyURL, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := v.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := httpclient.ReadResponseBodyLimited(resp.Body, turnstileMaxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	var result identity.TurnstileVerifyResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}

	return &result, nil
}
