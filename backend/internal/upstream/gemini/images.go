package gemini

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/gemini/codeassist"
)

// images.go sends encoded Gemini image requests and classifies image results.
// Code Assist wraps the JSON body once. The other credential modes preserve
// the wire bytes and select their own URL and authentication headers. Response
// decoding uses the shared image limits and skips private thought images.

// These semantic failure categories classify HTTP 200 Gemini image responses
// that return no decodable inline image due to safety blocks, recitation
// blocks, text-only replies, or transient empty generation outcomes.
const (
	ImageSemanticContentPolicy  = "CONTENT_POLICY_BLOCKED"          // safety, prohibited content, blocklist, or SPII rejection
	ImageSemanticRecitation     = "COPYRIGHT_OR_RECITATION_BLOCKED" // recitation or copyright/likeness restriction
	ImageSemanticNoImage        = "MODEL_NO_IMAGE_RETURNED"         // NO_IMAGE finish reason or text-only model reply
	ImageSemanticInvalidRequest = "INVALID_REQUEST_PARAMS"          // MAX_TOKENS, LANGUAGE, or malformed invocation finish reason
	ImageSemanticTransient      = "UPSTREAM_UNAVAILABLE"            // transient IMAGE_OTHER failure eligible for provider failover
)

// ImageSemanticError describes a structured HTTP 200 Gemini generation outcome
// that produced no decodable image.
type ImageSemanticError struct {
	// Category selects the normalized failure taxonomy; Reason preserves the raw
	// upstream blockReason or finishReason token; Message holds any upstream
	// explanation or text-only model response.
	Category, Reason, Message string
	// Retryable reports whether another provider or attempt should retry this
	// outcome; safety, recitation, and no-image classifications remain false.
	Retryable bool
}

// ImageExchangeResult pairs decoded image outputs with observed token usage and
// upstream response metadata from one Gemini image attempt.
type ImageExchangeResult struct {
	Outputs      []upstream.ImageOutput // selected zero-indexed decoded image result
	Usage        *upstream.TokenUsage   // extracted six-bucket Gemini usageMetadata counters
	ModelVersion string                 // upstream modelVersion string when present
	RequestID    string                 // upstream correlation header value when present
	TargetURL    string                 // resolved outbound generation endpoint URL
	StatusCode   int                    // observed HTTP response status code
	Headers      http.Header            // cloned upstream HTTP response headers
	ErrorBody    []byte                 // bounded response body retained on HTTP status >= 400
}

// ImageOptions supplies image endpoint selection, credentials, transport, and
// failure callbacks.
type ImageOptions struct {
	Response *upstream.ImageResponse // independent image limits and numeric observations
	Request  RequestPlan             // authentication and target callbacks for a native generateContent
	// Do returns a usable response and body on success. GenerateImagesDetailed closes
	// successful exchanges; the callback cleans up any response returned with an
	// error.
	Do           func(*http.Request) (*http.Response, error)
	HTTPError    func(int, string) error    // image HTTP error mapping
	Invalid      func(string, ...any) error // image input error mapping
	ErrorMessage func([]byte) string        // upstream error text extraction
	// Enter optionally registers the image attempt and returns a nonnil release
	// callback. Its release runs after the response closes or a later preparation
	// failure.
	Enter func() (func(), error) // optional image attempt registration
}

// Error formats the semantic failure category, raw reason, and message.
func (e *ImageSemanticError) Error() string {
	if e == nil {
		return "gemini image semantic failure"
	}
	if e.Reason != "" && e.Message != "" {
		return fmt.Sprintf("gemini image %s (%s): %s", strings.ToLower(e.Category), e.Reason, e.Message)
	}
	if e.Message != "" {
		return fmt.Sprintf("gemini image %s: %s", strings.ToLower(e.Category), e.Message)
	}
	if e.Reason != "" {
		return fmt.Sprintf("gemini image %s (%s)", strings.ToLower(e.Category), e.Reason)
	}
	return fmt.Sprintf("gemini image %s", strings.ToLower(e.Category))
}

// ParseImageOutputs returns the last decodable non-thought inline image part
// from the first response candidate as one zero-indexed image. Empty or
// malformed JSON payloads and embedded HTTP 200 top-level error envelopes
// invoke httpError, while structured safety, recitation, no-image signals, or
// text-only replies return an *ImageSemanticError.
//
// Existing inlineData takes precedence over inline_data, while a blank MIME
// type falls back to image/png when base64 image bytes decode cleanly.
func ParseImageOutputs(body []byte, httpError func(int, string) error) ([]upstream.ImageOutput, error) {
	outputs, err := parseImageOutputs(body, httpError, upstream.NewImageResponse(protocol.ImageLimits{}))
	if failure, ok := errors.AsType[*upstream.ImageFailure](err); ok {
		return nil, httpError(http.StatusBadGateway, failure.Message)
	}
	return outputs, err
}

// parseImageOutputs visits non-thought images from the end. A later malformed
// part must not displace an earlier usable result or retain every decoded file.
func parseImageOutputs(body []byte, httpError func(int, string) error, response *upstream.ImageResponse) ([]upstream.ImageOutput, error) {
	root, err := upstream.ImageJSONFields(body, "candidates", "error")
	if err != nil {
		return nil, upstream.InvalidImageResponse("gemini upstream returned malformed or truncated JSON")
	}
	if raw := root["error"]; raw != nil && root["candidates"] == nil {
		obj := gjson.ParseBytes(raw)
		status := int(obj.Get("code").Int())
		if status < 400 || status >= 600 {
			status = http.StatusBadGateway
		}
		msg := strings.TrimSpace(obj.Get("message").String())
		if msg == "" {
			msg = "gemini upstream returned an error envelope"
		}
		return nil, httpError(status, msg)
	}
	candidates, _ := upstream.ImageJSONArray(root["candidates"])
	var parts [][]byte
	if len(candidates) > 0 {
		candidate, _ := upstream.ImageJSONFields(candidates[0], "content")
		content, _ := upstream.ImageJSONFields(candidate["content"], "parts")
		parts, _ = upstream.ImageJSONArray(content["parts"])
	}
	var textParts []string
	var invalid error
	for _, rawPart := range slices.Backward(parts) {
		part, _ := upstream.ImageJSONFields(rawPart, "thought", "text", "inlineData", "inline_data")
		if gjson.ParseBytes(part["thought"]).Bool() {
			continue
		}
		if txt := upstream.ImageJSONString(part["text"]); len(txt) > 0 {
			textParts = append(textParts, string(txt))
		}
		raw := part["inlineData"]
		if raw == nil {
			raw = part["inline_data"]
		}
		if raw == nil {
			continue
		}
		inline, _ := upstream.ImageJSONFields(raw, "data", "mimeType", "mime_type")
		encoded := upstream.ImageJSONString(inline["data"])
		decoded, err := response.Decode(encoded)
		if err != nil {
			if failure, ok := errors.AsType[*upstream.ImageFailure](err); ok && failure.Code == upstream.ImageOutputTooLarge {
				return nil, err
			}
			invalid = err
			continue
		}
		mime := string(upstream.ImageJSONString(inline["mimeType"]))
		if mime == "" {
			mime = string(upstream.ImageJSONString(inline["mime_type"]))
		}
		if mime == "" {
			mime = decoded.Mime
		}
		return []upstream.ImageOutput{{Bytes: decoded.Bytes, Mime: mime}}, nil
	}
	if invalid != nil {
		return nil, invalid
	}
	slices.Reverse(textParts)
	if semantic := classifyMissingImageSemanticError(body, textParts); semantic != nil {
		return nil, semantic
	}
	if len(parts) == 0 {
		return nil, upstream.InvalidImageResponse("gemini upstream returned no content parts")
	}
	return nil, upstream.InvalidImageResponse("gemini upstream returned no image output")
}

// classifyMissingImageSemanticError inspects promptFeedback, candidate finish
// reasons, and non-thought text parts when an HTTP 200 Gemini response contains
// no decodable image. Nil is returned when no semantic signal is present so the
// caller can treat the empty payload as an ordinary upstream 502 error.
func classifyMissingImageSemanticError(body []byte, textParts []string) *ImageSemanticError {
	joinedText := strings.TrimSpace(strings.Join(textParts, " "))
	blockReason := strings.ToUpper(strings.TrimSpace(gjson.GetBytes(body, "promptFeedback.blockReason").String()))
	blockMessage := strings.TrimSpace(gjson.GetBytes(body, "promptFeedback.blockReasonMessage").String())
	if blockReason != "" && blockReason != "BLOCK_REASON_UNSPECIFIED" {
		msg := blockMessage
		if msg == "" {
			msg = joinedText
		}
		return semanticErrorForReason(blockReason, msg)
	}

	finishReason := strings.ToUpper(strings.TrimSpace(gjson.GetBytes(body, "candidates.0.finishReason").String()))
	finishMessage := strings.TrimSpace(gjson.GetBytes(body, "candidates.0.finishMessage").String())
	msg := finishMessage
	if msg == "" {
		msg = joinedText
	}
	if finishReason != "" && finishReason != "FINISH_REASON_UNSPECIFIED" && finishReason != "STOP" {
		return semanticErrorForReason(finishReason, msg)
	}
	if joinedText != "" {
		return &ImageSemanticError{
			Category:  ImageSemanticNoImage,
			Reason:    finishReason,
			Message:   joinedText,
			Retryable: false,
		}
	}
	return nil
}

// semanticErrorForReason maps an uppercase Gemini blockReason or finishReason
// token and optional upstream detail text to an *ImageSemanticError.
func semanticErrorForReason(reason, message string) *ImageSemanticError {
	switch reason {
	case "SAFETY", "IMAGE_SAFETY", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII", "IMAGE_PROHIBITED_CONTENT":
		return &ImageSemanticError{
			Category:  ImageSemanticContentPolicy,
			Reason:    reason,
			Message:   message,
			Retryable: false,
		}
	case "RECITATION", "IMAGE_RECITATION":
		return &ImageSemanticError{
			Category:  ImageSemanticRecitation,
			Reason:    reason,
			Message:   message,
			Retryable: false,
		}
	case "NO_IMAGE":
		return &ImageSemanticError{
			Category:  ImageSemanticNoImage,
			Reason:    reason,
			Message:   message,
			Retryable: false,
		}
	case "MAX_TOKENS", "LANGUAGE", "MALFORMED_FUNCTION_CALL":
		return &ImageSemanticError{
			Category:  ImageSemanticInvalidRequest,
			Reason:    reason,
			Message:   message,
			Retryable: false,
		}
	case "IMAGE_OTHER", "OTHER":
		// When the model returned explanatory refusal text under OTHER, keep it
		// nonretryable as a no-image explanation; bare IMAGE_OTHER/OTHER without
		// text remains retryable across sibling providers.
		if message != "" && reason == "OTHER" {
			return &ImageSemanticError{
				Category:  ImageSemanticNoImage,
				Reason:    reason,
				Message:   message,
				Retryable: false,
			}
		}
		return &ImageSemanticError{
			Category:  ImageSemanticTransient,
			Reason:    reason,
			Message:   message,
			Retryable: true,
		}
	default:
		return &ImageSemanticError{
			Category:  ImageSemanticContentPolicy,
			Reason:    reason,
			Message:   message,
			Retryable: false,
		}
	}
}

// GenerateImagesDetailed executes one authenticated Gemini image exchange and
// returns decoded image bytes alongside observed usageMetadata, modelVersion,
// HTTP response headers, and any status >= 400 response body bytes.
func GenerateImagesDetailed(ctx context.Context, body []byte, options ImageOptions) (ImageExchangeResult, error) {
	var result ImageExchangeResult
	if options.Enter != nil {
		done, err := options.Enter()
		if err != nil {
			return result, err
		}
		defer done()
	}
	plan := options.Request
	plan.Native, plan.Action, plan.UpstreamStream = true, "generateContent", false
	// The same token snapshot controls Code Assist envelope construction and
	// response unwrapping. Token and project validation failures retain the
	// existing transport failure policy, unlike malformed local image options.
	var wrapped, tokenFailed bool
	if acquire := plan.Token; acquire != nil {
		plan.Token = func(ctx context.Context) (TokenSnapshot, error) {
			token, err := acquire(ctx)
			tokenFailed = err != nil
			wrapped = plan.Mode == OAuthCredential && !plan.ForceAIStudio && strings.TrimSpace(token.ProjectID) != ""
			return token, err
		}
	}
	if plan.Mode == OAuthCredential {
		// OAuth image calls keep CLI identity on the REST route as well.
		apply := plan.ApplyHeaders
		plan.ApplyHeaders = func(headers http.Header) {
			headers.Set("User-Agent", codeassist.GeminiCLIUserAgent)
			if apply != nil {
				apply(headers)
			}
		}
	}
	req, _, err := BuildRequest(ctx, body, plan)
	if err != nil {
		if tokenFailed || wrapped {
			return result, options.HTTPError(0, err.Error())
		}
		return result, options.Invalid("build gemini image request: %s", err.Error())
	}
	result.TargetURL = req.URL.String()
	resp, err := options.Do(req)
	if err != nil {
		return result, options.HTTPError(0, err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	result.StatusCode = resp.StatusCode
	if resp.Header != nil {
		result.Headers = resp.Header.Clone()
		result.RequestID = strings.TrimSpace(resp.Header.Get("x-goog-request-id"))
		if result.RequestID == "" {
			result.RequestID = strings.TrimSpace(resp.Header.Get("x-request-id"))
		}
	}
	response := options.Response
	if response == nil {
		response = upstream.NewImageResponse(protocol.ImageLimits{})
	}
	var respBody []byte
	if resp.StatusCode >= 400 {
		respBody, err = upstream.ReadLimitedBody(resp.Body, 128<<20)
	} else {
		respBody, err = response.Read(resp)
	}
	if _, ok := errors.AsType[*upstream.ImageFailure](err); ok {
		return result, err
	}
	if err != nil {
		return result, options.HTTPError(0, err.Error())
	}
	if resp.StatusCode >= 400 {
		result.ErrorBody = respBody
		msg := ""
		if options.ErrorMessage != nil {
			msg = options.ErrorMessage(respBody)
		}
		return result, options.HTTPError(resp.StatusCode, msg)
	}
	// Unwrap only the project-bearing OAuth response because that route used the
	// internal envelope; REST and service-account responses already carry the
	// selected generation payload.
	if wrapped {
		envelope, parseErr := upstream.ImageJSONFields(respBody, "response")
		if parseErr != nil {
			return result, parseErr
		}
		if nested := envelope["response"]; len(nested) > 0 && nested[0] == '{' {
			respBody = nested
		}
	}
	result.Usage = ExtractGeminiUsage(respBody)
	result.ModelVersion = strings.TrimSpace(gjson.GetBytes(respBody, "modelVersion").String())
	outputs, parseErr := parseImageOutputs(respBody, options.HTTPError, response)
	result.Outputs = outputs
	return result, parseErr
}
