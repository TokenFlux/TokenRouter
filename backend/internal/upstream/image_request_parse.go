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

// ImageRequest keeps the single decoded request and transport metadata.
// Native retries use the original bytes held by the gateway. All other
// attempts borrow the IR, with edits confined to a private attempt copy.
type ImageRequest struct {
	*ir.Request `json:"-"` // canonical image operation, inputs and delivery controls
	Endpoint    string     // original generation or editing path
	ContentType string     // includes the multipart boundary
	Multipart   bool       // distinguishes multipart usage fingerprints
	bodyHash    string     // truncated digest for promptless affinity
}

// ModerationBody returns new JSON bytes containing a trimmed prompt, nonblank
// URL references, and encoded image uploads. Nil requests, empty moderation
// content, or marshaling errors return nil; upload data URLs come from
// ModerationDataURL.
func (r *ImageRequest) ModerationBody() []byte {
	if r == nil || r.Request == nil {
		return nil
	}
	payload := map[string]any{}
	if prompt := r.prompt(); prompt != "" {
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
	refs := r.ImageReferences()
	images := make([]map[string]string, 0, len(refs)+1)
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
	for _, ref := range refs {
		add(ref)
	}
	add(r.Image.Mask)
	return images
}

// IsEdits reports whether Endpoint exactly equals the normalized image-edit
// path. Nil requests return false; callers normalize the endpoint before using
// this predicate to choose reference-image parsing or capability selection.
func (r *ImageRequest) IsEdits() bool {
	return r != nil && r.Endpoint == OpenAIImagesEditsEndpoint
}

// Protocol identifies the admitted client entry, independent of the
// provider's native transport or hosted tool.
func (r *ImageRequest) Protocol() protocol.ProtocolID {
	if r.IsEdits() {
		return protocol.ProtocolImagesEdits
	}
	return protocol.ProtocolImagesGenerations
}

// prompt reads the single user instruction shared by Images encodings.
func (r *ImageRequest) prompt() string {
	return r.Messages[0].Parts[0].Text
}

// StickySessionSeed joins trimmed endpoint, model, size, and prompt values
// with an image-domain prefix for routing affinity. Nil requests return empty;
// the fields are joined with unescaped delimiters.
//
// Only a promptless request needs its truncated body digest to distinguish
// different inputs. Unescaped components and finite digests can collide, so
// this seed is only a routing hint.
func (r *ImageRequest) StickySessionSeed() string {
	if r == nil || r.Request == nil {
		return ""
	}
	seed := strings.Join([]string{"openai-images", r.Endpoint, strings.TrimSpace(r.Model), r.Image.Size, r.prompt()}, "|")
	if r.bodyHash != "" {
		seed += "|body=" + r.bodyHash
	}
	return seed
}

// decodeImageMultipart assembles the same single user turn as the JSON
// decoder. Reserve the first part for the prompt, which can arrive after
// the files. Reject oversized parts without forwarding a truncated prefix.
func decodeImageMultipart(body []byte, boundary string, edits bool) (*ir.Request, error) {
	if boundary == "" {
		return nil, fmt.Errorf("multipart boundary is required")
	}
	options := &ir.ImageOptions{Operation: "generate", N: 1}
	partCount := 1
	if edits {
		options.Operation = "edit"
		partCount++
	}
	req := &ir.Request{Image: options}
	parts := make([]ir.Part, 1, partCount)
	parts[0].Kind = ir.PartText
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	gifSeen := false
	controls := map[string]int{}
	seenScalars := map[string]struct{}{}
	maskPartSeen := false
	hasUpload := false
	var resolution string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read multipart body: %w", err)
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
			return nil, fmt.Errorf("read multipart field %s: %w", name, err)
		}

		if len(data) > OpenAIImageMaxUploadPartSize {
			return nil, ErrImagePartTooLarge
		}
		if !edits && protocol.ImageEditField(name) {
			return nil, errors.New("image references and masks require the edits endpoint")
		}
		if fileName := strings.TrimSpace(part.FileName()); fileName != "" {
			if err := validateOpenAIImageMultipartFileName(name, &maskPartSeen); err != nil {
				return nil, err
			}
			if name == "mask" || name == "image" || strings.HasPrefix(name, "image[") {
				if len(data) == 0 {
					return nil, errors.New("empty image upload")
				}
				media := uploadedImage(fileName, part.Header.Get("Content-Type"), data)
				if name == "mask" {
					options.Mask = media
					options.Operation = "inpaint"
				} else {
					hasUpload = true
					parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: media})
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
			return nil, err
		}
		switch name {
		case "model":
			req.Model = value
		case "prompt":
			parts[0].Text = value
		case "size":
			options.Size = value
		case "resolution":
			resolution = value
		case "aspect_ratio":
			options.AspectRatio = value
		case "image", "image_url":
			if edits && value != "" {
				parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: ir.ImageReference(value)})
			}
		case "mask", "mask_image_url":
			if edits && value != "" {
				if options.Mask != nil {
					return nil, errors.New("duplicate multipart field: mask")
				}
				maskPartSeen = true
				options.Mask = ir.ImageReference(value)
				options.Operation = "inpaint"
			}
		case "response_format":
			options.ResponseFormat = strings.ToLower(value)
		case "stream":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return nil, fmt.Errorf("invalid stream field value")
			}
			req.Stream = parsed
		case "n":
			n, err := strconv.Atoi(value)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("n must be a positive integer")
			}
			options.N = n
		case "quality":
			options.Quality = value
		case "complexity":
			options.Complexity = value
		case "background":
			options.Background = value
		case "output_format":
			options.OutputFormat = value
		case "moderation":
			options.Moderation = value
		case "input_fidelity":
			options.InputFidelity = value
		case "style":
			options.Style = value
		case "output_compression":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("invalid output_compression field value")
			}
			options.OutputCompression = &n
		case "frame_count", "frame_duration_ms":
			number, err := strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("%s must be an integer", name)
			}
			if name == "frame_count" {
				options.FrameCount = &number
			} else {
				options.FrameDurationMS = &number
			}
		case "partial_images":
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, fmt.Errorf("invalid partial_images field value")
			}
			options.PartialImages = &n
		}
	}

	if gifSeen {
		for field, count := range controls {
			if count > 1 {
				return nil, fmt.Errorf("duplicate GIF control: %s", field)
			}
		}
	}
	if resolution != "" {
		options.Size = resolution
	}
	if edits && !hasUpload {
		return nil, fmt.Errorf("image file is required")
	}
	req.Messages = []ir.Message{{Role: ir.RoleUser, Parts: parts}}
	return req, ir.Validate(req)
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

// ParseImageRequest decodes Images JSON or multipart once and leaves model
// inheritance to admission after the effective group has been selected.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func ParseImageRequest(path, contentType string, body []byte) (*ImageRequest, error) {
	endpoint := NormalizeOpenAIImagesEndpointPath(path)
	if endpoint == "" {
		return nil, fmt.Errorf("unsupported images endpoint")
	}
	req := &ImageRequest{Endpoint: endpoint, ContentType: strings.TrimSpace(contentType)}
	mediaType, params, err := mime.ParseMediaType(req.ContentType)
	req.Multipart = err == nil && strings.EqualFold(mediaType, "multipart/form-data")
	if req.Multipart {
		req.Request, err = decodeImageMultipart(body, strings.TrimSpace(params["boundary"]), req.IsEdits())
	} else {
		if len(body) == 0 {
			return nil, fmt.Errorf("request body is empty")
		}
		if err := ValidateGIFJSONControls(body); err != nil {
			return nil, err
		}
		req.Request, err = convert.DecodeRequest(req.Protocol(), body)
	}
	if err != nil {
		return nil, err
	}
	if err := NormalizeImageGIF(req.Image, req.Stream, req.Image.Mask != nil); err != nil {
		return nil, err
	}
	if req.prompt() == "" {
		sum := sha256.Sum256(body)
		req.bodyHash = hex.EncodeToString(sum[:8])
	}
	return req, nil
}

// String returns a fixed label for formatting that uses the Stringer
// interface. That path omits prompts, upload bytes, and signed image URLs;
// other formatting modes follow their own representation rules.
func (*ImageRequest) String() string { return "image wire request" }

// NormalizeImageGIF normalizes animation controls shared by Images and Responses tools.
// Images requests cannot stream GIFs or combine them with masks, previews, or
// compression. Static image requests reject supplied animation values instead of dropping them.
func NormalizeImageGIF(r *ir.ImageOptions, stream, hasMask bool) error {
	frames, duration, err := protocol.NormalizeGIFOptions(r.OutputFormat, r.FrameCount, r.FrameDurationMS)
	if err != nil {
		return err
	}
	if frames == 0 {
		return nil
	}
	if stream || hasMask || r.PartialImages != nil || r.OutputCompression != nil {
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
