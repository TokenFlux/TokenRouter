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
	for _, separator := range []string{"\n\n", "\r\n\r\n", ""} {
		reader := io.MultiReader(strings.NewReader(frame+separator+"data: {"), iotest.ErrReader(context.DeadlineExceeded))
		resp := &http.Response{StatusCode: http.StatusOK, ContentLength: -1, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(reader)}
		interrupted, completed := false, false
		opts := ImageResponseOptions{
			OnInterrupted: func() { interrupted = true }, OnCompleted: func() { completed = true },
			Consume: func(doc *images.Document) error { require.Len(t, doc.Items, 1); return nil },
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
