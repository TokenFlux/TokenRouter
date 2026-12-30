package responses

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// TestImageEventIgnoresUnrelatedResults checks that other tools cannot
// contribute images or prevent a genuine completed result being delivered.
func TestImageEventIgnoresUnrelatedResults(t *testing.T) {
	e, err := DecodeImageEvent([]byte(`{"type":"response.completed","response":{"output":[{"type":"web_search_call","result":{"data":"private"}},{"type":"image_generation_call","result":null},{"type":"image_generation_call","result":"aW1n","output_format":"jpeg"}]}}`))
	require.NoError(t, err)
	require.True(t, e.Terminal)
	require.Len(t, e.Parts, 1)
	require.Equal(t, "image/jpeg", e.Parts[0].Media.MIME)
	require.Equal(t, "aW1n", e.Parts[0].Media.Data)
}

func FuzzDecodeImageEvent(f *testing.F) {
	f.Add([]byte(`{"type":"response.output_item.done","item":{"type":"image_generation_call","result":"aW1n"}}`))
	f.Add([]byte(`{"type":"response.completed","response":{"tool_usage":{"image_gen":{"images":1}},"output":[]}}`))
	f.Add([]byte(`{"type":"response.image_generation_call.partial_image","partial_image_b64":"YQ=="}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		event, err := DecodeImageEvent(body)
		if err != nil {
			return
		}
		for _, p := range event.Parts {
			if p.Kind != ir.PartMedia || p.Media == nil || p.Media.Type != ir.MediaImage || p.Media.Data == "" {
				t.Fatal("invalid image part")
			}
			if event.Terminal && p.Media.Stage != "" {
				t.Fatal("preview in final output")
			}
		}
	})
}

// TestImageEventCreationSeconds accepts fractional Responses timestamps
// while keeping the Images client timestamp in whole Unix seconds.
func TestImageEventCreationSeconds(t *testing.T) {
	for _, ts := range []string{"1750000000", "1750000000.25", "1750000000.999999999", "1.75000000025e9"} {
		for _, typ := range []string{"response.created", "response.in_progress", "response.completed"} {
			e, err := DecodeImageEvent([]byte(`{"type":"` + typ + `","response":{"created_at":` + ts + `}}`))
			require.NoError(t, err, ts)
			require.EqualValues(t, 1750000000, e.CreatedAt, ts)
		}
	}
	for _, ts := range []string{`"now"`, `true`, `1e100`} {
		_, err := DecodeImageEvent([]byte(`{"type":"response.completed","response":{"created_at":` + ts + `}}`))
		require.Error(t, err, ts)
	}
}
