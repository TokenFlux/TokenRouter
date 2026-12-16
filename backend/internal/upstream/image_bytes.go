package upstream

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// image_bytes.go decodes base64 image payloads, detects supported image
// signatures, and reads bounded response bodies.
// Image responses may encode their bytes with or without base64 padding.
// Incremental decoding selects the padding mode and detects PNG, JPEG, WebP or GIF from a
// short signature check; unknown bytes retain the PNG default used by image
// response consumers.

// Stable result failures occur after an accepted exchange. Never retry generation.
const (
	ImageResponseTooLarge    = "IMAGE_RESPONSE_TOO_LARGE"
	ImageOutputTooLarge      = "IMAGE_OUTPUT_TOO_LARGE"
	ImageDownloadFailed      = "IMAGE_DOWNLOAD_FAILED"
	InvalidImageResponseCode = "INVALID_IMAGE_RESPONSE"
	InvalidImageOutputCode   = "INVALID_IMAGE_OUTPUT"
)

// ImageFailure separates local protocol and size failures from transport errors.
type ImageFailure struct {
	Code    string // stable result error
	Stage   string // failing operation
	Message string // safe client-facing explanation
}

// ImageResponse holds numeric diagnostics for one exchange. It never retains
// user text, credentials, a response body or an image URL.
type ImageResponse struct {
	HTTPStatus         int    `json:"upstream_status_code,omitempty"`
	ContentLength      *int64 `json:"content_length,omitempty"`
	BytesRead          int64  `json:"bytes_read"`
	ResponseLimitBytes int64  `json:"response_limit_bytes"`
	DecodedBytes       int64  `json:"decoded_bytes"`
	OutputLimitBytes   int64  `json:"output_limit_bytes"`
	HasUsage           bool   `json:"-"` // includes an explicitly reported zero snapshot
}

// DecodedImage holds decoded payload bytes and the MIME label selected for
// them.
type DecodedImage struct {
	Bytes []byte // decoded image payload bytes
	Mime  string // selected image MIME type
}

// ImageOutput carries one indexed image payload returned by a platform
// executor.
type ImageOutput struct {
	Index int    // image response output index
	Bytes []byte // returned image payload bytes
	Mime  string // returned image MIME type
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

// DecodeBase64Image accepts both padded and raw standard Base64.
func DecodeBase64Image(raw string) (DecodedImage, error) {
	return NewImageResponse(protocol.ImageLimits{}).Decode([]byte(raw))
}

// NewImageResponse resolves omitted budgets for isolated protocol consumers.
func NewImageResponse(limits protocol.ImageLimits) *ImageResponse {
	limits = limits.Resolved()
	return &ImageResponse{ResponseLimitBytes: limits.ResponseBytes, OutputLimitBytes: limits.OutputBytes}
}

// Decode decodes directly into one bounded file allocation. Encoded length
// excludes CR/LF and padding; decoding still checks the complete final quantum.
func (r *ImageResponse) Decode(encoded []byte) (DecodedImage, error) {
	length, err := r.CheckEncoded(encoded)
	if err != nil {
		return DecodedImage{}, err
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
			return DecodedImage{}, InvalidImageOutput("Upstream image data is not valid Base64")
		}
	}
	r.DecodedBytes = int64(n)
	if err != nil || n == 0 {
		return DecodedImage{}, InvalidImageOutput("Upstream image data is not valid Base64")
	}
	mime := SniffImageMIME(dst)
	if mime == "" {
		mime = "image/png"
	}
	return DecodedImage{Bytes: dst, Mime: mime}, nil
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
			return nil, err
		}
		var probe [1]byte
		extra, err := io.ReadFull(resp.Body, probe[:])
		r.BytesRead += int64(extra)
		if errors.Is(err, io.EOF) {
			return b, nil
		}
		if err != nil {
			return nil, err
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
		return nil, err
	}
	return buf.Bytes(), nil
}
