package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNativeIsGeminiInlineImageMIMEType_RecognizesSupportedRasterTypes checks
// exact lowercase GIF, JPEG, PNG, and WebP acceptance while rejecting uppercase,
// SVG, PDF, and empty MIME strings.
func TestNativeIsGeminiInlineImageMIMEType_RecognizesSupportedRasterTypes(t *testing.T) {
	for _, allowed := range []string{"image/gif", "image/jpeg", "image/png", "image/webp"} {
		require.True(t, NativeIsGeminiInlineImageMIMEType(allowed), allowed)
	}
	for _, rejected := range []string{"", "IMAGE/PNG", "image/svg+xml", "application/pdf", "text/plain"} {
		require.False(t, NativeIsGeminiInlineImageMIMEType(rejected), rejected)
	}
}
