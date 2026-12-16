package gemini

// images.go classifies inline image MIME labels in native Gemini responses.

// NativeIsGeminiInlineImageMIMEType reports whether mimeType exactly matches
// one of the four lowercase raster image MIME types ("image/gif", "image/jpeg",
// "image/png", or "image/webp") recognized for Gemini inline image parts.
// Uppercase variants, media-type parameters, and other MIME types return false.
func NativeIsGeminiInlineImageMIMEType(mimeType string) bool {
	switch mimeType {
	case "image/gif", "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}
