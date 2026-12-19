package upstream

import (
	"net/http"
	"testing"
)

// TestIsUpstreamModelNotFoundError varies 404 message and code spellings
// against endpoint-only and non-404 errors. It checks that the strict detector
// requires both status and model-specific wording.
func TestIsUpstreamModelNotFoundError(t *testing.T) {
	tests := []struct {
		name       string // named missing-model error scenario
		statusCode int    // upstream HTTP response status
		body       []byte // raw upstream error fixture
		want       bool   // expected strict detector result
	}{
		{
			name:       "404 model not found message",
			statusCode: http.StatusNotFound,
			body:       []byte(`{"error":{"message":"model not found"}}`),
			want:       true,
		},
		{
			name:       "404 model_not_found code",
			statusCode: http.StatusNotFound,
			body:       []byte(`{"error":{"code":"model_not_found","message":"The requested model was not found"}}`),
			want:       true,
		},
		{
			name:       "404 unknown model message",
			statusCode: http.StatusNotFound,
			body:       []byte(`{"error":{"message":"unknown model gpt-5.4"}}`),
			want:       true,
		},
		{
			name:       "404 endpoint not found is not model specific",
			statusCode: http.StatusNotFound,
			body:       []byte(`{"error":{"message":"endpoint not found"}}`),
			want:       false,
		},
		{
			name:       "404 arbitrary body is not model specific",
			statusCode: http.StatusNotFound,
			body:       []byte(`404 page not found`),
			want:       false,
		},
		{
			name:       "non 404 does not match",
			statusCode: http.StatusBadRequest,
			body:       []byte(`{"error":{"message":"model not found"}}`),
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsModelNotFoundError(tt.statusCode, tt.body); got != tt.want {
				t.Fatalf("IsModelNotFoundError() = %v, want %v", got, tt.want)
			}
		})
	}
}
