package protocol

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
