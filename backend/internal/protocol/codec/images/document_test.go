package images

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

// document_test.go checks retained fields and allocated space for a large reply.

// TestDocumentBorrowsImageBytes exercises both raw and escaped field forms.
// The common Base64 path must keep a span into the original payload.
func TestDocumentBorrowsImageBytes(t *testing.T) {
	body := []byte(`{"model":"actual","created":11,"size":"4K","quality":"high","output_format":"webp","data":[{"b64_json":"YWJj"},{"url":"https:\/\/example.org","quality":"low"}],"usage":{"input_tokens":7,"output_tokens":4}}`)
	doc, raw, err := DecodeDocument(body)
	require.NoError(t, err)
	require.Nil(t, raw)
	require.Equal(t, "actual", doc.Model)
	require.Len(t, doc.Items, 2)
	require.Same(t, &body[bytes.Index(body, []byte("YWJj"))], &doc.Items[0].Encoded[0])
	require.Equal(t, "https://example.org", string(doc.Items[1].URL))
	require.Equal(t, "low", doc.Items[1].Quality)
	require.Equal(t, 4, doc.Usage.ImageOutputTokens)
	require.Equal(t, "webp", doc.Items[0].Format)
	require.Equal(t, "4K", doc.Items[0].Size)
	require.Equal(t, "high", doc.Items[0].Quality)
	require.EqualValues(t, 7, doc.Usage.InputTokens)
}

// BenchmarkDecodeDocumentLarge tracks allocations of unescaped Base64 spans.
func BenchmarkDecodeDocumentLarge(b *testing.B) {
	body := append([]byte(`{"data":[{"b64_json":"`), bytes.Repeat([]byte("YQAB"), 2<<20)...)
	body = append(body, `"}],"usage":{"input_tokens":16,"output_tokens":9}}`...)
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		doc, _, err := DecodeDocument(body)
		if err != nil || len(doc.Items[0].Encoded) != 8<<20 {
			b.Fatal(err)
		}
	}
}
