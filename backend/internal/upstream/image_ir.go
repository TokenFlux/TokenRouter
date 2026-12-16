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
	opts := r.ImageOptions
	opts.N = max(1, opts.N)
	opts.Operation = "generate"
	if r.IsEdits() {
		opts.Operation = "edit"
	}
	if opts.Mask != nil {
		opts.Operation = "inpaint"
	}
	parts := make([]ir.Part, 1, len(r.References)+1)
	parts[0] = ir.Part{Kind: ir.PartText, Text: r.Prompt}
	parts = append(parts, r.References...)
	return &ir.Request{Model: r.Model, Stream: r.Stream, Image: &opts, Extra: r.Extra, Messages: []ir.Message{{Role: ir.RoleUser, Parts: parts}}}
}

// media keeps binary data in its original storage until target encoding.
func (u ImageUpload) media() *ir.Media {
	mime := strings.TrimSpace(u.ContentType)
	if mime == "" || mime == "application/octet-stream" {
		mime = http.DetectContentType(u.Data)
	}
	return &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBytes, Bytes: u.Data, MIME: mime, Name: u.FileName}
}
