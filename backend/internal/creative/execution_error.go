package creative

import (
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// execution_error.go supplies Creative Studio's held-quota diagnostic copy
// on top of gateway/image and upstream image error codes.

// CreativeImageResultError identifies a failed image download or decode after
// an upstream response arrived.
func CreativeImageResultError(code, message string) *gatewayimage.UpstreamError {
	return withCreativeDefaultMessage(gatewayimage.ImageResultError(code, message), message == "")
}

func withCreativeDefaultMessage(err *gatewayimage.UpstreamError, useDefault bool) *gatewayimage.UpstreamError {
	if err != nil && useDefault {
		err.Message = DefaultCreativeErrorMessage(err.Code, err.StatusCode)
	}
	return err
}

// DefaultCreativeErrorMessage returns Creative Studio diagnostic copy when an
// upstream error response lacks usable user-facing explanation.
func DefaultCreativeErrorMessage(code string, statusCode int) string {
	switch code {
	case upstream.ImageRateLimited:
		return "The image model channel is temporarily rate limited. Held quota has been released; try again shortly."
	case upstream.ImageDownloadFailed:
		return "The generated image could not be retrieved from upstream storage. Held quota has been released."
	case upstream.InvalidImageOutputCode:
		return "The upstream service returned an incomplete or unreadable image payload. Held quota has been released."
	case upstream.ImageUpstreamUnavailable, "":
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
