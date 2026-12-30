package openai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images_response_test.go checks the stream idle budget when the OAuth image
// tool is buffered for a JSON or final-image client.

func TestBufferedImageStreamTimesOutOnlyOnSilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer func() { _ = writer.Close(); _ = reader.Close() }()
		go func() {
			for range 3 {
				time.Sleep(750 * time.Millisecond)
				if _, err := io.WriteString(writer, ": heartbeat\n\n"); err != nil {
					return
				}
			}
		}()
		start := time.Now()
		_, _, _, err := ReadImagesOAuthNonStreaming(&http.Response{Body: reader, ContentLength: -1}, nil, ImageResponseOptions{StreamInterval: func() time.Duration { return time.Second }}, "", "art")
		require.ErrorContains(t, err, "timed out")
		require.Equal(t, 3250*time.Millisecond, time.Since(start))
	})
}

// TestOAuthTaskRetainsFramedImages accepts complete tool items preceding
// a read error, never the truncated tail or an unframed prefix.
func TestOAuthTaskRetainsFramedImages(t *testing.T) {
	const frame = `data: {"type":"response.output_item.done","item":{"type":"image_generation_call","id":"out","result":"aW1n"}}`
	for _, separator := range []string{"\n\n", "\r\n\r\n", "\n\r\n", "\r\r", "\n\r", ""} {
		reader := io.MultiReader(strings.NewReader(frame+separator+"data: {"), iotest.ErrReader(context.DeadlineExceeded))
		resp := &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(reader)}
		interrupted, completed := false, false
		opts := ImageResponseOptions{
			OnInterrupted: func() { interrupted = true },
			Consume:       func(doc *images.Document) error { require.Len(t, doc.Items, 1); completed = true; return nil },
		}
		_, count, _, err := ReadImagesOAuthNonStreaming(resp, nil, opts, "", "image")
		require.True(t, interrupted)
		require.Equal(t, separator != "", completed)
		if separator == "" {
			require.Error(t, err)
			require.Zero(t, count)
		} else {
			require.NoError(t, err)
			require.Equal(t, 1, count)
		}
	}
}

// An empty terminal can precede completed items. A successful terminal
// still ends the exchange and tolerates a malformed trailer.
func TestHostedBufferedLateResults(t *testing.T) {
	const empty = `data: {"type":"response.completed","response":{"output":[],"tool_usage":{"image_gen":{"images":2}}}}` + "\n\n"
	const a = `data: {"type":"response.output_item.done","item":{"type":"image_generation_call","id":"a","result":"YQ=="}}` + "\n\n"
	const b = `data: {"type":"response.output_item.done","item":{"type":"image_generation_call","id":"b","result":"Yg=="}}` + "\n\n"
	const terminal = `data: {"type":"response.completed","response":{"output":[{"type":"image_generation_call","id":"a","result":"YQ=="}]}}` + "\n\n"
	out, seen, err := CollectOpenAIImagesFromResponsesBody([]byte(empty + a + a + b))
	require.NoError(t, err)
	require.True(t, seen)
	require.Len(t, out.Parts, 2)
	require.JSONEq(t, `{"images":2}`, string(out.ToolUsage))
	out, seen, err = CollectOpenAIImagesFromResponsesBody([]byte(terminal + "data: {bad}\n\n" + b))
	require.NoError(t, err)
	require.True(t, seen)
	require.Len(t, out.Parts, 1)
	require.Equal(t, "YQ==", out.Parts[0].Media.Data)
}

// TestHostedLateImageDoneMarker ends a held-open stream as soon as the
// sentinel follows the late image. A subsequent transport error is irrelevant.
func TestHostedLateImageDoneMarker(t *testing.T) {
	const body = "data: " + `{"type":"response.completed","response":{"output":[]}}` + "\n\n" +
		"data: " + `{"type":"response.output_item.done","item":{"type":"image_generation_call","result":"YQ=="}}` + "\n\r\n" +
		"data: [DONE]\r\n\r\n"
	reader := io.MultiReader(iotest.OneByteReader(strings.NewReader(body)), iotest.ErrReader(io.ErrUnexpectedEOF))
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(reader)}
	opts := imagesTestResponseOptions()
	sink := new(imagesContractSink)
	_, count, _, err := ReadImagesOAuthStreaming(resp, upstream.NewOutputContext(sink), opts, time.Now(), "", "image_generation", "image")
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.Equal(t, 1, strings.Count(strings.Join(sink.chunks, ""), "event: image_generation.completed"))
}
