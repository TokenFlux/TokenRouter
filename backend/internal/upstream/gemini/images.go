package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/gemini/codeassist"
)

// images.go builds and sends Gemini image generation requests and selects a
// decoded image result.
// Creative Gemini image requests embed reference bytes in generation parts and
// select API-key, OAuth, or service-account endpoints from caller options.
// Project-bearing OAuth adds the Code Assist envelope, while service accounts
// obtain their already resolved model URL from the caller and other modes use
// a validated REST base.
//
// The request is serialized before authentication, and provider header
// handling runs after credential headers are applied. Response reads retain
// at most 128 MiB through the shared limiter so 8K lossless PNG inline payloads
// decode without truncation, returning a prefix successfully when that limit is
// reached. Image parsing walks the first
// candidate and keeps the last decodable inline part as one zero-indexed
// result; earlier decoded images and other candidates are omitted by this
// creative-result selection rule.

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

// ImageRequestInput supplies prompt text, generation controls, and decoded
// reference-image bytes.
type ImageRequestInput struct {
	// Prompt supplies user text; ImageSize selects size; AspectRatio selects
	// shape; Background selects optional alpha mode; ThinkingLevel selects reasoning.
	Prompt, ImageSize, AspectRatio, Background, ThinkingLevel string
	// decoded inline reference images
	Sources []upstream.DecodedImage
}

// ImageOptions supplies image endpoint selection, credentials, transport, and
// failure callbacks.
type ImageOptions struct {
	Response *upstream.ImageResponse // independent image limits and numeric observations
	Mode     CredentialMode          // selected image credential family
	// Model identifies the upstream model; ProjectID identifies its Code Assist
	// project.
	Model, ProjectID string
	// APIKey is required for API-key mode and is read during endpoint validation
	// and again during header authentication; callers supply a consistent
	// credential across those reads.
	APIKey func() string // API-key credential source callback
	// bearer access-token source callback
	// Token supplies bearer credentials for every mode except API-key mode. A
	// missing callback is an input error; acquisition failures pass through
	// HTTPError.
	Token func(context.Context) (string, error)
	// BaseURL and ValidateGeminiBaseURL resolve REST destinations; ValidateURL
	// validates Code Assist destinations; VertexURL builds service-account
	// destinations. Callers supply the callbacks used by the selected route.
	BaseURL func() string // configured image REST API base
	// ValidateURL checks the Code Assist base; ValidateGeminiBaseURL checks the
	// REST base.
	ValidateURL, ValidateGeminiBaseURL func(string) (string, error)
	VertexURL                          func() (string, error) // service-account image endpoint builder
	// ApplyHeaders and Do are required after successful construction; HTTPError
	// and Invalid map applicable failures. Endpoint validation/build callbacks
	// are required for the branch selected by Mode and ProjectID.
	// post-authentication header mutation callback
	ApplyHeaders func(http.Header)
	// Do returns a usable response and body on success. GenerateImages closes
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

// BuildImageRequest returns image generation parts with trimmed prompt/control
// text and base64 reference data. Blank source MIME uses image/png, output
// requests TEXT and IMAGE, and a nonblank thinking level adds controls with
// thoughts excluded.
func BuildImageRequest(input ImageRequestInput) wire.ImageGenerateRequest {
	parts := make([]wire.ImagePart, 0, len(input.Sources)+1)
	if prompt := strings.TrimSpace(input.Prompt); prompt != "" {
		parts = append(parts, wire.ImagePart{Text: prompt})
	}
	for _, source := range input.Sources {
		mime := strings.TrimSpace(source.Mime)
		if mime == "" {
			mime = "image/png"
		}
		parts = append(parts, wire.ImagePart{InlineData: &wire.ImageInlineData{
			MimeType: mime,
			Data:     base64.StdEncoding.EncodeToString(source.Bytes),
		}})
	}
	imageConfig := &wire.ImageConfig{
		ImageSize:   strings.TrimSpace(input.ImageSize),
		AspectRatio: strings.TrimSpace(input.AspectRatio),
	}
	// Forward explicit transparent or opaque background modes as uppercase enum
	// tokens while omitting empty or auto values so older Gemini models that do
	// not recognize imageConfig.background retain default behavior.
	switch strings.ToLower(strings.TrimSpace(input.Background)) {
	case "transparent":
		imageConfig.Background = "TRANSPARENT"
	case "opaque":
		imageConfig.Background = "OPAQUE"
	}
	config := wire.ImageGenerationConfig{
		ResponseModalities: []string{"TEXT", "IMAGE"},
		ImageConfig:        imageConfig,
	}
	if thinkingLevel := strings.TrimSpace(input.ThinkingLevel); thinkingLevel != "" {
		config.ThinkingConfig = &wire.ImageThinkingConfig{
			ThinkingLevel:   thinkingLevel,
			IncludeThoughts: false,
		}
	}
	return wire.ImageGenerateRequest{
		Contents:         []wire.ImageContent{{Parts: parts}},
		GenerationConfig: config,
	}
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

// GenerateImages selects an endpoint, authenticates the image request, and
// returns its selected creative image result. Callers supply callbacks for the
// selected ImageOptions route, and optional lifecycle registration remains
// held through response closing.
//
// Project-bearing OAuth wraps the serialized request for Code Assist, service
// accounts use VertexURL, and remaining routes use validated REST
// construction. API-key acquisition occurs again when setting authentication,
// and ApplyHeaders can override prepared headers before Do. The bounded
// response read precedes error-status mapping and optional OAuth unwrapping;
// decoding then returns the final decodable image of the first candidate.
func GenerateImages(ctx context.Context, request wire.ImageGenerateRequest, options ImageOptions) ([]upstream.ImageOutput, error) {
	result, err := GenerateImagesDetailed(ctx, request, options)
	return result.Outputs, err
}

// GenerateImagesDetailed executes one authenticated Gemini image exchange and
// returns decoded image bytes alongside observed usageMetadata, modelVersion,
// HTTP response headers, and any status >= 400 response body bytes.
func GenerateImagesDetailed(ctx context.Context, request wire.ImageGenerateRequest, options ImageOptions) (ImageExchangeResult, error) {
	var result ImageExchangeResult
	if options.Enter != nil {
		done, err := options.Enter()
		if err != nil {
			return result, err
		}
		defer done()
	}
	body, err := json.Marshal(request)
	if err != nil {
		return result, err
	}

	var targetURL string
	projectID := strings.TrimSpace(options.ProjectID)
	switch {
	case options.Mode == ServiceAccountCredential:
		// Resolve the service-account model resource through the supplied Vertex
		// builder before authentication so project and location stay with the caller
		// selected endpoint policy.
		targetURL, err = options.VertexURL()
		if err != nil {
			return result, options.Invalid("build vertex gemini url: %s", err.Error())
		}
	case options.Mode == OAuthCredential && projectID != "":
		// Include the caller project and model alongside generation data for the
		// internal endpoint, keeping its routing envelope distinct from the REST
		// request shape.
		baseURL, validateErr := options.ValidateURL(codeassist.GeminiCliBaseURL)
		if validateErr != nil {
			return result, options.HTTPError(0, validateErr.Error())
		}
		targetURL = strings.TrimRight(baseURL, "/") + "/v1internal:generateContent"
		wrapped := map[string]any{"model": options.Model, "project": projectID}
		var inner any
		if err := json.Unmarshal(body, &inner); err != nil {
			return result, err
		}
		wrapped["request"] = inner
		body, err = json.Marshal(wrapped)
		if err != nil {
			return result, err
		}
	case options.Mode == APIKeyCredential:
		apiKey := strings.TrimSpace(options.APIKey())
		if apiKey == "" {
			return result, options.Invalid("gemini api_key not configured")
		}
		baseURL, validateErr := options.ValidateGeminiBaseURL(options.BaseURL())
		if validateErr != nil {
			return result, options.Invalid("gemini base url invalid: %s", validateErr.Error())
		}
		targetURL, err = BuildGeminiAIStudioModelActionURL(baseURL, options.Model, "generateContent", false)
		if err != nil {
			return result, options.Invalid("build gemini url: %s", err.Error())
		}
	default:
		// A remaining mode uses the REST endpoint builder and bearer authentication;
		// callers validate supported credential modes before passing image options
		// to this technical operation.
		baseURL, validateErr := options.ValidateGeminiBaseURL(options.BaseURL())
		if validateErr != nil {
			return result, options.Invalid("gemini base url invalid: %s", validateErr.Error())
		}
		targetURL, err = BuildGeminiAIStudioModelActionURL(baseURL, options.Model, "generateContent", false)
		if err != nil {
			return result, options.Invalid("build gemini url: %s", err.Error())
		}
	}
	result.TargetURL = targetURL

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := applyImageAuth(ctx, req, options); err != nil {
		return result, err
	}
	// Apply caller header handling after authentication so its allowed overrides
	// can replace built-in values before the selected transport sends this
	// prepared request.
	options.ApplyHeaders(req.Header)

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
	if options.Mode == OAuthCredential && projectID != "" {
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

// applyImageAuth sets an API-key header or acquires a bearer token from the
// selected callback. Blank API keys and absent bearer callbacks return input
// errors; OAuth mode also selects the Gemini CLI User-Agent.
func applyImageAuth(ctx context.Context, req *http.Request, options ImageOptions) error {
	if options.Mode == APIKeyCredential {
		apiKey := strings.TrimSpace(options.APIKey())
		if apiKey == "" {
			return options.Invalid("gemini api_key not configured")
		}
		req.Header.Set("x-goog-api-key", apiKey)
		return nil
	}
	if options.Token == nil {
		return options.Invalid("gemini token provider is not configured")
	}
	token, err := options.Token(ctx)
	if err != nil {
		return options.HTTPError(0, err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if options.Mode == OAuthCredential {
		req.Header.Set("User-Agent", codeassist.GeminiCLIUserAgent)
	}
	return nil
}
