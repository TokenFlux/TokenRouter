package upstream

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// image_document_test.go covers borrowed fields and complete-envelope validation.

// TestImageDocumentSpans preserves escaped JSON strings, validates late entries and enforces file size.
func TestImageDocumentSpans(t *testing.T) {
	response := NewImageResponse(protocol.ImageLimits{OutputBytes: 3})
	doc, _, err := response.InspectImages([]byte(`{"data":[{"b64_json":"Y\u0057Jj","size":"8K"},{"url":"https:\/\/example.org"}]}`))
	require.NoError(t, err)
	require.Equal(t, "YWJj", string(doc.Items[0].Encoded))
	require.Equal(t, "https://example.org", string(doc.Items[1].URL))
	require.Equal(t, []string{"8K"}, doc.Sizes)
	for _, raw := range []string{`{"data":[{"b64_json":"YQ=="},{}]}`, `{"data":[{"b64_json":"YQ=="}]}{}`, `{"data":[`, `[]`, `{"usage":false,"data":[{"url":"url"}]}`} {
		_, _, err = response.InspectImages([]byte(raw))
		var failure *ImageFailure
		require.ErrorAs(t, err, &failure)
		require.Equal(t, InvalidImageResponseCode, failure.Code)
	}
	_, _, err = response.InspectImages([]byte(`{"data":[{"b64_json":"YWJjZA=="}]}`))
	var failure *ImageFailure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, ImageOutputTooLarge, failure.Code)
}
