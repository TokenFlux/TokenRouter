package upstream

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/textproto"
	"testing"

	"github.com/stretchr/testify/require"
)

// image_request_parse_test.go checks native image request validation before
// provider selection. Animation controls are shared by JSON and multipart input,
// while malformed or ambiguous controls must not reach an authenticated upstream.

// TestParseImageRequestGIF rejects incompatible and ambiguous animation controls.
// These failures occur before provider selection, including duplicate fields whose
// effective value could otherwise differ between the gateway and upstream parser.
func TestParseImageRequestGIF(t *testing.T) {
	for _, fields := range []string{
		`"stream":true`, `"partial_images":0`, `"mask":{}`, `"output_compression":80`,
		`"frame_count":1`, `"frame_count":2.5`, `"frame_duration_ms":2001`,
		`"frame_count":"null"`, `"frame_duration_ms":"null"`,
		`"size":"16x16extra"`, `"output_format":"png"`,
	} {
		_, err := ParseImageRequest("/v1/images/generations", "application/json", []byte(`{"output_format":"gif",`+fields+`}`))
		require.Error(t, err, fields)
	}
	err := ValidateGIFJSONControls([]byte(`{"tools":[{"type":"image_generation","output_format":"png"}],"tools":[{"type":"image_generation","output_format":"gif"}]}`))
	require.Error(t, err)
}

// TestParseImageRequestNullableAnimationControls compares omitted and null JSON
// controls for generation and editing. GIF defaults preserve explicit companion
// values, while static requests keep their animation settings absent.
func TestParseImageRequestNullableAnimationControls(t *testing.T) {
	for _, endpoint := range []string{OpenAIImagesGenerationsEndpoint, OpenAIImagesEditsEndpoint} {
		t.Run(endpoint, func(t *testing.T) {
			for _, test := range []struct {
				name     string // request case label
				fields   string // supplied JSON options
				frames   int    // expected frame count
				duration int    // milliseconds per frame
			}{
				{"omitted", `"output_format":"gif"`, 9, 200},
				{"null_count", `"output_format":"gif","frame_count":null`, 9, 200},
				{"null_duration", `"output_format":"gif","frame_duration_ms":null`, 9, 200},
				{"both_null", `"output_format":"gif","frame_count":null,"frame_duration_ms":null`, 9, 200},
				{"explicit_duration", `"output_format":"gif","frame_count":null,"frame_duration_ms":500`, 9, 500},
				{"explicit_count", `"output_format":"gif","frame_count":3,"frame_duration_ms":null`, 3, 200},
				{"static", `"output_format":"png","frame_count":null,"frame_duration_ms":null`, 0, 0},
			} {
				t.Run(test.name, func(t *testing.T) {
					refs := ""
					if endpoint == OpenAIImagesEditsEndpoint {
						refs = `"images":[{"image_url":"https://example.com/reference.png"}],`
					}
					body := `{"model":"gpt-image-2.6-flare","prompt":"fixture",` + refs + test.fields + `}`
					req, err := ParseImageRequest(endpoint, "application/json", []byte(body))
					require.NoError(t, err)
					if test.frames == 0 {
						require.Nil(t, req.Image.FrameCount)
						require.Nil(t, req.Image.FrameDurationMS)
						return
					}
					require.NotNil(t, req.Image.FrameCount)
					require.NotNil(t, req.Image.FrameDurationMS)
					require.Equal(t, test.frames, *req.Image.FrameCount)
					require.Equal(t, test.duration, *req.Image.FrameDurationMS)
				})
			}
		})
	}
}

// TestParseImageRequestRejectsDuplicateAndCaseVariantControls verifies that
// JSON and multipart image requests reject duplicate or case-ambiguous scalar
// controls while still accepting multi-file image edit uploads.
func TestParseImageRequestRejectsDuplicateAndCaseVariantControls(t *testing.T) {
	for _, body := range []string{
		`{"model":"gpt-image-1-mini","prompt":"cat","model":"gpt-image-2"}`,
		`{"model":"gpt-image-1-mini","Model":"gpt-image-2","prompt":"cat"}`,
		`{"model":"gpt-image-2","Prompt":"cat"}`,
	} {
		_, err := ParseImageRequest(OpenAIImagesGenerationsEndpoint, "application/json", []byte(body))
		require.Error(t, err, body)
	}

	buildEditMultipart := func(fields [][2]string, files [][2]string) ([]byte, string) {
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		for _, field := range fields {
			require.NoError(t, writer.WriteField(field[0], field[1]))
		}
		for _, file := range files {
			part, err := writer.CreateFormFile(file[0], file[1])
			require.NoError(t, err)
			_, err = part.Write([]byte("PNGDATA"))
			require.NoError(t, err)
		}
		require.NoError(t, writer.Close())
		return buf.Bytes(), writer.FormDataContentType()
	}

	validBody, validType := buildEditMultipart(
		[][2]string{{"model", "gpt-image-2"}, {"prompt", "combine"}},
		[][2]string{{"image", "a.png"}, {"image", "b.png"}},
	)
	parsed, err := ParseImageRequest(OpenAIImagesEditsEndpoint, validType, validBody)
	require.NoError(t, err)
	require.Len(t, parsed.ImageReferences(), 2)

	for _, fields := range [][][2]string{
		{{"model", "gpt-image-1-mini"}, {"model", "gpt-image-2"}, {"prompt", "edit"}},
		{{"model", "gpt-image-1-mini"}, {"Model", "gpt-image-2"}, {"prompt", "edit"}},
		{{"model", "gpt-image-2"}, {"prompt", "safe"}, {"prompt", "blocked"}},
		{{"model", "gpt-image-2.6-flare"}, {"complexity", "low"}, {"complexity", "high"}, {"prompt", "edit"}},
		{{"model", "gpt-image-2.6-flare"}, {"Complexity", "low"}, {"prompt", "edit"}},
	} {
		badBody, badType := buildEditMultipart(fields, [][2]string{{"image", "a.png"}})
		_, err := ParseImageRequest(OpenAIImagesEditsEndpoint, badType, badBody)
		require.Error(t, err)
	}

	jsonComplexity, err := ParseImageRequest(OpenAIImagesGenerationsEndpoint, "application/json", []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"poster","complexity":"low"}`))
	require.NoError(t, err)
	require.Equal(t, "low", jsonComplexity.Image.Complexity)
	nullComplexity, err := ParseImageRequest(OpenAIImagesGenerationsEndpoint, "application/json", []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"poster","complexity":null}`))
	require.NoError(t, err)
	require.Empty(t, nullComplexity.Image.Complexity)

	mpComplexityBody, mpComplexityType := buildEditMultipart(
		[][2]string{{"model", "gpt-image-2.6-flare"}, {"prompt", "swap sign"}, {"complexity", "low"}},
		[][2]string{{"image", "a.png"}},
	)
	mpComplexity, err := ParseImageRequest(OpenAIImagesEditsEndpoint, mpComplexityType, mpComplexityBody)
	require.NoError(t, err)
	require.Equal(t, "low", mpComplexity.Image.Complexity)
}

// TestValidateGIFJSONControls_EscapedNestedAndZeroAllocNonAnimated exercises
// escaped animation control keys, nested hosted image_generation tools in
// array, object, and missing-comma array forms, and non-animated duplicate
// fields. Large non-animated Responses payloads must keep body inspection
// zero-copy over borrowed ParseView slices.
func TestValidateGIFJSONControls_EscapedNestedAndZeroAllocNonAnimated(t *testing.T) {
	require.ErrorContains(
		t,
		ValidateGIFJSONControls([]byte(`{"output\u005fformat":"GIF","model":"gpt-image-2","model":"gpt-image-1"}`)),
		"duplicate GIF control: model",
	)
	require.ErrorContains(
		t,
		ValidateGIFJSONControls([]byte(`{"model":"gpt-5","tools":[{"type":"image_generation","frame\u005fcount":4,"action":"generate","action":"edit"}]}`)),
		"duplicate GIF control: action",
	)
	require.ErrorContains(
		t,
		ValidateGIFJSONControls([]byte(`{"model":"gpt-5","tools":{"type":"image_generation","output_format":"gif","n":1,"n":2}}`)),
		"duplicate GIF control: n",
	)
	malformedTools := []byte(`{"tools":[{}{"output_format":"gif","n":1,"n":2}]}`)
	require.ErrorContains(
		t,
		ValidateGIFJSONControls(malformedTools),
		"duplicate GIF control: n",
	)
	_, err := ParseImageRequest(OpenAIImagesGenerationsEndpoint, "application/json", malformedTools)
	require.ErrorContains(t, err, "duplicate GIF control: n")
	require.NoError(
		t,
		ValidateGIFJSONControls([]byte(`{"model":"gpt-5","model":"gpt-5","tools":[{"type":"image_generation","output_format":"png"}],"input":"static"}`)),
	)

	var noToolsBuf bytes.Buffer
	_, _ = noToolsBuf.WriteString(`{"model":"gpt-5","input":[`)
	msg := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + string(bytes.Repeat([]byte("z"), 8192)) + `"}]}`
	for i := range 256 {
		if i > 0 {
			_ = noToolsBuf.WriteByte(',')
		}
		_, _ = noToolsBuf.WriteString(msg)
	}
	_, _ = noToolsBuf.WriteString(`]}`)
	noToolsBody := noToolsBuf.Bytes()
	noToolsAllocs := testing.AllocsPerRun(10, func() {
		if err := ValidateGIFJSONControls(noToolsBody); err != nil {
			t.Fatal(err)
		}
	})
	require.Equal(t, 0.0, noToolsAllocs)

	var buf bytes.Buffer
	_, _ = buf.WriteString(`{"model":"gpt-5","tools":[{"type":"function","name":"ping"}],"input":[`)
	for i := range 256 {
		if i > 0 {
			_ = buf.WriteByte(',')
		}
		_, _ = buf.WriteString(msg)
	}
	_, _ = buf.WriteString(`]}`)
	largeBody := buf.Bytes()
	snapshot := bytes.Clone(largeBody)

	res := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := ValidateGIFJSONControls(largeBody); err != nil {
				b.Fatal(err)
			}
		}
	})
	require.LessOrEqual(t, res.AllocedBytesPerOp(), int64(256))
	require.Equal(t, snapshot, largeBody)
}

// BenchmarkValidateGIFJSONControls8MB measures borrowed ParseView GIF control
// validation on an 8 MiB, 1,024-message Responses payload carrying an ordinary
// function tool. It reports throughput and heap allocations on non-animated bodies.
func BenchmarkValidateGIFJSONControls8MB(b *testing.B) {
	msg := `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + string(bytes.Repeat([]byte("a"), 8192)) + `"}]}`
	var buf bytes.Buffer
	_, _ = buf.WriteString(`{"model":"gpt-5","stream":false,"tools":[{"type":"function","name":"ping"}],"input":[`)
	for i := range 1024 {
		if i > 0 {
			_ = buf.WriteByte(',')
		}
		_, _ = buf.WriteString(msg)
	}
	_, _ = buf.WriteString(`]}`)
	body := buf.Bytes()
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := ValidateGIFJSONControls(body); err != nil {
			b.Fatal(err)
		}
	}
}

// TestImageMultipartOverflow rejects an otherwise valid edit whose last
// reference exceeds the upload budget. It must never turn into a smaller edit.
func TestImageMultipartOverflow(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	f, err := w.CreateFormFile("image", "source.png")
	require.NoError(t, err)
	_, err = f.Write(make([]byte, OpenAIImageMaxUploadPartSize+1))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	_, err = ParseImageRequest(OpenAIImagesEditsEndpoint, w.FormDataContentType(), body.Bytes())
	require.ErrorIs(t, err, ErrImagePartTooLarge)
}

// TestImagesOperationBoundary checks both encodings before routing. Uploads
// cannot turn a generation-only entry into an edit, even with a compatible target.
func TestImagesOperationBoundary(t *testing.T) {
	for _, field := range []string{"image", "image[]", "mask", "images", "reference_images"} {
		t.Run(field, func(t *testing.T) {
			var buf bytes.Buffer
			w := multipart.NewWriter(&buf)
			require.NoError(t, w.WriteField("prompt", "draw"))
			part, err := w.CreateFormFile(field, "photo.png")
			require.NoError(t, err)
			_, err = part.Write([]byte("photo"))
			require.NoError(t, err)
			require.NoError(t, w.Close())
			_, err = ParseImageRequest(OpenAIImagesGenerationsEndpoint, w.FormDataContentType(), buf.Bytes())
			require.ErrorContains(t, err, "edits endpoint")
		})
	}
	for _, raw := range []string{
		`{"prompt":"draw","images":[{"image_url":"data:image/png;base64,YQ=="}]}`,
		`{"prompt":"draw","mask":{"image_url":"https://example.com/mask.png"}}`,
		`{"prompt":"draw","image":{"url":"https://example.com/source.png"}}`,
	} {
		_, err := ParseImageRequest(OpenAIImagesGenerationsEndpoint, "application/json", []byte(raw))
		require.ErrorContains(t, err, "edits endpoint")
	}
}

// TestImagesSharedRequest checks controls, reference order and moderation
// when the prompt arrives after the files and the mask precedes a source.
func TestImagesSharedRequest(t *testing.T) {
	const raw = `{"model":" art ","prompt":" edit ","stream":true,"size":"1024x1024","response_format":"B64_JSON","output_compression":0,"partial_images":0,"images":[{"image_url":"data:image/png;base64,YQ=="},{"image_url":"data:image/png;base64,Yg=="}],"mask":{"image_url":"data:image/png;base64,bQ=="}}`
	js, err := ParseImageRequest(OpenAIImagesEditsEndpoint, "application/json", []byte(raw))
	require.NoError(t, err)

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, entry := range [][2]string{{"image[]", "a"}, {"mask", "m"}, {"image[1]", "b"}} {
		f, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="` + entry[0] + `"; filename="input.png"`},
			"Content-Type":        {"image/png"},
		})
		require.NoError(t, err)
		_, err = f.Write([]byte(entry[1]))
		require.NoError(t, err)
	}
	for _, field := range [][2]string{{"model", " art "}, {"prompt", " edit "}, {"size", "1024x1024"}, {"stream", "true"}, {"partial_images", "0"}, {"output_compression", "0"}, {"response_format", "B64_JSON"}} {
		require.NoError(t, w.WriteField(field[0], field[1]))
	}
	require.NoError(t, w.Close())
	before := bytes.Clone(body.Bytes())
	mp, err := ParseImageRequest(OpenAIImagesEditsEndpoint, w.FormDataContentType(), body.Bytes())
	require.NoError(t, err)
	require.True(t, mp.IsEdits())
	require.Equal(t, "art", mp.Model)
	require.Equal(t, 2, mp.ImageIntent().References)
	require.Equal(t, js.ImageIntent(), mp.ImageIntent())
	require.Equal(t, js.StickySessionSeed(), mp.StickySessionSeed())
	for _, parsed := range []*ImageRequest{js, mp} {
		require.Equal(t, "inpaint", parsed.Image.Operation)
		require.Equal(t, "b64_json", parsed.Image.ResponseFormat)
		require.True(t, parsed.Stream)
		require.Equal(t, new(0), parsed.Image.PartialImages)
		require.Equal(t, new(0), parsed.Image.OutputCompression)
		require.JSONEq(t, `{"prompt":"edit","images":[{"image_url":"data:image/png;base64,YQ=="},{"image_url":"data:image/png;base64,Yg=="},{"image_url":"data:image/png;base64,bQ=="}]}`, string(parsed.ModerationBody()))
	}
	require.Equal(t, before, body.Bytes())
}

// TestImagesPromptlessAffinity verifies the original request bytes supply
// the routing fingerprint even when the admitted model is inherited later.
func TestImagesPromptlessAffinity(t *testing.T) {
	body := []byte(`{"size":"1024x1024","future":9007199254740993}`)
	req, err := ParseImageRequest(OpenAIImagesGenerationsEndpoint, "application/json", body)
	require.NoError(t, err)
	canonical := req.Request
	require.Empty(t, canonical.Model)
	require.Equal(t, "generate", req.Image.Operation)
	req.Model = "group-default"
	require.Equal(t, "group-default", canonical.Model)
	require.Equal(t, "9007199254740993", string(req.Extra.Members["future"]))
	sum := sha256.Sum256(body)
	require.Equal(t, "openai-images|/v1/images/generations|group-default|1024x1024||body="+hex.EncodeToString(sum[:8]), req.StickySessionSeed())
	metadata, err := json.Marshal(req)
	require.NoError(t, err)
	require.NotContains(t, string(metadata), hex.EncodeToString(sum[:8]))
	require.NotContains(t, string(metadata), "9007199254740993")
}

// BenchmarkImageRequestAdmission measures parsing and reading the intent at
// admission and across two attempts. Both encodings carry three references.
func BenchmarkImageRequestAdmission(b *testing.B) {
	var multipartBody bytes.Buffer
	writer := multipart.NewWriter(&multipartBody)
	if err := writer.WriteField("prompt", "edit"); err != nil {
		b.Fatal(err)
	}
	for range 3 {
		file, err := writer.CreateFormFile("image[]", "a.png")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := file.Write([]byte("image")); err != nil {
			b.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		b.Fatal(err)
	}
	const ref = `{"image_url":"data:image/png;base64,aW1hZ2U="}`
	for _, input := range []struct {
		name        string
		contentType string
		body        []byte
	}{
		{"json", "application/json", []byte(`{"prompt":"edit","images":[` + ref + "," + ref + "," + ref + `]}`)},
		{"multipart", writer.FormDataContentType(), multipartBody.Bytes()},
	} {
		b.Run(input.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				req, err := ParseImageRequest(OpenAIImagesEditsEndpoint, input.contentType, input.body)
				if err != nil {
					b.Fatal(err)
				}
				for range 3 {
					if req.ImageIntent().References != 3 {
						b.Fatal("missing references")
					}
				}
			}
		})
	}
}
