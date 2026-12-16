package images

import (
	"bytes"
	"slices"
	"testing"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// request_encode_test.go checks target isolation, deterministic multipart
// bodies and direct conversion from a native request to the hosted tool.

func TestGenerationRetainsNativeExtrasAndExplicitZero(t *testing.T) {
	c := Codec{Protocol: protocol.ProtocolImagesGenerations}
	req, err := c.DecodeRequest([]byte(`{"model":"demo","prompt":"sun","output_format":"webp","output_compression":0,"ext":{"num":9223372036854775807}}`))
	if err != nil {
		t.Fatal(err)
	}
	body, typ, losses, err := EncodeRequest(req, ir.Dialect{})
	if err != nil || typ != "application/json" || len(losses) != 0 {
		t.Fatalf("encode native request: %v %s %v", err, typ, losses)
	}
	if !bytes.Contains(body, []byte(`"num":9223372036854775807`)) || !bytes.Contains(body, []byte(`"output_compression":0`)) {
		t.Fatalf("unexpected generation payload %s", body)
	}
	again, err := c.DecodeRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, _, _, err := EncodeRequest(again, ir.Dialect{})
	if err != nil || !bytes.Equal(roundTrip, body) {
		t.Fatalf("generation round trip was unstable: %v", err)
	}
	d := ir.Dialect{Image: ir.ImageDialect{OAuth: true, MainModel: "driver"}}
	tool, _, losses, err := EncodeRequest(req, d)
	if err != nil || bytes.Contains(tool, []byte(`"ext"`)) || !slices.Contains(losses, ir.Loss{Kind: ir.LossExtraDropped}) {
		t.Fatalf("foreign extensions reached the hosted tool: %v %v", err, losses)
	}
}

func TestEditMultipartAndToolShareOrderedUploads(t *testing.T) {
	c := Codec{Protocol: protocol.ProtocolImagesEdits}
	req, err := c.DecodeRequest([]byte(`{"prompt":"cat","model":"image","images":[{"image_url":"data:image/png;base64,YQ=="},{"image_url":"data:image/jpeg;base64,Yg=="}],"mask":{"image_url":"data:image/png;base64,Yw=="},"input_fidelity":"high"}`))
	if err != nil {
		t.Fatal(err)
	}
	body, typ, losses, err := EncodeRequest(req, ir.Dialect{})
	if err != nil || len(losses) != 0 {
		t.Fatalf("encode edit: %v %v", err, losses)
	}
	again, nextType, _, err := EncodeRequest(req, ir.Dialect{})
	if err != nil || typ != nextType || !bytes.Equal(body, again) {
		t.Fatalf("edit payload or boundary changed on retry: %v", err)
	}
	for _, part := range []string{"\r\n\r\na\r\n", "\r\n\r\nb\r\n", "\r\n\r\nc\r\n"} {
		index := bytes.Index(body, []byte(part))
		if index < 0 {
			t.Fatal("missing or out-of-order source or mask")
		}
		body = body[index+len(part):]
	}
	tool, _, losses, err := EncodeRequest(req, ir.Dialect{Image: ir.ImageDialect{OAuth: true, MainModel: "driver"}})
	if err != nil || !bytes.Contains(tool, []byte(`"input_image_mask":{"image_url":"data:image/png;base64,Yw=="}`)) {
		t.Fatalf("unexpected tool mask: %v %s", err, tool)
	}
	if bytes.Contains(tool, []byte("input_fidelity")) || !slices.Contains(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "image.input_fidelity"}) {
		t.Fatalf("unsupported input fidelity must be reported: %v", losses)
	}
	if _, _, _, err := EncodeRequest(req, ir.Dialect{Image: ir.ImageDialect{Grok: true}}); err == nil {
		t.Fatal("Grok accepted a mask")
	}
	req.Messages[0].Parts[1].Media = ir.ImageReference("https://example.invalid/source.jpg")
	if _, _, _, err := EncodeRequest(req, ir.Dialect{}); err == nil {
		t.Fatal("multipart upload accepted a remote URL")
	}
}
