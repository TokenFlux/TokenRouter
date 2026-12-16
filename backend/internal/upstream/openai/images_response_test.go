package openai

import (
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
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
