package upstream

import (
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// image_ir.go projects a validated native request into the generation IR.
// The original body stays available for native retries and identity checks.

// IR borrows uploaded files and URL strings without encoding multipart data.
func (r *ImageRequest) IR() *ir.Request {
	if r == nil {
		return nil
	}
	o := &ir.ImageOptions{
		Operation: "generate", Size: r.Size, Quality: r.Quality, Complexity: r.Complexity, Style: r.Style,
		Background: r.Background, OutputFormat: r.OutputFormat, InputFidelity: r.InputFidelity,
		ResponseFormat: r.ResponseFormat, Moderation: r.Moderation, N: max(r.N, 1),
		FrameCount: r.FrameCount, FrameDurationMS: r.FrameDurationMS, OutputCompression: r.OutputCompression, PartialImages: r.PartialImages,
	}
	if r.IsEdits() {
		o.Operation = "edit"
	}
	if r.MaskUpload != nil {
		o.Mask = r.MaskUpload.media()
	} else if r.MaskImageURL != "" {
		o.Mask = ir.ImageReference(r.MaskImageURL)
	}
	if o.Mask != nil {
		o.Operation = "inpaint"
	}
	parts := []ir.Part{{Kind: ir.PartText, Text: r.Prompt}}
	for _, raw := range r.InputImageURLs {
		if strings.TrimSpace(raw) != "" {
			parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: ir.ImageReference(raw)})
		}
	}
	for _, u := range r.Uploads {
		parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: u.media()})
	}
	return &ir.Request{Model: r.Model, Stream: r.Stream, Image: o, Messages: []ir.Message{{Role: ir.RoleUser, Parts: parts}}}
}

// media keeps binary data in its original storage until target encoding.
func (u ImageUpload) media() *ir.Media {
	mime := strings.TrimSpace(u.ContentType)
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(u.Data)
	}
	return &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBytes, Bytes: u.Data, MIME: mime, Name: u.FileName}
}
