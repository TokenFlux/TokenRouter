package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images_test.go verifies image transport and semantic response handling.

// TestGenerateImagesLocalWireAndLastOutput returns two inline image spellings
// from a local TLS generation endpoint. It checks controls,
// post-authentication header override, selection of the last image, zero
// indexing, and response/lifecycle release.
func TestGenerateImagesLocalWireAndLastOutput(t *testing.T) {
	first, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC")
	require.NoError(t, err)
	last, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	require.NoError(t, err)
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
	options := ImageOptions{Request: RequestPlan{Mode: APIKeyCredential, Model: "gemini-image", APIKey: func() string { return "fixture" }, BaseURL: func() string { return server.URL }, ValidateURL: func(v string) (string, error) { return v, nil }, ApplyHeaders: func(h http.Header) { h.Set("x-goog-api-key", "overridden-fixture") }}, Do: func(req *http.Request) (*http.Response, error) {
		res, err := server.Client().Do(req)
		if res != nil {
			res.Body = &executeBody{ReadCloser: res.Body, closes: &closes}
		}
		return res, err
	}, HTTPError: func(status int, message string) error { return fmt.Errorf("http %d: %s", status, message) }, Invalid: fmt.Errorf, ErrorMessage: func(b []byte) string { return string(b) }, Enter: func() (func(), error) { return func() { releases.Add(1) }, nil }}
	body := []byte(`{"contents":[{"parts":[{"text":"fixture"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"imageSize":"2K"},"thinkingConfig":{"thinkingLevel":"low","includeThoughts":false}}}`)
	result, err := GenerateImagesDetailed(t.Context(), body, options)
	outputs := result.Outputs
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, last, outputs[0].Bytes)
	require.Equal(t, 0, outputs[0].Index)
	require.EqualValues(t, 1, closes.Load())
	require.EqualValues(t, 1, releases.Load())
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
			category:  upstream.ImageContentPolicyBlocked,
			reason:    "PROHIBITED_CONTENT",
			message:   "Prompt violates safety policy",
			retryable: false,
		},
		{
			name:      "candidate image safety",
			payload:   `{"candidates":[{"finishReason":"IMAGE_SAFETY","finishMessage":"Generated image filtered by safety check"}]}`,
			category:  upstream.ImageContentPolicyBlocked,
			reason:    "IMAGE_SAFETY",
			message:   "Generated image filtered by safety check",
			retryable: false,
		},
		{
			name:      "candidate recitation",
			payload:   `{"candidates":[{"finishReason":"IMAGE_RECITATION","finishMessage":"Protected brand likeness detected"}]}`,
			category:  upstream.ImageCopyrightBlocked,
			reason:    "IMAGE_RECITATION",
			message:   "Protected brand likeness detected",
			retryable: false,
		},
		{
			name:      "candidate no image",
			payload:   `{"candidates":[{"finishReason":"NO_IMAGE","finishMessage":"Model produced no image candidate"}]}`,
			category:  upstream.ImageModelNoImageReturned,
			reason:    "NO_IMAGE",
			message:   "Model produced no image candidate",
			retryable: false,
		},
		{
			name:      "text only refusal under stop",
			payload:   `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"thought":true,"text":"internal"},{"text":"I cannot generate an image from this ambiguous request; please describe the visual scene."}]}}]}`,
			category:  upstream.ImageModelNoImageReturned,
			reason:    "STOP",
			message:   "I cannot generate an image from this ambiguous request; please describe the visual scene.",
			retryable: false,
		},
		{
			name:      "transient image other",
			payload:   `{"candidates":[{"finishReason":"IMAGE_OTHER"}]}`,
			category:  upstream.ImageUpstreamUnavailable,
			reason:    "IMAGE_OTHER",
			message:   "",
			retryable: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			httpCalled = false
			outputs, err := parseImageOutputs([]byte(tc.payload), httpErr, upstream.NewImageResponse(protocol.ImageLimits{}))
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
	outputs, err := parseImageOutputs([]byte(thoughtBlocked), func(status int, msg string) error {
		return fmt.Errorf("http %d: %s", status, msg)
	}, upstream.NewImageResponse(protocol.ImageLimits{}))
	require.Nil(t, outputs)
	var semErr *ImageSemanticError
	require.ErrorAs(t, err, &semErr)
	require.Equal(t, upstream.ImageContentPolicyBlocked, semErr.Category)

	var gotStatus int
	var gotMsg string
	outputs, err = parseImageOutputs([]byte(`{"error":{"code":429,"message":"Resource exhausted"}}`), func(status int, msg string) error {
		gotStatus = status
		gotMsg = msg
		return fmt.Errorf("http %d: %s", status, msg)
	}, upstream.NewImageResponse(protocol.ImageLimits{}))
	require.Nil(t, outputs)
	require.Error(t, err)
	require.Equal(t, 429, gotStatus)
	require.Equal(t, "Resource exhausted", gotMsg)

	outputs, err = parseImageOutputs([]byte(`{"candidates":[{"content":`), func(status int, msg string) error {
		return fmt.Errorf("http %d: %s", status, msg)
	}, upstream.NewImageResponse(protocol.ImageLimits{}))
	require.Nil(t, outputs)
	var failure *upstream.ImageFailure
	require.ErrorAs(t, err, &failure)
	require.Equal(t, upstream.InvalidImageResponseCode, failure.Code)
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

// TestGenerateImagesBearerRequest verifies that the shared Gemini transport
// wraps exactly the project-bearing OAuth variant and preserves large numbers.
func TestGenerateImagesBearerRequest(t *testing.T) {
	const payload = `{"contents":[{"parts":[{"text":"draw"}]}],"extra":9007199254740993}`
	const result = `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"}}]}}]}`
	for _, tc := range []struct {
		name                  string
		mode                  CredentialMode
		project, expectedPath string
		wrapped               bool
	}{
		{"oauth", OAuthCredential, "project-id", "/v1internal:generateContent", true},
		{"studio", OAuthCredential, "", "/v1beta/models/gemini-image:generateContent", false},
		{"vertex", ServiceAccountCredential, "project-id", "/vertex:generateContent", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokenCalls := 0
			opts := ImageOptions{
				Request: RequestPlan{
					Mode: tc.mode, Model: "gemini-image",
					Token: func(context.Context) (TokenSnapshot, error) {
						tokenCalls++
						return TokenSnapshot{AccessToken: "fixture", ProjectID: tc.project}, nil
					},
					BaseURL:     func() string { return "https://example.invalid" },
					ValidateURL: func(base string) (string, error) { return base, nil },
					VertexURL: func(action string, stream bool) (string, error) {
						require.False(t, stream)
						return "https://example.invalid/vertex:" + action, nil
					},
				},
				Do: func(req *http.Request) (*http.Response, error) {
					require.Equal(t, tc.expectedPath, req.URL.Path)
					require.Equal(t, "Bearer fixture", req.Header.Get("Authorization"))
					if tc.mode == OAuthCredential {
						require.NotEmpty(t, req.Header.Get("User-Agent"))
					}
					wire, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					reply := result
					if tc.wrapped {
						require.Contains(t, string(wire), `"project":"project-id"`)
						require.Contains(t, string(wire), `"request":`+payload)
						reply = `{"response":` + result + `}`
					} else {
						require.Equal(t, payload, string(wire))
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
				},
				Invalid:   fmt.Errorf,
				HTTPError: func(status int, msg string) error { return fmt.Errorf("status %d: %s", status, msg) },
			}
			res, err := GenerateImagesDetailed(t.Context(), []byte(payload), opts)
			require.NoError(t, err)
			require.Len(t, res.Outputs, 1)
			require.Equal(t, 1, tokenCalls)
		})
	}
}

// TestGeminiFinalImageUsesFileMetadata rejects non-images even when they
// decode as Base64, and skips a corrupt tail after a valid earlier candidate.
func TestGeminiFinalImageUsesFileMetadata(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	const body = `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/jpeg","data":"` + png + `"}},{"inline_data":{"data":"SGVsbG8="}}]}}]}`
	outputs, err := parseImageOutputs([]byte(body), nil, upstream.NewImageResponse(protocol.ImageLimits{}))
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, png, base64.StdEncoding.EncodeToString(outputs[0].Bytes))
	require.Equal(t, "image/png", outputs[0].Mime)
	require.Equal(t, "1x1", outputs[0].Size)
}
