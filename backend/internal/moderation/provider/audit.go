package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// audit.go executes external moderation requests through the selected proxy
// and decodes bounded successful responses.
// Moderation HTTP exchanges return response status separately from transport
// and decoding failures. Proxy resolution precedes the request, both direct and
// proxied traffic share httpclient.GetClient pooling, failed responses contribute
// a bounded diagnostic prefix, and successful bodies are capped before decoding.

// maxModerationAuditResponseBytes caps accepted 2xx moderation response bodies
// so an oversized upstream payload cannot exhaust server memory during decode.
const maxModerationAuditResponseBytes = 4 * 1024 * 1024 // 4 MiB

// AuditClient posts JSON input to a moderation endpoint through direct or
// selected proxy transport.
type AuditClient struct {
	client *http.Client // shared instrumented direct HTTP client
}

// NewAuditClient constructs the request executor backed by httpclient.GetClient
// for direct traffic, falling back to an instrumented default transport only if
// shared client construction fails. Callers supply the request context that
// bounds each exchange.
func NewAuditClient() *AuditClient {
	client, err := httpclient.GetClient(httpclient.Options{})
	if err != nil {
		return &AuditClient{client: timing.InstrumentClient(nil)}
	}
	return &AuditClient{client: client}
}

// Execute posts raw JSON using key as a bearer credential and calls the
// required proxy resolver before choosing a client. An empty proxy URL uses the
// shared direct httpclient.GetClient pool; resolver or client-construction
// errors stop the request without falling back to direct egress.
//
// The response body is closed on every received reply. Non-2xx replies return
// status and at most 512 body bytes even if reading fails; 2xx replies read at
// most maxModerationAuditResponseBytes and decode into output.
func (s *AuditClient) Execute(ctx context.Context, endpoint, key string, raw []byte, proxy func() (string, error), output any) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	proxyURL, err := proxy()
	if err != nil {
		return 0, nil, err
	}
	var client *http.Client
	if s != nil {
		client = s.client
	}
	if proxyURL != "" || client == nil {
		client, err = httpclient.GetClient(httpclient.Options{ProxyURL: proxyURL})
		if err != nil {
			return 0, nil, fmt.Errorf("build moderation proxy client: %w", err)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	// Release the received response body after either diagnostic capture or JSON
	// decoding; closure errors do not replace the exchange or decode result.
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Capture a small diagnostic prefix for HTTP failures; partial bytes survive
		// a read error, and core failure records later select generic public messages.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return resp.StatusCode, body, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModerationAuditResponseBytes+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(body) > maxModerationAuditResponseBytes {
		return resp.StatusCode, nil, fmt.Errorf("moderation api response exceeds %d bytes", maxModerationAuditResponseBytes)
	}
	if err := json.Unmarshal(body, output); err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, nil, nil
}
