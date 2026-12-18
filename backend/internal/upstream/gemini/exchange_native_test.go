package gemini

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A failure returns directly to the shared budget, including transport
// timeouts that leave the downstream context alive.
func TestExchangeNoOrdinaryReplay(t *testing.T) {
	for _, status := range []int{0, 403, 429, 500, 502, 503, 504, 529} {
		options := exchangeTestOptions()
		options.FinalError = errors.New
		calls := 0
		options.Do = func(*http.Request) (*http.Response, error) {
			calls++
			if status == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("upstream"))}, nil
		}
		result, err := exchange(t.Context(), options)
		require.Equal(t, 1, calls)
		if status == 0 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, status, result.Response.StatusCode)
		require.NoError(t, result.Response.Body.Close())
	}
}
func TestExchangeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	options := exchangeTestOptions()
	options.Do = func(*http.Request) (*http.Response, error) { cancel(); return nil, io.ErrUnexpectedEOF }
	_, err := exchange(ctx, options)
	require.ErrorIs(t, err, context.Canceled)
}
