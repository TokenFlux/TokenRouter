package messages

import (
	"context"
	"net/http"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// converted_output.go selects the upstream Messages reader for converted output.
// Both official and compatible endpoints return the same native observation.

// readConvertedOutput binds the deferred sink to the original client's mode.
// Partial reads retain native evidence alongside any delivery error.
func readConvertedOutput(ctx context.Context, resp *http.Response, sink *upstream.OutputContext, exchange *convert.Exchange, opts anthropic.ConvertedOutputOptions, original, model string, effort *string, start time.Time) (*gatewayexecution.NativeResult, error) {
	read := anthropic.ReadConvertedBuffered
	if exchange.Info().Stream {
		read = anthropic.ReadConvertedStreaming
	}
	observed, err := read(ctx, resp, sink, exchange, opts, original, model, start)
	if observed == nil {
		return nil, err
	}
	result := gatewayexecution.FromAttempt(*observed)
	result.ReasoningEffort = effort
	return result, err
}
