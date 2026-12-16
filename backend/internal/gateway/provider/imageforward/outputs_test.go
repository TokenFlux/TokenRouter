package imageforward

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// outputs_test.go verifies that IR, task delivery and billing share a receipt
// and that retries are limited to downloading existing outputs.

// TestImageReceiptProjection retains the URL fallback and uses actual output
// dimensions. Explicit modality details must not be added to the input total.
func TestImageReceiptProjection(t *testing.T) {
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mPk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	require.NoError(t, err)
	response := upstream.NewImageResponse(protocol.ImageLimits{})
	doc, raw, err := response.InspectImages([]byte(`{"created":42,"model":"actual","size":"1024x1024","data":[{"url":"https://cdn.example.com/result.png","quality":"high","revised_prompt":"upstream"}]}`))
	require.NoError(t, err)
	require.Empty(t, raw)
	var diag AttemptDiagnostics
	err = diag.consumeImageOutputs(t.Context(), doc, response, func(_ context.Context, rawURL string) (string, error) {
		require.True(t, strings.HasPrefix(rawURL, "https://cdn.example.com/"))
		return base64.StdEncoding.EncodeToString(png), nil
	})
	require.NoError(t, err)
	diag.observeImagesResult(upstream.AttemptResult{
		ObservedImages: 1, HasUsage: true,
		Usage: protocol.TokenUsage{
			InputTokens: 80, CacheReadInputTokens: 10, CacheCreationInputTokens: 5, OutputTokens: 90,
			ImageInputTokens: 32, ImageCacheReadTokens: 7, ImageOutputTokens: 84,
		},
	})
	require.NoError(t, ir.ValidateResponse(diag.Response))
	require.Equal(t, "actual", diag.Response.Model)
	require.EqualValues(t, 42, diag.Response.CreatedAt)
	require.Equal(t, []string{"1x1"}, diag.ImageOutputSizes)
	require.Equal(t, "high", diag.ServedImageQuality)
	require.Len(t, diag.Outputs, 1)
	require.Equal(t, png, diag.Outputs[0].Bytes)
	media := diag.Response.Parts[0].Media
	require.Same(t, &diag.Outputs[0].Bytes[0], &media.Bytes[0])
	require.Equal(t, "upstream", media.RevisedPrompt)
	require.Equal(t, "1x1", media.Size)
	require.Equal(t, ir.MediaSourceBytes, media.Source)
	require.EqualValues(t, 80, diag.Response.Usage.InclusiveInputTokens())
	require.Same(t, diag.Usage, diag.Response.Usage)
	u := diag.creativeUsage()
	require.Equal(t, 65, u.InputTokens)
	require.Equal(t, 10, u.CacheReadTokens)
	require.Equal(t, 32, u.ImageInputTokens)
	require.Equal(t, 7, u.ImageCacheReadTokens)
	require.Equal(t, 84, u.ImageOutputTokens)
	require.Equal(t, 90, u.OutputTokens)
}

// TestImageReceiptUsagePresence distinguishes no usage from all-zero usage
// and preserves Gemini's already disjoint cache accounting.
func TestImageReceiptUsagePresence(t *testing.T) {
	for _, reported := range []bool{false, true} {
		var diag AttemptDiagnostics
		diag.acceptImage(upstream.DecodedImage{Bytes: []byte("img"), Mime: "image/png"}, upstream.ImageItem{}, 0)
		diag.observeImagesResult(upstream.AttemptResult{ObservedImages: 1, HasUsage: reported})
		require.Equal(t, reported, diag.creativeUsage().HasUsage)
		require.Equal(t, reported, diag.Response.Usage != nil)
	}
	var diag AttemptDiagnostics
	diag.projectResult(&ir.Usage{Input: 7, CacheRead: 4, ImageCacheRead: 3})
	require.Equal(t, 7, diag.creativeUsage().InputTokens)
	require.Equal(t, 3, diag.creativeUsage().ImageCacheReadTokens)
}

// TestImageReceiptDownloadFailure preserves settlement evidence without
// publishing a successful image when all protected download attempts fail.
func TestImageReceiptDownloadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var diag AttemptDiagnostics
		response := upstream.NewImageResponse(protocol.ImageLimits{})
		doc, _, err := response.InspectImages([]byte(`{"data":[{"url":"https://cdn.example.com/result.png"}]}`))
		require.NoError(t, err)
		downloads := 0
		err = diag.consumeImageOutputs(t.Context(), doc, response, func(context.Context, string) (string, error) {
			downloads++
			return "", errors.New("expired")
		})
		require.Equal(t, upstream.ImageDownloadFailure(), err)
		diag.observeImagesResult(upstream.AttemptResult{
			ObservedImages: 1, HasUsage: true,
			Usage: protocol.TokenUsage{InputTokens: 7, CacheCreationInputTokens: 3, OutputTokens: 11},
		})
		require.Equal(t, 3, downloads)
		require.Equal(t, 1, diag.ObservedImages)
		require.EqualValues(t, 11, diag.Usage.Output)
		require.EqualValues(t, 3, diag.Usage.CacheWrite)
		require.EqualValues(t, 4, diag.Usage.Input)
		require.Nil(t, diag.Response)
		require.Empty(t, diag.Outputs)
	})
}
