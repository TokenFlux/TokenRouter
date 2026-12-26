package deepseek

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// search_test.go checks the Search wire contract, borrowed request bytes and
// the text and media evidence produced before scheduling.

func TestPrepareSearchRequest(t *testing.T) {
	for _, tc := range []struct {
		body, text, ref string
	}{
		{`{"query":"  test  ","ori_question":null}`, "test", ""},
		{`{"type":"text","query":"news","count":1}`, "news", ""},
		{`{"type":"text_to_image","query":"海报","ori_question":"什么颜色","localization":"1.2.3.4","count":50,"need_content":true,"extra":123}`, "海报\n什么颜色", ""},
		{`{"type":"image_to_image","image":{"url":"HTTPS://example.org/a?sig=%2B","region":{"y_min":0.1,"x_max":0.6}}}`, "", "https://example.org/a?sig=%2B"},
		{`{"type":"image_to_image","image":{"url":"http://example.org/a","region":{}},"query":"  蓝色  "}`, "蓝色", "http://example.org/a"},
	} {
		input := []byte(tc.body)
		got, err := PrepareToolRequest(ToolSearch, "application/json", input)
		require.NoError(t, err)
		require.Equal(t, tc.text, got.ModerationText)
		require.Equal(t, tc.ref, got.ModerationImage.Reference())
		require.Equal(t, tc.body, string(got.Body))
		require.Same(t, &input[0], &got.Body[0])
	}
}

func TestPrepareSearchRequestValidation(t *testing.T) {
	query := strings.Repeat("猫", 10000)
	_, err := PrepareToolRequest(ToolSearch, "", []byte(`{"type":"text_to_image","query":"`+query+`","ori_question":"`+query+`"}`))
	require.NoError(t, err)
	for _, raw := range []string{
		`{"type":"image","query":"test"}`,
		`{"type":null,"query":"test"}`,
		`{"type":"text_to_image"}`,
		`{"type":"text_to_image","query":"  "}`,
		`{"type":"text_to_image","query":"test","image":null}`,
		`{"query":"a","image":{}}`,
		`{"query":"` + query + `x"}`,
		`{"query":"a","ori_question":"` + query + `x"}`,
		`{"query":"a","ori_question":""}`,
		`{"query":"a","count":0}`,
		`{"query":"a","count":51}`,
		`{"query":"a","count":1.1}`,
		`{"query":"a","need_content":"true"}`,
		`{"query":"a","localization":1}`,
		`{"type":"image_to_image","query":"test"}`,
		`{"type":"image_to_image","query":" ","image":{"url":"https://example.org"}}`,
		`{"type":"image_to_image","query":null,"image":{"url":"https://example.org"}}`,
	} {
		_, err := PrepareToolRequest(ToolSearch, "", []byte(raw))
		require.ErrorAs(t, err, new(*RequestValidationError))
	}
}

func TestSearchImageRejectsInvalidSourcesAndRegions(t *testing.T) {
	for _, input := range []string{
		`{}`, `null`, `[]`, `{"url":null}`, `{"url":"https://example.org","base64":null}`,
		`{"url":"https://example.org","base64":"YWJj"}`, `{"url":"file:///tmp/test"}`,
		`{"url":"http://user:pass@example.org"}`, `{"url":"https://:80"}`, `{"url":"https://"}`,
		`{"url":"https://example.org/` + strings.Repeat("x", 8192) + `"}`,
		`{"base64":""}`, `{"base64":"data:image/png;base64,YWJj"}`, `{"base64":"not base64"}`, `{"base64":"YWJj"}`,
		`{"url":"https://example.org","url":"http://example.org"}`,
		`{"url":"https://example.org","region":null}`,
		`{"url":"https://example.org","region":{"x_min":0.5,"x_max":0.5}}`,
		`{"url":"https://example.org","region":{"y_max":0}}`,
		`{"url":"https://example.org","region":{"x_min":-0.1}}`,
		`{"url":"https://example.org","region":{"y_max":1.1}}`,
		`{"url":"https://example.org","region":{"y_min":"0.1"}}`,
	} {
		_, err := PrepareToolRequest(ToolSearch, "", []byte(`{"type":"image_to_image","image":`+input+`}`))
		require.Error(t, err)
	}
}

func TestInlineSearchImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 10, 16))
	for _, format := range []string{"png", "gif", "jpeg", "webp"} {
		var b bytes.Buffer
		switch format {
		case "png":
			require.NoError(t, png.Encode(&b, img))
		case "jpeg":
			require.NoError(t, jpeg.Encode(&b, img, nil))
		case "gif":
			require.NoError(t, gif.Encode(&b, img, nil))
		case "webp":
			// A lossless single-color WebP with a 10 by 16 canvas.
			raw, err := base64.StdEncoding.DecodeString("UklGRhwAAABXRUJQVlA4TA8AAAAvCcADAAdQxIj+ByKi/wEA")
			require.NoError(t, err)
			_, err = b.Write(raw)
			require.NoError(t, err)
		}
		encoded := base64.StdEncoding.EncodeToString(b.Bytes())
		got, err := PrepareToolRequest(ToolSearch, "", []byte(`{"type":"image_to_image","image":{"base64":"`+encoded+`"}}`))
		require.NoError(t, err, format)
		require.Equal(t, "data:image/"+format+";base64,"+encoded, got.ModerationImage.Reference())
		require.Empty(t, got.ModerationText)
		_, err = inlineSearchImage(encoded + "!!!!")
		require.Error(t, err)
	}
	for _, width := range []int{9, 8193} {
		var b bytes.Buffer
		require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, width, 10))))
		_, err := inlineSearchImage(base64.StdEncoding.EncodeToString(b.Bytes()))
		require.ErrorContains(t, err, "dimensions")
	}
}

// Search must reject spellings that a case-insensitive relay could bind to a
// different image or crop than the gateway validated.
func TestSearchRejectsAmbiguousImageFields(t *testing.T) {
	for _, fields := range []string{
		`"url":"https://example.org/a","URL":"https://example.org/b"`,
		`"URL":"https://example.org/b","url":"https://example.org/a"`,
		`"url":"https://example.org/a","Base64":"abc"`,
		`"url":"https://example.org/a","Region":{}`,
		`"url":"https://example.org/a","region":{"x_min":0.1,"X_MIN":0.8}`,
		`"url":"https://example.org/a","region":{"Y_\u004dAX":0.8}`,
	} {
		body := []byte(`{"type":"image_to_image","image":{` + fields + `}}`)
		_, err := PrepareToolRequest(ToolSearch, "application/json", body)
		require.ErrorContains(t, err, "JSON key", fields)
	}
}

// A large, valid inline image must not require a second Base64-sized buffer
// just to pass request validation, including during provider tests.
func TestPrepareSearchBorrowsInlineImage(t *testing.T) {
	var body bytes.Buffer
	_, _ = body.WriteString(`{"type":"image_to_image","image":{"base64":"`)
	encoded := base64.NewEncoder(base64.StdEncoding, &body)
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encoder.Encode(encoded, image.NewRGBA(image.Rect(0, 0, 1024, 1024))))
	require.NoError(t, encoded.Close())
	_, _ = body.WriteString(`"}}`)
	require.Greater(t, body.Len(), 4<<20)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got, err := PrepareToolRequest(ToolSearch, "application/json", body.Bytes())
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.Same(t, &body.Bytes()[0], &got.Body[0])
	// Leave ample space for the stream decoder and JSON validation.
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(body.Len()/2))
}
