package convert

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// images_test.go checks image-specific routing and conversion laws independent
// of the upstream HTTP adapters.

func TestImageExchangeHistory(t *testing.T) {
	req, err := DecodeRequest(protocol.ProtocolGeminiGenerateContent, []byte(`{
 "contents":[{"role":"user","parts":[{"text":"one"},{"inlineData":{"mimeType":"image/png","data":"b2xk"}}]},
 {"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"cmVzdWx0"}},{"thought":true,"inlineData":{"mimeType":"image/png","data":"cHJpdmF0ZQ=="}}]},
 {"role":"user","parts":[{"text":"two"}]}],
 "generation_config":{"response_modalities":["IMAGE"],"image_config":{"aspect_ratio":"1:1","image_size":"1K","future":9007199254740993}}
 }`))
	require.NoError(t, err)
	require.Equal(t, "edit", req.Image.Operation)
	require.Equal(t, "1K", req.Image.Size)
	require.Equal(t, "1:1", req.Image.AspectRatio)
	raw, _, err := EncodeRequest(protocol.ProtocolGeminiGenerateContent, req, Dialect{})
	require.NoError(t, err)
	require.Contains(t, string(raw), `"future":9007199254740993`)
	x, err := NewExchangeFromIR(req, Options{Route: Route{Client: protocol.ProtocolGeminiGenerateContent, Upstream: protocol.ProtocolImagesEdits}})
	require.NoError(t, err)
	req.Image.Quality = "mutated"
	body, err := x.UpstreamRequest()
	require.NoError(t, err)
	require.Contains(t, x.ContentType(), "multipart/form-data")
	require.Contains(t, string(body), "result")
	for _, absent := range []string{"old\r\n", "private", "mutated"} {
		require.NotContains(t, string(body), absent)
	}
	require.Equal(t, 2, x.LossCounts()["media_unsupported"])
	require.Equal(t, 1, x.LossCounts()["image_history_merged"])
	require.Equal(t, 1, x.LossCounts()["extra_dropped"])
}

func TestImageExchangeBothDirections(t *testing.T) {
	x, err := NewExchange([]byte(`{"model":"image","prompt":"draw","quality":"high"}`), Options{Route: Route{Client: protocol.ProtocolImagesGenerations, Upstream: protocol.ProtocolGeminiGenerateContent}})
	require.NoError(t, err)
	b, err := x.UpstreamRequest()
	require.NoError(t, err)
	require.Contains(t, string(b), `"responseModalities":["TEXT","IMAGE"]`)
	require.Equal(t, 1, x.LossCounts()["image_option_dropped"])
	b, err = x.Response([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"b2s="}}]},"finishReason":"STOP"}]}`))
	require.NoError(t, err)
	require.Contains(t, string(b), `"b64_json":"b2s="`)
	require.NotContains(t, string(b), "![image]")
	y, err := NewExchange([]byte(`{"contents":[{"parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`), Options{Route: Route{Client: protocol.ProtocolGeminiGenerateContent, Upstream: protocol.ProtocolImagesGenerations}, ClientModel: "art"})
	require.NoError(t, err)
	result, err := y.Response(b)
	require.NoError(t, err)
	require.Contains(t, string(result), `"inlineData"`)
	require.Contains(t, string(result), `"data":"b2s="`)
}

func TestImageOutputStream(t *testing.T) {
	response := &ir.Response{Parts: []ir.Part{{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBytes, MIME: "image/png", Bytes: []byte("ok")}}}, Usage: &ir.Usage{Input: 11, Output: 9, ImageOutput: 9}, Finish: ir.Finish{Reason: ir.FinishStop}}
	for _, id := range []protocol.ProtocolID{protocol.ProtocolImagesEdits, protocol.ProtocolImagesGenerations, protocol.ProtocolGeminiGenerateContent} {
		view := ClientView{Request: &ir.Request{Image: &ir.ImageOptions{Operation: "generate"}, Stream: true}}
		frames, _, err := ImageOutput(id, response, view)
		require.NoError(t, err)
		require.True(t, frames[len(frames)-1].Terminal)
		d, err := NewStreamDecoder(id)
		require.NoError(t, err)
		var events []ir.Event
		for _, frame := range frames {
			ev, err := d.Decode(frame)
			require.NoError(t, err)
			events = append(events, ev...)
		}
		events = append(events, d.Close(nil)...)
		acc, err := ir.Accumulate(events)
		require.NoError(t, err)
		require.Len(t, acc.Parts, 1)
		require.Equal(t, "b2s=", acc.Parts[0].Media.Data)
		require.Equal(t, response.Usage, acc.Usage)
	}
	response.Parts[0].Media.Stage = ir.ImageThought
	_, _, err := ImageOutput(protocol.ProtocolGeminiGenerateContent, response, ClientView{})
	require.Error(t, err)
}

// BenchmarkImageOutput measures encoding one large image, including delivery
// metadata. The input buffer is borrowed across iterations.
func BenchmarkImageOutput(b *testing.B) {
	image := bytes.Repeat([]byte{1}, 8<<20)
	resp := &ir.Response{Parts: []ir.Part{{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBytes, MIME: "image/png", Bytes: image}}}, Finish: ir.Finish{Reason: ir.FinishStop}}
	for _, id := range []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesGenerations} {
		b.Run(string(id), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(image)))
			for b.Loop() {
				if _, _, err := ImageOutput(id, resp, ClientView{}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestImageEssenceLaw detects a missing declared quality loss and a mutated
// prompt, including when the source contains historical model messages.
func TestImageEssenceLaw(t *testing.T) {
	for _, tc := range []struct {
		src, dst protocol.ProtocolID
		body     string
	}{
		{protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesGenerations, `{"contents":[{"parts":[{"text":"first"}]},{"role":"model","parts":[{"text":"second"}]},{"parts":[{"text":"third"}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`},
		{protocol.ProtocolImagesGenerations, protocol.ProtocolGeminiGenerateContent, `{"model":"art","prompt":"draw","quality":"high"}`},
	} {
		req, err := DecodeRequest(tc.src, []byte(tc.body))
		require.NoError(t, err)
		x, err := NewExchangeFromIR(req, Options{Route: Route{Client: tc.src, Upstream: tc.dst}})
		require.NoError(t, err)
		body, err := x.UpstreamRequest()
		require.NoError(t, err)
		target, err := DecodeRequest(tc.dst, body)
		require.NoError(t, err)
		src, dst := ir.Essence(req), ir.Essence(target)
		diff, err := testkit.VerifyEssence(src, dst, x.Losses())
		require.NoError(t, err)
		require.Empty(t, diff)
		diff, err = testkit.VerifyEssence(src, dst, nil)
		require.NoError(t, err)
		require.NotEmpty(t, diff)
		dst.Messages[0].Parts[0].Text += "?"
		diff, err = testkit.VerifyEssence(src, dst, x.Losses())
		require.NoError(t, err)
		require.NotEmpty(t, diff)
	}
}
