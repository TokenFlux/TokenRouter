package upstream

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// TestImageByteDefaultsRemainCompatible supplies an unpadded standard-base64
// payload with a PNG prefix. It checks the decoded fixture bytes and PNG label
// returned to image consumers.
func TestImageByteDefaultsRemainCompatible(t *testing.T) {
	data := []byte("\x89PNG\r\n\x1a\nfixture")
	decoded, err := NewImageResponse(protocol.ImageLimits{}).Decode([]byte(base64.RawStdEncoding.EncodeToString(data)))
	require.NoError(t, err)
	require.Equal(t, data, decoded.Bytes)
	require.Equal(t, "image/png", decoded.Mime)
}

// TestImageResponseRead distinguishes complete, overflowing and interrupted bodies.
func TestImageResponseRead(t *testing.T) {
	for _, size := range []int{7, 8, 9} {
		for _, declared := range []int64{-1, int64(size)} {
			response := NewImageResponse(protocol.ImageLimits{ResponseBytes: 8})
			src := strings.NewReader(strings.Repeat("a", size))
			data, err := response.Read(&http.Response{Body: io.NopCloser(src), ContentLength: declared, StatusCode: 200})
			if size <= 8 {
				require.NoError(t, err)
				require.Len(t, data, size)
				require.EqualValues(t, size, response.BytesRead)
				continue
			}
			var overflow *ImageFailure
			require.ErrorAs(t, err, &overflow)
			require.Equal(t, ImageResponseTooLarge, overflow.Code)
			require.Nil(t, data)
			if declared > 0 {
				require.Equal(t, size, src.Len())
			} else {
				require.EqualValues(t, 9, response.BytesRead)
			}
			require.Contains(t, response.Detail(overflow.Stage), `"upstream_status_code":200`)
		}
	}
	r := NewImageResponse(protocol.ImageLimits{ResponseBytes: 8})
	_, err := r.Read(&http.Response{Body: io.NopCloser(strings.NewReader("abc")), ContentLength: 8})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	_, err = zw.Write(bytes.Repeat([]byte{'x'}, 256))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	length := int64(compressed.Len())
	zr, err := gzip.NewReader(&compressed)
	require.NoError(t, err)
	defer func() { require.NoError(t, zr.Close()) }()
	r = NewImageResponse(protocol.ImageLimits{ResponseBytes: 64})
	_, err = r.Read(&http.Response{Body: zr, ContentLength: length, Uncompressed: true})
	require.ErrorContains(t, err, "too large")
	require.EqualValues(t, 65, r.BytesRead)
}

// TestImageResponseDecode exercises padded and raw payloads at the decoded boundary.
func TestImageResponseDecode(t *testing.T) {
	r := NewImageResponse(protocol.ImageLimits{OutputBytes: 11})
	for _, codec := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		for _, n := range []int{10, 11, 12} {
			data := bytes.Repeat([]byte{'x'}, n)
			text := codec.EncodeToString(data)
			file, err := r.Decode([]byte(text[:4] + "\r\n" + text[4:]))
			if n <= 11 {
				require.NoError(t, err)
				require.Equal(t, data, file.Bytes)
			} else {
				var failure *ImageFailure
				require.ErrorAs(t, err, &failure)
				require.Equal(t, ImageOutputTooLarge, failure.Code)
			}
		}
	}
	for _, raw := range []string{"", "=", "!!!!", "YQ==!", "YQ==YQ==", "YQ="} {
		_, err := r.Decode([]byte(raw))
		require.Error(t, err, raw)
	}
}

// TestDecodeOutputChecksContainer distinguishes valid image headers from a
// complete transfer while preserving measured animation metadata.
func TestDecodeOutputChecksContainer(t *testing.T) {
	const gif = "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAkQBACwAAAAAAQABAAACAkQBADs="
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	const webp = "UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA"
	var jpg bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 1, 1)), nil))
	r := NewImageResponse(protocol.ImageLimits{})
	for _, tc := range []struct {
		data, mime string
		frames     int
	}{
		{png, "image/png", 0},
		{gif, "image/gif", 2},
		{webp, "image/webp", 0},
		{base64.StdEncoding.EncodeToString(jpg.Bytes()), "image/jpeg", 0},
	} {
		img, err := r.DecodeOutput([]byte(tc.data))
		require.NoError(t, err)
		require.Equal(t, "1x1", img.Size)
		require.Equal(t, tc.mime, img.Mime)
		require.Equal(t, tc.frames, img.FrameCount)
		_, err = r.DecodeOutput([]byte(tc.data[:len(tc.data)-4]))
		var failure *ImageFailure
		require.ErrorAs(t, err, &failure)
		require.Equal(t, InvalidImageOutputCode, failure.Code)
	}
}

// TestImageDocumentSpans preserves escaped JSON strings, validates late entries and enforces file size.
func TestImageDocumentSpans(t *testing.T) {
	response := NewImageResponse(protocol.ImageLimits{OutputBytes: 3})
	doc, _, err := response.InspectImages([]byte(`{"data":[{"b64_json":"Y\u0057Jj","size":"8K"},{"url":"https:\/\/example.org"}]}`))
	require.NoError(t, err)
	require.Equal(t, "YWJj", string(doc.Items[0].Encoded))
	require.Equal(t, "https://example.org", string(doc.Items[1].URL))
	require.Equal(t, []string{"8K"}, doc.Sizes)
	for _, raw := range []string{`{"data":[{"b64_json":"YQ=="},{}]}`, `{"data":[{"b64_json":"YQ=="}]}{}`, `{"data":[`, `[]`, `{"usage":false,"data":[{"url":"url"}]}`} {
		_, _, err = response.InspectImages([]byte(raw))
		var failure *ImageFailure
		require.ErrorAs(t, err, &failure)
		require.Equal(t, InvalidImageResponseCode, failure.Code)
	}
	_, _, err = response.InspectImages([]byte(`{"data":[{"b64_json":"YWJjZA=="}]}`))
	var failure *ImageFailure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, ImageOutputTooLarge, failure.Code)
}
