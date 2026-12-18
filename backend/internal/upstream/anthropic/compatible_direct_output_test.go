package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// compatible_direct_output_test.go protects the validation boundary before
// native output commits or publishes billable evidence.
func TestCompatibleBufferedRejectsInvalidBodyBeforeOutput(t *testing.T) {
	for _, raw := range []string{"", `{"usage":{"input_tokens":23}`, `{"model":"partial"} trailing`} {
		rejection := errors.New("rejected before delivery")
		resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(raw))}
		opts := NativeAnthropicOptions{
			UpdateWindow: func(context.Context, http.Header) {},
			ReadBody:     io.ReadAll,
			InvalidJSON: func(_ context.Context, response *http.Response, body []byte, cause error, model string) error {
				require.Same(t, resp, response)
				require.Equal(t, raw, string(body))
				require.IsType(t, &json.SyntaxError{}, cause)
				require.Equal(t, "billing", model)
				return rejection
			},
		}
		out, err := NativeAnthropicBuffered(t.Context(), resp, nil, opts, "billing")
		require.ErrorIs(t, err, rejection)
		require.Nil(t, out.Usage)
		require.Empty(t, out.UpstreamResponseModel)
		require.NoError(t, resp.Body.Close())
	}
}
