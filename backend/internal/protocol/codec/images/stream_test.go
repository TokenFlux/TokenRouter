package images

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// stream_test.go checks that duplicate completions can update accounting.

// TestSparseImageUsage keeps cached input from a previous completion and
// accepts explicit zero modality details without double-counting an image.
func TestSparseImageUsage(t *testing.T) {
	var d StreamDecoder

	for _, usage := range []string{
		`{"input_tokens":90,"input_tokens_details":{"cached_tokens":20,"cache_write_tokens":5,"cached_tokens_details":{"image_tokens":8},"image_tokens":35}}`,
		`{"output_tokens":41}`,
		`{"output_tokens_details":{"image_tokens":0}}`,
	} {
		event, err := d.Decode(sse.Frame{Data: []byte(`{"type":"image_generation.completed","b64_json":"YQ==","usage":` + usage + `}`)}, nil, false)
		require.NoError(t, err)
		require.False(t, event.Failure)
	}
	require.Equal(t, 1, d.Counter.Count())
	require.Equal(t, &ir.Usage{Input: 65, CacheRead: 20, CacheWrite: 5, ImageCacheRead: 8, ImageInput: 35, Output: 41}, new(ir.UsageFromInclusiveTokenUsage(d.Usage.ImageTokenUsage())))
}

// TestImageStreamNestedReceipt checks that replay of the same ID does not
// produce an extra image and that a usage-only tail can override image counts.
func TestImageStreamNestedReceipt(t *testing.T) {
	var d StreamDecoder

	for _, frame := range []sse.Frame{
		{Event: "image_edit.partial_image", Data: []byte(`{"url":"https://example.org/preview"}`)},
		{Event: "image_edit.completed", Data: []byte(`{"item":{"id":"one","b64_json":"YQ=="},"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":2}}}`)},
		{Data: []byte(`{"type":"image_edit.completed","output":{"id":"one","b64_json":"Yg=="},"usage":{"output_tokens":7}}`)},
		{Data: []byte(`{"usage":{"output_tokens_details":{"image_tokens":0}}}`)},
		{Data: []byte("[DONE]")},
	} {
		ev, err := d.Decode(frame, nil, false)
		require.NoError(t, err)
		if len(ev.Item.Raw) > 0 && !ev.Duplicate {
			d.Append(ev.Item)
		}
	}
	require.Len(t, d.Items, 1)
	require.Equal(t, "YQ==", string(d.Items[0].Encoded))
	require.Equal(t, &ir.Usage{Input: 8, CacheRead: 2, Output: 7}, new(ir.UsageFromInclusiveTokenUsage(d.Usage.ImageTokenUsage())))
}

// BenchmarkCompletedImageLarge includes content-based deduplication for a
// completed frame without a provider-supplied image ID.
func BenchmarkCompletedImageLarge(b *testing.B) {
	payload := append([]byte(`{"type":"image_generation.completed","b64_json":"`), bytes.Repeat([]byte("YQAB"), 2<<20)...)
	payload = append(payload, `","usage":{"output_tokens":42}}`...)
	frame := sse.Frame{Data: payload}
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	for b.Loop() {
		var d StreamDecoder
		item, err := d.Decode(frame, nil, false)
		if err != nil || len(item.Item.Encoded) != 8<<20 || d.Counter.Count() != 1 {
			b.Fatalf("image completion: %v", err)
		}
	}
}
