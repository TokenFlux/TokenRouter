package images

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// wire.go defines the JSON boundary of Images. The public multipart entry
// constructs the same IR from validated uploads and retains raw native input.

// Codec distinguishes generation from editing even when a request is invalid.
type Codec struct {
	Protocol protocol.ProtocolID
}

// wireReference contains a JSON edit source.
type wireReference struct {
	FileID jsontext.Value `json:"file_id"`
	URL    string         `json:"image_url"`
}

// wireRequest decodes controls without coercing extension numbers.
type wireRequest struct {
	Model             string                    `json:"model"`
	Prompt            string                    `json:"prompt"`
	Stream            bool                      `json:"stream"`
	N                 *int                      `json:"n"`
	Size              string                    `json:"size"`
	Quality           string                    `json:"quality"`
	Style             string                    `json:"style"`
	Background        string                    `json:"background"`
	Complexity        string                    `json:"complexity"`
	InputFidelity     string                    `json:"input_fidelity"`
	Moderation        string                    `json:"moderation"`
	OutputFormat      string                    `json:"output_format"`
	ResponseFormat    string                    `json:"response_format"`
	OutputCompression *int                      `json:"output_compression"`
	FrameCount        *int                      `json:"frame_count"`
	FrameDurationMS   *int                      `json:"frame_duration_ms"`
	PartialImages     *int                      `json:"partial_images"`
	Images            []wireReference           `json:"images"`
	Mask              *wireReference            `json:"mask"`
	Unknown           map[string]jsontext.Value `json:",embed"`
}

// DecodeRequest accepts JSON input. Multipart transport is unpacked outside
// the codec so retries do not reparse large uploads.
func (c Codec) DecodeRequest(body []byte) (*ir.Request, error) {
	if err := wirejson.ValidateRequestObject(body); err != nil {
		return nil, err
	}
	var raw wireRequest
	if err := json.Unmarshal(body, &raw, jsontext.AllowInvalidUTF8(true)); err != nil {
		return nil, err
	}
	o := &ir.ImageOptions{
		Operation: "generate", N: 1, Size: strings.TrimSpace(raw.Size),
		Quality: strings.TrimSpace(raw.Quality), Style: strings.TrimSpace(raw.Style),
		Background: strings.TrimSpace(raw.Background), Complexity: strings.TrimSpace(raw.Complexity),
		Moderation: strings.TrimSpace(raw.Moderation), InputFidelity: strings.TrimSpace(raw.InputFidelity),
		OutputFormat: strings.TrimSpace(raw.OutputFormat), ResponseFormat: strings.ToLower(strings.TrimSpace(raw.ResponseFormat)),
		OutputCompression: raw.OutputCompression, FrameCount: raw.FrameCount, FrameDurationMS: raw.FrameDurationMS, PartialImages: raw.PartialImages,
	}
	if raw.N != nil {
		if *raw.N < 1 {
			return nil, errors.New("n must be positive")
		}
		o.N = *raw.N
	}
	parts := []ir.Part{{Kind: ir.PartText, Text: strings.TrimSpace(raw.Prompt)}}
	if c.Protocol == protocol.ProtocolImagesEdits {
		o.Operation = "edit"
		for _, ref := range raw.Images {
			if strings.TrimSpace(ref.URL) == "" {
				if ref.FileID != nil {
					return nil, errors.New("images[].file_id is not supported (use images[].image_url instead)")
				}
				return nil, errors.New("images[].image_url is required")
			}
			parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: ir.ImageReference(ref.URL)})
		}
		if len(raw.Images) == 0 {
			return nil, errors.New("images[].image_url is required")
		}
		if raw.Mask != nil {
			if raw.Mask.FileID != nil {
				return nil, errors.New("mask.file_id is not supported (use mask.image_url instead)")
			}
			if strings.TrimSpace(raw.Mask.URL) == "" {
				return nil, errors.New("mask.image_url is required")
			}
			o.Mask = ir.ImageReference(raw.Mask.URL)
			o.Operation = "inpaint"
		}
	} else {
		if len(raw.Images) > 0 || raw.Mask != nil {
			return nil, errors.New("image references and masks require the edits endpoint")
		}
		for key := range raw.Unknown {
			if protocol.ImageEditField(key) {
				return nil, errors.New("image references and masks require the edits endpoint")
			}
		}
	}
	req := &ir.Request{Model: strings.TrimSpace(raw.Model), Stream: raw.Stream, Image: o, Messages: []ir.Message{{Role: ir.RoleUser, Parts: parts}}}
	if len(raw.Unknown) > 0 {
		req.Extra = ir.Extra{Origin: c.Protocol, Members: raw.Unknown}
	}
	return req, ir.Validate(req)
}

// EncodeRequest implements the byte-only codec entry. HTTP callers use the
// exchange content type when the selected wire format is multipart.
func (Codec) EncodeRequest(req *ir.Request, d ir.Dialect) ([]byte, []ir.Loss, error) {
	b, _, l, err := EncodeRequest(req, d)
	return b, l, err
}
