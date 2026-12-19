package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// openai_resources.go adapts user and image concurrency admission to OpenAI
// HTTP error output.
// OpenAI HTTP entries share user concurrency and a process-local image limit.
// User admission returns cleanup bound to the arriving request context, while
// image admission can bypass limiting or reject with the protocol's streaming
// error format according to startup settings.

const imageConcurrencyLimitMessage = "Image generation concurrency limit exceeded, please retry later"

// OpenAIImageAdmissionOptions configures process-local admission for
// image-generation requests. The limiter bypasses admission when disabled or
// when Limit is nonpositive.
type OpenAIImageAdmissionOptions struct {
	Enabled bool // image admission enabled flag
	Limit   int  // concurrent image-request ceiling
	Wait    bool // full-limit waiting enabled flag
	// Timeout bounds a waiting acquisition. The image limiter rejects
	// waiting requests when this duration is nonpositive, even if no wait
	// has occurred.
	Timeout    time.Duration
	MaxWaiting int // positive waiting-request ceiling
}

// OpenAIHTTPResources exposes app-owned user concurrency and process-local
// image admission.
type OpenAIHTTPResources struct {
	Concurrency *ConcurrencyHelper                 // shared user-slot admission helper
	Images      *scheduler.ImageConcurrencyLimiter // process-local image-slot admission limiter
	// ImageOptions supplies the limiter's startup rules. A nil value
	// bypasses image admission, independently of whether Images has been
	// installed.
	ImageOptions *OpenAIImageAdmissionOptions
}

// AcquireUser waits for a user slot and returns its release callback on
// success. It derives the inbound client protocol from the request context to
// choose the matching SSE heartbeat format and error envelope, delegating to
// AcquireUserForProtocol. Cancellation also releases the slot.
func (r *OpenAIHTTPResources) AcquireUser(c *gin.Context, userID int64, limit int, stream bool, started *bool, log *zap.Logger) (func(), bool) {
	source, _ := requeststate.ClientProtocolFromContext(c.Request.Context())
	return r.AcquireUserForProtocol(c, source, userID, limit, stream, started, log, nil)
}

// AcquireUserForProtocol waits for a user slot using the SSE heartbeat format
// and error writer for source. When writeError is nil, failures are formatted
// using source's protocol envelope (Anthropic Messages, Google Gemini, or
// OpenAI). Cancellation releases the acquired slot.
func (r *OpenAIHTTPResources) AcquireUserForProtocol(
	c *gin.Context,
	source protocol.ProtocolID,
	userID int64,
	limit int,
	stream bool,
	started *bool,
	log *zap.Logger,
	writeError func(status int, kind, code, message string),
) (func(), bool) {
	ctx := c.Request.Context()
	helper := r.Concurrency.ForProtocol(source)
	release, err := helper.AcquireUserSlotWithWait(c, userID, limit, stream, started)
	if err != nil {
		if log != nil {
			log.Warn("openai.user_slot_acquire_failed", zap.String("protocol", string(source)), zap.Error(err))
		}
		status, kind, code, message := ConcurrencyErrorResponse(err, "user")
		if writeError != nil {
			writeError(status, kind, code, message)
		} else {
			writeUserSlotError(c, source, status, kind, code, started != nil && *started, message)
		}
		return nil, false
	}
	// Bind cleanup to the context captured before waiting, so disconnects
	// can release user capacity while repeated completion cleanup remains
	// harmless.
	return scheduler.WrapRelease(ctx, scheduler.ReleaseOnCancel, release), true
}

func writeUserSlotError(c *gin.Context, source protocol.ProtocolID, status int, kind, code string, started bool, message string) {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		DefaultOpenAIErrorOutput().writeAnthropicStreamingErrorWithCode(c, status, kind, code, message, started)
	case protocol.ProtocolGeminiGenerateContent:
		WriteGoogleError(c, status, message)
	default:
		DefaultOpenAIErrorOutput().WriteStreamingErrorWithCode(c, status, kind, code, message, started, false)
	}
}

// AcquireImage obtains an image slot using the request context and startup
// limits. Missing resource, limiter, or options bypasses admission with a nil
// release. Callers invoke a returned release after image work ends; rejection
// writes 429.
func (r *OpenAIHTTPResources) AcquireImage(c *gin.Context, started bool) (func(), bool) {
	release, ok := r.acquireImageSlot(c.Request.Context(), true)
	if ok {
		return release, true
	}
	DefaultOpenAIErrorOutput().StreamError(c, http.StatusTooManyRequests, "rate_limit_error", imageConcurrencyLimitMessage, started)
	return nil, false
}

// acquireImageSlot shares one limit across Images, Responses and Gemini.
// Late discovery must not queue while holding user and provider slots.
func (r *OpenAIHTTPResources) acquireImageSlot(ctx context.Context, canWait bool) (func(), bool) {
	if r == nil || r.Images == nil || r.ImageOptions == nil {
		return nil, true
	}
	o := r.ImageOptions
	return r.Images.Acquire(ctx, o.Enabled, o.Limit, canWait && o.Wait, o.Timeout, o.MaxWaiting)
}
