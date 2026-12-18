package bedrock

import (
	"context"
	"errors"
	"net/http"
)

// http_execute.go executes authenticated Bedrock requests with bounded waits
// between eligible HTTP retries.
// Bedrock retry policy applies to eligible HTTP statuses after a newly built
// request is sent. Request construction selects bearer or SigV4
// authentication, and the final response body transfers to the caller for
// protocol handling.
//
// The elapsed budget is checked before another retry wait and caps that wait;
// it is not a deadline on an in-flight HTTP request. Error bytes are captured
// before a discarded body closes so retry observations still have diagnostic
// content. Transport errors end this loop immediately, while the context-aware
// wait can cancel before the next request. Caller delay, status, and body
// callbacks define the platform policy used by this technical sequence.

// RequestOptions supplies the regional Invoke endpoint identity,
// authentication mode, and transport.
type RequestOptions struct {
	// ModelID identifies the routed model; Region identifies the signing/source
	// region; APIKey supplies bearer credentials.
	ModelID, Region, APIKey string
	// Stream selects response framing; APIKeyMode selects bearer authentication.
	Stream, APIKeyMode bool
	// Signer is required when APIKeyMode is false. Its configured signing region
	// must match the source region selected for the constructed Invoke URL.
	Signer *BedrockSigner // SigV4 request signing instance
	// prepared request HTTP exchange
	// Do is required for every attempt and returns a usable response body on
	// success; a response returned together with an error is closed here.
	Do             func(*http.Request) (*http.Response, error)
	TransportError func(error, string) error
}

// ExecuteUpstream signs and dispatches one request. Only the gateway may
// retry ordinary statuses after it has released the selected capacity.
func ExecuteUpstream(ctx context.Context, body []byte, options RequestOptions) (*http.Response, error) {
	var err error
	var upstreamReq *http.Request
	if options.APIKeyMode {
		upstreamReq, err = BuildRequestAPIKey(ctx, body, options.ModelID, options.Region, options.Stream, options.APIKey)
	} else {
		upstreamReq, err = BuildRequest(ctx, body, options.ModelID, options.Region, options.Stream, options.Signer)
	}
	if err != nil {
		return nil, err
	}

	resp, err := options.Do(upstreamReq)
	if err != nil {
		// Transport errors end this loop immediately. Close an accompanying response
		// before error mapping because no caller receives that response for cleanup.
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if options.TransportError != nil {
			return nil, options.TransportError(err, upstreamReq.URL.String())
		}
		return nil, err
	}

	if resp == nil || resp.Body == nil {
		return nil, errors.New("upstream request failed: empty response")
	}
	return resp, nil
}
