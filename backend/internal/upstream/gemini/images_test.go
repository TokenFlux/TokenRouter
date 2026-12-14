package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// TestGenerateImagesLocalWireAndLastOutput returns two inline image spellings
// from a local TLS generation endpoint. It checks controls,
// post-authentication header override, selection of the last image, zero
// indexing, and response/lifecycle release.
func TestGenerateImagesLocalWireAndLastOutput(t *testing.T) {
	first, last := []byte("\x89PNG\r\n\x1a\nfirst"), []byte("\x89PNG\r\n\x1a\nlast")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/v1beta/models/gemini-image:generateContent", r.URL.Path)
		require.Equal(t, "overridden-fixture", r.Header.Get("x-goog-api-key"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		config, ok := body["generationConfig"].(map[string]any)
		require.True(t, ok)
		imageConfig, ok := config["imageConfig"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "2K", imageConfig["imageSize"])
		thinkingConfig, ok := config["thinkingConfig"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, false, thinkingConfig["includeThoughts"])
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":%q}},{"inline_data":{"mime_type":"image/png","data":%q}}]}}]}`, base64.StdEncoding.EncodeToString(first), base64.StdEncoding.EncodeToString(last))
	}))
	defer server.Close()
	var closes, releases atomic.Int32
	options := ImageOptions{Mode: APIKeyCredential, Model: "gemini-image", APIKey: func() string { return "fixture" }, BaseURL: func() string { return server.URL }, ValidateGeminiBaseURL: func(v string) (string, error) { return v, nil }, ApplyHeaders: func(h http.Header) { h.Set("x-goog-api-key", "overridden-fixture") }, Do: func(req *http.Request) (*http.Response, error) {
		res, err := server.Client().Do(req)
		if res != nil {
			res.Body = &executeBody{ReadCloser: res.Body, closes: &closes}
		}
		return res, err
	}, HTTPError: func(status int, message string) error { return fmt.Errorf("http %d: %s", status, message) }, Invalid: fmt.Errorf, ErrorMessage: func(b []byte) string { return string(b) }, Enter: func() (func(), error) { return func() { releases.Add(1) }, nil }}
	outputs, err := GenerateImages(context.Background(), BuildImageRequest(ImageRequestInput{Prompt: "fixture", ImageSize: "2K", ThinkingLevel: "low"}), options)
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, last, outputs[0].Bytes)
	require.Equal(t, 0, outputs[0].Index)
	require.EqualValues(t, 1, closes.Load())
	require.EqualValues(t, 1, releases.Load())

	// Explicit transparent background serializes as uppercase TRANSPARENT on
	// imageConfig, whereas auto leaves background omitted for legacy models.
	transparentReq := BuildImageRequest(ImageRequestInput{
		Prompt:     "sticker",
		ImageSize:  "8K",
		Background: "transparent",
	})
	require.NotNil(t, transparentReq.GenerationConfig.ImageConfig)
	require.Equal(t, "8K", transparentReq.GenerationConfig.ImageConfig.ImageSize)
	require.Equal(t, "TRANSPARENT", transparentReq.GenerationConfig.ImageConfig.Background)

	autoReq := BuildImageRequest(ImageRequestInput{
		Prompt:     "sticker",
		ImageSize:  "4K",
		Background: "auto",
	})
	require.NotNil(t, autoReq.GenerationConfig.ImageConfig)
	require.Empty(t, autoReq.GenerationConfig.ImageConfig.Background)
}

// TestParseImageOutputsClassifiesSemanticHTTP200Failures feeds safety,
// recitation, NO_IMAGE, text-only refusal, and IMAGE_OTHER HTTP 200 payloads to
// ParseImageOutputs. Nonretryable policy/no-image outcomes must return typed
// ImageSemanticError values without invoking the 502 fallback mapper, while
// bare IMAGE_OTHER remains retryable across providers.
func TestParseImageOutputsClassifiesSemanticHTTP200Failures(t *testing.T) {
	httpCalled := false
	httpErr := func(status int, message string) error {
		httpCalled = true
		return fmt.Errorf("http %d: %s", status, message)
	}

	cases := []struct {
		name      string // subtest scenario label
		payload   string // simulated HTTP 200 JSON body
		category  string // expected semantic failure category
		reason    string // expected upstream reason token
		message   string // expected extracted failure text
		retryable bool   // expected failover retry eligibility
	}{
		{
			name:      "prompt feedback prohibited content",
			payload:   `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT","blockReasonMessage":"Prompt violates safety policy"}}`,
			category:  ImageSemanticContentPolicy,
			reason:    "PROHIBITED_CONTENT",
			message:   "Prompt violates safety policy",
			retryable: false,
		},
		{
			name:      "candidate image safety",
			payload:   `{"candidates":[{"finishReason":"IMAGE_SAFETY","finishMessage":"Generated image filtered by safety check"}]}`,
			category:  ImageSemanticContentPolicy,
			reason:    "IMAGE_SAFETY",
			message:   "Generated image filtered by safety check",
			retryable: false,
		},
		{
			name:      "candidate recitation",
			payload:   `{"candidates":[{"finishReason":"IMAGE_RECITATION","finishMessage":"Protected brand likeness detected"}]}`,
			category:  ImageSemanticRecitation,
			reason:    "IMAGE_RECITATION",
			message:   "Protected brand likeness detected",
			retryable: false,
		},
		{
			name:      "candidate no image",
			payload:   `{"candidates":[{"finishReason":"NO_IMAGE","finishMessage":"Model produced no image candidate"}]}`,
			category:  ImageSemanticNoImage,
			reason:    "NO_IMAGE",
			message:   "Model produced no image candidate",
			retryable: false,
		},
		{
			name:      "text only refusal under stop",
			payload:   `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"thought":true,"text":"internal"},{"text":"I cannot generate an image from this ambiguous request; please describe the visual scene."}]}}]}`,
			category:  ImageSemanticNoImage,
			reason:    "STOP",
			message:   "I cannot generate an image from this ambiguous request; please describe the visual scene.",
			retryable: false,
		},
		{
			name:      "transient image other",
			payload:   `{"candidates":[{"finishReason":"IMAGE_OTHER"}]}`,
			category:  ImageSemanticTransient,
			reason:    "IMAGE_OTHER",
			message:   "",
			retryable: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			httpCalled = false
			outputs, err := ParseImageOutputs([]byte(tc.payload), httpErr)
			require.Nil(t, outputs)
			require.False(t, httpCalled)
			var semErr *ImageSemanticError
			require.ErrorAs(t, err, &semErr)
			require.Equal(t, tc.category, semErr.Category)
			require.Equal(t, tc.reason, semErr.Reason)
			require.Equal(t, tc.message, semErr.Message)
			require.Equal(t, tc.retryable, semErr.Retryable)
		})
	}
}

// TestParseImageOutputsSkipsThoughtImagesAndRejectsErrorEnvelope reproduces an
// IMAGE_SAFETY response carrying an intermediate thought image, an HTTP 200
// top-level error envelope, and truncated JSON. It verifies that thought image
// parts never masquerade as final deliverables and that error envelopes and
// malformed payloads invoke httpError with the expected status code.
func TestParseImageOutputsSkipsThoughtImagesAndRejectsErrorEnvelope(t *testing.T) {
	tinyPNG := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	thoughtBlocked := fmt.Sprintf(
		`{"candidates":[{"finishReason":"IMAGE_SAFETY","finishMessage":"Safety filter blocked final output","content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":%q}}]}}]}`,
		tinyPNG,
	)
	outputs, err := ParseImageOutputs([]byte(thoughtBlocked), func(status int, msg string) error {
		return fmt.Errorf("http %d: %s", status, msg)
	})
	require.Nil(t, outputs)
	var semErr *ImageSemanticError
	require.ErrorAs(t, err, &semErr)
	require.Equal(t, ImageSemanticContentPolicy, semErr.Category)

	var gotStatus int
	var gotMsg string
	outputs, err = ParseImageOutputs([]byte(`{"error":{"code":429,"message":"Resource exhausted"}}`), func(status int, msg string) error {
		gotStatus = status
		gotMsg = msg
		return fmt.Errorf("http %d: %s", status, msg)
	})
	require.Nil(t, outputs)
	require.Error(t, err)
	require.Equal(t, 429, gotStatus)
	require.Equal(t, "Resource exhausted", gotMsg)

	var truncatedStatus int
	outputs, err = ParseImageOutputs([]byte(`{"candidates":[{"content":`), func(status int, msg string) error {
		truncatedStatus = status
		return fmt.Errorf("http %d: %s", status, msg)
	})
	require.Nil(t, outputs)
	require.Error(t, err)
	require.Equal(t, 502, truncatedStatus)
}

// TestGeminiImageResultFailure keeps size and syntax failures outside HTTP recovery.
func TestGeminiImageResultFailure(t *testing.T) {
	for _, tc := range []struct{ body, code string }{
		{`{"candidates":[`, upstream.InvalidImageResponseCode},
		{`{"candidates":[{"content":{"parts":[{"inline_data":{"data":"YWJjZA=="}}]}}]}`, upstream.ImageOutputTooLarge},
		{`{"candidates":[{"content":{"parts":[{"inlineData":{"data":"????"}}]}}]}`, upstream.InvalidImageOutputCode},
	} {
		_, err := parseImageOutputs([]byte(tc.body), nil, upstream.NewImageResponse(protocol.ImageLimits{OutputBytes: 3}))
		var failure *upstream.ImageFailure
		require.ErrorAs(t, err, &failure)
		require.Equal(t, tc.code, failure.Code)
	}
}
