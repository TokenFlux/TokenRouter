package upstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// image_request_parse.go parses image generation and editing requests into
// forwarding, moderation, and routing evidence.
// Native routes keep the original request, including unknown members. IR
// routes borrow validated uploads. Oversized parts must never reach moderation
// or an image encoder as truncated payloads.

// These endpoint paths and the per-part read bound select supported image
// request forms and limit retained multipart payload storage.
const (
	OpenAIImagesGenerationsEndpoint = "/v1/images/generations" // image generation endpoint path
	OpenAIImagesEditsEndpoint       = "/v1/images/edits"       // image editing endpoint path
	OpenAIImageMaxUploadPartSize    = 20 << 20                 // 20 MiB per named multipart part
)

var (
	// ErrImagePartTooLarge rejects incomplete uploads before review or billing.
	ErrImagePartTooLarge = errors.New("image multipart part exceeds 20 MiB")

	// gifControlNames lists the JSON member names whose duplication can alter
	// animated GIF eligibility or hosted image tool parsing.
	gifControlNames = [...]string{
		"output_format",
		"frame_count",
		"frame_duration_ms",
		"stream",
		"partial_images",
		"output_compression",
		"mask",
		"input_image_mask",
		"tools",
		"type",
		"model",
		"action",
		"n",
	}
)

// ImageRequest retains parsed image options and shared input storage for
// gateway consumers.
type ImageRequest struct {
	ir.ImageOptions           // canonical controls shared by JSON and multipart
	Endpoint        string    // normalized native path
	ContentType     string    // original request MIME type
	Multipart       bool      // preserve native upload encoding
	Model           string    // client model before provider mapping
	Prompt          string    // validated instruction
	Stream          bool      // client stream preference
	SizeTier        string    // billing classification
	HasMask         bool      // includes explicit mask control for GIF policy
	References      []ir.Part // ordered references, borrowing upload bytes
	Extra           ir.Extra  // unmodeled fields for conversion loss accounting
	// Body borrows the original input slice supplied to ParseImageRequest.
	// Keep its bytes stable while forwarding or retained request consumers use it.
	Body     []byte // shared original request bytes
	BodyHash string `json:"-"` // hexadecimal truncated body SHA-256
}

// ModerationBody returns new JSON bytes containing a trimmed prompt, nonblank
// URL references, and encoded image uploads. Nil requests, empty moderation
// content, or marshaling errors return nil; upload data URLs come from
// ModerationDataURL.
func (r *ImageRequest) ModerationBody() []byte {
	if r == nil {
		return nil
	}
	payload := map[string]any{}
	if prompt := strings.TrimSpace(r.Prompt); prompt != "" {
		payload["prompt"] = prompt
	}
	images := r.moderationImages()
	if len(images) > 0 {
		payload["images"] = images
	}
	if len(payload) == 0 {
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		// Moderation callers interpret nil as absent extracted content. Keep the
		// same result on encoding failure rather than returning a partial
		// moderation payload.
		return nil
	}
	return body
}

// moderationImages keeps the same reference order used for editing and
// appends the optional mask last. Uploaded bytes remain borrowed until review.
func (r *ImageRequest) moderationImages() []map[string]string {
	images := make([]map[string]string, 0, len(r.References)+1)
	add := func(m *ir.Media) {
		if m == nil {
			return
		}
		var url string
		switch m.Source {
		case ir.MediaSourceURL:
			url = m.Data
		case ir.MediaSourceBase64:
			url = protocol.ImageData{Encoded: m.Data}.DataURL(m.MIME)
		case ir.MediaSourceBytes:
			url = ImageUpload{ContentType: m.MIME, Data: m.Bytes}.ModerationDataURL()
		}
		if url != "" {
			images = append(images, map[string]string{"image_url": url})
		}
	}
	for _, p := range r.References {
		add(p.Media)
	}
	add(r.Mask)
	return images
}

// IsEdits reports whether Endpoint exactly equals the normalized image-edit
// path. Nil requests return false; callers normalize the endpoint before using
// this predicate to choose reference-image parsing or capability selection.
func (r *ImageRequest) IsEdits() bool {
	return r != nil && r.Endpoint == OpenAIImagesEditsEndpoint
}

// StickySessionSeed joins trimmed endpoint, model, size, and prompt values
// with an image-domain prefix for routing affinity. Nil requests return empty;
// the fields are joined with unescaped delimiters.
//
// When prompt is blank and BodyHash is nonempty, its truncated body digest is
// appended so promptless payload differences can affect the seed. Other
// request options enter this seed only through that condition. Consumers treat
// the value as a routing hint because unescaped components and finite digest
// size permit collisions.
func (r *ImageRequest) StickySessionSeed() string {
	if r == nil {
		return ""
	}
	parts := []string{
		"openai-images",
		strings.TrimSpace(r.Endpoint),
		strings.TrimSpace(r.Model),
		strings.TrimSpace(r.Size),
		strings.TrimSpace(r.Prompt),
	}
	seed := strings.Join(parts, "|")
	// A promptless request still needs payload-sensitive routing input. Append
	// the retained body digest in that case; prompt-bearing requests use their
	// selected endpoint, model, size, and prompt fields as the routing input.
	if strings.TrimSpace(r.Prompt) == "" && r.BodyHash != "" {
		seed += "|body=" + r.BodyHash
	}
	return seed
}

// ParseOpenAIImagesJSONRequest uses the same JSON decoder as the IR
// exchange. Preserve native request bytes separately for passthrough.
func ParseOpenAIImagesJSONRequest(body []byte, req *ImageRequest) error {
	if err := ValidateGIFJSONControls(body); err != nil {
		return err
	}
	source := protocol.ProtocolImagesGenerations
	if req.IsEdits() {
		source = protocol.ProtocolImagesEdits
	}
	decoded, err := convert.DecodeRequest(source, body)
	if err != nil {
		return err
	}
	req.Model, req.Stream = decoded.Model, decoded.Stream
	req.ImageOptions = *decoded.Image
	req.Extra = decoded.Extra
	req.HasMask = req.Mask != nil
	parts := decoded.Messages[0].Parts
	req.Prompt, req.References = parts[0].Text, parts[1:]
	return nil
}

// ParseOpenAIImagesMultipartRequest fills a nonnil request from named
// multipart parts using the supplied boundary. It leaves partial updates on
// error, appends image uploads, and rejects duplicate or case-ambiguous scalar
// control fields and duplicate mask uploads.
//
// Read one byte beyond the part limit to distinguish exact fits from overflow.
func ParseOpenAIImagesMultipartRequest(body []byte, contentType string, req *ImageRequest) error {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return fmt.Errorf("invalid multipart content-type: %w", err)
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return fmt.Errorf("multipart boundary is required")
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	gifSeen := false
	controls := map[string]int{}
	seenScalars := map[string]struct{}{}
	maskPartSeen := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read multipart body: %w", err)
		}
		name := strings.TrimSpace(part.FormName())
		if name == "" {
			// Unnamed parts supply no request field. Close them so their unread
			// payload is drained before advancing to the next named form part.
			_ = part.Close()
			continue
		}

		data, err := io.ReadAll(io.LimitReader(part, OpenAIImageMaxUploadPartSize+1))
		_ = part.Close()
		if err != nil {
			return fmt.Errorf("read multipart field %s: %w", name, err)
		}

		if len(data) > OpenAIImageMaxUploadPartSize {
			return ErrImagePartTooLarge
		}
		if !req.IsEdits() && protocol.ImageEditField(name) {
			return errors.New("image references and masks require the edits endpoint")
		}
		if fileName := strings.TrimSpace(part.FileName()); fileName != "" {
			if err := validateOpenAIImageMultipartFileName(name, &maskPartSeen); err != nil {
				return err
			}
			if name == "mask" || name == "image" || strings.HasPrefix(name, "image[") {
				if len(data) == 0 {
					return errors.New("empty image upload")
				}
				media := ImageUpload{FieldName: name, FileName: fileName, ContentType: part.Header.Get("Content-Type"), Data: data}.media()
				if name == "mask" {
					req.Mask = media
					req.HasMask = true
				} else {
					req.References = append(req.References, ir.Part{Kind: ir.PartMedia, Media: media})
				}
			}
			continue
		}
		value := strings.TrimSpace(string(data))
		if imageGIFControl(name) {
			controls[name]++
		}
		gifSeen = gifSeen || name == "output_format" && strings.EqualFold(value, "gif") || name == "frame_count" || name == "frame_duration_ms"
		if err := validateOpenAIImageMultipartScalarName(name, gifSeen, seenScalars); err != nil {
			return err
		}
		switch name {
		case "model":
			req.Model = value
		case "prompt":
			req.Prompt = value
		case "size":
			req.Size = value
		case "response_format":
			req.ResponseFormat = strings.ToLower(value)
		case "stream":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("invalid stream field value")
			}
			req.Stream = parsed
		case "n":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return fmt.Errorf("n must be a positive integer")
			}
			req.N = n
		case "quality":
			req.Quality = value
		case "complexity":
			req.Complexity = value
		case "background":
			req.Background = value
		case "output_format":
			req.OutputFormat = value
		case "moderation":
			req.Moderation = value
		case "input_fidelity":
			req.InputFidelity = value
		case "style":
			req.Style = value
		case "output_compression":
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid output_compression field value")
			}
			req.OutputCompression = &n
		case "frame_count", "frame_duration_ms":
			number, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("%s must be an integer", name)
			}
			if name == "frame_count" {
				req.FrameCount = &number
			} else {
				req.FrameDurationMS = &number
			}
		case "partial_images":
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid partial_images field value")
			}
			req.PartialImages = &n
		}
	}

	if gifSeen {
		for field, count := range controls {
			if count > 1 {
				return fmt.Errorf("duplicate GIF control: %s", field)
			}
		}
	}
	if len(req.References) == 0 && req.IsEdits() {
		return fmt.Errorf("image file is required")
	}
	return nil
}

// validateOpenAIImageMultipartFileName checks multipart upload field casing and
// rejects duplicate mask file parts while permitting multiple image uploads.
// Seeing a canonical mask part sets *maskPartSeen so any second mask upload in
// the same request fails before overwriting the first mask.
func validateOpenAIImageMultipartFileName(name string, maskPartSeen *bool) error {
	folded := strings.ToLower(name)
	switch {
	case folded == "mask":
		if name != "mask" {
			return fmt.Errorf("ambiguous case variant %q for multipart field \"mask\"", name)
		}
		if *maskPartSeen {
			return fmt.Errorf("duplicate multipart field: mask")
		}
		*maskPartSeen = true
	case folded == "image" || strings.HasPrefix(folded, "image["):
		if !strings.HasPrefix(name, "image") {
			return fmt.Errorf("ambiguous case variant %q for multipart field \"image\"", name)
		}
	}
	return nil
}

// validateOpenAIImageMultipartScalarName rejects duplicate or case-variant
// scalar control parts in multipart image requests. Recognized fields are
// recorded in seen, and animated GIF requests retain their dedicated duplicate
// GIF control error message.
func validateOpenAIImageMultipartScalarName(name string, gifSeen bool, seen map[string]struct{}) error {
	folded := strings.ToLower(name)
	switch folded {
	case "model", "prompt", "size", "response_format", "stream", "n",
		"quality", "complexity", "background", "output_format", "moderation",
		"input_fidelity", "style", "output_compression",
		"frame_count", "frame_duration_ms", "partial_images", "mask", "image":
		if name != folded {
			return fmt.Errorf("ambiguous case variant %q for multipart field %q", name, folded)
		}
		if _, exists := seen[name]; exists {
			if gifSeen && imageGIFControl(name) {
				return fmt.Errorf("duplicate GIF control: %s", name)
			}
			return fmt.Errorf("duplicate multipart field: %s", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// ApplyOpenAIImagesDefaults normalizes counts and explicit model names.
// Group inheritance belongs to admission, after the effective group is known.
func ApplyOpenAIImagesDefaults(req *ImageRequest) {
	if req == nil {
		return
	}
	if req.N <= 0 {
		req.N = 1
	}
	req.Model = strings.TrimSpace(req.Model)
}

// NormalizeOpenAIImagesEndpointPath selects a supported endpoint by substring
// in trimmed, case-sensitive path text. Generations wins when both substrings
// occur; unrecognized paths return empty for the request parser to reject.
func NormalizeOpenAIImagesEndpointPath(path string) string {
	trimmed := strings.TrimSpace(path)
	switch {
	case strings.Contains(trimmed, "/images/generations"):
		return OpenAIImagesGenerationsEndpoint
	case strings.Contains(trimmed, "/images/edits"):
		return OpenAIImagesEditsEndpoint
	default:
		return ""
	}
}

// ParseImageRequest collects image request evidence from JSON or recognized
// multipart input and preserves omitted model identity. It returns a new
// request whose Body borrows the caller's bytes; keep that storage stable
// while the request is retained.
//
// Recognized multipart input uses the declared boundary, while every other
// media type uses complete JSON syntax validation before path extraction. A
// supported path substring selects generation or editing. Model-family
// acceptance, provider capability selection, and billing size classification
// remain with gateway consumers; successful parsing alone does not establish
// those decisions.
func ParseImageRequest(path, contentType string, body []byte) (*ImageRequest, error) {
	endpoint := NormalizeOpenAIImagesEndpointPath(path)
	if endpoint == "" {
		return nil, fmt.Errorf("unsupported images endpoint")
	}

	contentType = strings.TrimSpace(contentType)
	req := &ImageRequest{
		Endpoint:     endpoint,
		ContentType:  contentType,
		ImageOptions: ir.ImageOptions{N: 1},
		Body:         body,
	}
	if len(body) > 0 {
		sum := sha256.Sum256(body)
		// Eight digest bytes provide sixteen hex characters for promptless affinity.
		req.BodyHash = hex.EncodeToString(sum[:8])
	}

	// Recognized multipart MIME selects file-part parsing. Other MIME values
	// and MIME parse errors follow JSON syntax validation before request path extraction.
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		req.Multipart = true
		if parseErr := ParseOpenAIImagesMultipartRequest(body, contentType, req); parseErr != nil {
			return nil, parseErr
		}
	} else {
		if len(body) == 0 {
			return nil, fmt.Errorf("request body is empty")
		}
		if parseErr := ParseOpenAIImagesJSONRequest(body, req); parseErr != nil {
			return nil, parseErr
		}
	}

	ApplyOpenAIImagesDefaults(req)
	if err := req.NormalizeGIF(); err != nil {
		return nil, err
	}

	return req, nil
}

// String returns a fixed label for formatting that uses the Stringer
// interface. That path omits prompts, upload bytes, and signed image URLs;
// other formatting modes follow their own representation rules.
func (*ImageRequest) String() string { return "image wire request" }

// NormalizeGIF validates animation-only controls and supplies normalized defaults.
// Images requests cannot stream GIFs or combine them with masks, previews, or
// compression. Static image requests reject supplied animation values instead of dropping them.
func (r *ImageRequest) NormalizeGIF() error {
	frames, duration, err := protocol.NormalizeGIFOptions(r.OutputFormat, r.FrameCount, r.FrameDurationMS)
	if err != nil {
		return err
	}
	if frames == 0 {
		return nil
	}
	if r.Stream || r.HasMask || r.PartialImages != nil || r.OutputCompression != nil {
		return fmt.Errorf("GIF output does not support streaming, partial_images, masks, or output_compression")
	}
	if r.Size != "" && r.Size != "auto" {
		widthText, heightText, found := strings.Cut(r.Size, "x")
		width, widthErr := strconv.Atoi(widthText)
		height, heightErr := strconv.Atoi(heightText)
		if !found || widthErr != nil || heightErr != nil || width <= 0 || height <= 0 || width%16 != 0 || height%16 != 0 {
			return fmt.Errorf("GIF size must be auto or positive dimensions divisible by 16")
		}
	}
	r.OutputFormat = "gif"
	r.FrameCount, r.FrameDurationMS = &frames, &duration
	return nil
}

// ValidateGIFJSONControls rejects duplicate controls on animated image requests.
// Native image fields and each Responses image tool are examined independently
// over a borrowed ParseView of body without copying the full request payload.
// A duplicated tools list is rejected when any occurrence requests GIF output,
// preventing provider eligibility and upstream parsing from choosing different values.
func ValidateGIFJSONControls(body []byte) error {
	_, err := validateGIFJSONObject(wirejson.ParseView(body))
	return err
}

// validateGIFJSONObject checks one image request object and hosted image tools.
// It reports whether any checked occurrence requests animation, including an
// overwritten tools member. Non-animation requests leave duplicate-key
// rejection to whole-object validation.
func validateGIFJSONObject(value gjson.Result) (bool, error) {
	animated := false
	var counts [len(gifControlNames)]int
	var failure error
	value.ForEach(func(key, field gjson.Result) bool {
		keyName := key.String()
		if idx := imageGIFControlIndex(keyName); idx >= 0 {
			counts[idx]++
		}
		if keyName == "output_format" && strings.EqualFold(field.String(), "gif") ||
			keyName == "frame_count" ||
			keyName == "frame_duration_ms" {
			animated = true
		}
		if keyName == "tools" {
			for _, tool := range field.Array() {
				child, err := validateGIFJSONObject(tool)
				animated = animated || child
				if err != nil {
					failure = err
					return false
				}
			}
		}
		return true
	})
	if failure != nil {
		return animated, failure
	}
	if animated {
		for idx, count := range counts {
			if count > 1 {
				return true, fmt.Errorf("duplicate GIF control: %s", gifControlNames[idx])
			}
		}
	}
	return animated, nil
}

// imageGIFControl reports whether name is a field whose ambiguity can alter animation eligibility.
func imageGIFControl(name string) bool {
	return imageGIFControlIndex(name) >= 0
}

// imageGIFControlIndex returns the gifControlNames slot for name, or -1 when
// name cannot affect animated GIF eligibility.
func imageGIFControlIndex(name string) int {
	switch name {
	case "output_format":
		return 0
	case "frame_count":
		return 1
	case "frame_duration_ms":
		return 2
	case "stream":
		return 3
	case "partial_images":
		return 4
	case "output_compression":
		return 5
	case "mask":
		return 6
	case "input_image_mask":
		return 7
	case "tools":
		return 8
	case "type":
		return 9
	case "model":
		return 10
	case "action":
		return 11
	case "n":
		return 12
	default:
		return -1
	}
}
