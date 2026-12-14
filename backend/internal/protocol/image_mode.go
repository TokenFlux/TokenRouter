package protocol

// image_mode.go defines transport modes and independent image response budgets.
// A provider declares these capabilities separately for generation and editing.
// The client response mode remains independent so adapters can convert a single
// upstream execution into the representation requested by the client.

const (
	// DefaultImageOutputBytes includes container overhead above 8192² RGBA8.
	DefaultImageOutputBytes = 264 << 20
	// ImageEnvelopeBytes reserves space for metadata beyond a single Base64 image.
	ImageEnvelopeBytes = 4 << 20
	// DefaultImageResponseBytes bounds the full envelope, even with multiple images.
	DefaultImageResponseBytes = (DefaultImageOutputBytes+2)/3*4 + ImageEnvelopeBytes

	// ImageModeBoth follows the client, while the single-mode values select the
	// only request representation accepted by the configured Images endpoint.
	ImageModeBoth         ImageStreamMode = "both"
	ImageModeNonStreaming ImageStreamMode = "non_streaming"
	ImageModeStreaming    ImageStreamMode = "streaming"
)

// ImageLimits applies to image generation and editing, independently of text responses.
type ImageLimits struct {
	OutputBytes   int64 // single decoded file
	ResponseBytes int64 // complete JSON, SSE event or retained collection
}

// ImageStreamMode identifies the accepted request modes of one Images endpoint.
type ImageStreamMode string

// Resolved fills omitted limits for adapters created without application configuration.
func (l ImageLimits) Resolved() ImageLimits {
	if l.OutputBytes <= 0 {
		l.OutputBytes = DefaultImageOutputBytes
	}
	if l.ResponseBytes <= 0 {
		l.ResponseBytes = DefaultImageResponseBytes
	}
	return l
}

// Valid reports whether the mode is a supported stored capability value.
func (m ImageStreamMode) Valid() bool {
	return m == ImageModeBoth || m == ImageModeNonStreaming || m == ImageModeStreaming
}

// UpstreamStream selects an upstream mode from the client request and capability.
// Empty mode values follow the client before request construction, matching the
// default used when older providers have no endpoint mode configuration.
func (m ImageStreamMode) UpstreamStream(clientStream bool) bool {
	switch m {
	case ImageModeStreaming:
		return true
	case ImageModeNonStreaming:
		return false
	default:
		return clientStream
	}
}
