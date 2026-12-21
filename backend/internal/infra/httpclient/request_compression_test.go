package httpclient

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
)

// request_compression_test.go checks wire consistency, replay, and attempt
// isolation using a real local HTTP exchange and all supported encoder presets.

func TestRequestZstdRoundTrip(t *testing.T) {
	body := bytes.Repeat([]byte("abcdefgh"), 2048)
	for _, level := range []int{1, 3, 6, 10} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			ctx, stages := timing.WithStages(t.Context(), time.Now(), nil)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				raw, err := io.ReadAll(req.Body)
				if !assertWire(t, req, raw, body, err) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, bytes.NewReader(body))
			require.NoError(t, err)
			req.Header["content-encoding"] = []string{"gzip"}
			req.Header.Set("Content-Length", "1")
			req.Header.Set("Content-Type", "application/json")
			policy := RequestZstd{MinBytes: len(body), Level: level}
			req = policy.Apply(req, body)
			require.Less(t, req.ContentLength, int64(len(body)))
			replay, err := req.GetBody()
			require.NoError(t, err)
			wire, err := io.ReadAll(replay)
			require.NoError(t, err)
			require.NoError(t, replay.Close())
			require.Equal(t, policy.encode(body), wire)
			req = req.WithContext(timing.BeginHTTPTrace(req.Context()))
			res, err := timing.Do(server.Client(), req)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			require.Equal(t, 200, res.StatusCode)
			for _, values := range []map[string]int64{stages.AttemptFailureSnapshot(), stages.FailureSnapshot(), stages.Snapshot()} {
				require.Equal(t, int64(len(body)), values["upstream_request_original_bytes"])
				require.Equal(t, int64(len(wire)), values["upstream_request_bytes"])
				require.Equal(t, int64(1), values["upstream_request_compressed"])
				require.Equal(t, int64(level), values["upstream_request_zstd_level"])
				require.Contains(t, values, "upstream_request_compression_ms")
				require.NotContains(t, values, "request_compressed")
			}
			_ = timing.BeginHTTPTrace(ctx)
			require.NotContains(t, stages.Snapshot(), "upstream_request_zstd_level")
			require.NotContains(t, stages.Snapshot(), "upstream_request_original_bytes")
		})
	}
}

func assertWire(t *testing.T, req *http.Request, wire, original []byte, err error) bool {
	t.Helper()
	if err != nil || req.ContentLength != int64(len(wire)) || req.Header.Get("Content-Encoding") != "zstd" || req.Header.Get("Content-Type") != "application/json" {
		t.Errorf("invalid wire request: length=%d header=%v err=%v", req.ContentLength, req.Header, err)
		return false
	}
	decoder, err := zstd.NewReader(nil)
	if err != nil {
		t.Error(err)
		return false
	}
	defer decoder.Close()
	decoded, err := decoder.DecodeAll(wire, nil)
	if err != nil || !bytes.Equal(decoded, original) {
		t.Errorf("unexpected decoded request: %v", err)
		return false
	}
	return true
}

func TestRequestZstdIdentity(t *testing.T) {
	for _, test := range []struct {
		name            string
		minBytes, level int
		attempted       bool
	}{
		{"disabled", 0, 0, false},
		{"below threshold", 100, 1, false},
		{"no gain", 1, 1, true},
		{"unavailable encoder", 1, 999, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := []byte("{}")
			ctx, s := timing.WithStages(t.Context(), time.Now(), nil)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.test", bytes.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Content-Encoding", "gzip")
			policy := RequestZstd{MinBytes: test.minBytes, Level: test.level}
			req = policy.Apply(req, body)
			s.SetAttemptRequestBody(s.BeginAttempt(), req)
			require.Empty(t, req.Header.Get("Content-Encoding"))
			require.Equal(t, int64(len(body)), req.ContentLength)
			got, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Equal(t, body, got)
			snap := s.Snapshot()
			require.Contains(t, snap, "upstream_request_compressed")
			require.Zero(t, snap["upstream_request_compressed"])
			_, attempted := snap["upstream_request_compression_ms"]
			require.Equal(t, test.attempted, attempted)
		})
	}
}

// BenchmarkRequestZstd reports encoded size and allocations for two workloads
// with repeated structure and a high-entropy control.
func BenchmarkRequestZstd(b *testing.B) {
	for _, size := range []int{512_000, 2_000_000, 5_000_000} {
		for _, kind := range []string{"code", "logs", "entropy"} {
			data := make([]byte, 0, size+256)
			rng := rand.New(rand.NewPCG(12, 34))
			for len(data) < size {
				switch kind {
				case "code":
					data = fmt.Appendf(data, "func example%d() int { return %d }\n", len(data), rng.Uint32())
				case "logs":
					data = fmt.Appendf(data, "request=%x model=test duration_ms=%d status=ok\n", rng.Uint64(), rng.IntN(5000))
				case "entropy":
					data = append(data, byte(rng.Uint32()))
				}
			}
			data = data[:size]
			for _, level := range []int{1, 3, 6, 10} {
				b.Run(fmt.Sprintf("%s/%d/L%d", kind, size, level), func(b *testing.B) {
					policy := RequestZstd{MinBytes: 1, Level: level}
					b.SetBytes(int64(size))
					b.ReportAllocs()
					encoded := policy.encode(data)
					for b.Loop() {
						encoded = policy.encode(data)
					}
					b.ReportMetric(float64(len(encoded))/float64(size), "ratio")
				})
			}
		}
	}
}
