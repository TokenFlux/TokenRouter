package openai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/internal/responsebody"
)

var _ upstream.OutputSink = (*captureOutputSink)(nil)

type captureOutputSink struct {
	status int
}

func (s *captureOutputSink) Begin(head upstream.OutputHead) error {
	s.status = head.Status
	return nil
}

func (s *captureOutputSink) Emit(upstream.OutputEvent) error { return nil }

// TestCountInputTokens_RejectsOversizedBody verifies that CountInputTokens
// enforces responsebody.DefaultMaxBytes and emits a 502 error without decoding
// an unbounded payload.
func TestCountInputTokens_RejectsOversizedBody(t *testing.T) {
	t.Parallel()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://example.invalid/v1/responses/input_tokens", nil)
	require.NoError(t, err)

	oversized := io.LimitReader(strings.NewReader(strings.Repeat("a", int(responsebody.DefaultMaxBytes)+2)), responsebody.DefaultMaxBytes+1)
	var writtenStatus int
	var writtenType string
	sink := &captureOutputSink{}

	err = CountInputTokens(req, InputTokensOptions{
		Do: func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(oversized),
			}, nil
		},
		TransportError: func(err error) error { return err },
		HTTPError:      func(*http.Response, []byte) error { t.Fatal("unexpected HTTPError"); return nil },
		WriteError: func(status int, errType, _ string) {
			writtenStatus = status
			writtenType = errType
		},
	}, sink)

	require.ErrorIs(t, err, responsebody.ErrTooLarge)
	require.Equal(t, http.StatusBadGateway, writtenStatus)
	require.Equal(t, "upstream_error", writtenType)
}
