package protocol

import (
	"cmp"
	"strings"
)

// image_intent.go describes the operation without carrying user data through
// provider selection. Infer only applies to a mapped image-only model.

// ImageIntent describes hard constraints for one generation or editing request.
type ImageIntent struct {
	Explicit   bool // image output requested on the wire
	Infer      bool // permit image-only model inference on GenerateContent
	Edit       bool // at least one selected reference
	Mask       bool // requires masked editing
	GIF        bool // requires animation
	Preview    bool // requires partial images
	Remote     bool // requires native file or URL support
	Count      int  // requested final images
	References int  // number of selected input images
}

// ImageEditField identifies source and mask controls shared by Images and
// xAI-compatible clients. Both upload and JSON forms obey the same gate.
func ImageEditField(name string) bool {
	key, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(name)), "[")
	switch key {
	case "image", "images", "image_url", "mask", "mask_image_url", "input_image_mask", "reference_images":
		return true
	}
	return false
}

// MappedImageModel resolves the spelling used for protocol selection,
// attribute lookup and forwarding. A blank mapping preserves the group model.
func MappedImageModel(mapped, group string) string {
	return cmp.Or(strings.TrimSpace(mapped), strings.TrimSpace(group))
}
