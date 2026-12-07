package anthropic

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
)

// request_passthrough.go builds API-key passthrough requests with provider
// authentication and beta policy enforcement.
// API-key passthrough forwards allowed client request headers while replacing
// the credential used for the selected provider. Optional body fields still
// depend on the beta header selected by policy and provider overrides, so
// passthrough preparation can change the returned wire bytes.
//
// OriginalPolicy evaluates the supplied model and client beta before FastMode
// can revise the body or headers. The filtered or overridden beta is checked by
// CheckFinalBeta against group block policies and then gates body sanitization.
// Authentication replacement follows allowed-header copying, required protocol
// headers receive defaults, and provider overrides apply before filtered group
// beta tokens are re-stripped from anthropic-beta. The returned body lets the
// exchange synchronize parsed input before dispatch.

// BuildRequestPassthrough returns an API-key Messages request and its sanitized
// wire body. Callers provide URL, OriginalPolicy, FastMode, BetaOverride,
// CheckFinalBeta, and ApplyOverrides; policy and fast-mode errors stop
// construction before dispatch.
//
// The initial beta-policy evaluation uses the client's model and header, while
// CheckFinalBeta and body sanitization use the value selected after fast-mode
// processing and any provider beta override. Allowed headers are copied with
// wire casing, client credentials are replaced by token, and provider overrides
// apply before filtered group beta tokens are re-stripped from anthropic-beta.
// The returned bytes may differ from body and remain available to parsed-input
// synchronization.
//
// The request reader and its GetBody snapshots can share prepared input
// storage. Callers keep those bytes unchanged while the transport can still
// read them.
func BuildRequestPassthrough(ctx context.Context, body []byte, token string, options RequestOptions) (*http.Request, []byte, error) {
	body = StripDeferredToolCacheControl(body)
	targetURL, err := options.URL()
	if err != nil {
		return nil, nil, err
	}
	clientHeaders := options.ClientHeaders
	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	filterSet, err := options.OriginalPolicy(ctx, GetHeaderRaw(clientHeaders, "anthropic-beta"), model)
	if err != nil {
		return nil, nil, err
	}
	body, clientHeaders, err = options.FastMode(ctx, body, clientHeaders)
	if err != nil {
		return nil, nil, err
	}
	clientBeta := StripBetaTokensWithSet(GetHeaderRaw(clientHeaders, "anthropic-beta"), filterSet)
	// The provider beta override replaces the forwarded value at final header
	// application. Re-check group block and filter rules against that override
	// so optional body fields and headers stay aligned with group policy.
	if beta, ok := options.BetaOverride(); ok {
		clientBeta = beta
	}
	if options.CheckFinalBeta != nil && clientBeta != "" {
		if blockErr := options.CheckFinalBeta(ctx, clientBeta); blockErr != nil {
			return nil, nil, blockErr
		}
	}
	if len(filterSet) > 0 && clientBeta != "" {
		clientBeta = StripBetaTokensWithSet(clientBeta, filterSet)
	}
	if sanitized, changed := SanitizeAnthropicBodyForBetaTokens(body, clientBeta); changed {
		body = sanitized
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}

	for key, values := range clientHeaders {
		lowerKey := strings.ToLower(strings.TrimSpace(key))
		if !AllowedHeaders[lowerKey] {
			continue
		}
		wireKey := ResolveWireCasing(key)
		for _, v := range values {
			AddHeaderRaw(req.Header, wireKey, v)
		}
	}
	// Allowed-header forwarding can retain client betas that policy removed.
	// Replace their case forms with the selected value used to sanitize this
	// request's body.
	DeleteHeaderAllForms(req.Header, "anthropic-beta")
	if clientBeta != "" {
		SetHeaderRaw(req.Header, "anthropic-beta", clientBeta)
	}

	// Allowed client headers are copied before credential selection. Remove
	// credential and cookie entries so the prepared request uses the selected
	// provider token before final overrides.
	req.Header.Del("authorization")
	req.Header.Del("x-api-key")
	req.Header.Del("x-goog-api-key")
	req.Header.Del("cookie")
	SetAPIKeyAuthHeader(req.Header, options.APIKeyBearer, token)

	if GetHeaderRaw(req.Header, "content-type") == "" {
		SetHeaderRaw(req.Header, "content-type", "application/json")
	}
	if GetHeaderRaw(req.Header, "anthropic-version") == "" {
		SetHeaderRaw(req.Header, "anthropic-version", "2023-06-01")
	}

	// Provider overrides run after forwarded values, policy-selected beta,
	// credentials, and defaults. Re-apply group beta drop rules afterward so a
	// provider anthropic-beta override cannot restore filtered tokens.
	options.ApplyOverrides(req.Header)
	if len(filterSet) > 0 {
		if stripped := StripBetaTokensWithSet(GetHeaderRaw(req.Header, "anthropic-beta"), filterSet); stripped != "" {
			DeleteHeaderAllForms(req.Header, "anthropic-beta")
			SetHeaderRaw(req.Header, "anthropic-beta", stripped)
		} else {
			DeleteHeaderAllForms(req.Header, "anthropic-beta")
		}
	}

	return req, body, nil
}
