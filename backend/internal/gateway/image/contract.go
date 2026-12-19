package image

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// contract.go defines shared image execution contracts, provider catalogue
// interfaces, and normalization helpers used by gateway image execution and
// Creative Studio without introducing a reverse import from gateway onto the
// creative package.

const (
	// PlatformOpenAI identifies OpenAI-family image execution providers.
	PlatformOpenAI = capability.PlatformOpenAI
	// PlatformGemini identifies Gemini/Vertex image execution providers.
	PlatformGemini = capability.PlatformGemini
	// PlatformGrok identifies xAI Grok image execution providers.
	PlatformGrok = capability.PlatformGrok

	// OperationGenerate creates new images from a text prompt.
	OperationGenerate = "generate"
	// OperationEdit transforms one or more reference images using a prompt.
	OperationEdit = "edit"
	// OperationInpaint edits masked regions of a reference image.
	OperationInpaint = "inpaint"

	maxSanitizedMessageChars = 500 // maximum public message length in runes
)

// ErrExecutionPending requests a short requeue when provider concurrency
// admission is temporarily unavailable.
var ErrExecutionPending = errors.New("creative execution is pending concurrency admission")

// Output aliases the shared indexed image bytes and MIME returned by
// platform execution.
type Output = upstream.ImageOutput

// InputImage pairs caller-owned image bytes with the MIME label used by
// provider request builders.
type InputImage struct {
	// Bytes remains caller-owned through normalization, which retains the same
	// storage. Keep it stable until request construction and transient saving
	// finish reading the image.
	Bytes []byte // caller supplied image byte buffer
	Mime  string // source image MIME label
}

// Task carries the persistent execution metadata subset required by gateway
// image routing, IR construction, and Ops diagnostics.
type Task struct {
	RunID                string // public task identifier
	UserID               int64  // authenticated task owner identifier
	GroupID              int64  // saved target group identifier
	APIKeyID             int64  // managed execution key identifier
	Platform             string // optional pinned execution platform
	Model                string // normalized public request model
	RequestedModel       string // supplied request model spelling
	Operation            string // image operation name
	RequestedOutputCount int    // requested output count
	ImageSize            string // selected image size tier or pixel preset
	AspectRatio          string // selected image aspect ratio
	ResponseMIMEType     string // saved default response MIME
	FrameCount           int    // requested animation frame count
	FrameDurationMS      int    // milliseconds per animation frame
}

// TaskPayload stores plaintext execution input temporarily with references to
// separately stored media. Sources and Mask are excluded from JSON and rebuilt
// before provider execution.
type TaskPayload struct {
	FrameCount      int `json:"frame_count,omitempty"`       // requested animation frame count
	FrameDurationMS int `json:"frame_duration_ms,omitempty"` // milliseconds per animation frame

	RunID              string `json:"run_id"`                       // public task identifier
	UserID             int64  `json:"user_id"`                      // authenticated task owner identifier
	GroupID            int64  `json:"group_id"`                     // saved target group identifier
	APIKeyID           int64  `json:"api_key_id"`                   // managed execution key identifier
	Model              string `json:"model"`                        // normalized public request model
	Operation          string `json:"operation"`                    // image operation name
	Prompt             string `json:"prompt"`                       // trimmed plaintext execution prompt
	ImageSize          string `json:"image_size"`                   // selected image size tier
	AspectRatio        string `json:"aspect_ratio"`                 // selected image aspect ratio
	Background         string `json:"background,omitempty"`         // selected image background option
	ThinkingLevel      string `json:"thinking_level,omitempty"`     // selected image reasoning option
	Quality            string `json:"quality,omitempty"`            // selected image quality option
	OutputFormat       string `json:"output_format,omitempty"`      // requested output format token
	OutputCompression  *int   `json:"output_compression,omitempty"` // JPEG or WebP compression 0..100
	Complexity         string `json:"complexity,omitempty"`         // requested scene planning complexity level
	Style              string `json:"style,omitempty"`              // requested image style option
	InputFidelity      string `json:"input_fidelity,omitempty"`     // reference image fidelity level
	SourceCount        int    `json:"source_count"`                 // separately stored input image count
	HasMask            bool   `json:"has_mask"`                     // separately stored mask presence flag
	RequestFingerprint string `json:"request_fingerprint"`          // SHA-256 normalized request digest

	Sources []InputImage `json:"-"` // loaded execution source image values
	Mask    *InputImage  `json:"-"` // optional loaded mask image value
}

// TokenUsage captures observed or estimated multimodal token counts for a
// single generation request and all its outputs.
type TokenUsage struct {
	InputTokens          int  // uncached aggregate prompt tokens
	OutputTokens         int  // aggregate text, reasoning, and image output tokens
	CacheReadTokens      int  // aggregate cache-read prompt tokens
	ImageInputTokens     int  // image-modality subset of input tokens
	ImageOutputTokens    int  // image-modality subset of output tokens
	ImageCacheReadTokens int  // image-modality cached subset
	HasUsage             bool // true for populated usage metadata
}

// ExecuteResult contains the selected provider's image outputs, final route
// attribution, and observed token usage.
type ExecuteResult struct {
	ServedImageQuality string     // explicit quality evidence from the upstream receipt
	Outputs            []Output   // normalized provider image result values
	ProviderID         int64      // final executing provider identifier
	Platform           string     // final executing provider platform
	UpstreamModel      string     // final model submitted to upstream provider
	ReferenceModel     string     // resolved profile reference model identity
	ServiceTier        string     // observed or forwarded billing service tier
	Usage              TokenUsage // observed upstream multimodal token usage
	ProviderCost       float64    // reported provider cost metadata
}

// CatalogProvider supplies a provider's scheduling state, platform, model
// mappings, and protocol capabilities for image catalogue discovery.
type CatalogProvider interface {
	SupportsImageGIF(protocol.ProtocolID) bool
	PlatformID() string
	ResolveProtocol(protocol.ProtocolID, map[protocol.ProtocolID][]protocol.ProtocolID, protocol.ImageIntent) (protocol.ProtocolID, bool)
	IsSchedulable() bool
	GetModelMapping() map[string]string
	GetConfiguredRequestModels() []string
	ResolveMappedModel(string) (string, bool)
	IsModelSupported(string) bool
}

// BeforeAttemptFunc runs synchronously right before dispatching an upstream
// image attempt so callers can persist the actual selected provider identity
// before network I/O begins (including after in-turn failover).
type BeforeAttemptFunc func(ctx context.Context, providerID int64, platform string) error

type beforeAttemptKey struct{}

type executionRoutesKey struct{}

// HasPositiveTokens reports whether any of the six multimodal token buckets
// carries a positive token count.
func (u TokenUsage) HasPositiveTokens() bool {
	return u.InputTokens > 0 ||
		u.OutputTokens > 0 ||
		u.CacheReadTokens > 0 ||
		u.ImageInputTokens > 0 ||
		u.ImageOutputTokens > 0 ||
		u.ImageCacheReadTokens > 0
}

// WithBeforeAttempt attaches fn to ctx for downstream image runners.
func WithBeforeAttempt(ctx context.Context, fn BeforeAttemptFunc) context.Context {
	if ctx == nil || fn == nil {
		return ctx
	}
	return context.WithValue(ctx, beforeAttemptKey{}, fn)
}

// BeforeAttemptFromContext returns any BeforeAttemptFunc stored on ctx.
func BeforeAttemptFromContext(ctx context.Context) BeforeAttemptFunc {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(beforeAttemptKey{}).(BeforeAttemptFunc)
	return fn
}

// WithExecutionRoutes attaches a precomputed execution route slice to ctx so
// execution can reuse routes resolved during admission without recomputing them.
func WithExecutionRoutes(ctx context.Context, routes []OperationRoute) context.Context {
	if ctx == nil || len(routes) == 0 {
		return ctx
	}
	return context.WithValue(ctx, executionRoutesKey{}, routes)
}

// ExecutionRoutesFromContext returns any precomputed route slice stored on ctx.
func ExecutionRoutesFromContext(ctx context.Context) ([]OperationRoute, bool) {
	if ctx == nil {
		return nil, false
	}
	routes, ok := ctx.Value(executionRoutesKey{}).([]OperationRoute)
	return routes, ok && len(routes) > 0
}

// OperationsForPlatform returns the image operations supported natively by the
// given platform family.
func OperationsForPlatform(platform string) []string {
	switch strings.TrimSpace(platform) {
	case PlatformOpenAI:
		return []string{OperationGenerate, OperationEdit, OperationInpaint}
	case PlatformGemini, PlatformGrok:
		return []string{OperationGenerate, OperationEdit}
	default:
		return nil
	}
}

// OutputFormatFromMIME returns the normalized lowercase output format token
// ("png", "jpeg", "webp", or "gif") for the supplied MIME label.
func OutputFormatFromMIME(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg", "image/jpg":
		return "jpeg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	default:
		return "png"
	}
}

// SanitizeMessage strips control characters and invalid UTF-8 sequences and
// caps the returned string at 500 runes.
func SanitizeMessage(message string) string {
	message = strings.TrimSpace(message)
	message = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' || (r >= 0x20 && r != 0x7f) {
			return r
		}
		return ' '
	}, message)
	if !utf8.ValidString(message) {
		message = strings.ToValidUTF8(message, "?")
	}
	runes := []rune(message)
	if len(runes) > maxSanitizedMessageChars {
		message = string(runes[:maxSanitizedMessageChars])
	}
	return message
}
