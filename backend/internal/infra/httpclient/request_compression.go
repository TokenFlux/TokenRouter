package httpclient

import (
	"bytes"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// request_compression.go encodes a finalized JSON body for a single HTTP
// dispatch. The original slice remains available for retries and diagnostics.

// Each request competes only for local CPU work, never for a network lifetime.
var (
	requestEncoders = newRequestEncoderPool(runtime.GOMAXPROCS(0))
)

// RequestZstd is the selected provider's encoding policy. A zero threshold
// keeps the original JSON body and records an uncompressed observation.
type RequestZstd struct {
	MinBytes int // inclusive threshold after rewriting the request
	Level    int // representative zstd level
}

// encodedBody has separate lifetimes for a transport reader and its replay
// source. A redirect can need GetBody after Close, and the transport can
// finish reading asynchronously after Client.Do returns. Neither reference
// should keep the frame alive for the duration of a streaming response.
type encodedBody struct {
	reader atomic.Pointer[bytes.Reader]
	replay atomic.Pointer[bytes.Reader]
}

// Apply owns the body headers for builders that start with unencoded JSON.
// A nil policy leaves unrelated routes untouched. A failed or unprofitable
// encoding retains the original reader and does not cause an extra dispatch.
// @project-doc docs/operations/upstream_transport_security.md#request_body_encoding
func (policy *RequestZstd) Apply(req *http.Request, body []byte) *http.Request {
	return policy.apply(req, body, requestEncoders)
}

func (policy *RequestZstd) apply(req *http.Request, body []byte, pool *requestEncoderPool) *http.Request {
	if policy == nil {
		return req
	}
	// Overrides can use raw header casing. The transport derives length from
	// ContentLength and must never receive an encoding for plain JSON.
	for name := range req.Header {
		if strings.EqualFold(name, "Content-Encoding") || strings.EqualFold(name, "Content-Length") {
			delete(req.Header, name)
		}
	}
	obs := telemetry.RequestCompression{OriginalBytes: int64(len(body))}
	encoded := policy.encode(req, body, pool, &obs)
	if obs.Status == telemetry.CompressionApplied {
		req.Header.Set("Content-Encoding", "zstd")
		req.ContentLength = int64(len(encoded))
		frame := &encodedBody{}
		frame.reader.Store(bytes.NewReader(encoded))
		frame.replay.Store(bytes.NewReader(encoded))
		req.Body = frame
		req.GetBody = frame.getBody
	}
	obs.WireBytes = req.ContentLength
	// This builder owns the request. Keep the dispatch-local context without
	// allocating a second http.Request on every passthrough.
	*req = *req.WithContext(telemetry.WithRequestCompression(req.Context(), obs))
	return req
}

// encode returns an independently owned frame only when it saves bytes. A
// resource miss leaves the original reader untouched, without a second send.
func (policy *RequestZstd) encode(req *http.Request, body []byte, pool *requestEncoderPool, obs *telemetry.RequestCompression) []byte {
	switch {
	case policy.MinBytes <= 0:
		obs.Status = telemetry.CompressionDisabled
	case len(body) < policy.MinBytes:
		obs.Status = telemetry.CompressionBelowThreshold
	case req.Context().Err() != nil:
		obs.Status = telemetry.CompressionCanceled
	default:
		lease, skip := pool.tryAcquire(policy.Level, len(body))
		if skip != 0 {
			obs.Status = skip
			return nil
		}
		defer lease.release()
		obs.Level = policy.Level
		started := time.Now()
		encoded, err := lease.encode(body)
		obs.Elapsed = time.Since(started)
		switch {
		case err != nil || len(encoded) == 0:
			obs.Status = telemetry.CompressionEncodeError
		case len(encoded) >= len(body):
			obs.Status = telemetry.CompressionNoGain
		default:
			obs.Status = telemetry.CompressionApplied
			return encoded
		}
	}
	return nil
}

// Read and WriteTo use only their own reader. A concurrent Close detaches
// the pointer without resetting a reader still in use by the transport.
func (b *encodedBody) Read(dst []byte) (int, error) {
	if r := b.reader.Load(); r != nil {
		return r.Read(dst)
	}
	return 0, http.ErrBodyReadAfterClose
}

// WriteTo preserves the bytes.Reader fast path used by io.Copy.
func (b *encodedBody) WriteTo(w io.Writer) (int64, error) {
	if r := b.reader.Load(); r != nil {
		return r.WriteTo(w)
	}
	return 0, http.ErrBodyReadAfterClose
}

// Close drops only this read cursor. The HTTP client owns replay until Do returns.
func (b *encodedBody) Close() error {
	b.reader.Store(nil)
	return nil
}

// getBody copies the original cursor, never a partially consumed one.
func (b *encodedBody) getBody() (io.ReadCloser, error) {
	original := b.replay.Load()
	if original == nil {
		return nil, http.ErrBodyReadAfterClose
	}
	cursor := *original
	next := &encodedBody{}
	next.reader.Store(&cursor)
	return next, nil
}
