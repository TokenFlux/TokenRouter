package anthropic

import (
	"bytes"
	"context"
	"net/http"
)

// ExchangePassthrough sends the exact prepared body once. The gateway
// handles provider policy after receiving the readable response.
func ExchangePassthrough(ctx context.Context, body []byte, options ExchangeOptions) (*http.Response, []byte, error) {
	var resp *http.Response
	lastWireBody := body
	// Context release follows construction and precedes dispatch. The
	// callback therefore supplies a request context that remains usable
	// when its release function returns.
	upstreamCtx, releaseUpstreamCtx := options.Context(ctx, options.Stream)
	upstreamReq, wireBody, err := options.Build(upstreamCtx, body)
	releaseUpstreamCtx()
	if err != nil {
		return nil, lastWireBody, err
	}
	lastWireBody = wireBody
	if options.SynchronizeBody && !bytes.Equal(wireBody, body) {
		// Beta sanitization can change the sent body. Update parsed caller
		// state before dispatch, then use those same bytes as the next
		// retry input.
		if err := options.ReplaceBody(wireBody); err != nil {
			return nil, lastWireBody, err
		}
		body = wireBody
	}

	resp, err = options.Do(upstreamReq)
	if err != nil {
		// A failed sender can still return a response handle. Close that
		// unused body before transport-error classification returns the
		// recorded wire bytes to the caller.
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, lastWireBody, options.TransportError(ctx, err, upstreamReq.URL.String())
	}

	return resp, lastWireBody, nil
}
