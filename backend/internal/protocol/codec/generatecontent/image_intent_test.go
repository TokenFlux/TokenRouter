package generatecontent

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// image_intent_test.go compares scheduler evidence with the full request codec.
func TestImageIntentMatchesDecodedTurns(t *testing.T) {
	const inline = `{"inline_data":{"mime_type":"image/png","data":"YQ=="}}`
	const file = `{"fileData":{"fileUri":"gs://bucket/a.png"}}`
	const history = `{"role":"model","parts":[` + file + `,` + inline + `,{"thought":true,"inlineData":{"mimeType":"image/png","data":"Yg=="}}]},`
	for _, tc := range []struct {
		name, config, prior, refs string
		want                      protocol.ImageIntent
	}{
		{"explicit text", `"responseModalities":["TEXT"],"imageConfig":{"imageSize":"2K"}`, history, "," + inline, protocol.ImageIntent{}},
		{"explicit audio", `"response_modalities":["AUDIO"],"image_config":{}`, "", "", protocol.ImageIntent{}},
		{"empty list", `"responseModalities":[],"imageConfig":{}`, "", "", protocol.ImageIntent{}},
		{"inherits final", `"image_config":{"aspect_ratio":"4:3"}`, history, "", protocol.ImageIntent{Explicit: true, Edit: true, References: 1, Count: 1}},
		{"current replaces history", `"responseModalities":["IMAGE","TEXT"],"candidate_count":2`, history, "," + inline + "," + file, protocol.ImageIntent{Explicit: true, Edit: true, Remote: true, References: 2, Count: 2}},
		{"infer", "", "", "," + inline, protocol.ImageIntent{Infer: true, Edit: true, References: 1, Count: 1}},
		{"document", "", "", `,{"fileData":{"fileUri":"gs://bucket/a.pdf"}}`, protocol.ImageIntent{Infer: true, Count: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"generation_config":{%s},"contents":[%s{"parts":[{"text":"draw"}%s]}]}`, tc.config, tc.prior, tc.refs))
			got, err := InspectImageIntent(body)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			plain, err := DecodeRequest(body)
			require.NoError(t, err)
			require.Equal(t, tc.want.Explicit, plain.Image != nil)
			req, err := DecodeImageRequest(body)
			if !tc.want.Explicit && !tc.want.Infer {
				require.Error(t, err)
				enc, _, err := EncodeRequest(plain, ir.Dialect{})
				require.NoError(t, err)
				require.Contains(t, string(enc), "responseModalities")
				require.Contains(t, string(enc), "imageConfig")
				return
			}
			require.NoError(t, err)
			got.Infer = false
			got.Explicit = true
			require.Equal(t, got, req.ImageIntent())
		})
	}
}

func BenchmarkInspectImageIntent(b *testing.B) {
	for _, key := range []string{"text", "inlineData"} {
		prefix, suffix := `{"contents":[{"parts":[{"text":"`, `"}]}]}`
		if key == "inlineData" {
			prefix, suffix = `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"`, `"}}]}]}`
		}
		body := bytes.Join([][]byte{[]byte(prefix), bytes.Repeat([]byte("a"), 8<<20), []byte(suffix)}, nil)
		b.Run(key, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				_, err := InspectImageIntent(body)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestImageInputSize reads only declared sizes. Unknown tiers survive for
// billing normalization and invalid documents provide no size evidence.
func TestImageInputSize(t *testing.T) {
	for _, size := range []string{"1K", "2K", "4K", "8K", "1k", "4k", "3K", "16K", "invalid", "", "   "} {
		body := []byte(fmt.Sprintf(`{"generationConfig":{"imageConfig":{"imageSize":%q}}}`, size))
		require.Equal(t, strings.TrimSpace(size), ImageInputSize(body))
	}
	for _, body := range []string{`{"contents":[]}`, `{"generationConfig":{"temperature":0.7}}`, `{"generationConfig":{"imageConfig":{}}}`, `not valid json`, `{"broken":`} {
		require.Empty(t, ImageInputSize([]byte(body)))
	}
	require.Equal(t, "4K", ImageInputSize([]byte(`{"generation_config":{"image_config":{"image_size":" 4K "}}}`)))
}
