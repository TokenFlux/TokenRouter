package images

import (
	"errors"
	"io"
	"net/http"
	"sync/atomic"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
)

// taskExchange tracks only transport evidence for one paid generation, never
// credentials, request content or result downloads. A failed exchange after
// submission cannot safely be classified by the HTTP status alone.
type taskExchange struct {
	interrupted atomic.Bool
	completed   bool
}

type observedBody struct {
	io.ReadCloser
	observe func(int, error)
}

func (b *observedBody) Read(dst []byte) (int, error) {
	n, err := b.ReadCloser.Read(dst)
	b.observe(n, err)
	return n, err
}

// send distinguishes a connection failure before upload from an unknown
// outcome after the transport consumed the request. Explicit HTTP rejections
// continue through ordinary provider classification and retry policy.
func (e *taskExchange) send(req *http.Request, do func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if e == nil {
		return do(req)
	}
	var uploaded atomic.Bool
	if req.Body != nil {
		req = req.WithContext(req.Context())
		req.Body = &observedBody{req.Body, func(n int, _ error) {
			if n > 0 {
				uploaded.Store(true)
			}
		}}
	}
	resp, err := do(req)
	if err != nil && uploaded.Load() {
		e.interrupted.Store(true)
	}
	if resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 && resp.Body != nil {
		resp.Body = &observedBody{resp.Body, func(_ int, err error) {
			if err != nil && !errors.Is(err, io.EOF) {
				e.interrupted.Store(true)
			}
		}}
	}
	return resp, err
}

// resolve gives a validated completion priority over a trailing transport
// error. A preview or a token count by itself is never proof of generation.
func (e *taskExchange) resolve(diag *AttemptDiagnostics) {
	if diag.Response != nil && diag.ObservedImages > 0 && !diag.UserError {
		diag.TerminalErr = nil
		diag.FailoverErr = nil
		diag.Retryable = false
		return
	}
	if e.completed && diag.ObservedImages > 0 && !diag.UserError {
		diag.deliveryLost = true
		diag.TerminalErr = nil
		diag.FailoverErr = nil
		diag.Retryable = false
		return
	}
	if e.interrupted.Load() && (diag.TerminalErr != nil || diag.FailoverErr != nil) {
		diag.TerminalErr = gatewayimage.ErrOutcomeUnknown
		diag.FailoverErr = nil
		diag.Retryable = false
	}
}
