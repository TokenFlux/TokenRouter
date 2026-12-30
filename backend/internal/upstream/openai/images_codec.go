package openai

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images_codec.go builds Images requests through Responses and converts image
// results, usage, and failures back to Images shapes.
// A Codex Images request carries a text model at the Responses level and the
// requested image model inside image_generation. The builder supplies that
// split identity, an explicit tool choice, and instructions asking the model to
// use the trimmed image prompt verbatim. Uploaded images become data URLs
// before the request is sent.
//
// Image results may appear in completed-item events before a response terminal.
// Collection keeps those items as an alternative when terminal output is empty,
// combines lifecycle metadata, and reconciles dimensions. Error classification
// distinguishes upstream error evidence from missing-image inference based on
// model text. Tool usage replaces ordinary Responses usage only when its
// required token fields form a complete valid record, preventing partial tool
// metadata from replacing observed accounting.

// These values control the unavailable-tool cooldown key and default lifetime
// used by provider policy.
const (
	OpenAIImagesOAuthUnavailableDefaultCooldown = 30 * time.Minute
	OpenAIImagesOAuthUnavailableReason          = "openai_images_oauth_tool_unavailable"
)

// OpenAIImagesUpstreamError holds image failure evidence for client
// presentation and provider retry decisions.
type OpenAIImagesUpstreamError struct {
	ResultFailure *upstream.ImageFailure // local validation failure, excluded from provider retry policy
	// StatusCode is presented unchanged when positive; ClientStatusCode uses HTTP
	// 502 for a nonpositive value, while retry eligibility reads this stored value.
	StatusCode int
	// ErrorType supplies ClientErrorType when nonblank; a blank value selects
	// upstream_error even when the stored status belongs to another category.
	ErrorType string
	// Code identifies the upstream failure and supplies ClientMessage when Message
	// is blank; diagnostic Error formatting prefers it over ErrorType.
	Code string
	// Message holds presentation text sanitized by the provided constructors;
	// callers building errors directly own redaction before passing them to writers.
	Message           string
	Param             string // rejected upstream parameter path
	UpstreamRequestID string // upstream request identity

	// SynthesizedFromModelText marks a non-policy missing-image inference. The
	// gateway excludes marked image_generation_unavailable errors from capability
	// cooldown; text policy refusals leave it false.
	SynthesizedFromModelText bool
}

// OpenAIImagesSelfBuiltRequestContextKey identifies gateway-built image
// requests with controlled tool choice and declarations.
type OpenAIImagesSelfBuiltRequestContextKey struct{}

// Unwrap preserves the local typed error for non-HTTP image consumers.
func (e *OpenAIImagesUpstreamError) Unwrap() error {
	if e == nil || e.ResultFailure == nil {
		return nil
	}
	return e.ResultFailure
}

// Error formats the available code or error type together with the image
// failure message. A nil receiver returns an empty string; missing labels and
// message select a fixed image-error description.
func (e *OpenAIImagesUpstreamError) Error() string {
	if e == nil {
		return ""
	}
	code := strings.TrimSpace(e.Code)
	if code == "" {
		code = strings.TrimSpace(e.ErrorType)
	}
	message := strings.TrimSpace(e.Message)
	if code != "" && message != "" {
		return fmt.Sprintf("openai images upstream error: %s: %s", code, message)
	}
	if message != "" {
		return "openai images upstream error: " + message
	}
	if code != "" {
		return "openai images upstream error: " + code
	}
	return "openai images upstream error"
}

// ClientStatusCode returns a positive stored status or HTTP 502 for a nil
// receiver or nonpositive value. It accepts positive values as supplied, so
// constructors and callers determine whether that value is a valid HTTP error
// status.
func (e *OpenAIImagesUpstreamError) ClientStatusCode() int {
	if e == nil {
		return http.StatusBadGateway
	}
	if e.StatusCode > 0 {
		return e.StatusCode
	}
	return http.StatusBadGateway
}

// ClientErrorType returns the trimmed image error type, defaulting to
// upstream_error when the receiver or type is absent. The stored type is
// presented as supplied rather than inferred from status here.
func (e *OpenAIImagesUpstreamError) ClientErrorType() string {
	if e == nil {
		return "upstream_error"
	}
	if trimmed := strings.TrimSpace(e.ErrorType); trimmed != "" {
		return trimmed
	}
	return "upstream_error"
}

// ClientMessage selects a trimmed message, then a trimmed code, then the
// standard upstream-failure text. A nil receiver uses the standard text.
// Constructors own redaction before storing messages used for client
// presentation.
func (e *OpenAIImagesUpstreamError) ClientMessage() string {
	if e == nil {
		return "Upstream request failed"
	}
	if trimmed := strings.TrimSpace(e.Message); trimmed != "" {
		return trimmed
	}
	if trimmed := strings.TrimSpace(e.Code); trimmed != "" {
		return trimmed
	}
	return "Upstream request failed"
}

// IsOpenAIImagesRetryableUpstreamError reports whether a nonnil image error has
// status 500 or greater and originates from the provider.
func IsOpenAIImagesRetryableUpstreamError(err *OpenAIImagesUpstreamError) bool {
	return err != nil && err.ResultFailure == nil && err.StatusCode >= http.StatusInternalServerError
}

// OpenAIImagesSSEErrorStatus maps trimmed, lowercased SSE error type and code
// to an HTTP error status. Rate-limit evidence takes precedence over
// authentication, permission, missing-resource, and invalid-request evidence;
// unknown combinations use HTTP 502.
//
// The ordered checks matter when a type and code name different categories.
// Moderation, content-policy, and safety codes classify as HTTP 400 even when
// their type is not an invalid-request type. Message text is not examined by
// this mapping.
func OpenAIImagesSSEErrorStatus(errType, code string) int {
	errType = strings.ToLower(strings.TrimSpace(errType))
	code = strings.ToLower(strings.TrimSpace(code))

	switch {
	case isPayloadLimit(code, errType):
		return http.StatusRequestEntityTooLarge
	case strings.Contains(errType, "rate_limit"), strings.Contains(code, "rate_limit"):
		return http.StatusTooManyRequests
	case strings.Contains(errType, "authentication"), strings.Contains(code, "invalid_api_key"), code == "unauthorized":
		return http.StatusUnauthorized
	case strings.Contains(errType, "permission"), code == "forbidden":
		return http.StatusForbidden
	case strings.Contains(errType, "not_found"), strings.Contains(code, "not_found"):
		return http.StatusNotFound
	case strings.Contains(errType, "invalid_request"),
		errType == "image_generation_user_error",
		code == "moderation_blocked",
		strings.Contains(code, "content_policy"),
		strings.Contains(code, "policy_violation"),
		strings.Contains(code, "safety_violation"):
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

// OpenAIImagesUpstreamErrorResponseBody builds an OpenAI error envelope from
// client-facing type/message and optional code/parameter. Nil errors return
// nil. Fixed-path writes into a known JSON template are best effort, and
// message redaction belongs to the error constructor.
func OpenAIImagesUpstreamErrorResponseBody(err *OpenAIImagesUpstreamError) []byte {
	if err == nil {
		return nil
	}
	// Known JSON templates and fixed scalar paths use supported sjson writes;
	// these envelope builders discard patch errors instead of exposing them.
	body := []byte(`{"error":{"type":"","message":""}}`)
	body, _ = sjson.SetBytes(body, "error.type", err.ClientErrorType())
	body, _ = sjson.SetBytes(body, "error.message", err.ClientMessage())
	if code := strings.TrimSpace(err.Code); code != "" {
		body, _ = sjson.SetBytes(body, "error.code", code)
	}
	if param := strings.TrimSpace(err.Param); param != "" {
		body, _ = sjson.SetBytes(body, "error.param", param)
	}
	return body
}

// WithOpenAIImagesSelfBuiltRequest marks a context as carrying a gateway-built
// Images Responses request. Nil selects context.Background. The marker records
// request provenance for compatibility policy; the builder's controlled tool
// declaration remains part of the payload.
func WithOpenAIImagesSelfBuiltRequest(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, OpenAIImagesSelfBuiltRequestContextKey{}, true)
}

// IsOpenAIImagesSelfBuiltRequest reports whether a nonnil context contains the
// true gateway-built image marker.
func IsOpenAIImagesSelfBuiltRequest(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	selfBuilt, _ := ctx.Value(OpenAIImagesSelfBuiltRequestContextKey{}).(bool)
	return selfBuilt
}

// BuildOpenAIImagesResponsesRequest constructs a streaming Responses request
// from Images IR and the image-tool model. Nil input, a blank trimmed
// prompt or main model, empty upload data, and edits without an input image
// return errors.
//
// The Responses model is supplied by provider policy while the tool carries
// toolModel, keeping text execution separate from image selection. Gateway
// instructions request verbatim use of the trimmed prompt, and the request
// declares image_generation as its selected tool. Response readers still
// classify replies that produce text instead of an image.
// Optional numeric fields retain supplied zero values through their pointers; n
// is sent only for eligible multi-image models, honoring optional resolved
// media capabilities before falling back to ShouldPassOpenAIImagesN.
func BuildOpenAIImagesResponsesRequest(
	parsed *ir.Request,
	toolModel, mainModel string,
	media ...*modelcatalog.MediaCapabilities,
) ([]byte, []ir.Loss, error) {
	if parsed == nil || parsed.Image == nil {
		return nil, nil, fmt.Errorf("parsed images request is required")
	}
	var resolvedMedia *modelcatalog.MediaCapabilities
	if len(media) > 0 {
		resolvedMedia = media[0]
	}
	client := protocol.ProtocolImagesGenerations
	if parsed.Image.Operation != "generate" {
		client = protocol.ProtocolImagesEdits
	}
	// The encoder borrows the immutable uploads and options across attempts.
	req := *parsed
	req.Model = toolModel
	req.Stream = true
	body, _, losses, err := convert.EncodeImageRequest(&req, convert.Route{
		Client: client, Upstream: protocol.ProtocolOpenAIResponses,
		Dialect: ir.Dialect{Image: ir.ImageDialect{
			OAuth: true, MainModel: mainModel,
			PassN: ShouldPassOpenAIImagesNForMedia(toolModel, parsed.Image.N, resolvedMedia),
		}},
	})
	return body, losses, err
}

// OpenAIImagesMainModelError identifies a Codex rejection of the image request's
// text driver and includes both model roles in the returned diagnostic. A
// matching HTTP 400 plan rejection must name the exact driver in quotes;
// unrelated messages and image-tool denials return nil for ordinary handling.
//
// The text driver is selected before the image tool executes, so rejecting that
// driver does not establish that the account lacks the requested image model.
// Callers present this error before image capability cooldown or provider
// failover. The upstream message is sanitized before inclusion in client text.
func OpenAIImagesMainModelError(status int, body []byte, mainModel, imageModel string) *OpenAIImagesUpstreamError {
	if mainModel == "" || imageModel == "" || !IsCodexPlanGatedModelError(status, body) {
		return nil
	}
	message := upstream.ExtractErrorMessage(body)
	if !strings.Contains(message, "'"+mainModel+"'") && !strings.Contains(message, "\""+mainModel+"\"") {
		return nil
	}
	return &OpenAIImagesUpstreamError{
		StatusCode: status,
		ErrorType:  "invalid_request_error",
		Code:       "image_main_model_unsupported",
		Param:      "model",
		Message: fmt.Sprintf(
			"Image Responses main model %q is not supported by this Codex account (image model: %q). "+
				"Configure the provider's image Responses model. Upstream: %s",
			mainModel, imageModel, logredact.SanitizeUpstreamQueries(message),
		),
	}
}

// ShouldPassOpenAIImagesN allows n greater than one unless model is dall-e-3
// after trimming and case folding. Other model names are accepted here;
// supported counts and model availability are validated by the caller or
// upstream.
func ShouldPassOpenAIImagesN(model string, n int) bool {
	if n <= 1 {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(model), "dall-e-3")
}

// ShouldPassOpenAIImagesNForMedia reports whether an image tool payload should
// include n. Counts of one or less are omitted; a resolved MaxOutputCount
// capability governs when present, and otherwise ShouldPassOpenAIImagesN applies.
func ShouldPassOpenAIImagesNForMedia(model string, n int, media *modelcatalog.MediaCapabilities) bool {
	if n <= 1 {
		return false
	}
	if media != nil && media.MaxOutputCount != nil {
		return *media.MaxOutputCount > 1
	}
	return ShouldPassOpenAIImagesN(model, n)
}

// CollectOpenAIImagesFromResponsesBody decodes a buffered tool exchange for
// both HTTP clients and provider probes. The returned terminal flag distinguishes
// a clean completed-item fallback from an explicit response.completed.
func CollectOpenAIImagesFromResponsesBody(body []byte) (ir.ImageOutput, bool, error) {
	return collectHostedImages(body, false, nil)
}

func collectHostedImages(body []byte, interrupted bool, observe func([]byte)) (ir.ImageOutput, bool, error) {
	var stream convert.HostedImages
	var failure error
	observeFrame := func(data []byte) {
		if observe != nil {
			observe(data)
		}
		if _, _, err := stream.Consume(data); err != nil {
			failure = upstream.InvalidImageResponse("Upstream image stream contains invalid JSON")
		}
	}
	var events wire.SSEDataAccumulator
	for len(body) > 0 {
		end := imageLineEnd(body)
		if end == 0 {
			break
		}
		events.AddBytes(body[:end], observeFrame)
		body = body[end:]
	}
	// A transport error never flushes a partial frame, even if the JSON
	// fragment already parses. Clean EOF keeps the compatibility fallback.
	if !interrupted {
		if len(body) > 0 {
			events.AddBytes(body, observeFrame)
		}
		events.Flush(observeFrame)
	}
	if len(stream.Output.Parts) == 0 {
		stream.Finish()
	}
	reconcileImageSizes(stream.Output.Parts)
	return stream.Output, stream.Terminal(), failure
}

// ExtractOpenAIImagesUpstreamError returns the first recognized error, failed,
// or incomplete event from an SSE body. Invalid payloads and unrelated events
// are skipped. Plain JSON HTTP errors use the separate HTTP constructor.
func ExtractOpenAIImagesUpstreamError(body []byte) *OpenAIImagesUpstreamError {
	var upstreamErr *OpenAIImagesUpstreamError
	wire.ForEachSSEDataPayload(string(body), func(payload []byte) {
		if upstreamErr != nil || !gjson.ValidBytes(payload) {
			return
		}
		upstreamErr = OpenAIImagesUpstreamErrorFromSSEPayload(payload)
	})
	return upstreamErr
}

// OpenAIImagesUpstreamErrorFromSSEPayload classifies valid error,
// response.failed, and response.incomplete payloads. Failed events retain the
// response ID; bare errors have no response ID. Invalid JSON and unrelated
// event types return nil.
func OpenAIImagesUpstreamErrorFromSSEPayload(payload []byte) *OpenAIImagesUpstreamError {
	if !gjson.ValidBytes(payload) {
		return nil
	}
	switch gjson.GetBytes(payload, "type").String() {
	case "error":
		return OpenAIImagesUpstreamErrorFromGJSON(gjson.GetBytes(payload, "error"), "")
	case "response.failed":
		response := gjson.GetBytes(payload, "response")
		return OpenAIImagesUpstreamErrorFromGJSON(response.Get("error"), response.Get("id").String())
	case "response.incomplete":
		// An incomplete response carries a reason rather than a normal error object;
		// route it through policy-versus-retry classification for image readers.
		return OpenAIImagesIncompleteUpstreamError(gjson.GetBytes(payload, "response"))
	default:
		return nil
	}
}

// ExtractOpenAIImagesModelText collects trimmed output text from deltas,
// completed responses, and completed items for no-image classification. A valid
// JSON body is treated as one payload; otherwise SSE data payloads are visited.
// Collected fragments are separated by spaces.
//
// The collector can include both deltas and their full completed text, so its
// output is diagnostic evidence rather than a reconstructed transcript. The
// final text is capped at six hundred bytes, which can split UTF-8. Refusal
// classification examines that retained prefix.
func ExtractOpenAIImagesModelText(body []byte) string {
	var b strings.Builder
	collect := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			if b.Len() > 0 {
				_ = b.WriteByte(' ')
			}
			_, _ = b.WriteString(s)
		}
	}
	consumePayload := func(payload []byte) {
		if !gjson.ValidBytes(payload) {
			return
		}
		switch gjson.GetBytes(payload, "type").String() {
		case "response.output_text.delta":
			collect(gjson.GetBytes(payload, "delta").String())
		case "response.completed", "response.output_item.done":
			gjson.GetBytes(payload, "response.output").ForEach(func(_, item gjson.Result) bool {
				if item.Get("type").String() == "message" {
					item.Get("content").ForEach(func(_, part gjson.Result) bool {
						if part.Get("type").String() == "output_text" {
							collect(part.Get("text").String())
						}
						return true
					})
				}
				return true
			})
			if item := gjson.GetBytes(payload, "item"); item.Get("type").String() == "message" {
				item.Get("content").ForEach(func(_, part gjson.Result) bool {
					if part.Get("type").String() == "output_text" {
						collect(part.Get("text").String())
					}
					return true
				})
			}
		}
	}
	if gjson.ValidBytes(body) {
		consumePayload(body)
	} else {
		wire.ForEachSSEDataPayload(string(body), consumePayload)
	}
	text := strings.TrimSpace(b.String())
	// Cap diagnostic model text by bytes; this truncation can split a UTF-8
	// character before downstream refusal classification.
	const maxText = 600
	if len(text) > maxText {
		return text[:maxText]
	}
	return text
}

// IsOpenAIImagesContentPolicyRefusal reports whether case-folded text contains
// a configured English or Chinese safety/moderation marker. This is a substring
// heuristic for image text classification, so callers apply it only after the
// response has produced no usable image.
func IsOpenAIImagesContentPolicyRefusal(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"content policy", "content_policy", "content filter", "content_filter",
		"safety system", "safety policy", "safety violation", "moderation",
		"安全系统", "安全策略", "安全政策", "内容政策", "内容审核", "违规内容", "不适合生成",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// OpenAIImagesTextFallbackError classifies collected model text through
// OpenAIImagesTextFallbackErrorForText for no-image response handling.
func OpenAIImagesTextFallbackError(body []byte) *OpenAIImagesUpstreamError {
	return OpenAIImagesTextFallbackErrorForText(ExtractOpenAIImagesModelText(body))
}

// OpenAIImagesTextFallbackErrorForText classifies a trimmed nonblank reply when
// image execution produced no result. Blank text returns nil. A
// safety/moderation marker becomes HTTP 400 with a sanitized policy message.
//
// Other text produces a retryable HTTP 502 image_generation_unavailable error
// marked SynthesizedFromModelText. That marker distinguishes missing-image
// inference from structured capability evidence at the gateway's
// unavailable-tool cooldown check. Policy refusals retain their own code and
// leave the marker false, even though their message also came from model text.
func OpenAIImagesTextFallbackErrorForText(text string) *OpenAIImagesUpstreamError {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if IsOpenAIImagesContentPolicyRefusal(text) {
		return &OpenAIImagesUpstreamError{
			StatusCode: http.StatusBadRequest,
			ErrorType:  "image_generation_user_error",
			Code:       "content_policy_violation",
			Message:    logredact.SanitizeUpstreamQueries(text),
		}
	}
	return &OpenAIImagesUpstreamError{
		StatusCode: http.StatusBadGateway,
		ErrorType:  "upstream_error",
		Code:       "image_generation_unavailable",
		Message:    "Upstream did not execute image generation",
		// Unavailable-image inference remains retryable, but the gateway skips
		// capability cooldown unless its unavailable-tool error carries structured
		// upstream evidence.
		SynthesizedFromModelText: true,
	}
}

// SummarizeOpenAIImagesNoOutputBody summarizes SSE event/status evidence and
// includes up to 1024 body bytes before a truncation suffix. The result can
// contain raw upstream text; callers apply the redaction policy required by
// their diagnostic destination.
func SummarizeOpenAIImagesNoOutputBody(body []byte) string {
	return SummarizeOpenAIImagesNoOutputBodyWithSnippet(body, true, 1024)
}

// SummarizeOpenAIImagesNoOutputBodyWithSnippet summarizes the latest nonblank
// SSE type, response status, and incomplete reason, optionally followed by body
// text. Nonpositive maxSnippet selects 1024 bytes. Caller policy owns
// redaction.
//
// Each observed label advances independently, so a later payload lacking a
// status or reason leaves that earlier label present. The snippet is trimmed
// and byte-truncated before a suffix is added; the result can exceed maxSnippet
// and can contain a split UTF-8 character. This is a diagnostic summary rather
// than one authoritative terminal record.
func SummarizeOpenAIImagesNoOutputBodyWithSnippet(body []byte, includeBody bool, maxSnippet int) string {
	var lastType, status, incompleteReason string
	wire.ForEachSSEDataPayload(string(body), func(payload []byte) {
		if !gjson.ValidBytes(payload) {
			return
		}
		if t := strings.TrimSpace(gjson.GetBytes(payload, "type").String()); t != "" {
			lastType = t
		}
		if resp := gjson.GetBytes(payload, "response"); resp.Exists() {
			if s := strings.TrimSpace(resp.Get("status").String()); s != "" {
				status = s
			}
			if r := strings.TrimSpace(resp.Get("incomplete_details.reason").String()); r != "" {
				incompleteReason = r
			}
		}
	})
	var b strings.Builder
	_, _ = b.WriteString("no_image_output")
	if lastType != "" {
		fmt.Fprintf(&b, " last_event=%s", lastType)
	}
	if status != "" {
		fmt.Fprintf(&b, " status=%s", status)
	}
	if incompleteReason != "" {
		fmt.Fprintf(&b, " incomplete_reason=%s", incompleteReason)
	}
	if !includeBody {
		return b.String()
	}
	// Truncate raw body bytes before appending the diagnostic suffix; callers
	// redact the combined summary before using a destination that requires it.
	snippet := strings.TrimSpace(string(body))
	if maxSnippet <= 0 {
		maxSnippet = 1024
	}
	if len(snippet) > maxSnippet {
		snippet = snippet[:maxSnippet] + "...(truncated)"
	}
	if snippet != "" {
		fmt.Fprintf(&b, " body=%s", snippet)
	}
	return b.String()
}

// OpenAIImagesIncompleteUpstreamError classifies a present response as an
// incomplete image generation. Missing responses return nil. Content-filter or
// moderation reasons become HTTP 400; other reasons become retryable HTTP 502.
// The message is query-sanitized and the response ID remains available for
// diagnostics.
func OpenAIImagesIncompleteUpstreamError(response gjson.Result) *OpenAIImagesUpstreamError {
	if !response.Exists() {
		return nil
	}
	reason := strings.TrimSpace(response.Get("incomplete_details.reason").String())
	// Missing and ordinary incomplete reasons remain retryable; policy evidence
	// below changes both status and client error category together.
	statusCode := http.StatusBadGateway
	errType := "incomplete_error"
	if strings.Contains(strings.ToLower(reason), "content_filter") ||
		strings.Contains(strings.ToLower(reason), "moderation") {
		statusCode = http.StatusBadRequest
		errType = "image_generation_user_error"
	}
	message := "Upstream did not complete image generation"
	if reason != "" {
		message = fmt.Sprintf("Upstream image generation incomplete: %s", reason)
	}
	return &OpenAIImagesUpstreamError{
		StatusCode:        statusCode,
		ErrorType:         errType,
		Code:              "response_incomplete",
		Message:           logredact.SanitizeUpstreamQueries(message),
		UpstreamRequestID: strings.TrimSpace(response.Get("id").String()),
	}
}

// OpenAIImagesUpstreamErrorFromGJSON builds image failure evidence from a
// present error object and supplied request ID. Status follows type/code
// mapping; missing messages use standard failure text. Message queries are
// sanitized, while code, parameter, and ID retain their trimmed values.
func OpenAIImagesUpstreamErrorFromGJSON(errorObj gjson.Result, upstreamRequestID string) *OpenAIImagesUpstreamError {
	if !errorObj.Exists() {
		return nil
	}
	code := strings.TrimSpace(errorObj.Get("code").String())
	errType := strings.TrimSpace(errorObj.Get("type").String())
	message := strings.TrimSpace(errorObj.Get("message").String())
	param := strings.TrimSpace(errorObj.Get("param").String())
	statusCode := OpenAIImagesSSEErrorStatus(errType, code)
	for _, field := range []string{"status_code", "status"} {
		if explicit := int(errorObj.Get(field).Int()); explicit >= 400 && explicit <= 599 {
			statusCode = explicit
			break
		}
	}
	if statusCode == http.StatusRequestEntityTooLarge {
		errType = OpenAIImagesErrorTypeForStatus(statusCode)
	}
	if message == "" {
		message = "Upstream request failed"
	}
	return &OpenAIImagesUpstreamError{
		StatusCode:        statusCode,
		ErrorType:         errType,
		Code:              code,
		Message:           logredact.SanitizeUpstreamQueries(message),
		Param:             param,
		UpstreamRequestID: strings.TrimSpace(upstreamRequestID),
	}
}

// OpenAIImagesErrorTypeForStatus maps standard client failures and server
// statuses to Images error categories. Other statuses use upstream_error. This
// helper selects a category only; callers retain the actual HTTP status
// separately.
func OpenAIImagesErrorTypeForStatus(status int) string {
	switch {
	case status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnsupportedMediaType || status == http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusNotFound:
		return "not_found_error"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status >= 500:
		return "api_error"
	default:
		return "upstream_error"
	}
}

// OpenAIImagesUpstreamErrorFromHTTP combines actual HTTP status with error
// type, code, parameter, and message extracted from the body. A blank type is
// inferred from status, and a blank message receives a status-based
// description.
//
// The upstream x-request-id header supplies transport identity independently of
// response JSON. Messages are query-sanitized before storage, while code and
// parameter retain upstream spelling after trimming. This constructor keeps
// actual HTTP status authoritative rather than replacing it with SSE type/code
// inference.
func OpenAIImagesUpstreamErrorFromHTTP(statusCode int, header http.Header, body []byte) *OpenAIImagesUpstreamError {
	errType := strings.TrimSpace(gjson.GetBytes(body, "error.type").String())
	code := strings.TrimSpace(upstream.ExtractErrorCode(body))
	param := strings.TrimSpace(gjson.GetBytes(body, "error.param").String())
	message := logredact.SanitizeUpstreamQueries(strings.TrimSpace(upstream.ExtractErrorMessage(body)))
	if message == "" {
		message = fmt.Sprintf("Upstream request failed (status %d)", statusCode)
	}
	if errType == "" {
		errType = OpenAIImagesErrorTypeForStatus(statusCode)
	}
	requestID := ""
	if header != nil {
		requestID = strings.TrimSpace(header.Get("x-request-id"))
	}
	return &OpenAIImagesUpstreamError{
		StatusCode:        statusCode,
		ErrorType:         errType,
		Code:              code,
		Message:           message,
		Param:             param,
		UpstreamRequestID: requestID,
	}
}

// OpenAIImagesStreamPrefix selects image_edit for parsed edits and
// image_generation for other or nil requests.
func OpenAIImagesStreamPrefix(parsed *upstream.ImageRequest) string {
	if parsed != nil && parsed.IsEdits() {
		return "image_edit"
	}
	return "image_generation"
}

// BuildOpenAIImagesStreamErrorBody creates an Images SSE error payload with the
// supplied message. A blank trimmed message selects standard failure text. This
// builder does not sanitize nonblank text, so diagnostic callers decide what is
// safe to present.
func BuildOpenAIImagesStreamErrorBody(message string) []byte {
	// Known JSON templates and fixed scalar paths use supported sjson writes;
	// these envelope builders discard patch errors instead of exposing them.
	body := []byte(`{"type":"error","error":{"type":"upstream_error","message":""}}`)
	if strings.TrimSpace(message) == "" {
		message = "upstream request failed"
	}
	body, _ = sjson.SetBytes(body, "error.message", message)
	return body
}

// BuildOpenAIImagesStreamErrorBodyFromUpstream adds client type/message and
// optional code/parameter to an Images SSE error payload. A nil error uses
// standard failure text. Constructors own sanitization before this builder
// presents stored error evidence.
func BuildOpenAIImagesStreamErrorBodyFromUpstream(err *OpenAIImagesUpstreamError) []byte {
	if err == nil {
		return BuildOpenAIImagesStreamErrorBody("")
	}
	body := BuildOpenAIImagesStreamErrorBody(err.ClientMessage())
	body, _ = sjson.SetBytes(body, "error.type", err.ClientErrorType())
	if code := strings.TrimSpace(err.Code); code != "" {
		body, _ = sjson.SetBytes(body, "error.code", code)
	}
	if param := strings.TrimSpace(err.Param); param != "" {
		body, _ = sjson.SetBytes(body, "error.param", param)
	}
	return body
}

// ParseOpenAIImagesSSEUsageBytes first observes ordinary Responses usage, then
// replaces it with complete image-tool usage on response.completed. A nil
// destination, invalid payload, unrelated event, or incomplete tool record
// leaves that ordinary parsing outcome intact.
//
// Replacement assigns a new ForwardUsage value, including zero values for
// fields absent from the tool representation. Explicit cache subdivisions are
// retained when supplied. It does not
// merge token fields from different records. Requiring all mandatory tool
// counters together prevents a partial image-only observation from discarding
// an otherwise usable Responses usage record.
func ParseOpenAIImagesSSEUsageBytes(data []byte, usage *wire.ForwardUsage) bool {
	observed := wire.ParseSSEUsageBytes(data, usage)
	if usage == nil || !gjson.ValidBytes(data) || gjson.GetBytes(data, "type").String() != "response.completed" {
		return observed
	}
	if toolUsage, ok := OpenAIImagesToolUsageFromGJSON(gjson.GetBytes(data, "response.tool_usage.image_gen")); ok {
		// Replace the entire value after complete validation, so partial tool
		// counters cannot mix with accounting fields from ordinary Responses usage.
		*usage = toolUsage
		return true
	}
	return observed
}

// OpenAIImagesToolUsageFromGJSON decodes a complete nonnegative image-tool
// token record within the wire integer bounds. Input tokens, output tokens, and
// image output tokens are required; absent image input tokens mean zero. A
// present invalid image-input counter rejects the whole record.
//
// This all-or-nothing result lets ParseOpenAIImagesSSEUsageBytes replace
// ordinary usage using one representation. A rejected record returns ok=false
// for that caller to retain its prior observation. The returned value contains
// token and explicit cache fields; frame observations remain independent.
func OpenAIImagesToolUsageFromGJSON(value gjson.Result) (wire.ForwardUsage, bool) {
	if !value.Exists() || !value.IsObject() {
		return wire.ForwardUsage{}, false
	}
	inputTokens, inputOK := wire.BoundedJSONNonNegativeInt(value.Get("input_tokens"))
	outputTokens, outputOK := wire.BoundedJSONNonNegativeInt(value.Get("output_tokens"))
	imageOutputTokens, imageOutputOK := wire.BoundedJSONNonNegativeInt(value.Get("output_tokens_details.image_tokens"))
	if !inputOK || !outputOK || !imageOutputOK {
		return wire.ForwardUsage{}, false
	}
	imageInputTokens := 0
	if imageInputValue := value.Get("input_tokens_details.image_tokens"); imageInputValue.Exists() {
		var imageInputOK bool
		imageInputTokens, imageInputOK = wire.BoundedJSONNonNegativeInt(imageInputValue)
		if !imageInputOK {
			return wire.ForwardUsage{}, false
		}
	}
	return wire.ForwardUsage{
		InputTokens:          inputTokens,
		ImageInputTokens:     imageInputTokens,
		ImageCacheReadTokens: wire.OpenAIImageCacheReadTokens(value),
		CacheReadInputTokens: wire.OpenAICacheReadTokensFromUsage(value),
		OutputTokens:         outputTokens,
		ImageOutputTokens:    imageOutputTokens,
	}, true
}
