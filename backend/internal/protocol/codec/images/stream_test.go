package images

import (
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
	var events []ir.Event
	for _, usage := range []string{
		`{"input_tokens":90,"input_tokens_details":{"cached_tokens":20,"cache_write_tokens":5,"cached_tokens_details":{"image_tokens":8},"image_tokens":35}}`,
		`{"output_tokens":41}`,
		`{"output_tokens_details":{"image_tokens":0}}`,
	} {
		next, err := d.Decode(sse.Frame{Data: []byte(`{"type":"image_generation.completed","b64_json":"YQ==","usage":` + usage + `}`)})
		require.NoError(t, err)
		events = append(events, next...)
	}
	events = append(events, d.Close(nil)...)
	require.NoError(t, ir.ValidateStream(events))
	var acc ir.Accumulator
	for _, event := range events {
		acc.Add(event)
	}
	r := acc.Response()
	require.Len(t, r.Parts, 1)
	require.Equal(t, &ir.Usage{Input: 65, CacheRead: 20, CacheWrite: 5, ImageCacheRead: 8, ImageInput: 35, Output: 41}, r.Usage)
}
