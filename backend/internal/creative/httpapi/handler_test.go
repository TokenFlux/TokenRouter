package httpapi

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
)

// handler_test.go verifies creative multipart upload limits, model-native
// form-field parsing, and browser workspace header normalization.
// Multipart limits are checked while file parts are consumed, before creative
// submission begins. Handler scope tests separately exercise missing and
// malformed workspace headers and confirm that an accepted UUID is normalized
// while retaining the supplied user identifier.

// TestParseCreativeCreateRunMultipartStopsAtTotalLimit uploads two file parts
// whose combined bytes exceed the parser total limit. Parsing returns no
// request and CREATIVE_INPUT_TOO_LARGE before domain submission occurs.
func TestParseCreativeCreateRunMultipartStopsAtTotalLimit(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("group_id", "12"))
	part, err := writer.CreateFormFile("source_images[]", "source.png")
	require.NoError(t, err)
	_, err = part.Write([]byte("123456"))
	require.NoError(t, err)
	part, err = writer.CreateFormFile("source_images[]", "source-2.png")
	require.NoError(t, err)
	_, err = part.Write([]byte("7890"))
	require.NoError(t, err)
	// Finish the multipart boundary so this case reaches the cumulative file-byte
	// limit rather than failing because its synthetic HTTP form is incomplete.
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/creative/runs", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = req

	parsed, err := parseCreativeCreateRunMultipart(ctx, 32, 8)
	require.Nil(t, parsed)
	require.ErrorIs(t, err, creative.ErrCreativeInputTooLarge)
}

// TestCreativeRunScopeFromRequest supplies absent, invalid, and uppercase
// workspace headers to the scope helper. It checks the distinct errors and the
// normalized UUID paired with user seven.
func TestCreativeRunScopeFromRequest(t *testing.T) {
	t.Run("缺失 header", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		_, err := creativeRunScopeFromRequest(c, 7)
		require.ErrorIs(t, err, creative.ErrCreativeWorkspaceRequired)
	})

	t.Run("非法 UUID", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = &http.Request{Header: make(http.Header)}
		c.Request.Header.Set(creative.CreativeWorkspaceHeader, "invalid")
		_, err := creativeRunScopeFromRequest(c, 7)
		require.ErrorIs(t, err, creative.ErrCreativeWorkspaceInvalid)
	})

	t.Run("规范化 UUID", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = &http.Request{Header: make(http.Header)}
		c.Request.Header.Set(creative.CreativeWorkspaceHeader, "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA")
		scope, err := creativeRunScopeFromRequest(c, 7)
		require.NoError(t, err)
		require.Equal(t, creative.CreativeRunScope{UserID: 7, WorkspaceID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, scope)
	})
}

// TestParseCreativeCreateRunMultipartNativeControls submits custom dimensions,
// JPEG compression, style, and reference fidelity fields in a multipart request.
// It verifies normalized field decoding and confirms non-numeric integer fields
// and raw response_mime_type overrides return CREATIVE_INVALID_PARAMS.
func TestParseCreativeCreateRunMultipartNativeControls(t *testing.T) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("group_id", "88"))
	require.NoError(t, writer.WriteField("model", "gpt-image-2.5"))
	require.NoError(t, writer.WriteField("operation", "EDIT"))
	require.NoError(t, writer.WriteField("prompt", "studio product shot"))
	require.NoError(t, writer.WriteField("width", "1536"))
	require.NoError(t, writer.WriteField("height", "1024"))
	require.NoError(t, writer.WriteField("output_format", "WEBP"))
	require.NoError(t, writer.WriteField("output_compression", "85"))
	require.NoError(t, writer.WriteField("complexity", "MEDIUM"))
	require.NoError(t, writer.WriteField("style", "NATURAL"))
	require.NoError(t, writer.WriteField("input_fidelity", "HIGH"))
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, "/creative/runs", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = req

	parsed, err := parseCreativeCreateRunMultipart(ctx, 1024, 2048)
	require.NoError(t, err)
	require.NotNil(t, parsed)
	require.Equal(t, int64(88), parsed.GroupID)
	require.Equal(t, "edit", parsed.Operation)
	require.NotNil(t, parsed.Width)
	require.Equal(t, 1536, *parsed.Width)
	require.NotNil(t, parsed.Height)
	require.Equal(t, 1024, *parsed.Height)
	require.Equal(t, "webp", parsed.OutputFormat)
	require.NotNil(t, parsed.OutputCompression)
	require.Equal(t, 85, *parsed.OutputCompression)
	require.Equal(t, "medium", parsed.Complexity)
	require.Equal(t, "natural", parsed.Style)
	require.Equal(t, "high", parsed.InputFidelity)

	for _, invalidField := range [][2]string{
		{"width", "wide"},
		{"output_compression", "high"},
		{"response_mime_type", "image/webp"},
	} {
		var badBody bytes.Buffer
		badWriter := multipart.NewWriter(&badBody)
		require.NoError(t, badWriter.WriteField("group_id", "88"))
		require.NoError(t, badWriter.WriteField(invalidField[0], invalidField[1]))
		require.NoError(t, badWriter.Close())

		badReq := httptest.NewRequest(http.MethodPost, "/creative/runs", &badBody)
		badReq.Header.Set("Content-Type", badWriter.FormDataContentType())
		badCtx, _ := gin.CreateTestContext(httptest.NewRecorder())
		badCtx.Request = badReq

		badParsed, badErr := parseCreativeCreateRunMultipart(badCtx, 1024, 2048)
		require.Nil(t, badParsed)
		require.ErrorIs(t, badErr, creative.ErrCreativeInvalidParams)
	}
}
