package deepseek

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// tools.go validates, executes, and classifies DeepSeek standalone Search,
// Fetch, OCR, TTS, and ASR API exchanges. DeepSeek authenticates all five
// model-less tool endpoints with the same Bearer API key as model inference
// while applying distinct wire formats and billing quantities: Search and Fetch
// exchange JSON and charge non-empty results, OCR and ASR accept multipart file
// uploads and report page_count or duration_ms in JSON, and TTS accepts JSON
// text and returns raw audio bytes with no usage envelope.
//
// PrepareToolRequest validates JSON or multipart framing before moderation and
// provider scheduling, capturing submitted TTS rune counts while preserving the
// caller's original multipart boundary bytes. ToolExecutor buffers bounded
// upstream responses and verifies HTTP 200 payloads before committing client
// output or charging usage, while ClassifyToolHTTPErrorForKind separates
// client, media, and Fetch target-site errors from failover-eligible faults.

const (
	// ToolSearch, ToolFetch, ToolOCR, ToolTTS, and ToolASR identify which
	// DeepSeek standalone tool operation is executing.
	ToolSearch ToolKind = "search" // standalone web search tool
	ToolFetch  ToolKind = "fetch"  // standalone webpage Markdown fetch tool
	ToolOCR    ToolKind = "ocr"    // standalone document and image OCR tool
	ToolTTS    ToolKind = "tts"    // standalone text-to-speech synthesis tool
	ToolASR    ToolKind = "asr"    // standalone speech recognition tool

	// ToolEndpointSearch through ToolEndpointASR are canonical upstream paths
	// appended to DeepSeek's validated root URL.
	ToolEndpointSearch = "/v1/tools/search" // standalone Search API path
	ToolEndpointFetch  = "/v1/tools/fetch"  // standalone Fetch API path
	ToolEndpointOCR    = "/v1/tools/ocr"    // standalone OCR API path
	ToolEndpointTTS    = "/v1/tools/tts"    // standalone TTS API path
	ToolEndpointASR    = "/v1/tools/asr"    // standalone ASR API path

	// ToolModelSearch through ToolModelASR are synthetic logical model names
	// recorded in usage logs and Marketplace cards for standalone tool calls.
	ToolModelSearch = "deepseek-search" // Search usage-log model label
	ToolModelFetch  = "deepseek-fetch"  // Fetch usage-log model label
	ToolModelOCR    = "deepseek-ocr"    // OCR usage-log model label
	ToolModelTTS    = "deepseek-tts"    // TTS usage-log model label
	ToolModelASR    = "deepseek-asr"    // ASR usage-log model label

	// defaultToolReadLimit, millisecondsPerHour, MaxToolOCRPages, and
	// MaxToolASRDurationMS bound buffered responses and billable unit parsing so
	// malformed upstream numbers cannot overflow int64 or PostgreSQL NUMERIC(20,10).
	defaultToolReadLimit = 16 << 20      // 16 MiB default buffered response cap
	millisecondsPerHour  = 3_600_000.0   // milliseconds in one billed audio hour
	MaxToolOCRPages      = 100_000       // upper bound on billable OCR pages per call
	MaxToolASRDurationMS = 360_000_000.0 // upper bound on billable ASR duration (100 hours)
)

// ToolKind identifies which DeepSeek standalone tool operation is executing.
type ToolKind string

// RequestValidationError reports a deterministic client request-field or
// content-type error safe to return verbatim in HTTP 400 responses.
type RequestValidationError struct {
	Message string // client-safe validation failure message
}

// PreparedToolRequest carries a validated DeepSeek tool payload alongside its
// outbound content negotiation headers, optional moderation text, and precounted
// TTS input runes.
type PreparedToolRequest struct {
	Body              []byte // validated raw JSON or multipart request bytes
	ContentType       string // outbound Content-Type header preserving boundary parameters
	Accept            string // outbound Accept header matching JSON or binary audio output
	ModerationText    string // extracted query, URL, or TTS text for moderation; empty for uploads
	RequestedTTSChars int    // Unicode rune count of submitted TTS text
}

// ToolErrorDecision describes gateway failover and health policy for one
// non-2xx DeepSeek tool or Alpha Search HTTP status.
type ToolErrorDecision struct {
	// Failover permits retrying another provider when client output has not
	// started. Client validation, media format, and target-site errors keep this false.
	Failover bool
	// BalanceCooldown signals HTTP 402 insufficient balance so the gateway can
	// apply DeepSeek's temporary balance cooldown before switching providers.
	BalanceCooldown bool
	// RecordHealth marks provider-side faults (such as 401 or 5xx) that should
	// update provider health state; client/target errors and tool-only 429s
	// keep this false.
	RecordHealth bool
	// SkipModelCooldown prevents tool QPS or per-domain 429 limits from cooling
	// down healthy DeepSeek model-inference traffic on the same key.
	SkipModelCooldown bool
}

// HTTPError carries a buffered non-2xx DeepSeek upstream response for gateway
// error policy, health handling, and failover classification.
type HTTPError struct {
	Status int         // received upstream HTTP status code
	Header http.Header // cloned upstream response headers
	Body   []byte      // bounded upstream error response body
}

// ToolTarget supplies the resolved endpoint, credentials, content headers, and
// transport callbacks for one buffered DeepSeek standalone tool or Alpha Search exchange.
type ToolTarget struct {
	ProviderID int64  // selected upstream provider identifier
	URL        string // validated full upstream request URL
	Token      string `json:"-"` // DeepSeek API key credential
	// ContentType overrides the outbound Content-Type header when non-empty;
	// empty values default to application/json for JSON tool requests.
	ContentType string
	// Accept overrides the outbound Accept header when non-empty; empty values
	// default to */* for ToolTTS and application/json for JSON tools.
	Accept string
	// RequestedTTSChars supplies the precounted input rune quantity for ToolTTS
	// so Execute bills only HTTP 200 responses that return non-empty audio bytes.
	RequestedTTSChars int
	// ReadLimit bounds buffered upstream response bytes. Nonpositive values use
	// defaultToolReadLimit (16 MiB) with one extra byte read to detect overflow.
	ReadLimit int64
	// Enter optionally registers the exchange with application shutdown tracking.
	// A returned release callback is deferred until body cleanup finishes.
	Enter func() (func(), error)
	// ApplyHeaders optionally merges provider header overrides after Bearer and
	// content negotiation headers are populated.
	ApplyHeaders func(http.Header)
	// Do executes the prepared HTTP request and returns an open response body
	// that Execute closes on exit.
	Do func(*http.Request) (*http.Response, error)
	// WriteHeaders copies filtered upstream headers into the client response map
	// before Execute ensures a fallback Content-Type header.
	WriteHeaders func(http.Header, http.Header)
}

// ToolResult combines common attempt telemetry with billable DeepSeek tool
// quantities observed from a completed HTTP 200 exchange.
type ToolResult struct {
	upstream.AttemptResult
	// SearchCount, FetchCount, OCRPages, TTSChars, and ASRHours hold verified
	// billable quantities produced by an HTTP 200 exchange; failed or empty
	// responses leave the corresponding fields at zero.
	SearchCount int     // billable DeepSeek Search operations
	FetchCount  int     // billable DeepSeek Fetch operations
	OCRPages    int     // billable DeepSeek OCR pages from page_count
	TTSChars    int     // billable DeepSeek TTS input runes when audio is returned
	ASRHours    float64 // billable DeepSeek ASR audio hours from duration_ms
}

// ToolExecutor executes one buffered DeepSeek standalone tool request.
type ToolExecutor struct{}

// IsKnown reports whether k names one of the five supported DeepSeek tools.
func (k ToolKind) IsKnown() bool {
	switch k {
	case ToolSearch, ToolFetch, ToolOCR, ToolTTS, ToolASR:
		return true
	default:
		return false
	}
}

// ProtocolID returns the persisted gateway protocol identifier matching k.
func (k ToolKind) ProtocolID() protocol.ProtocolID {
	switch k {
	case ToolFetch:
		return protocol.ProtocolDeepSeekFetch
	case ToolOCR:
		return protocol.ProtocolDeepSeekOCR
	case ToolTTS:
		return protocol.ProtocolDeepSeekTTS
	case ToolASR:
		return protocol.ProtocolDeepSeekASR
	default:
		return protocol.ProtocolDeepSeekSearch
	}
}

// EndpointPath returns the canonical upstream and inbound path for k.
func (k ToolKind) EndpointPath() string {
	switch k {
	case ToolFetch:
		return ToolEndpointFetch
	case ToolOCR:
		return ToolEndpointOCR
	case ToolTTS:
		return ToolEndpointTTS
	case ToolASR:
		return ToolEndpointASR
	default:
		return ToolEndpointSearch
	}
}

// LogicalModel returns the synthetic model name recorded in usage logs for k.
func (k ToolKind) LogicalModel() string {
	switch k {
	case ToolFetch:
		return ToolModelFetch
	case ToolOCR:
		return ToolModelOCR
	case ToolTTS:
		return ToolModelTTS
	case ToolASR:
		return ToolModelASR
	default:
		return ToolModelSearch
	}
}

// Error returns the client-safe validation failure text.
func (e *RequestValidationError) Error() string {
	return e.Message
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

// ToolEndpointURL builds the standalone tool endpoint URL from a validated
// DeepSeek base URL, preserving any recognized API version suffix on relays.
func ToolEndpointURL(base string, kind ToolKind) string {
	return httpclient.BuildOpenAIEndpointURL(base, kind.EndpointPath())
}

// PrepareToolRequest validates a standalone DeepSeek tool payload according to
// kind's wire format and extracts moderation text and TTS rune counts. JSON
// tools reject malformed or duplicate-key objects and blank required fields;
// multipart OCR and ASR tools verify a valid multipart boundary with a non-empty
// file part while retaining the original body slice for upstream forwarding.
func PrepareToolRequest(kind ToolKind, contentType string, body []byte) (PreparedToolRequest, error) {
	switch kind {
	case ToolSearch, ToolFetch, ToolTTS:
		if len(bytes.TrimSpace(body)) == 0 {
			return PreparedToolRequest{}, &RequestValidationError{Message: "request body is required"}
		}
		if err := wirejson.ValidateRequestObject(body); err != nil {
			return PreparedToolRequest{}, err
		}
		switch kind {
		case ToolSearch:
			field := gjson.GetBytes(body, "query")
			query := strings.TrimSpace(field.String())
			if !field.Exists() || field.Type != gjson.String || query == "" {
				return PreparedToolRequest{}, &RequestValidationError{Message: "query is required"}
			}
			return PreparedToolRequest{
				Body:           body,
				ContentType:    "application/json",
				Accept:         "application/json",
				ModerationText: query,
			}, nil
		case ToolFetch:
			field := gjson.GetBytes(body, "url")
			targetURL := strings.TrimSpace(field.String())
			if !field.Exists() || field.Type != gjson.String || targetURL == "" {
				return PreparedToolRequest{}, &RequestValidationError{Message: "url is required"}
			}
			return PreparedToolRequest{
				Body:           body,
				ContentType:    "application/json",
				Accept:         "application/json",
				ModerationText: targetURL,
			}, nil
		default:
			field := gjson.GetBytes(body, "text")
			rawText := field.String()
			if !field.Exists() || field.Type != gjson.String || strings.TrimSpace(rawText) == "" {
				return PreparedToolRequest{}, &RequestValidationError{Message: "text is required"}
			}
			return PreparedToolRequest{
				Body:              body,
				ContentType:       "application/json",
				Accept:            "*/*",
				ModerationText:    rawText,
				RequestedTTSChars: utf8.RuneCountInString(rawText),
			}, nil
		}
	case ToolOCR, ToolASR:
		return prepareMultipartToolRequest(kind, contentType, body)
	default:
		return PreparedToolRequest{}, fmt.Errorf("unsupported DeepSeek tool kind: %s", kind)
	}
}

// prepareMultipartToolRequest checks that contentType declares multipart/form-data
// with a boundary and that body contains a well-formed multipart stream. At least
// one non-empty file part is required, and any supplied OCR purpose field must
// contain non-whitespace text.
func prepareMultipartToolRequest(kind ToolKind, contentType string, body []byte) (PreparedToolRequest, error) {
	if len(body) == 0 {
		return PreparedToolRequest{}, &RequestValidationError{Message: "request body is required"}
	}
	mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(contentType))
	boundary := strings.TrimSpace(params["boundary"])
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || boundary == "" {
		return PreparedToolRequest{}, &RequestValidationError{Message: "multipart/form-data with boundary is required"}
	}
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	hasFile := false
	for {
		part, partErr := reader.NextPart()
		if errors.Is(partErr, io.EOF) {
			break
		}
		if partErr != nil {
			return PreparedToolRequest{}, partErr
		}
		if err := inspectMultipartToolPart(kind, part, &hasFile); err != nil {
			_ = part.Close()
			return PreparedToolRequest{}, err
		}
		_ = part.Close()
	}
	if !hasFile {
		return PreparedToolRequest{}, &RequestValidationError{Message: "file is required"}
	}
	return PreparedToolRequest{
		Body:        body,
		ContentType: contentType,
		Accept:      "application/json",
	}, nil
}

// inspectMultipartToolPart validates one multipart section for OCR or ASR and
// sets hasFile when a non-empty file part is observed. Remaining part bytes are
// drained so truncated multipart boundaries fail before upstream dispatch.
func inspectMultipartToolPart(kind ToolKind, part *multipart.Part, hasFile *bool) error {
	switch part.FormName() {
	case "file":
		var firstByte [1]byte
		n, err := part.Read(firstByte[:])
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n > 0 {
			*hasFile = true
		}
		_, err = io.Copy(io.Discard, part)
		return err
	case "purpose":
		if kind == ToolOCR {
			// Sample the leading 1 KiB to verify non-blank OCR purpose text without buffering large fields.
			purposeBytes, err := io.ReadAll(io.LimitReader(part, 1024))
			if err != nil {
				return err
			}
			if _, err := io.Copy(io.Discard, part); err != nil {
				return err
			}
			if strings.TrimSpace(string(purposeBytes)) == "" {
				return &RequestValidationError{Message: "purpose must not be empty"}
			}
			return nil
		}
	}
	_, err := io.Copy(io.Discard, part)
	return err
}

// ValidateToolRequest validates a standalone JSON tool payload (Search, Fetch,
// or TTS) and returns its extracted moderation text. Callers handling multipart
// OCR or ASR uploads use PrepareToolRequest with the inbound Content-Type header.
func ValidateToolRequest(kind ToolKind, body []byte) (string, error) {
	prepared, err := PrepareToolRequest(kind, "application/json", body)
	if err != nil {
		return "", err
	}
	return prepared.ModerationText, nil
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

// VerifyToolResponse checks that an HTTP 200 standalone DeepSeek tool payload
// has a well-formed non-error envelope matching kind's wire contract. Broken
// relays returning HTML pages, JSON error envelopes, empty audio, or out-of-range
// OCR/ASR quantities fail verification before client output or billing runs.
func VerifyToolResponse(kind ToolKind, contentType string, respBody []byte) error {
	if kind == ToolTTS {
		if len(respBody) == 0 {
			return errors.New("DeepSeek TTS returned empty audio payload")
		}
		if IsNonAudioTTSPayload(contentType, respBody) {
			return errors.New("DeepSeek TTS returned non-audio payload")
		}
		return nil
	}
	trimmed := bytes.TrimSpace(respBody)
	if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) {
		return fmt.Errorf("DeepSeek %s returned invalid JSON", kind)
	}
	doc := gjson.ParseBytes(trimmed)
	if !doc.IsObject() {
		return fmt.Errorf("DeepSeek %s response must be a JSON object", kind)
	}
	if hasJSONErrorField(doc) {
		return fmt.Errorf("DeepSeek %s response contains an error payload", kind)
	}
	switch kind {
	case ToolSearch:
		results := doc.Get("results")
		if !results.Exists() || !results.IsArray() {
			return errors.New("DeepSeek search response is missing results array")
		}
	case ToolFetch:
		// Fetch returns a JSON object whose content may legitimately be empty.
	case ToolOCR:
		if _, ok := ParsePositiveToolInt(doc.Get("page_count"), MaxToolOCRPages); !ok {
			return errors.New("DeepSeek OCR response has invalid page_count")
		}
	case ToolASR:
		if _, ok := ParseNonNegativeToolFloat(doc.Get("duration_ms"), MaxToolASRDurationMS); !ok {
			return errors.New("DeepSeek ASR response has invalid duration_ms")
		}
	default:
		return fmt.Errorf("unsupported DeepSeek tool kind: %s", kind)
	}
	return nil
}

// hasJSONErrorField reports whether a parsed JSON object carries a non-null
// error object or non-blank error message string.
func hasJSONErrorField(doc gjson.Result) bool {
	errField := doc.Get("error")
	if errField.IsObject() {
		return true
	}
	return errField.Type == gjson.String && strings.TrimSpace(errField.String()) != ""
}

// IsNonAudioTTSPayload reports whether contentType or leading bytes indicate a
// JSON or HTML error document rather than synthesized binary audio. Callers may
// pass either a full response buffer or a leading byte prefix.
func IsNonAudioTTSPayload(contentType string, head []byte) bool {
	mediaType := strings.ToLower(strings.TrimSpace(contentType))
	if semi, _, found := strings.Cut(mediaType, ";"); found {
		mediaType = strings.TrimSpace(semi)
	}
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") || mediaType == "text/html" || mediaType == "text/plain" {
		return true
	}
	trimmed := bytes.TrimLeft(head, " \t\r\n")
	lower := bytes.ToLower(trimmed)
	if bytes.HasPrefix(lower, []byte("<!doctype html")) || bytes.HasPrefix(lower, []byte("<html")) {
		return true
	}
	if bytes.HasPrefix(trimmed, []byte("{")) {
		if mediaType == "" || bytes.Contains(lower, []byte(`"error"`)) {
			return true
		}
	}
	return false
}

// applyToolResponseMetrics extracts billable quantities from a verified HTTP 200
// DeepSeek standalone tool response. Search and Fetch inspect JSON results, OCR
// reads positive page_count while ignoring informational token usage, ASR
// converts positive duration_ms to hours, and TTS bills input runes.
func applyToolResponseMetrics(kind ToolKind, reqBody, respBody []byte, requestedTTSChars int, result *ToolResult) {
	switch kind {
	case ToolSearch, ToolFetch:
		result.SearchCount, result.FetchCount = CountToolBillableOperations(kind, respBody)
	case ToolOCR:
		if len(respBody) == 0 || !gjson.ValidBytes(respBody) {
			return
		}
		pageField := gjson.GetBytes(respBody, "page_count")
		if pages, ok := ParsePositiveToolInt(pageField, MaxToolOCRPages); ok {
			result.OCRPages = pages
		}
	case ToolTTS:
		if len(respBody) == 0 {
			return
		}
		chars := requestedTTSChars
		if chars <= 0 && len(reqBody) > 0 && gjson.ValidBytes(reqBody) {
			textField := gjson.GetBytes(reqBody, "text")
			if textField.Type == gjson.String && strings.TrimSpace(textField.String()) != "" {
				chars = utf8.RuneCountInString(textField.String())
			}
		}
		if chars > 0 {
			result.TTSChars = chars
		}
	case ToolASR:
		if len(respBody) == 0 || !gjson.ValidBytes(respBody) {
			return
		}
		durationField := gjson.GetBytes(respBody, "duration_ms")
		if durationMS, ok := ParseNonNegativeToolFloat(durationField, MaxToolASRDurationMS); ok && durationMS > 0 {
			// Convert reported ASR audio milliseconds into fractional billed hours.
			result.ASRHours = durationMS / millisecondsPerHour
		}
	}
}

// ParsePositiveToolInt extracts a positive whole integer in [1, maxVal] from a
// JSON number or numeric string field. Nonpositive bounds, fractional values,
// nonfinite numbers, or out-of-range inputs return zero and false.
func ParsePositiveToolInt(field gjson.Result, maxVal int) (int, bool) {
	if maxVal <= 0 {
		return 0, false
	}
	switch field.Type {
	case gjson.Number:
		val := field.Float()
		if math.IsNaN(val) || math.IsInf(val, 0) || val < 1 || val > float64(maxVal) || math.Trunc(val) != val {
			return 0, false
		}
		return int(val), true
	case gjson.String:
		parsed, err := strconv.Atoi(strings.TrimSpace(field.String()))
		if err != nil || parsed < 1 || parsed > maxVal {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// ParseNonNegativeToolFloat extracts a finite floating-point number in
// [0, maxVal] from a JSON number or numeric string field. Negative, nonfinite,
// or out-of-range values and invalid bounds return zero and false.
func ParseNonNegativeToolFloat(field gjson.Result, maxVal float64) (float64, bool) {
	if maxVal < 0 || math.IsNaN(maxVal) || math.IsInf(maxVal, 0) {
		return 0, false
	}
	switch field.Type {
	case gjson.Number:
		val := field.Float()
		if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > maxVal {
			return 0, false
		}
		return val, true
	case gjson.String:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(field.String()), 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 || parsed > maxVal {
			return 0, false
		}
		return parsed, true
	default:
		return 0, false
	}
}

// ClassifyToolHTTPError maps a non-200 DeepSeek Fetch or Alpha Search status
// code to gateway failover and provider-health actions. Target-site 403 and 404
// responses pass through without failover because open commands fetch external URLs.
func ClassifyToolHTTPError(status int) ToolErrorDecision {
	return ClassifyToolHTTPErrorForKind(ToolFetch, status)
}

// ClassifyToolHTTPErrorForKind maps a non-200 DeepSeek standalone tool status
// code to gateway failover and provider-health actions. Client validation and
// media format errors (400, 413, 415, 422) never fail over or penalize the
// provider; 403 and 404 pass through only on ToolFetch (target-website status),
// whereas on Search, OCR, TTS, and ASR they fail over across providers so a
// chat-only relay or restricted key yields to an official DeepSeek provider.
func ClassifyToolHTTPErrorForKind(kind ToolKind, status int) ToolErrorDecision {
	switch {
	case status == http.StatusBadRequest,
		status == http.StatusRequestEntityTooLarge,
		status == http.StatusUnsupportedMediaType,
		status == http.StatusUnprocessableEntity:
		return ToolErrorDecision{}
	case status == http.StatusForbidden:
		if kind == ToolFetch {
			return ToolErrorDecision{}
		}
		return ToolErrorDecision{Failover: true, RecordHealth: true}
	case status == http.StatusNotFound:
		if kind == ToolFetch {
			return ToolErrorDecision{}
		}
		return ToolErrorDecision{Failover: true, SkipModelCooldown: true}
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

// Execute sends one prepared DeepSeek standalone tool request, buffers and
// verifies the HTTP 200 payload, classifies non-200 or malformed upstream
// responses as HTTPError, and writes verified JSON or audio output to sink. It
// requires a configured ToolTarget with a non-nil Do callback and a supported ToolKind.
//
// Billable quantities are computed from the verified HTTP 200 payload before
// downstream delivery so empty search results commit with zero charge, malformed
// relay responses fail over without billing, and a mid-write client disconnect
// retains verified usage for completion recording.
func (ToolExecutor) Execute(ctx context.Context, kind ToolKind, target *ToolTarget, reqBody []byte, sink upstream.OutputSink) (result ToolResult, failure error) {
	defer func() { result.Finish(ctx, failure) }()
	if target == nil || target.Do == nil || strings.TrimSpace(target.URL) == "" {
		return result, errors.New("DeepSeek tool target is not configured")
	}
	if !kind.IsKnown() {
		return result, fmt.Errorf("unsupported DeepSeek tool kind: %s", kind)
	}
	defaultAccept := "application/json"
	defaultRespContentType := "application/json"
	if kind == ToolTTS {
		defaultAccept = "*/*"
		defaultRespContentType = "audio/wav"
	}
	return executeBufferedToolRequest(
		ctx,
		target,
		reqBody,
		sink,
		kind.LogicalModel(),
		defaultAccept,
		defaultRespContentType,
		func(respHeader http.Header, respBody []byte) error {
			return VerifyToolResponse(kind, respHeader.Get("Content-Type"), respBody)
		},
		func(respBody []byte, out *ToolResult) {
			applyToolResponseMetrics(kind, reqBody, respBody, target.RequestedTTSChars, out)
		},
	)
}

// executeBufferedToolRequest performs the shared buffered POST exchange used by
// standalone DeepSeek tools and Codex Alpha Search. The verify callback rejects
// malformed HTTP 200 envelopes as 502 HTTPError before applyMetrics computes
// billable quantities or downstream delivery commits the response.
func executeBufferedToolRequest(
	ctx context.Context,
	target *ToolTarget,
	reqBody []byte,
	sink upstream.OutputSink,
	logicalModel string,
	defaultAccept string,
	defaultRespContentType string,
	verify func(respHeader http.Header, respBody []byte) error,
	applyMetrics func(respBody []byte, result *ToolResult),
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
	reqContentType := strings.TrimSpace(target.ContentType)
	if reqContentType == "" {
		reqContentType = "application/json"
	}
	reqAccept := strings.TrimSpace(target.Accept)
	if reqAccept == "" {
		reqAccept = defaultAccept
	}
	req.Header.Set("Authorization", "Bearer "+target.Token)
	req.Header.Set("Content-Type", reqContentType)
	req.Header.Set("Accept", reqAccept)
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

	if response.StatusCode != http.StatusOK {
		result.FailureClass = "upstream"
		return result, &HTTPError{
			Status: response.StatusCode,
			Header: response.Header.Clone(),
			Body:   body,
		}
	}
	if verify != nil {
		if err := verify(response.Header, body); err != nil {
			result.FailureClass = "upstream"
			return result, &HTTPError{
				Status: http.StatusBadGateway,
				Header: response.Header.Clone(),
				Body:   body,
			}
		}
	}

	if applyMetrics != nil {
		applyMetrics(body, &result)
	}
	result.Served = true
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
		contentType = defaultRespContentType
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
