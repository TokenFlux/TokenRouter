package upstream

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"

	"golang.org/x/image/webp"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// image_bytes.go decodes base64 image payloads, detects supported image
// signatures, and reads bounded response bodies.
// Image responses may encode their bytes with or without base64 padding.
// Base64 decoding detects a candidate MIME from file signatures. Final image
// delivery additionally verifies dimensions and container boundaries.

const (
	// Semantic and transport image error codes shared across upstream image
	// platforms, gateway/image classification, and Creative Studio.
	ImageContentPolicyBlocked = "CONTENT_POLICY_BLOCKED"          // upstream safety, moderation, or prohibited-content block
	ImageCopyrightBlocked     = "COPYRIGHT_OR_RECITATION_BLOCKED" // recitation, copyright, brand, or likeness restriction
	ImageModelNoImageReturned = "MODEL_NO_IMAGE_RETURNED"         // model returned text or NO_IMAGE without image bytes
	ImageUnsupportedInput     = "UNSUPPORTED_IMAGE_INPUT"         // reference image or mask MIME, dimensions, or format rejected
	ImageInvalidRequestParams = "INVALID_REQUEST_PARAMS"          // unsupported parameter combination rejected by upstream
	ImageRateLimited          = "RATE_LIMITED"                    // all eligible providers exhausted by 429 rate limits
	ImageUpstreamUnavailable  = "UPSTREAM_UNAVAILABLE"            // all eligible providers exhausted by 5xx or transport failures

	// Stable result failures occur after an accepted exchange. Never retry generation.
	ImageResponseTooLarge    = "IMAGE_RESPONSE_TOO_LARGE"
	ImageOutputTooLarge      = "IMAGE_OUTPUT_TOO_LARGE"
	ImageDownloadFailed      = "IMAGE_DOWNLOAD_FAILED"
	InvalidImageResponseCode = "INVALID_IMAGE_RESPONSE"
	InvalidImageOutputCode   = "INVALID_IMAGE_OUTPUT"
)

// ErrIncompleteImageCount means the exchange finished with fewer completed
// images than requested. Any completed files remain chargeable.
var ErrIncompleteImageCount = errors.New("upstream returned fewer images than requested")

// ImageFailure separates local protocol and size failures from transport errors.
type ImageFailure struct {
	cause   error  // optional codec classification for transport policy
	Code    string // stable result error
	Stage   string // failing operation
	Message string // safe client-facing explanation
}

// ImageResponse holds numeric diagnostics for one exchange. It never retains
// user text, credentials, a response body or an image URL.
type ImageResponse struct {
	HTTPStatus         int       `json:"upstream_status_code,omitempty"`
	ContentLength      *int64    `json:"content_length,omitempty"`
	BytesRead          int64     `json:"bytes_read"`
	ResponseLimitBytes int64     `json:"response_limit_bytes"`
	DecodedBytes       int64     `json:"decoded_bytes"`
	OutputLimitBytes   int64     `json:"output_limit_bytes"`
	Losses             []ir.Loss `json:"-"` // response-side omissions, without payloads
	Generated          bool      `json:"-"` // a complete hosted result has closed recovery, independent of delivery
	HasUsage           bool      `json:"-"` // includes an explicitly reported zero snapshot
}

// ReadLimitedBody reads at most limit bytes from a nonnil reader into new
// storage. Nonpositive limits select sixty-four MiB; reaching the limit
// returns the prefix successfully, so callers cannot infer truncation from the
// error result.
func ReadLimitedBody(body io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = 64 << 20
	}
	// Reaching this cap returns a prefix successfully. Callers needing oversize
	// rejection read an additional byte themselves instead of using this bounded helper.
	return io.ReadAll(io.LimitReader(body, limit))
}

// NewImageResponse resolves omitted budgets for isolated protocol consumers.
func NewImageResponse(limits protocol.ImageLimits) *ImageResponse {
	limits = limits.Resolved()
	return &ImageResponse{ResponseLimitBytes: limits.ResponseBytes, OutputLimitBytes: limits.OutputBytes}
}

// InspectImages applies transport budgets to borrowed codec spans. Keep
// protocol errors typed for the caller's retry and health policy.
func (r *ImageResponse) InspectImages(body []byte) (*images.Document, []byte, error) {
	if int64(len(body)) > r.ResponseLimitBytes {
		return nil, nil, ImageOverflow("convert")
	}
	doc, envelope, err := images.DecodeDocument(body)
	if err != nil {
		failure := InvalidImageResponse(err.Error())
		failure.cause = err
		return nil, nil, failure
	}
	if envelope != nil {
		return nil, envelope, nil
	}
	for _, item := range doc.Items {
		if _, err := r.CheckEncoded(item.InlineData()); err != nil {
			return nil, nil, err
		}
	}
	r.HasUsage = doc.HasUsage
	return doc, nil, nil
}

// RequireImageCount checks the delivery contract before reporting success.
// Zero expected means one. Callers retain observed units on failure.
func RequireImageCount(expected, completed int) error {
	if completed >= max(1, expected) {
		return nil
	}
	failure := InvalidImageResponse(ErrIncompleteImageCount.Error())
	failure.cause = ErrIncompleteImageCount
	return failure
}

// Decode decodes directly into one bounded file allocation. Encoded length
// excludes CR/LF and padding; decoding still checks the complete final quantum.
func (r *ImageResponse) Decode(encoded []byte) (images.Output, error) {
	length, err := r.CheckEncoded(encoded)
	if err != nil {
		return images.Output{}, err
	}
	codec := base64.RawStdEncoding
	if bytes.HasSuffix(bytes.TrimRight(encoded, "\r\n"), []byte("=")) {
		codec = base64.StdEncoding
	}
	dst := make([]byte, length)
	decoder := base64.NewDecoder(codec, bytes.NewReader(encoded))
	n, err := io.ReadFull(decoder, dst)
	var extra [1]byte
	if err == nil {
		count, tailErr := decoder.Read(extra[:])
		if count != 0 || !errors.Is(tailErr, io.EOF) {
			return images.Output{}, InvalidImageOutput("Upstream image data is not valid Base64")
		}
	}
	r.DecodedBytes = int64(n)
	if err != nil || n == 0 {
		return images.Output{}, InvalidImageOutput("Upstream image data is not valid Base64")
	}
	return images.Output{Bytes: dst, Mime: SniffImageMIME(dst)}, nil
}

// ImageDimensions reads a static image header without expanding its pixels.
// Upload validation and output delivery share the same geometry decoders.
func ImageDimensions(data []byte, mime string) (int, int, error) {
	var cfg image.Config
	var err error
	switch mime {
	case "image/webp":
		cfg, err = webp.DecodeConfig(bytes.NewReader(data))
	case "image/png", "image/jpeg":
		cfg, _, err = image.DecodeConfig(bytes.NewReader(data))
	default:
		return 0, 0, fmt.Errorf("unsupported image mime %s", mime)
	}
	return cfg.Width, cfg.Height, err
}

// DecodeOutput accepts only recognized files with a readable header and a
// bounded container. It never allocates a pixel buffer. Static terminators
// detect truncated transfers even when their headers have arrived intact.
func (r *ImageResponse) DecodeOutput(encoded []byte) (images.Output, error) {
	file, err := r.Decode(encoded)
	if err != nil {
		return images.Output{}, err
	}
	return r.ValidateOutput(file.Bytes)
}

// ValidateOutput checks downloaded and inline bytes under the same budget
// without a second Base64 representation or an expanded pixel buffer.
func (r *ImageResponse) ValidateOutput(data []byte) (images.Output, error) {
	r.DecodedBytes = int64(len(data))
	if r.DecodedBytes > r.OutputLimitBytes {
		return images.Output{}, &ImageFailure{Code: ImageOutputTooLarge, Stage: "decode", Message: "Generated image exceeds the file size limit"}
	}
	file := images.Output{Bytes: data, Mime: SniffImageMIME(data)}
	complete := false
	switch file.Mime {
	case "image/png":
		complete = bytes.HasSuffix(data, []byte("\x00\x00\x00\x00IEND\xaeB\x60\x82"))
	case "image/jpeg":
		complete = bytes.HasSuffix(data, []byte{0xff, 0xd9})
	case "image/webp":
		complete = uint64(binary.LittleEndian.Uint32(data[4:8]))+8 == uint64(len(data))
	case "image/gif":
		metadata, err := protocol.ParseGIFMetadata(data)
		if err != nil {
			return images.Output{}, InvalidImageOutput("Upstream returned an incomplete GIF")
		}
		file.Size = fmt.Sprintf("%dx%d", metadata.Width, metadata.Height)
		file.FrameCount = metadata.FrameCount
		return file, nil
	}
	width, height, err := ImageDimensions(data, file.Mime)
	if !complete || err != nil || width <= 0 || height <= 0 {
		return images.Output{}, InvalidImageOutput("Upstream returned invalid image data")
	}
	file.Size = fmt.Sprintf("%dx%d", width, height)
	return file, nil
}

// CheckEncoded guards large passthrough values without decoding or rewriting them.
func (r *ImageResponse) CheckEncoded(encoded []byte) (int, error) {
	size := len(encoded) - bytes.Count(encoded, []byte("\n")) - bytes.Count(encoded, []byte("\r"))
	tail := bytes.TrimRight(encoded, "\r\n")
	for range 2 {
		if len(tail) == 0 || tail[len(tail)-1] != '=' {
			break
		}
		size--
		tail = bytes.TrimRight(tail[:len(tail)-1], "\r\n")
	}
	n := base64.RawStdEncoding.DecodedLen(size)
	if int64(n) > r.OutputLimitBytes {
		return 0, &ImageFailure{Code: ImageOutputTooLarge, Stage: "decode", Message: "Generated image exceeds the file size limit"}
	}
	return n, nil
}

// SniffImageMIME reports PNG, JPEG, WebP, or GIF from the recognized leading byte
// signatures. Unknown or insufficient bytes return empty; this signature check
// does not decode or validate a complete image.
func SniffImageMIME(data []byte) string {
	// These short signature checks supply output labels for the image consumer;
	// they accept matching prefixes even when the rest of the payload is malformed.
	if len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") {
		return "image/gif"
	}
	if len(data) >= 8 && data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G' {
		return "image/png"
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp"
	}
	return ""
}

// Error exposes only the static diagnostic.
func (e *ImageFailure) Error() string { return e.Message }

// Unwrap preserves the codec diagnosis without exposing response bytes.
func (e *ImageFailure) Unwrap() error { return e.cause }

// InvalidImageResponse identifies malformed successful responses.
func InvalidImageResponse(message string) *ImageFailure {
	return &ImageFailure{Code: InvalidImageResponseCode, Stage: "parse", Message: message}
}

// ImageDownloadFailure never includes the signed URL or underlying network error.
func ImageDownloadFailure() *ImageFailure {
	return &ImageFailure{Code: ImageDownloadFailed, Stage: "download", Message: "Failed to download upstream image output"}
}

// InvalidImageOutput identifies invalid encoded or decoded files.
func InvalidImageOutput(message string) *ImageFailure {
	return &ImageFailure{Code: InvalidImageOutputCode, Stage: "decode", Message: message}
}

// ImageOverflow identifies a complete document, frame or aggregate overflow.
func ImageOverflow(stage string) *ImageFailure {
	return &ImageFailure{Code: ImageResponseTooLarge, Stage: stage, Message: "Upstream response too large"}
}

// Detail records measured byte counts. At overflow the count is a lower bound.
func (r *ImageResponse) Detail(stage string) string {
	data, _ := json.Marshal(struct {
		*ImageResponse
		Stage string `json:"failure_stage"`
	}{r, stage})
	return string(data)
}

// Observe keeps compressed lengths for diagnostics only. They cannot bound
// the decoded bytes returned by the HTTP transport.
func (r *ImageResponse) Observe(resp *http.Response) {
	r.HTTPStatus = resp.StatusCode
	if resp.ContentLength > 0 || resp.ContentLength == 0 && resp.Header.Get("Content-Length") == "0" {
		n := resp.ContentLength
		r.ContentLength = &n
	}
}

// Read requires a complete body. The extra byte detects chunked or decompressed
// overflow without making a truncated prefix available to protocol parsers.
// @project-doc docs/interfaces/configuration.md#image_response_limits
func (r *ImageResponse) Read(resp *http.Response) ([]byte, error) {
	body, err := r.ReadWithPartial(resp)
	if err != nil {
		return nil, err
	}
	return body, nil
}

// ReadWithPartial preserves bounded bytes on transport failure for a worker
// that can recover complete SSE frames. Size and protocol failures never
// expose a partial document.
func (r *ImageResponse) ReadWithPartial(resp *http.Response) ([]byte, error) {
	r.Observe(resp)
	limit := r.ResponseLimitBytes
	n := resp.ContentLength
	if resp.Uncompressed || resp.Header.Get("Content-Encoding") != "" {
		n = -1
	}
	if n > limit {
		return nil, ImageOverflow("read")
	}
	// Probe the byte after the declared body separately. A transport error
	// after the last data byte must not be mistaken for a clean EOF.
	if n > 0 {
		b := make([]byte, int(n))
		got, err := io.ReadFull(resp.Body, b)
		r.BytesRead = int64(got)
		if err != nil {
			return b[:got], err
		}
		var probe [1]byte
		extra, err := io.ReadFull(resp.Body, probe[:])
		r.BytesRead += int64(extra)
		if errors.Is(err, io.EOF) {
			return b, nil
		}
		if err != nil {
			return b, err
		}
		if r.BytesRead > limit {
			return nil, ImageOverflow("read")
		}
		return nil, InvalidImageResponse("Upstream image exceeds its declared content length")
	}
	var buf bytes.Buffer
	count, err := buf.ReadFrom(io.LimitReader(resp.Body, limit+1))
	r.BytesRead = count
	if count > limit {
		return nil, ImageOverflow("read")
	}
	if err != nil {
		return buf.Bytes(), err
	}
	return buf.Bytes(), nil
}
