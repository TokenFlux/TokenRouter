package creative

import gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"

// execution_error.go aliases the shared gateway/image failure classification
// and zero-prompt-retention diagnostic helpers while keeping Creative Studio's
// held-quota copy on DefaultCreativeErrorMessage.

const (
	CreativeErrorCodeContentPolicyBlocked  = gatewayimage.ErrorCodeContentPolicyBlocked
	CreativeErrorCodeCopyrightBlocked      = gatewayimage.ErrorCodeCopyrightBlocked
	CreativeErrorCodeModelNoImage          = gatewayimage.ErrorCodeModelNoImage
	CreativeErrorCodeUnsupportedImage      = gatewayimage.ErrorCodeUnsupportedImage
	CreativeErrorCodeInvalidParams         = gatewayimage.ErrorCodeInvalidParams
	CreativeErrorCodeRateLimited           = gatewayimage.ErrorCodeRateLimited
	CreativeErrorCodeUpstreamUnavailable   = gatewayimage.ErrorCodeUpstreamUnavailable
	CreativeErrorCodeImageDownloadFailed   = gatewayimage.ErrorCodeImageDownloadFailed
	CreativeErrorCodeImageResponseTooLarge = gatewayimage.ErrorCodeImageResponseTooLarge
	CreativeErrorCodeImageOutputTooLarge   = gatewayimage.ErrorCodeImageOutputTooLarge
	CreativeErrorCodeInvalidImageResponse  = gatewayimage.ErrorCodeInvalidImageResponse
	CreativeErrorCodeInvalidImageOutput    = gatewayimage.ErrorCodeInvalidImageOutput
)

// CreativeUpstreamError aliases the shared gateway/image classified upstream error.
type CreativeUpstreamError = gatewayimage.UpstreamError

// CreativeImageResultError identifies a failed image download or decode after
// an upstream response arrived.
func CreativeImageResultError(code, message string) *CreativeUpstreamError {
	return withCreativeDefaultMessage(gatewayimage.ImageResultError(code, message), message == "")
}

// CreativeNonRetryableError formats a nonretryable execution failure with
// credential and URL redaction applied to the formatted message.
func CreativeNonRetryableError(format string, args ...any) *CreativeUpstreamError {
	return gatewayimage.NonRetryableError(format, args...)
}

// CreativeHTTPStatusError classifies HTTP and transport failures into stable
// diagnostic codes while sanitizing any upstream message without prompt context.
func CreativeHTTPStatusError(statusCode int, message string) *CreativeUpstreamError {
	return ClassifyCreativeUpstreamFailure(statusCode, "", "", message, "", statusCode == 0 || statusCode == 429 || statusCode >= 500)
}

// ClassifyCreativeUpstreamFailure maps upstream HTTP status, protocol error
// code/type, and raw message text to a sanitized CreativeUpstreamError.
func ClassifyCreativeUpstreamFailure(
	statusCode int,
	upstreamCode string,
	upstreamType string,
	rawMessage string,
	prompt string,
	retryableHint bool,
) *CreativeUpstreamError {
	classified := gatewayimage.ClassifyUpstreamFailure(statusCode, upstreamCode, upstreamType, rawMessage, prompt, retryableHint)
	return withCreativeDefaultMessage(classified, classified.Message == gatewayimage.DefaultErrorMessage(classified.Code, classified.StatusCode))
}

func withCreativeDefaultMessage(err *CreativeUpstreamError, useDefault bool) *CreativeUpstreamError {
	if err != nil && useDefault {
		err.Message = DefaultCreativeErrorMessage(err.Code, err.StatusCode)
	}
	return err
}

// DefaultCreativeErrorMessage returns Creative Studio diagnostic copy when an
// upstream error response lacks usable user-facing explanation.
func DefaultCreativeErrorMessage(code string, statusCode int) string {
	switch code {
	case CreativeErrorCodeRateLimited:
		return "The image model channel is temporarily rate limited. Held quota has been released; try again shortly."
	case CreativeErrorCodeImageDownloadFailed:
		return "The generated image could not be retrieved from upstream storage. Held quota has been released."
	case CreativeErrorCodeInvalidImageOutput:
		return "The upstream service returned an incomplete or unreadable image payload. Held quota has been released."
	case CreativeErrorCodeUpstreamUnavailable, "":
		if statusCode == 429 {
			return "The image model channel is temporarily rate limited. Held quota has been released; try again shortly."
		}
		return "The upstream image service is temporarily unavailable. Held quota has been released."
	default:
		if msg := gatewayimage.DefaultErrorMessage(code, statusCode); msg != gatewayimage.DefaultErrorMessage("", 0) {
			return msg
		}
		if statusCode == 429 {
			return "The image model channel is temporarily rate limited. Held quota has been released; try again shortly."
		}
		return "The upstream image service is temporarily unavailable. Held quota has been released."
	}
}

// SanitizeCreativeDiagnosticMessage strips HTML or JSON dumps, credentials,
// URLs, host literals, cloud project paths, and echoed user prompt substrings.
func SanitizeCreativeDiagnosticMessage(rawMessage, prompt string) string {
	return gatewayimage.SanitizeDiagnosticMessage(rawMessage, prompt)
}

// IsRetryableCreativeError reports whether err permits worker retry.
func IsRetryableCreativeError(err error) bool {
	return gatewayimage.IsRetryableError(err)
}
