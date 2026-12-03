package gemini

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// model_get_test.go tests AI Studio single-model GET request construction, path
// suffix validation, custom header callback ordering, and authentication header
// preservation. Stubbed transports inspect the outgoing request directly so
// tests run deterministically without network listeners.

// TestReadAIStudioModelAppliesCustomHeadersBeforeAPIKeyAuth reads a model
// resource in API-key mode with an ApplyHeaders callback that sets both a
// custom relay header and a conflicting x-goog-api-key header. Authentication
// written afterward must retain the configured API key alongside custom headers.
func TestReadAIStudioModelAppliesCustomHeadersBeforeAPIKeyAuth(t *testing.T) {
	var captured *http.Request
	result, err := ReadAIStudioModel(context.Background(), "/v1beta/models/gemini-2.5-pro", ModelGetOptions{
		Mode:        APIKeyCredential,
		BaseURL:     func() string { return "https://relay.example.com" },
		APIKey:      func() string { return "real-gemini-key" },
		ValidateURL: func(raw string) (string, error) { return raw, nil },
		ApplyHeaders: func(h http.Header) {
			h.Set("X-End-User-Id", "42")
			h.Set("x-goog-api-key", "attempted-override")
		},
		Do: func(req *http.Request) (*http.Response, error) {
			captured = req
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"name":"models/gemini-2.5-pro"}`)),
			}, nil
		},
		FilterHeaders: func(h http.Header) http.Header { return h.Clone() },
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, result.StatusCode)
	require.NotNil(t, captured)
	require.Equal(t, "42", captured.Header.Get("X-End-User-Id"))
	require.Equal(t, "real-gemini-key", captured.Header.Get("X-Goog-Api-Key"))
}
