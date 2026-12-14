package creative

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

// execution_error.go classifies creative upstream failures into stable public
// error codes and sanitizes diagnostic messages under zero-prompt-retention rules.
// Creative Studio persists task failure metadata in PostgreSQL while promising
// never to store plaintext prompts, media bytes, credentials, or raw upstream
// payloads. Upstream providers frequently echo user prompt fragments inside 400
// or safety error strings, return HTML gateway pages on 502, or embed signed
// URLs and project identifiers in transport errors.
//
// SanitizeCreativeDiagnosticMessage rejects raw HTML, stack traces, and JSON
// documents, redacts secrets, URLs, host addresses, and cloud resource paths,
// and replaces echoed prompt clauses or sliding rune windows with a fixed
// placeholder before truncating to 280 runes. ClassifyCreativeUpstreamFailure
// pairs that cleaned text with a stable error code and disables worker retries
// for policy, copyright, no-image, and invalid-input rejections.

// These stable error codes classify creative generation failures for client
// diagnostics, localized UI guidance, and worker retry suppression.
const (
	CreativeErrorCodeContentPolicyBlocked  = "CONTENT_POLICY_BLOCKED"          // upstream safety, moderation, or prohibited-content block
	CreativeErrorCodeCopyrightBlocked      = "COPYRIGHT_OR_RECITATION_BLOCKED" // recitation, copyright, brand, or likeness restriction
	CreativeErrorCodeModelNoImage          = "MODEL_NO_IMAGE_RETURNED"         // model returned text or NO_IMAGE without image bytes
	CreativeErrorCodeUnsupportedImage      = "UNSUPPORTED_IMAGE_INPUT"         // reference image or mask MIME, dimensions, or format rejected
	CreativeErrorCodeInvalidParams         = "INVALID_REQUEST_PARAMS"          // unsupported parameter combination rejected by upstream
	CreativeErrorCodeRateLimited           = "RATE_LIMITED"                    // all eligible providers exhausted by 429 rate limits
	CreativeErrorCodeUpstreamUnavailable   = "UPSTREAM_UNAVAILABLE"            // all eligible providers exhausted by 5xx or transport failures
	CreativeErrorCodeImageDownloadFailed   = upstream.ImageDownloadFailed      // temporary generated image URL could not be downloaded
	CreativeErrorCodeImageResponseTooLarge = upstream.ImageResponseTooLarge    // encoded document or event exceeded its budget
	CreativeErrorCodeImageOutputTooLarge   = upstream.ImageOutputTooLarge      // decoded file exceeded its budget
	CreativeErrorCodeInvalidImageResponse  = upstream.InvalidImageResponseCode // malformed response envelope
	CreativeErrorCodeInvalidImageOutput    = upstream.InvalidImageOutputCode   // generated payload contained missing or undecodable image bytes

	maxCreativeDiagnosticRunes = 280 // maximum persisted diagnostic message length in runes
	minPromptFragmentRunes     = 4   // minimum split clause length stripped as an echoed prompt fragment
	promptSlidingWindowRunes   = 10  // sliding rune window length stripped when upstream echoes unpunctuated substrings
)

var (
	// diagnosticURLPattern matches HTTP, HTTPS, and SOCKS5 proxy URLs so upstream
	// hostnames, proxy credentials, and signed query strings never reach persisted error text.
	diagnosticURLPattern = regexp.MustCompile(`(?i)(?:https?|socks5h?)://[^\s"'<>()]+`)
	// diagnosticBearerPattern masks bearer, sk-style, and xai-style API tokens
	// appearing outside structured key/value pairs.
	diagnosticBearerPattern = regexp.MustCompile(`(?i)\b(?:bearer\s+[A-Za-z0-9._~+/=-]{8,}|(?:sk|xai)-[A-Za-z0-9_-]{12,})\b`)
	// diagnosticCloudProjectPattern masks Google Cloud project paths and Azure
	// subscription identifiers in upstream error descriptions.
	diagnosticCloudProjectPattern = regexp.MustCompile(`(?i)\b(?:projects/[A-Za-z0-9_.:-]+|subscriptions/[0-9a-f]{8}-[0-9a-f-]{27})\b`)
	// diagnosticIPPortPattern masks literal IPv4 and bracketed IPv6 endpoint addresses and ports.
	diagnosticIPPortPattern = regexp.MustCompile(`(?:\[[0-9a-fA-F:]+\]:\d{1,5}|\b(?:\d{1,3}\.){3}\d{1,3}(?::\d{1,5})?\b)`)
)

// CreativeUpstreamError describes an upstream execution failure, its public
// diagnostic category, and whether the queue worker may retry.
type CreativeUpstreamError struct {
	// Code overrides the worker status-derived code when nonempty, identifying
	// policy, no-image, input, or retrieval failures independently of HTTP status.
	Code string // persisted diagnostic error code
	// StatusCode retains the upstream HTTP status; zero identifies failures
	// without an HTTP response or HTTP 200 semantic rejections.
	StatusCode int    // upstream HTTP status number
	Message    string // sanitized public diagnostic message
	// Retryable permits another queue execution attempt below MaxAttempts; false
	// transitions the run directly to funding release.
	Retryable bool // worker retry permission flag
}

// CreativeImageResultError identifies a failed image download or decode after
// an upstream response arrived. The worker terminates the run without retry.
func CreativeImageResultError(code, message string) *CreativeUpstreamError {
	normalizedCode := strings.TrimSpace(code)
	if normalizedCode == "" {
		normalizedCode = CreativeErrorCodeInvalidImageOutput
	}
	cleaned := SanitizeCreativeDiagnosticMessage(message, "")
	if cleaned == "" {
		cleaned = DefaultCreativeErrorMessage(normalizedCode, 0)
	}
	return &CreativeUpstreamError{Code: normalizedCode, Message: cleaned, Retryable: false}
}

// Error formats the status, diagnostic code, and public message for logging.
// Nil receivers return a fixed label so error formatting never dereferences nil.
func (e *CreativeUpstreamError) Error() string {
	if e == nil {
		return "creative upstream error"
	}
	if e.Code != "" {
		return fmt.Sprintf("creative upstream error code=%s status=%d: %s", e.Code, e.StatusCode, e.Message)
	}
	return fmt.Sprintf("creative upstream error status=%d: %s", e.StatusCode, e.Message)
}

// CreativeNonRetryableError formats a nonretryable execution failure with
// credential and URL redaction applied to the formatted message.
func CreativeNonRetryableError(format string, args ...any) *CreativeUpstreamError {
	raw := fmt.Sprintf(format, args...)
	cleaned := SanitizeCreativeDiagnosticMessage(raw, "")
	if cleaned == "" {
		cleaned = DefaultCreativeErrorMessage(CreativeErrorCodeInvalidParams, 0)
	}
	return &CreativeUpstreamError{
		Code:       CreativeErrorCodeInvalidParams,
		StatusCode: 0,
		Message:    cleaned,
		Retryable:  false,
	}
}

// CreativeHTTPStatusError classifies HTTP and transport failures into stable
// diagnostic codes while sanitizing any upstream message without prompt context.
// Statuses 0, 429, and >= 500 remain retryable unless the upstream payload
// classifies as a nonretryable safety, recitation, or unsupported-input error.
func CreativeHTTPStatusError(statusCode int, message string) *CreativeUpstreamError {
	defaultRetryable := statusCode == 0 || statusCode == 429 || statusCode >= 500
	return ClassifyCreativeUpstreamFailure(statusCode, "", "", message, "", defaultRetryable)
}

// ClassifyCreativeUpstreamFailure maps upstream HTTP status, protocol error
// code/type, and raw message text to a sanitized CreativeUpstreamError. Policy,
// copyright, no-image, and client-input categories force Retryable false so the
// worker releases held funds immediately instead of repeating rejected inputs.
func ClassifyCreativeUpstreamFailure(
	statusCode int,
	upstreamCode string,
	upstreamType string,
	rawMessage string,
	prompt string,
	retryableHint bool,
) *CreativeUpstreamError {
	code := selectCreativeDiagnosticCode(statusCode, upstreamCode, upstreamType, rawMessage)
	retryable := retryableHint
	switch code {
	case CreativeErrorCodeContentPolicyBlocked,
		CreativeErrorCodeCopyrightBlocked,
		CreativeErrorCodeModelNoImage,
		CreativeErrorCodeUnsupportedImage,
		CreativeErrorCodeInvalidParams,
		CreativeErrorCodeImageDownloadFailed,
		CreativeErrorCodeInvalidImageResponse, CreativeErrorCodeImageResponseTooLarge, CreativeErrorCodeImageOutputTooLarge, CreativeErrorCodeInvalidImageOutput:
		retryable = false
	}

	cleaned := SanitizeCreativeDiagnosticMessage(rawMessage, prompt)
	if cleaned == "" || isGenericTransportNoise(code, statusCode, cleaned) || isGenericSafetyBoilerplate(code, cleaned) {
		cleaned = DefaultCreativeErrorMessage(code, statusCode)
	}
	return &CreativeUpstreamError{
		Code:       code,
		StatusCode: statusCode,
		Message:    cleaned,
		Retryable:  retryable,
	}
}

// selectCreativeDiagnosticCode chooses the normalized creative error code from
// explicit semantic codes, upstream error tokens, HTTP status, and message cues.
func selectCreativeDiagnosticCode(statusCode int, upstreamCode, upstreamType, rawMessage string) string {
	upperCode := strings.ToUpper(strings.TrimSpace(upstreamCode))
	switch upperCode {
	case CreativeErrorCodeContentPolicyBlocked,
		CreativeErrorCodeCopyrightBlocked,
		CreativeErrorCodeModelNoImage,
		CreativeErrorCodeUnsupportedImage,
		CreativeErrorCodeInvalidParams,
		CreativeErrorCodeRateLimited,
		CreativeErrorCodeUpstreamUnavailable,
		CreativeErrorCodeImageDownloadFailed,
		CreativeErrorCodeInvalidImageResponse, CreativeErrorCodeImageResponseTooLarge, CreativeErrorCodeImageOutputTooLarge, CreativeErrorCodeInvalidImageOutput:
		return upperCode
	}

	lowerCode := strings.ToLower(strings.TrimSpace(upstreamCode))
	lowerType := strings.ToLower(strings.TrimSpace(upstreamType))
	// Strip prompt-unrelated framing is handled later; inspect bounded lowercase
	// error tokens here to recognize vendor moderation, recitation, and MIME codes.
	lowerMsg := strings.ToLower(logredact.TruncateUTF8(strings.TrimSpace(rawMessage), 1024))
	combined := lowerCode + " " + lowerType + " " + lowerMsg

	// Explicit protocol error codes take priority before free-text substring
	// heuristics so parenthetical examples inside generic safety templates cannot
	// flip a content-moderation block into a copyright error.
	switch lowerCode {
	case "recitation", "image_recitation", "copyright_violation":
		return CreativeErrorCodeCopyrightBlocked
	case "moderation_blocked", "content_policy_violation", "safety_system",
		"image_safety", "prohibited_content", "image_prohibited_content",
		"safety", "blocklist", "spii":
		return CreativeErrorCodeContentPolicyBlocked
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
		return CreativeErrorCodeContentPolicyBlocked
	}

	if strings.Contains(combined, "copyright") ||
		strings.Contains(combined, "trademark") ||
		strings.Contains(combined, "recitation") ||
		strings.Contains(combined, "protected likeness") ||
		strings.Contains(combined, "版权") ||
		strings.Contains(combined, "商标") ||
		strings.Contains(combined, "近似复刻") {
		return CreativeErrorCodeCopyrightBlocked
	}

	if lowerCode == "no_image" ||
		lowerCode == "no_image_output" ||
		lowerCode == "text_fallback" ||
		lowerCode == "model_text_only" ||
		strings.Contains(combined, "did not return an image") ||
		strings.Contains(combined, "returned text instead of an image") {
		return CreativeErrorCodeModelNoImage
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
		return CreativeErrorCodeUnsupportedImage
	}

	if statusCode == 429 || lowerCode == "rate_limit_exceeded" || lowerType == "rate_limit_error" {
		return CreativeErrorCodeRateLimited
	}
	if statusCode == 400 || statusCode == 404 || statusCode == 422 {
		return CreativeErrorCodeInvalidParams
	}
	if statusCode == 0 || statusCode == 401 || statusCode == 403 || statusCode >= 500 {
		return CreativeErrorCodeUpstreamUnavailable
	}
	if statusCode >= 400 {
		return CreativeErrorCodeInvalidParams
	}
	return CreativeErrorCodeUpstreamUnavailable
}

// isGenericTransportNoise reports whether a cleaned message exposes low-level Go
// net/http transport internals rather than actionable user guidance on 5xx/0.
func isGenericTransportNoise(code string, statusCode int, message string) bool {
	if code != CreativeErrorCodeUpstreamUnavailable && statusCode != 0 && statusCode < 500 {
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

// isGenericSafetyBoilerplate reports whether a policy or recitation block
// message is generic moderation boilerplate or leaks upstream relay supplier
// branding (such as Adobe Firefly or Azure), so public persistence uses neutral
// category text while Ops logs retain the redacted upstream text.
func isGenericSafetyBoilerplate(code, message string) bool {
	if code != CreativeErrorCodeContentPolicyBlocked && code != CreativeErrorCodeCopyrightBlocked {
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

// DefaultCreativeErrorMessage returns safe, neutral diagnostic text when an
// upstream error response lacks usable user-facing explanation.
func DefaultCreativeErrorMessage(code string, statusCode int) string {
	switch code {
	case CreativeErrorCodeContentPolicyBlocked:
		return "Request was blocked by the model safety policy. Adjust sensitive descriptions or reference images and try again."
	case CreativeErrorCodeCopyrightBlocked:
		return "Request triggered copyright, brand, or likeness protection rules. Use general visual descriptions instead."
	case CreativeErrorCodeModelNoImage:
		return "The model returned no image for this prompt. Add concrete visual subject, style, and composition details."
	case CreativeErrorCodeUnsupportedImage:
		return "One or more uploaded images or masks use an unsupported format or dimension. Replace them with standard PNG or JPEG files."
	case CreativeErrorCodeInvalidParams:
		return "The selected model rejected this parameter combination. Check dimensions, format, or generation options."
	case CreativeErrorCodeRateLimited:
		return "The image model channel is temporarily rate limited. Held quota has been released; try again shortly."
	case CreativeErrorCodeImageDownloadFailed:
		return "The generated image could not be retrieved from upstream storage. Held quota has been released."
	case CreativeErrorCodeImageResponseTooLarge:
		return "Upstream image response exceeds the platform size limit."
	case CreativeErrorCodeImageOutputTooLarge:
		return "Generated image exceeds the file size limit."
	case CreativeErrorCodeInvalidImageResponse:
		return "Invalid upstream image response."
	case CreativeErrorCodeInvalidImageOutput:
		return "The upstream service returned an incomplete or unreadable image payload. Held quota has been released."
	default:
		if statusCode == 429 {
			return "The image model channel is temporarily rate limited. Held quota has been released; try again shortly."
		}
		return "The upstream image service is temporarily unavailable. Held quota has been released."
	}
}

// SanitizeCreativeDiagnosticMessage strips HTML or JSON dumps, credentials,
// URLs, host literals, cloud project paths, and echoed user prompt substrings
// from rawMessage. Blank inputs or messages reduced entirely to redaction
// placeholders return empty text, and surviving text is capped at 280 runes.
func SanitizeCreativeDiagnosticMessage(rawMessage, prompt string) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(rawMessage, ""))
	if trimmed == "" {
		return ""
	}
	if looksLikeRawMarkupOrTrace(trimmed) {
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
	return truncateDiagnosticRunes(cleaned, maxCreativeDiagnosticRunes)
}

// looksLikeRawMarkupOrTrace reports whether text is an HTML error page, raw
// JSON container, or runtime stack dump unsuitable for user display.
func looksLikeRawMarkupOrTrace(value string) bool {
	lower := strings.ToLower(value)
	if strings.HasPrefix(lower, "<!doctype") ||
		strings.HasPrefix(lower, "<html") ||
		strings.HasPrefix(lower, "<head") ||
		strings.HasPrefix(lower, "<body") ||
		strings.Contains(lower, "</html>") ||
		strings.Contains(lower, "<title>502") ||
		strings.Contains(lower, "cloudflare") && strings.Contains(lower, "<div") {
		return true
	}
	if (strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}")) ||
		(strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]")) {
		return true
	}
	return strings.Contains(value, "Traceback (most recent call last)") ||
		strings.Contains(lower, "\ngoroutine ")
}

// stripPromptEchoes replaces case-insensitive occurrences of the user's prompt,
// its punctuated clauses, and sliding rune windows with [prompt]. Blank prompts
// or messages return message unchanged, and adjacent placeholders collapse into
// a single [prompt] marker.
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

// collectPromptEchoCandidates extracts the full prompt, whitespace-collapsed
// prompt, punctuated clauses of at least four runes, and ten-rune sliding
// windows. Candidates are deduplicated case-insensitively and sorted longest
// first so full-prompt matches replace text before shorter fragments run.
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

	// Scrub the complete user prompt even when it is a 2-rune CJK term.
	addWithMin(rawPrompt, 2)
	addWithMin(collapsedPrompt, 2)

	// Split on common ASCII and CJK sentence/quote delimiters to catch partial echoes.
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

	// Add sliding rune windows over whitespace-collapsed text so unpunctuated or
	// multi-line prompt excerpts flattened by upstream error messages are scrubbed.
	runes := []rune(collapsedPrompt)
	if len(runes) >= promptSlidingWindowRunes {
		step := promptSlidingWindowRunes / 2
		for start := 0; start+promptSlidingWindowRunes <= len(runes); start += step {
			addWithMin(string(runes[start:start+promptSlidingWindowRunes]), 3)
		}
		addWithMin(string(runes[len(runes)-promptSlidingWindowRunes:]), 3)
	}

	sort.Slice(candidates, func(i, j int) bool {
		return len(candidates[i]) > len(candidates[j])
	})
	return candidates
}

// replaceCaseInsensitiveLiteral replaces every case-folded match of needle in
// text with replacement without compiling user text into an unescaped pattern.
// Empty inputs return text unchanged, and Unicode case-folding length changes
// fall back to a quoted literal regular expression.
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
	// Fall back to byte-level EqualFold matching when Unicode case folding changes
	// rune count so indices never drift out of bounds.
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

// equalRuneSlice reports whether two equal-length rune slices match elementwise.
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

// collapseDiagnosticWhitespace replaces line breaks, tabs, and repeated spaces
// with single ASCII spaces.
func collapseDiagnosticWhitespace(value string) string {
	return strings.Join(strings.Fields(SanitizeCreativeMessage(value)), " ")
}

// truncateDiagnosticRunes bounds value to maxRunes Unicode code points and
// appends an ASCII ellipsis when truncated beyond three runes. Nonpositive
// maxRunes returns empty text, and shorter strings return unchanged.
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

// IsRetryableCreativeError returns the embedded retry decision when err wraps
// CreativeUpstreamError. Every other nonnil error permits the worker to apply
// its attempt limit; nil reports false.
//
// Callers represent no error with a nil interface and keep matched upstream
// error pointers nonnil. A typed nil upstream error matches errors.AsType but
// panics when this method reads its Retryable field.
func IsRetryableCreativeError(err error) bool {
	if upstreamErr, ok := errors.AsType[*CreativeUpstreamError](err); ok {
		return upstreamErr.Retryable
	}
	// Generic transport and serialization errors carry no explicit retry decision.
	// Let the worker count these failures and stop them at its configured attempt
	// limit before moving the task to funding release recovery.
	return err != nil
}
