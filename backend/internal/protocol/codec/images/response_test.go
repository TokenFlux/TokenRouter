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
	r, err := codec.DecodeResponse([]byte(`{"created":1,"data":[{"b64_json":"YQ=="}],"usage":{"input_tokens":90,"output_tokens":41,"input_tokens_details":{"cached_tokens":20,"cache_write_tokens":5,"image_tokens":35,"cached_tokens_details":{"image_tokens":8}},"output_tokens_details":{"image_tokens":40}}}`))
	require.NoError(t, err)
	require.Equal(t, &ir.Usage{Input: 65, CacheRead: 20, CacheWrite: 5, Output: 41, ImageInput: 35, ImageCacheRead: 8, ImageOutput: 40}, r.Usage)
	body, losses, err := codec.EncodeResponse(r, ir.ClientView{})
	require.NoError(t, err)
	require.Empty(t, losses)
	require.True(t, bytes.Contains(body, []byte(`"cached_tokens_details":{"image_tokens":8}`)))
	require.True(t, bytes.Contains(body, []byte(`"total_tokens":131`)))
	again, err := codec.DecodeResponse(body)
	require.NoError(t, err)
	require.Equal(t, r.Usage, again.Usage)
}

// TestImageUsagePresence distinguishes unreported usage, reported zero,
// inferred native image output and an explicit zero image breakdown.
func TestImageUsagePresence(t *testing.T) {
	var codec Codec
	for _, tc := range []struct {
		fields string
		want   *ir.Usage
	}{
		{"", nil},
		{`,"usage":{"input_tokens":0,"output_tokens":0}`, &ir.Usage{}},
		{`,"usage":{"output_tokens":7}`, &ir.Usage{Output: 7, ImageOutput: 7}},
		{`,"usage":{"output_tokens":7,"output_tokens_details":{"image_tokens":0}}`, &ir.Usage{Output: 7}},
	} {
		r, err := codec.DecodeResponse([]byte(`{"data":[{"b64_json":"YQ=="}]` + tc.fields + `}`))
		require.NoError(t, err)
		require.Equal(t, tc.want, r.Usage)
	}
	_, err := codec.DecodeResponse([]byte(`{"data":[{"b64_json":"YQ=="}],"usage":{"input_tokens_details":{"cached_tokens_details":{"image_tokens":-1}}}}`))
	require.Error(t, err)
}
