package deepseek

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// tools.go validates, executes, and classifies DeepSeek standalone Search and
// Fetch API exchanges. DeepSeek exposes both endpoints as raw JSON POST calls
// authenticated with the same Bearer API key as model inference, while billing
// only HTTP 200 responses that yield actual content (non-empty search results
// or extracted webpage Markdown). Failed requests, empty result lists, and
// target-site 403/404 rejections incur no upstream charge.
//
// ToolExecutor buffers each bounded response before delivery so non-2xx
// statuses return a structured HTTPError for gateway failover policy without
// committing client output. Rate-limit responses (HTTP 429) can stem from
// Search/Fetch QPS limits or per-domain Fetch limits that are independent of
// model concurrency, so ClassifyToolHTTPError flags them to skip global model
// cooldowns during failover.

const (
	// ToolSearch selects DeepSeek's standalone web search endpoint.
	ToolSearch ToolKind = "search"
	// ToolFetch selects DeepSeek's standalone webpage Markdown fetch endpoint.
	ToolFetch ToolKind = "fetch"

	// ToolEndpointSearch and ToolEndpointFetch are canonical upstream paths
	// appended to DeepSeek's validated root URL.
	ToolEndpointSearch = "/v1/tools/search" // standalone Search API path
	ToolEndpointFetch  = "/v1/tools/fetch"  // standalone Fetch API path

	// ToolModelSearch and ToolModelFetch are synthetic logical model names
	// recorded in usage logs for standalone Search and Fetch requests.
	ToolModelSearch = "deepseek-search" // Search usage-log model label
	ToolModelFetch  = "deepseek-fetch"  // Fetch usage-log model label

	defaultToolReadLimit = 16 << 20 // 16 MiB default buffered response cap
)

// ToolKind identifies which DeepSeek standalone tool operation is executing.
type ToolKind string

// ToolErrorDecision describes gateway failover and health policy for one
// non-2xx DeepSeek tool or Alpha Search HTTP status.
type ToolErrorDecision struct {
	// Failover permits retrying another provider when client output has not
	// started. Client validation and target-site errors keep this false.
	Failover bool
	// BalanceCooldown signals HTTP 402 insufficient balance so the gateway can
	// apply DeepSeek's temporary balance cooldown before switching providers.
	BalanceCooldown bool
	// RecordHealth marks provider-side faults (such as 401 or 5xx) that should
	// update provider health state; client/target errors and tool-only 429s
	// keep this false.
	RecordHealth bool
	// SkipModelCooldown prevents Search/Fetch QPS or per-domain 429 limits from
	// cooling down healthy DeepSeek model-inference traffic on the same key.
	SkipModelCooldown bool
}

// HTTPError carries a buffered non-2xx DeepSeek upstream response for gateway
// error policy, health handling, and failover classification.
type HTTPError struct {
	Status int         // received upstream HTTP status code
	Header http.Header // cloned upstream response headers
	Body   []byte      // bounded upstream error response body
}

// ToolTarget supplies the resolved endpoint, credentials, and transport
// callbacks for one buffered DeepSeek Search, Fetch, or Alpha Search exchange.
type ToolTarget struct {
	ProviderID int64  // selected upstream provider identifier
	URL        string // validated full upstream request URL
	Token      string `json:"-"` // DeepSeek API key credential
	// ReadLimit bounds buffered upstream response bytes. Nonpositive values use
	// defaultToolReadLimit (16 MiB) with one extra byte read to detect overflow.
	ReadLimit int64
	// Enter optionally registers the exchange with application shutdown tracking.
	// A returned release callback is deferred until body cleanup finishes.
	Enter func() (func(), error)
	// ApplyHeaders optionally merges provider header overrides after Bearer and
	// JSON content headers are populated.
	ApplyHeaders func(http.Header)
	// Do executes the prepared HTTP request and returns an open response body
	// that Execute closes on exit.
	Do func(*http.Request) (*http.Response, error)
	// WriteHeaders copies filtered upstream headers into the client response map
	// before Execute ensures a JSON Content-Type header.
	WriteHeaders func(http.Header, http.Header)
}

// ToolResult combines common attempt telemetry with billable DeepSeek Search
// and Fetch call counts observed from a completed HTTP 200 exchange.
type ToolResult struct {
	upstream.AttemptResult
	// SearchCount and FetchCount hold verified billable call counts produced by
	// this exchange. Both stay zero when an HTTP 200 response carries empty
	// search results or no extractable page content.
	SearchCount int // billable DeepSeek Search operations
	FetchCount  int // billable DeepSeek Fetch operations
}

// ToolExecutor executes one buffered DeepSeek standalone Search or Fetch request.
type ToolExecutor struct{}

// ProtocolID returns the persisted gateway protocol identifier matching kind.
func (k ToolKind) ProtocolID() protocol.ProtocolID {
	if k == ToolFetch {
		return protocol.ProtocolDeepSeekFetch
	}
	return protocol.ProtocolDeepSeekSearch
}

// EndpointPath returns the canonical upstream and inbound path for kind.
func (k ToolKind) EndpointPath() string {
	if k == ToolFetch {
		return ToolEndpointFetch
	}
	return ToolEndpointSearch
}

// LogicalModel returns the synthetic model name recorded in usage logs for kind.
func (k ToolKind) LogicalModel() string {
	if k == ToolFetch {
		return ToolModelFetch
	}
	return ToolModelSearch
}

// TargetID returns the provider identifier bound to this target.
func (t *ToolTarget) TargetID() int64 {
	if t == nil {
		return 0
	}
	return t.ProviderID
}

// String formats the provider identifier without exposing API credentials.
func (t *ToolTarget) String() string {
	return fmt.Sprintf("deepseek tool target provider=%d", t.TargetID())
}

// GoString returns String's redacted diagnostic representation.
func (t *ToolTarget) GoString() string { return t.String() }

// Error describes the buffered upstream HTTP failure by status code.
func (e *HTTPError) Error() string {
	return fmt.Sprintf("DeepSeek tool upstream returned HTTP %d", e.Status)
}

// ToolEndpointURL builds the Search or Fetch endpoint URL from a validated
// DeepSeek base URL, preserving any recognized API version suffix on relays.
func ToolEndpointURL(base string, kind ToolKind) string {
	return httpclient.BuildOpenAIEndpointURL(base, kind.EndpointPath())
}

// ValidateToolRequest validates a standalone Search or Fetch JSON payload and
// returns the primary text value (query or url) for content moderation. It
// rejects malformed JSON, duplicate object keys, non-object bodies, and missing
// or whitespace-only required fields while leaving optional fields untouched.
func ValidateToolRequest(kind ToolKind, body []byte) (string, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return "", errors.New("request body is required")
	}
	if err := wirejson.ValidateRequestObject(body); err != nil {
		return "", err
	}
	switch kind {
	case ToolSearch:
		field := gjson.GetBytes(body, "query")
		query := strings.TrimSpace(field.String())
		if !field.Exists() || field.Type != gjson.String || query == "" {
			return "", errors.New("query is required")
		}
		return query, nil
	case ToolFetch:
		field := gjson.GetBytes(body, "url")
		targetURL := strings.TrimSpace(field.String())
		if !field.Exists() || field.Type != gjson.String || targetURL == "" {
			return "", errors.New("url is required")
		}
		return targetURL, nil
	default:
		return "", fmt.Errorf("unsupported DeepSeek tool kind: %s", kind)
	}
}

// CountToolBillableOperations evaluates whether an HTTP 200 Search or Fetch
// response body is billable under DeepSeek's published rules. Search bills one
// call only when results is a non-empty JSON array; Fetch bills one call only
// when content is a non-empty string. Invalid JSON or empty results return zero.
func CountToolBillableOperations(kind ToolKind, respBody []byte) (searchCalls, fetchCalls int) {
	if len(respBody) == 0 || !gjson.ValidBytes(respBody) {
		return 0, 0
	}
	switch kind {
	case ToolSearch:
		results := gjson.GetBytes(respBody, "results")
		if results.IsArray() && len(results.Array()) > 0 {
			return 1, 0
		}
		return 0, 0
	case ToolFetch:
		content := gjson.GetBytes(respBody, "content")
		if content.Type == gjson.String && strings.TrimSpace(content.String()) != "" {
			return 0, 1
		}
		return 0, 0
	default:
		return 0, 0
	}
}

// ClassifyToolHTTPError maps a non-2xx DeepSeek Search, Fetch, or Alpha Search
// status code to gateway failover and provider-health actions. Client validation
// and target-site Fetch errors (400, 403, 404, 413) are terminal and never
// penalize the provider; 402 triggers balance cooldown; 429 fails over without
// triggering global model cooldowns because tool QPS limits are separate.
func ClassifyToolHTTPError(status int) ToolErrorDecision {
	switch {
	case status == http.StatusBadRequest,
		status == http.StatusForbidden,
		status == http.StatusNotFound,
		status == http.StatusRequestEntityTooLarge:
		return ToolErrorDecision{}
	case status == http.StatusPaymentRequired:
		return ToolErrorDecision{Failover: true, BalanceCooldown: true, RecordHealth: true}
	case status == http.StatusUnauthorized:
		return ToolErrorDecision{Failover: true, RecordHealth: true}
	case status == http.StatusTooManyRequests:
		return ToolErrorDecision{Failover: true, SkipModelCooldown: true}
	case status == http.StatusRequestTimeout || status >= http.StatusInternalServerError:
		return ToolErrorDecision{Failover: true, RecordHealth: true}
	default:
		return ToolErrorDecision{}
	}
}

// Execute sends one prepared DeepSeek standalone Search or Fetch request,
// buffers the bounded response, classifies non-2xx statuses as HTTPError, and
// writes successful JSON output to sink. It requires a configured ToolTarget
// with a non-nil Do callback and matching Search or Fetch protocol.
//
// Billable counts are computed from the HTTP 200 payload before downstream
// delivery so an empty search array still commits HTTP 200 with zero charge
// while a mid-write client disconnect retains the billable count for recording.
// Response bodies and optional Enter releases are closed on every exit path.
func (ToolExecutor) Execute(ctx context.Context, kind ToolKind, target *ToolTarget, reqBody []byte, sink upstream.OutputSink) (result ToolResult, failure error) {
	defer func() { result.Finish(ctx, failure) }()
	if target == nil || target.Do == nil || strings.TrimSpace(target.URL) == "" {
		return result, errors.New("DeepSeek tool target is not configured")
	}
	if kind != ToolSearch && kind != ToolFetch {
		return result, fmt.Errorf("unsupported DeepSeek tool kind: %s", kind)
	}
	return executeBufferedToolRequest(ctx, target, reqBody, sink, kind.LogicalModel(), func(respBody []byte) (int, int) {
		return CountToolBillableOperations(kind, respBody)
	})
}

// executeBufferedToolRequest performs the shared buffered POST exchange used by
// standalone Search, Fetch, and DeepSeek Alpha Search. The countFn callback
// inspects an HTTP 200 body to return billable Search and Fetch counts before
// downstream delivery commits the response.
func executeBufferedToolRequest(
	ctx context.Context,
	target *ToolTarget,
	reqBody []byte,
	sink upstream.OutputSink,
	logicalModel string,
	countFn func(respBody []byte) (int, int),
) (result ToolResult, failure error) {
	if target.Enter != nil {
		done, enterErr := target.Enter()
		if enterErr != nil {
			return result, enterErr
		}
		// Retain shutdown tracking until response reading and client delivery complete.
		defer done()
	}
	started := time.Now()
	defer func() {
		result.Duration = time.Since(started)
		result.Cancelled = errors.Is(failure, context.Canceled) || errors.Is(failure, context.DeadlineExceeded)
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL, bytes.NewReader(reqBody))
	if err != nil {
		return result, err
	}
	req.Header.Set("Authorization", "Bearer "+target.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if target.ApplyHeaders != nil {
		target.ApplyHeaders(req.Header)
	}

	response, err := target.Do(req)
	if err != nil {
		result.FailureClass = "transport"
		return result, err
	}
	result.CaptureRequestAttempt(response)
	// Always close the transport response body so connections return to the pool.
	defer func() { _ = response.Body.Close() }()

	limit := target.ReadLimit
	if limit <= 0 {
		limit = defaultToolReadLimit
	}
	// Read one extra byte beyond limit to distinguish exact-size payloads from
	// oversized responses before committing client output.
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return result, err
	}
	if int64(len(body)) > limit {
		return result, errors.New("DeepSeek tool response exceeds size limit")
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		result.FailureClass = "upstream"
		return result, &HTTPError{
			Status: response.StatusCode,
			Header: response.Header.Clone(),
			Body:   body,
		}
	}

	searchCalls, fetchCalls := countFn(body)
	result.Served = true
	result.SearchCount = searchCalls
	result.FetchCount = fetchCalls
	result.Model = logicalModel
	result.UpstreamModel = logicalModel
	result.RequestID = strings.TrimSpace(response.Header.Get("x-request-id"))
	if result.RequestID == "" {
		result.RequestID = strings.TrimSpace(response.Header.Get("request-id"))
	}
	result.UpstreamHeaders = response.Header.Clone()

	if sink == nil {
		result.MediaBody = body
		return result, nil
	}
	header := make(http.Header)
	if target.WriteHeaders != nil {
		target.WriteHeaders(header, response.Header)
	}
	contentType := response.Header.Get("Content-Type")
	if contentType == "" {
		contentType = "application/json"
	}
	header.Set("Content-Type", contentType)
	// Mark retry committed before writing headers so a partial client write
	// cannot replay the already-billed upstream tool call on another provider.
	result.RetryCommitted = true
	if err = sink.Begin(upstream.OutputHead{Status: response.StatusCode, Header: header}); err == nil {
		result.HTTPCommitted = true
		err = sink.Emit(upstream.OutputEvent{Data: body, Semantic: true, CommitForRetry: true, Terminal: true})
	}
	result.ClientDisconnect = err != nil
	return result, err
}
