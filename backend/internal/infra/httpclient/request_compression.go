package httpclient

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// request_compression.go encodes a finalized JSON body for a single HTTP
// dispatch. The original slice remains available for retries and diagnostics.

// Encoders allocate their workspaces on first use. EncodeAll is concurrency
// safe and each preset bounds its own parallel work and retained scratch space.
var (
	requestEncoders = map[int]func() (*zstd.Encoder, error){
		1:  requestEncoder(zstd.SpeedFastest),
		3:  requestEncoder(zstd.SpeedDefault),
		6:  requestEncoder(zstd.SpeedBetterCompression),
		10: requestEncoder(zstd.SpeedBestCompression),
	}
)

// RequestZstd is the selected provider's encoding policy. A zero threshold
// keeps the original JSON body and records an uncompressed observation.
type RequestZstd struct {
	MinBytes int // inclusive threshold after rewriting the request
	Level    int // representative zstd level
}

func requestEncoder(level zstd.EncoderLevel) func() (*zstd.Encoder, error) {
	return sync.OnceValues(func() (*zstd.Encoder, error) {
		return zstd.NewWriter(nil, zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(1), zstd.WithLowerEncoderMem(true))
	})
}

// Apply owns the body headers for builders that start with unencoded JSON.
// A nil policy leaves unrelated routes untouched. A failed or unprofitable
// encoding retains the original reader and does not cause an extra dispatch.
// @project-doc docs/operations/upstream_transport_security.md#request_body_encoding
func (policy *RequestZstd) Apply(req *http.Request, body []byte) *http.Request {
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
	obs := timing.RequestCompression{OriginalBytes: int64(len(body))}
	if policy.MinBytes > 0 && len(body) >= policy.MinBytes && req.Context().Err() == nil {
		obs.Level = policy.Level
		started := time.Now()
		encoded := policy.encode(body)
		obs.Elapsed = time.Since(started)
		if len(encoded) > 0 && len(encoded) < len(body) {
			obs.Applied = true
			req.Header.Set("Content-Encoding", "zstd")
			req.ContentLength = int64(len(encoded))
			req.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(encoded)), nil
			}
			req.Body = io.NopCloser(bytes.NewReader(encoded))
		}
	}
	return req.WithContext(timing.WithRequestCompression(req.Context(), obs))
}

// encode returns an independently owned frame. Reusing encoder scratch buffers
// must not affect readers held by an earlier live request.
func (policy *RequestZstd) encode(body []byte) []byte {
	get := requestEncoders[policy.Level]
	if get == nil {
		return nil
	}
	encoder, err := get()
	if err != nil {
		return nil
	}
	return encoder.EncodeAll(body, make([]byte, 0, len(body)/3))
}
