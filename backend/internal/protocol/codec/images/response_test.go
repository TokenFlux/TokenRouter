package images

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// response_test.go covers usage presence and disjoint cache projections.

// TestImageUsageRoundTrip verifies cached image tokens are a subset of cache
// reads, while cache writes contribute to the inclusive prompt exactly once.
func TestImageUsageRoundTrip(t *testing.T) {
	var codec Codec
	doc, _, err := DecodeDocument([]byte(`{"created":1,"data":[{"b64_json":"YQ=="}],"usage":{"input_tokens":90,"output_tokens":41,"input_tokens_details":{"cached_tokens":20,"cache_write_tokens":5,"image_tokens":35,"cached_tokens_details":{"image_tokens":8}},"output_tokens_details":{"image_tokens":40}}}`))
	require.NoError(t, err)
	u := ir.UsageFromInclusiveTokenUsage(doc.Usage.ImageTokenUsage())
	require.True(t, doc.HasUsage)
	r := &ir.Response{CreatedAt: doc.CreatedAt, Usage: &u, Parts: []ir.Part{{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBase64, MIME: "image/png", Data: string(doc.Items[0].Encoded)}}}}
	require.Equal(t, &ir.Usage{Input: 65, CacheRead: 20, CacheWrite: 5, Output: 41, ImageInput: 35, ImageCacheRead: 8, ImageOutput: 40}, r.Usage)
	body, losses, err := codec.EncodeResponse(r, ir.ClientView{})
	require.NoError(t, err)
	require.Empty(t, losses)
	require.True(t, bytes.Contains(body, []byte(`"cached_tokens_details":{"image_tokens":8}`)))
	require.True(t, bytes.Contains(body, []byte(`"total_tokens":131`)))
	again, _, err := DecodeDocument(body)
	require.NoError(t, err)
	require.Equal(t, doc.Usage, again.Usage)
}

// TestImageUsagePresence distinguishes unreported usage, reported zero,
// inferred native image output and an explicit zero image breakdown.
func TestImageUsagePresence(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   *ir.Usage
	}{
		{"", nil},
		{`,"usage":{"input_tokens":0,"output_tokens":0}`, &ir.Usage{}},
		{`,"usage":{"output_tokens":7}`, &ir.Usage{Output: 7, ImageOutput: 7}},
		{`,"usage":{"output_tokens":7,"output_tokens_details":{"image_tokens":0}}`, &ir.Usage{Output: 7}},
	} {
		doc, _, err := DecodeDocument([]byte(`{"data":[{"b64_json":"YQ=="}]` + tc.fields + `}`))
		require.NoError(t, err)
		require.Equal(t, tc.want != nil, doc.HasUsage)
		if tc.want != nil {
			require.Equal(t, *tc.want, ir.UsageFromInclusiveTokenUsage(doc.Usage.ImageTokenUsage()))
		}
	}
	_, _, err := DecodeDocument([]byte(`{"data":[{"b64_json":"YQ=="}],"usage":{"input_tokens_details":{"cached_tokens_details":{"image_tokens":-1}}}}`))
	require.Error(t, err)
}
