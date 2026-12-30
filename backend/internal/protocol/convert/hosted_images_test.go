package convert

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// hosted_images_test.go fixes the JSON and SSE reconciliation policies
// independently of transport, so later receipt changes cannot merge them.

func TestHostedImagesReceiptOrder(t *testing.T) {
	const created = `{"type":"response.created","response":{"created_at":7,"tools":[{"model":"art","background":"auto","output_format":"png","quality":"high"}]}}`
	const preview = `{"type":"response.image_generation_call.partial_image","partial_image_index":0,"partial_image_b64":"cA=="}`
	const a = `{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"a","result":"YQ=="}}`
	const b = `{"type":"response.completed","response":{"tool_usage":{"image_gen":{"images":2}},"output":[{"type":"image_generation_call","result":"Yg==","revised_prompt":"new"}]}}`
	for _, progressive := range []bool{false, true} {
		stream := HostedImages{Progressive: progressive}
		_, _, err := stream.Consume([]byte(created))
		require.NoError(t, err)
		early, _, err := stream.Consume([]byte(preview))
		require.NoError(t, err)
		require.False(t, stream.Generated())
		require.NotNil(t, early)
		f, losses, err := images.EncodeHostedEvent(early, 0, "image_edit", "url", ir.Runtime{})
		require.NoError(t, err)
		require.JSONEq(t, `{"type":"image_edit.partial_image","partial_image_index":0,"created_at":7,"model":"art","background":"auto","quality":"high","output_format":"png","url":"data:image/png;base64,cA==","b64_json":"cA=="}`, string(f.Data))
		require.Empty(t, losses)
		require.False(t, f.Terminal)
		for i := range 2 {
			_, retained, err := stream.Consume([]byte(a))
			require.NoError(t, err)
			require.Equal(t, i == 0, retained != nil)
			require.True(t, stream.Generated())
			require.Empty(t, stream.Output.Parts)
		}
		_, _, err = stream.Consume([]byte(b))
		require.NoError(t, err)
		require.True(t, stream.Terminal())
		if !progressive {
			data, err := images.EncodeHostedResponse(&stream.Output, "url", ir.Runtime{})
			require.NoError(t, err)
			require.JSONEq(t, `{"created":7,"model":"art","background":"auto","quality":"high","output_format":"png","data":[{"url":"data:image/png;base64,Yg==","revised_prompt":"new"}],"usage":{"images":2}}`, string(data))
			continue
		}
		require.Len(t, stream.Output.Parts, 2)
		for i, want := range []string{"Yg==", "YQ=="} {
			frame, losses, err := images.EncodeHostedEvent(&stream.Output, i, "image_generation", "url", ir.Runtime{})
			require.NoError(t, err)
			require.Equal(t, i == 0, len(losses) == 1)
			require.Equal(t, "image_generation.completed", frame.Event)
			require.Equal(t, i == 1, frame.Terminal)
			require.Equal(t, want, gjson.GetBytes(frame.Data, "b64_json").String())
			require.Equal(t, "data:image/png;base64,"+want, gjson.GetBytes(frame.Data, "url").String())
			require.EqualValues(t, 2, gjson.GetBytes(frame.Data, "usage.images").Int())
		}
	}
}

func TestHostedImagesTerminalDuplicate(t *testing.T) {
	var stream HostedImages
	stream.Progressive = true
	_, _, err := stream.Consume([]byte(`{"type":"response.output_item.done","item":{"type":"image_generation_call","result":"YQ=="}}`))
	require.NoError(t, err)
	_, _, err = stream.Consume([]byte(`{"type":"response.completed","response":{"output":[{"type":"image_generation_call","result":"YQ=="}]}}`))
	require.NoError(t, err)
	require.Len(t, stream.Output.Parts, 1)
	require.NoError(t, ir.ValidateResponse(&stream.Output.Response))
}

// TestBufferedHostedImagesRetainTerminalCardinality preserves the explicit
// output count even when the two requested images have identical content.
func TestBufferedHostedImagesRetainTerminalCardinality(t *testing.T) {
	var stream HostedImages
	_, _, err := stream.Consume([]byte(`{"type":"response.completed","response":{"output":[{"type":"image_generation_call","id":"a","result":"YQ=="},{"type":"image_generation_call","id":"b","result":"YQ=="}]}}`))
	require.NoError(t, err)
	require.Len(t, stream.Output.Parts, 2)
}

func BenchmarkHostedImage(b *testing.B) {
	data := []byte(`{"type":"response.completed","response":{"output":[{"type":"image_generation_call","result":"` + strings.Repeat("YQAA", 1<<18) + `"}]}}`)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		var stream HostedImages
		if _, _, err := stream.Consume(data); err != nil {
			b.Fatal(err)
		}
		if _, err := images.EncodeHostedResponse(&stream.Output, "", ir.DefaultRuntime()); err != nil {
			b.Fatal(err)
		}
	}
}

// TestHostedImageIdentity checks both waves of completion evidence. The
// final item supplies the actual format and payload used for delivery.
func TestHostedImageIdentity(t *testing.T) {
	const terminal = `{"type":"response.completed","response":{"output":[{"type":"image_generation_call","id":"ig_1","result":"YQ==","output_format":"jpeg"}]}}`
	for _, done := range []string{
		`{"type":"image_generation_call","id":"ig_1","result":"YQ==","output_format":"auto"}`,
		`{"type":"image_generation_call","id":"ig_1","result":"Yg==","output_format":"png"}`,
		`{"type":"image_generation_call","result":"YQ==","output_format":"auto"}`,
	} {
		stream := HostedImages{Progressive: true}
		_, _, err := stream.Consume([]byte(`{"type":"response.output_item.done","item":` + done + `}`))
		require.NoError(t, err)
		_, _, err = stream.Consume([]byte(terminal))
		require.NoError(t, err)
		require.Len(t, stream.Output.Parts, 1)
		p := stream.Output.Parts[0]
		require.Equal(t, "ig_1", p.ID)
		require.Equal(t, "image/jpeg", p.Media.MIME)
		require.Equal(t, "YQ==", p.Media.Data)
	}
}

func TestHostedImagePendingDeduplication(t *testing.T) {
	for _, progressive := range []bool{false, true} {
		stream := HostedImages{Progressive: progressive}
		for _, format := range []string{"auto", "jpeg"} {
			_, _, err := stream.Consume([]byte(`{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig","result":"YQ==","output_format":"` + format + `"}}`))
			require.NoError(t, err)
		}
		stream.Finish()
		require.Len(t, stream.Output.Parts, 1)
		require.Equal(t, "image/jpeg", stream.Output.Parts[0].Media.MIME)
	}
}
