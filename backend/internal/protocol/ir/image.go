package ir

import (
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// image.go defines the image generation branch shared by image endpoints,
// GenerateContent and in-process callers. Uploaded binary media is immutable
// and borrowed for the lifetime of an exchange, including provider retries.

const (
	MediaSourceBytes = "bytes"   // borrowed binary payload in Media.Bytes
	ImagePreview     = "preview" // an intermediate preview, never billable
	ImageThought     = "thought" // private model reasoning, never deliverable
)

// ImageDialect describes the wire variant selected by endpoint capabilities.
type ImageDialect struct {
	Grok      bool   // JSON edits and resolution/aspect controls
	OAuth     bool   // Responses hosted image tool
	PassN     bool   // tool accepts multiple outputs
	DallE     bool   // legacy Images request fields
	MainModel string // text model carrying the hosted tool
}

// ImageOutput accompanies normalized image parts with presentation fields
// shared by the image tool and Images clients. ToolUsage is a client-visible
// receipt only. Billing consumes validated counters independently.
type ImageOutput struct {
	Response
	Background   string
	Format       string
	PreviewIndex int64
	ToolUsage    jsontext.Value
}

// ImageOptions describes the requested output and operation. Reference images
// remain in ordered message parts and the mask has exactly one owner.
type ImageOptions struct {
	Operation          string   `json:"operation"`
	N                  int      `json:"n,omitzero"`
	Size               string   `json:"size,omitzero"`
	AspectRatio        string   `json:"aspect_ratio,omitzero"`
	Quality            string   `json:"quality,omitzero"`
	Complexity         string   `json:"complexity,omitzero"`
	Style              string   `json:"style,omitzero"`
	Background         string   `json:"background,omitzero"`
	OutputFormat       string   `json:"output_format,omitzero"`
	InputFidelity      string   `json:"input_fidelity,omitzero"`
	ResponseFormat     string   `json:"response_format,omitzero"`
	Moderation         string   `json:"moderation,omitzero"`
	ThinkingLevel      string   `json:"thinking_level,omitzero"`
	Mask               *Media   `json:"mask,omitzero"`
	FrameCount         *int     `json:"frame_count,omitzero"`
	FrameDurationMS    *int     `json:"frame_duration_ms,omitzero"`
	OutputCompression  *int     `json:"output_compression,omitzero"`
	PartialImages      *int     `json:"partial_images,omitzero"`
	ResponseModalities []string `json:"response_modalities,omitzero"`
}

// Clone copies mutable settings while sharing immutable media payloads.
func (o *ImageOptions) Clone() *ImageOptions {
	if o == nil {
		return nil
	}
	v := *o
	v.ResponseModalities = slices.Clone(o.ResponseModalities)
	if o.Mask != nil {
		v.Mask = new(*o.Mask)
	}
	for _, field := range []**int{&v.FrameCount, &v.FrameDurationMS, &v.OutputCompression, &v.PartialImages} {
		if *field != nil {
			*field = new(**field)
		}
	}
	return &v
}

// ImageInputs returns the visible prompt and the effective ordered references.
// A follow-up without new references inherits the last generated image only.
func (r *Request) ImageInputs() (string, []Media) {
	var text []string
	addText := func(role Role, parts []Part) {
		var lines []string
		for _, p := range parts {
			if p.Kind == PartText && strings.TrimSpace(p.Text) != "" {
				lines = append(lines, p.Text)
			}
		}
		if len(lines) == 0 {
			return
		}
		s := strings.Join(lines, "\n")
		if len(r.Messages) > 1 || len(r.System) > 0 {
			s = string(role) + ": " + s
		}
		text = append(text, s)
	}
	addText(RoleSystem, r.System)
	for _, msg := range r.Messages {
		addText(msg.Role, msg.Parts)
	}
	selected := r.ImageReferences()
	refs := make([]Media, len(selected))
	for i, m := range selected {
		refs[i] = *m
	}
	return strings.TrimSpace(strings.Join(text, "\n\n")), refs
}

// ImageReferences selects the latest user images or one previous model
// result. Borrowed pointers let loss accounting identify the selected parts
// without copying, hashing, or re-parsing any payload.
func (r *Request) ImageReferences() []*Media {
	return slices.Collect(r.imageReferences)
}

// imageReferences visits only the selected images. Admission can count them
// without allocating a reference slice for each candidate.
func (r *Request) imageReferences(yield func(*Media) bool) {
	foundUser := false
	for _, msg := range slices.Backward(r.Messages) {
		if !foundUser && msg.Role == RoleUser {
			foundUser = true
			selected := false
			for _, p := range msg.Parts {
				if finalImage(p) {
					selected = true
					if !yield(p.Media) {
						return
					}
				}
			}
			if selected {
				return
			}
		} else if foundUser && msg.Role == RoleAssistant {
			for _, p := range slices.Backward(msg.Parts) {
				if finalImage(p) {
					yield(p.Media)
					return
				}
			}
		}
	}
}

// finalImage excludes private thoughts and unfinished previews.
func finalImage(p Part) bool {
	return p.Kind == PartMedia && p.Media != nil && p.Media.Type == MediaImage && p.Media.Stage == ""
}

// ImageIntent projects only the constraints needed during route resolution.
func (r *Request) ImageIntent() protocol.ImageIntent {
	in := protocol.ImageIntent{Explicit: r.Image != nil, Count: 1}
	for m := range r.imageReferences {
		in.Edit = true
		in.References++
		if m.Source == MediaSourceFileID || m.Source == MediaSourceURL && !strings.HasPrefix(m.Data, "data:image/") {
			in.Remote = true
		}
	}
	if o := r.Image; o != nil {
		in.Count = max(o.N, 1)
		in.Mask = o.Mask != nil || o.Operation == "inpaint"
		in.GIF = strings.EqualFold(o.OutputFormat, "gif")
		in.Preview = o.PartialImages != nil && *o.PartialImages > 0
	}
	return in
}

// validateImage enforces operation semantics before generating a wire request.
func (r *Request) validateImage() error {
	o := r.Image
	if o == nil {
		return nil
	}
	if o.N < 0 {
		return fmt.Errorf("image.n must be positive when specified")
	}
	switch o.Operation {
	case "inpaint":
		if o.Mask == nil || o.Mask.Type != MediaImage {
			return fmt.Errorf("image.mask is required for inpainting")
		}
		if err := validateMedia(*o.Mask, "image.mask", false); err != nil {
			return err
		}
	case "edit", "generate":
		if o.Mask != nil {
			return fmt.Errorf("image.mask requires inpainting")
		}
	default:
		return fmt.Errorf("invalid image operation %q", o.Operation)
	}
	return nil
}

// ImageReference recognizes inline image payloads without fetching remote URLs.
func ImageReference(raw string) *Media {
	raw = strings.TrimSpace(raw)
	if header, data, ok := strings.Cut(raw, ","); ok && strings.HasPrefix(header, "data:image/") && strings.HasSuffix(header, ";base64") {
		return &Media{Type: MediaImage, Source: MediaSourceBase64, MIME: strings.TrimSuffix(header[5:], ";base64"), Data: data}
	}
	return &Media{Type: MediaImage, Source: MediaSourceURL, Data: raw}
}

// ImageMIME maps PNG, JPEG, WebP, and GIF format names to image MIME
// types and defaults unknown names to PNG. A supplied value containing a slash
// passes through unchanged, allowing callers to provide an existing MIME label.
func ImageMIME(outputFormat string) string {
	if outputFormat == "" {
		return "image/png"
	}
	if strings.Contains(outputFormat, "/") {
		return outputFormat
	}
	switch strings.ToLower(strings.TrimSpace(outputFormat)) {
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	default:
		return "image/png"
	}
}
