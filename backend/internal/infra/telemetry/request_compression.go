package telemetry

import (
	"context"
	"time"
)

// request_compression.go carries immutable outbound encoding measurements
// from the request builder to the usage snapshot or failed HTTP dispatch.
// The capture never owns request bytes or an encoder.

const (
	// These IDs are persisted in integer timing maps. Append new outcomes
	// without renumbering existing observations. Zero means unobserved.
	CompressionDisabled CompressionStatus = iota + 1
	CompressionBelowThreshold
	CompressionBusy
	CompressionMemoryLimit
	CompressionNoGain
	CompressionEncodeError
	CompressionApplied
	CompressionCanceled
)

// CompressionStatus distinguishes admission decisions from encoding outcomes.
type CompressionStatus int64

// RequestCompression describes one finalized HTTP body. Zero Level means
// the request never entered the encoder.
type RequestCompression struct {
	OriginalBytes int64             // JSON before compression
	WireBytes     int64             // selected body length, even before response headers
	Level         int               // attempted zstd level
	Elapsed       time.Duration     // encoder work only
	Status        CompressionStatus // outcome of the local encoding decision
}

type compressionKey struct{}

// String returns the stable export label for an observed compression result.
func (status CompressionStatus) String() string {
	switch status {
	case CompressionDisabled:
		return "disabled"
	case CompressionBelowThreshold:
		return "below_threshold"
	case CompressionBusy:
		return "busy"
	case CompressionMemoryLimit:
		return "memory_limit"
	case CompressionNoGain:
		return "no_gain"
	case CompressionEncodeError:
		return "encode_error"
	case CompressionApplied:
		return "compressed"
	case CompressionCanceled:
		return "canceled"
	default:
		return "unknown"
	}
}

// WithRequestCompression scopes the observation to this prepared request.
func WithRequestCompression(ctx context.Context, observation RequestCompression) context.Context {
	return context.WithValue(ctx, compressionKey{}, &observation)
}

// RequestCompressionFromContext returns the immutable observation, if present.
func RequestCompressionFromContext(ctx context.Context) *RequestCompression {
	obs, _ := ctx.Value(compressionKey{}).(*RequestCompression)
	return obs
}

// Record merges only encoding fields, preserving existing diagnostic evidence.
func (obs *RequestCompression) Record(values map[string]int64) {
	values["upstream_request_original_bytes"] = obs.OriginalBytes
	values["upstream_request_bytes"] = obs.WireBytes
	values["upstream_request_compression_status"] = int64(obs.Status)
	values["upstream_request_compressed"] = 0
	if obs.Status == CompressionApplied {
		values["upstream_request_compressed"] = 1
	}
	if obs.Level > 0 {
		values["upstream_request_zstd_level"] = int64(obs.Level)
		values["upstream_request_compression_ms"] = obs.Elapsed.Milliseconds()
	}
}

// MarkFailed captures the encoding of this exact bridge dispatch at its
// existing failure publication. Successful attempts report through usage.
// Call under the request capture lock. Repeated failure observations are safe.
// @project-doc docs/operations/request_lookup.md#request_identifier_sources
func (a *RequestAttempt) MarkFailed() {
	a.Outcome = "failed"
	if a.bridgeCompression == nil {
		return
	}
	if a.FailureTimings == nil {
		a.FailureTimings = make(map[string]int64, 6)
	}
	a.bridgeCompression.Record(a.FailureTimings)
	a.bridgeCompression = nil
}
