package images

import (
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// FuzzImageDecode exercises JSON input, completion documents and event tails.
func FuzzImageDecode(f *testing.F) {
	f.Add([]byte(`{"prompt":"draw","size":"1024x1024"}`))
	f.Add([]byte(`{"prompt":"edit","images":[{"image_url":"data:image/png;base64,YQ=="}]}`))
	f.Add([]byte(`{"type":"image_generation.completed","b64_json":"YQ=="}`))
	f.Add([]byte(`{"data":[{"b64_json":"YQ=="}],"usage":{"input_tokens":9}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, id := range []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits} {
			c := Codec{Protocol: id}
			if req, err := c.DecodeRequest(b); err == nil {
				_, _, _, _ = EncodeRequest(req, ir.Dialect{})
			}
		}
		var c Codec
		if resp, err := c.DecodeResponse(b); err == nil {
			_, _, _ = c.EncodeResponse(resp, ir.ClientView{})
		}
		var d StreamDecoder
		events, err := d.Decode(sse.Frame{Data: b})
		if err == nil {
			events = append(events, d.Close(nil)...)
			if err := ir.ValidateStream(events); err != nil {
				t.Fatal(err)
			}
		}
	})
}
