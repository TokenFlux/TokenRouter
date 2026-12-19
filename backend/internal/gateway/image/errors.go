package image

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// errors.go classifies upstream image failures into stable public error codes
// and sanitizes diagnostic messages under zero-prompt-retention rules. Default
// messages remain neutral and free of Creative Studio hold/refund phrasing so
// public gateway image endpoints can present them directly.

const (
	ErrorCodeContentPolicyBlocked  = "CONTENT_POLICY_BLOCKED"          // upstream safety, moderation, or prohibited-content block
	ErrorCodeCopyrightBlocked      = "COPYRIGHT_OR_RECITATION_BLOCKED" // recitation, copyright, brand, or likeness restriction
	ErrorCodeModelNoImage          = "MODEL_NO_IMAGE_RETURNED"         // model returned text or NO_IMAGE without image bytes
	ErrorCodeUnsupportedImage      = "UNSUPPORTED_IMAGE_INPUT"         // reference image or mask MIME, dimensions, or format rejected
	ErrorCodeInvalidParams         = "INVALID_REQUEST_PARAMS"          // unsupported parameter combination rejected by upstream
	ErrorCodeRateLimited           = "RATE_LIMITED"                    // all eligible providers exhausted by 429 rate limits
	ErrorCodeUpstreamUnavailable   = "UPSTREAM_UNAVAILABLE"            // all eligible providers exhausted by 5xx or transport failures
	ErrorCodeImageDownloadFailed   = upstream.ImageDownloadFailed      // temporary generated image URL could not be downloaded
	ErrorCodeImageResponseTooLarge = upstream.ImageResponseTooLarge    // encoded document or event exceeded its budget
	ErrorCodeImageOutputTooLarge   = upstream.ImageOutputTooLarge      // decoded file exceeded its budget
	ErrorCodeInvalidImageResponse  = upstream.InvalidImageResponseCode // malformed response envelope
	ErrorCodeInvalidImageOutput    = upstream.InvalidImageOutputCode   // generated payload contained missing or undecodable image bytes

	maxDiagnosticRunes     = 280 // maximum persisted diagnostic message length in runes
	minPromptFragmentRunes = 4   // minimum split clause length stripped as an echoed prompt fragment
	promptSlidingRunes     = 10  // sliding rune window length stripped when upstream echoes unpunctuated substrings
)

var (
	diagnosticURLPattern          = regexp.MustCompile(`(?i)(?:https?|socks5h?)://[^\s"'<>()]+`)
	diagnosticBearerPattern       = regexp.MustCompile(`(?i)\b(?:bearer\s+[A-Za-z0-9._~+/=-]{8,}|(?:sk|xai)-[A-Za-z0-9_-]{12,})\b`)
	diagnosticCloudProjectPattern = regexp.MustCompile(`(?i)\b(?:projects/[A-Za-z0-9_.:-]+|subscriptions/[0-9a-f]{8}-[0-9a-f-]{27})\b`)
	diagnosticIPPortPattern       = regexp.MustCompile(`(?:\[[0-9a-fA-F:]+\]:\d{1,5}|\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b)`)
)

// UpstreamError describes a classified upstream image failure, its public
// diagnostic code, and whether a caller or queue worker may retry.
type UpstreamError struct {
	Code       string // persisted diagnostic error code
	StatusCode int    // upstream HTTP status number
	Message    string // sanitized public diagnostic message
	Retryable  bool   // caller/worker retry permission flag
}

// ImageResultError identifies a failed image download or decode after an
// upstream response arrived.
func ImageResultError(code, message string) *UpstreamError {
	normalizedCode := strings.TrimSpace(code)
	if normalizedCode == "" {
		normalizedCode = ErrorCodeInvalidImageOutput
	}
	cleaned := SanitizeDiagnosticMessage(message, "")
	if cleaned == "" {
		cleaned = DefaultErrorMessage(normalizedCode, 0)
	}
	return &UpstreamError{Code: normalizedCode, Message: cleaned, Retryable: false}
}

// Error formats the status, diagnostic code, and public message for logging.
func (e *UpstreamError) Error() string {
	if e == nil {
		return "image upstream error"
	}
	if e.Code != "" {
		return fmt.Sprintf("image upstream error code=%s status=%d: %s", e.Code, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("image upstream error status=%d: %s", e.StatusCode, e.Message)
}

// NonRetryableError formats a nonretryable execution failure with credential
// and URL redaction applied to the formatted message.
func NonRetryableError(format string, args ...any) *UpstreamError {
	raw := fmt.Sprintf(format, args...)
	cleaned := SanitizeDiagnosticMessage(raw, "")
	if cleaned == "" {
		cleaned = DefaultErrorMessage(ErrorCodeInvalidParams, 0)
	}
	return &UpstreamError{
		Code:       ErrorCodeInvalidParams,
		StatusCode: 0,
		Message:    cleaned,
		Retryable:  false,
	}
}

// HTTPStatusError classifies HTTP and transport failures into stable diagnostic
// codes while sanitizing any upstream message without prompt context.
func HTTPStatusError(statusCode int, message string) *UpstreamError {
	defaultRetryable := statusCode == 0 || statusCode == 429 || statusCode >= 500
	return ClassifyUpstreamFailure(statusCode, "", "", message, "", defaultRetryable)
}

// ClassifyUpstreamFailure maps upstream HTTP status, protocol error code/type,
// and raw message text to a sanitized UpstreamError with neutral default copy.
func ClassifyUpstreamFailure(
	statusCode int,
	upstreamCode string,
	upstreamType string,
	rawMessage string,
	prompt string,
	retryableHint bool,
) *UpstreamError {
	code := selectDiagnosticCode(statusCode, upstreamCode, upstreamType, rawMessage)
	retryable := retryableHint
	switch code {
	case ErrorCodeContentPolicyBlocked,
		ErrorCodeCopyrightBlocked,
		ErrorCodeModelNoImage,
		ErrorCodeUnsupportedImage,
		ErrorCodeInvalidParams,
		ErrorCodeImageDownloadFailed,
		ErrorCodeInvalidImageResponse, ErrorCodeImageResponseTooLarge, ErrorCodeImageOutputTooLarge, ErrorCodeInvalidImageOutput:
		retryable = false
	}

	cleaned := SanitizeDiagnosticMessage(rawMessage, prompt)
	if cleaned == "" || isGenericTransportNoise(code, statusCode, cleaned) || isGenericSafetyBoilerplate(code, cleaned) {
		cleaned = DefaultErrorMessage(code, statusCode)
	}
	return &UpstreamError{
		Code:       code,
		StatusCode: statusCode,
		Message:    cleaned,
		Retryable:  retryable,
	}
}

func selectDiagnosticCode(statusCode int, upstreamCode, upstreamType, rawMessage string) string {
	upperCode := strings.ToUpper(strings.TrimSpace(upstreamCode))
	switch upperCode {
	case ErrorCodeContentPolicyBlocked,
		ErrorCodeCopyrightBlocked,
		ErrorCodeModelNoImage,
		ErrorCodeUnsupportedImage,
		ErrorCodeInvalidParams,
		ErrorCodeRateLimited,
		ErrorCodeUpstreamUnavailable,
		ErrorCodeImageDownloadFailed,
		ErrorCodeInvalidImageResponse, ErrorCodeImageResponseTooLarge, ErrorCodeImageOutputTooLarge, ErrorCodeInvalidImageOutput:
		return upperCode
	}

	lowerCode := strings.ToLower(strings.TrimSpace(upstreamCode))
	lowerType := strings.ToLower(strings.TrimSpace(upstreamType))
	lowerMsg := strings.ToLower(logredact.TruncateUTF8(strings.TrimSpace(rawMessage), 1024))
	combined := lowerCode + " " + lowerType + " " + lowerMsg

	switch lowerCode {
	case "recitation", "image_recitation", "copyright_violation":
		return ErrorCodeCopyrightBlocked
	case "moderation_blocked", "content_policy_violation", "safety_system",
		"image_safety", "prohibited_content", "image_prohibited_content",
		"safety", "blocklist", "spii":
		return ErrorCodeContentPolicyBlocked
	}

	if statusCode == 451 ||
		strings.Contains(combined, "content_policy") ||
		strings.Contains(combined, "content policy") ||
		strings.Contains(combined, "safety system") ||
		strings.Contains(combined, "safety policy") ||
		strings.Contains(combined, "moderation") ||
		strings.Contains(combined, "prohibited_content") ||
		strings.Contains(combined, "prohibited content") ||
		strings.Contains(combined, "violates our usage policies") ||
		strings.Contains(combined, "sensitive content") ||
		strings.Contains(combined, "nsfw") ||
		strings.Contains(combined, "安全策略") ||
		strings.Contains(combined, "内容政策") ||
		strings.Contains(combined, "敏感内容") ||
		strings.Contains(combined, "成人内容") ||
		strings.Contains(combined, "暴力血腥") ||
		strings.Contains(combined, "内容审核") {
		return ErrorCodeContentPolicyBlocked
	}

	if strings.Contains(combined, "copyright") ||
		strings.Contains(combined, "trademark") ||
		strings.Contains(combined, "recitation") ||
		strings.Contains(combined, "protected likeness") ||
		strings.Contains(combined, "版权") ||
		strings.Contains(combined, "商标") ||
		strings.Contains(combined, "近似复刻") {
		return ErrorCodeCopyrightBlocked
	}

	if lowerCode == "no_image" ||
		lowerCode == "no_image_output" ||
		lowerCode == "text_fallback" ||
		lowerCode == "model_text_only" ||
		strings.Contains(combined, "did not return an image") ||
		strings.Contains(combined, "returned text instead of an image") {
		return ErrorCodeModelNoImage
	}

	if statusCode == 415 ||
		lowerCode == "invalid_image_format" ||
		lowerCode == "unsupported_image_format" ||
		lowerCode == "image_parse_error" ||
		strings.Contains(combined, "unsupported image") ||
		strings.Contains(combined, "unsupported media type") ||
		strings.Contains(combined, "invalid image file") ||
		strings.Contains(combined, "invalid mask") ||
		strings.Contains(combined, "mask dimensions") ||
		strings.Contains(combined, "图片类型不受支持") ||
		strings.Contains(combined, "不支持的图片") {
		return ErrorCodeUnsupportedImage
	}

	if statusCode == 429 || lowerCode == "rate_limit_exceeded" || lowerType == "rate_limit_error" {
		return ErrorCodeRateLimited
	}
	if statusCode == 400 || statusCode == 404 || statusCode == 422 {
		return ErrorCodeInvalidParams
	}
	if statusCode == 0 || statusCode == 401 || statusCode == 403 || statusCode == 408 || statusCode >= 500 {
		return ErrorCodeUpstreamUnavailable
	}
	if statusCode >= 400 {
		return ErrorCodeInvalidParams
	}
	return ErrorCodeUpstreamUnavailable
}

func isGenericTransportNoise(code string, statusCode int, message string) bool {
	if code != ErrorCodeUpstreamUnavailable && statusCode != 0 && statusCode < 500 {
		return false
	}
	lower := strings.ToLower(message)
	for _, token := range []string{
		"context deadline exceeded",
		"client.timeout",
		"connection refused",
		"connection reset by peer",
		"eof",
		"tls handshake",
		"no such host",
		"dial tcp",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func isGenericSafetyBoilerplate(code, message string) bool {
	if code != ErrorCodeContentPolicyBlocked && code != ErrorCodeCopyrightBlocked {
		return false
	}
	lower := strings.ToLower(message)
	for _, token := range []string{
		"adobe",
		"firefly",
		"azure",
		"safety system",
		"safety policy",
		"content policy",
		"usage policies",
		"内容审核未通过",
		"内容政策",
		"安全策略",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

// DefaultErrorMessage returns neutral diagnostic text (without hold/refund
// phrasing) when an upstream error response lacks usable explanation.
func DefaultErrorMessage(code string, statusCode int) string {
	switch code {
	case ErrorCodeContentPolicyBlocked:
		return "Request was blocked by the model safety policy. Adjust sensitive descriptions or reference images and try again."
	case ErrorCodeCopyrightBlocked:
		return "Request triggered copyright, brand, or likeness protection rules. Use general visual descriptions instead."
	case ErrorCodeModelNoImage:
		return "The model returned no image for this prompt. Add concrete visual subject, style, and composition details."
	case ErrorCodeUnsupportedImage:
		return "One or more uploaded images or masks use an unsupported format or dimension. Replace them with standard PNG or JPEG files."
	case ErrorCodeInvalidParams:
		return "The selected model rejected this parameter combination. Check dimensions, format, or generation options."
	case ErrorCodeRateLimited:
		return "The image model is temporarily rate limited. Try again shortly."
	case ErrorCodeImageDownloadFailed:
		return "The generated image could not be retrieved from upstream storage."
	case ErrorCodeImageResponseTooLarge:
		return "Upstream image response exceeds the platform size limit."
	case ErrorCodeImageOutputTooLarge:
		return "Generated image exceeds the file size limit."
	case ErrorCodeInvalidImageResponse:
		return "Invalid upstream image response."
	case ErrorCodeInvalidImageOutput:
		return "The upstream service returned an incomplete or unreadable image payload."
	default:
		if statusCode == 429 {
			return "The image model is temporarily rate limited. Try again shortly."
		}
		return "The upstream image service is temporarily unavailable."
	}
}

// SanitizeDiagnosticMessage strips HTML or JSON dumps, credentials, URLs, host
// literals, cloud project paths, and echoed user prompt substrings from
// rawMessage, capping surviving text at 280 runes.
func SanitizeDiagnosticMessage(rawMessage, prompt string) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(rawMessage, ""))
	if trimmed == "" || looksLikeRawMarkupOrTrace(trimmed) {
		return ""
	}
	cleaned := logredact.RedactText(trimmed, "api_key", "apikey", "x-goog-api-key", "authorization", "token", "secret")
	cleaned = logredact.SanitizeUpstreamQueries(cleaned)
	cleaned = diagnosticBearerPattern.ReplaceAllString(cleaned, "[redacted]")
	cleaned = diagnosticURLPattern.ReplaceAllString(cleaned, "[url]")
	cleaned = diagnosticCloudProjectPattern.ReplaceAllString(cleaned, "[project]")
	cleaned = diagnosticIPPortPattern.ReplaceAllString(cleaned, "[host]")

	cleaned = collapseDiagnosticWhitespace(cleaned)
	cleaned = stripPromptEchoes(cleaned, prompt)
	cleaned = collapseDiagnosticWhitespace(cleaned)
	if cleaned == "" || cleaned == "[prompt]" || cleaned == "[url]" || cleaned == "[redacted]" {
		return ""
	}
	return truncateDiagnosticRunes(cleaned, maxDiagnosticRunes)
}

func looksLikeRawMarkupOrTrace(value string) bool {
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "<!doctype") ||
		strings.HasPrefix(lower, "<html") ||
		strings.HasPrefix(lower, "<head") ||
		strings.HasPrefix(lower, "<body") ||
		strings.Contains(lower, "</html>") ||
		strings.Contains(lower, "<title>502") ||
		(strings.Contains(lower, "cloudflare") && strings.Contains(lower, "<div")) {
		return true
	}
	if (strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}")) ||
		(strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]")) {
		return true
	}
	return strings.Contains(value, "Traceback (most recent call last)") ||
		strings.Contains(lower, "\ngoroutine ")
}

func stripPromptEchoes(message, prompt string) string {
	trimmedPrompt := strings.TrimSpace(strings.ToValidUTF8(prompt, ""))
	if trimmedPrompt == "" || message == "" {
		return message
	}
	normalizedPrompt := collapseDiagnosticWhitespace(trimmedPrompt)
	candidates := collectPromptEchoCandidates(trimmedPrompt, normalizedPrompt)
	out := message
	for _, candidate := range candidates {
		out = replaceCaseInsensitiveLiteral(out, candidate, "[prompt]")
	}
	for strings.Contains(out, "[prompt][prompt]") {
		out = strings.ReplaceAll(out, "[prompt][prompt]", "[prompt]")
	}
	for strings.Contains(out, "[prompt] [prompt]") {
		out = strings.ReplaceAll(out, "[prompt] [prompt]", "[prompt]")
	}
	return out
}

func collectPromptEchoCandidates(rawPrompt, collapsedPrompt string) []string {
	seen := make(map[string]struct{})
	var candidates []string
	addWithMin := func(s string, minRunes int) {
		s = strings.TrimSpace(s)
		if utf8.RuneCountInString(s) < minRunes {
			return
		}
		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		candidates = append(candidates, s)
	}

	addWithMin(rawPrompt, 2)
	addWithMin(collapsedPrompt, 2)

	for _, source := range []string{rawPrompt, collapsedPrompt} {
		clauses := strings.FieldsFunc(source, func(r rune) bool {
			switch r {
			case '\n', '\r', ',', '.', ';', ':', '!', '?', '"', '\'', '(', ')', '[', ']',
				'，', '。', '；', '：', '！', '？', '“', '”', '‘', '’', '（', '）', '、':
				return true
			default:
				return false
			}
		})
		for _, clause := range clauses {
			addWithMin(collapseDiagnosticWhitespace(clause), minPromptFragmentRunes)
		}
	}

	runes := []rune(collapsedPrompt)
	if len(runes) >= promptSlidingRunes {
		step := promptSlidingRunes / 2
		for start := 0; start+promptSlidingRunes <= len(runes); start += step {
			addWithMin(string(runes[start:start+promptSlidingRunes]), 3)
		}
		addWithMin(string(runes[len(runes)-promptSlidingRunes:]), 3)
	}

	sort.Slice(candidates, func(i, j int) bool {
		return len(candidates[i]) > len(candidates[j])
	})
	return candidates
}

func replaceCaseInsensitiveLiteral(text, needle, replacement string) string {
	if needle == "" || text == "" {
		return text
	}
	lowerNeedle := strings.ToLower(needle)
	needleRunes := []rune(lowerNeedle)
	if len(needleRunes) == 0 {
		return text
	}
	textRunes := []rune(text)
	lowerTextRunes := []rune(strings.ToLower(text))
	if len(textRunes) != len(lowerTextRunes) {
		re := regexp.MustCompile("(?i)" + regexp.QuoteMeta(needle))
		return re.ReplaceAllLiteralString(text, replacement)
	}

	var b strings.Builder
	b.Grow(len(text))
	i := 0
	for i < len(textRunes) {
		if i+len(needleRunes) <= len(textRunes) && equalRuneSlice(lowerTextRunes[i:i+len(needleRunes)], needleRunes) {
			_, _ = b.WriteString(replacement)
			i += len(needleRunes)
			continue
		}
		_, _ = b.WriteRune(textRunes[i])
		i++
	}
	return b.String()
}

func equalRuneSlice(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func collapseDiagnosticWhitespace(value string) string {
	return strings.Join(strings.Fields(SanitizeMessage(value)), " ")
}

func truncateDiagnosticRunes(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return strings.TrimSpace(string(runes[:maxRunes-3])) + "..."
}

// IsRetryableError returns the embedded retry decision when err wraps
// UpstreamError. Every other nonnil error permits retry; nil reports false.
func IsRetryableError(err error) bool {
	if upstreamErr, ok := errors.AsType[*UpstreamError](err); ok {
		return upstreamErr.Retryable
	}
	return err != nil
}
