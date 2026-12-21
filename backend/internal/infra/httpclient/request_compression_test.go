package httpclient

import (
	"bytes"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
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
			require.Equal(t, req.ContentLength, int64(len(wire)))
			pool := NewUpstreamPool()
			defer pool.CloseIdleConnections()
			res, err := pool.Do(req, UpstreamRequestOptions{ProviderID: 1})
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			require.Equal(t, 200, res.StatusCode)
			for _, values := range []map[string]int64{stages.AttemptFailureSnapshot(), stages.FailureSnapshot(), stages.Snapshot()} {
				require.Equal(t, int64(len(body)), values["upstream_request_original_bytes"])
				require.Equal(t, int64(len(wire)), values["upstream_request_bytes"])
				require.Equal(t, int64(1), values["upstream_request_compressed"])
				require.Equal(t, int64(telemetry.CompressionApplied), values["upstream_request_compression_status"])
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
		{"unavailable encoder", 1, 999, false},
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
					pool := newRequestEncoderPool(4)
					policy := RequestZstd{MinBytes: 1, Level: level}
					req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(data))
					var obs telemetry.RequestCompression
					policy.encode(req, data, pool, &obs)
					b.SetBytes(int64(size))
					b.ReportAllocs()
					var encoded []byte
					for b.Loop() {
						encoded = policy.encode(req, data, pool, &obs)
					}
					wire := len(encoded)
					if wire == 0 {
						wire = size
					}
					b.ReportMetric(float64(wire)/float64(size), "ratio")
				})
			}
		}
	}
}

// BenchmarkRequestZstdBurst isolates decision and encoding latency from
// network I/O. Each round stages independent requests behind one barrier and
// shares immutable payloads. Run with -benchtime=5x for repeatable burst sizes.
func BenchmarkRequestZstdBurst(b *testing.B) {
	bodies := map[int][]byte{}
	for _, mb := range []int{2, 5, 20} {
		data := make([]byte, 0, mb*1_000_000+128)
		data = append(data, `{"input":"`...)
		rng := rand.New(rand.NewPCG(42, 9))
		for len(data) < mb*1_000_000 {
			data = fmt.Appendf(data, "func example%d() int { return %d } ", len(data), rng.Uint32())
		}
		bodies[mb] = append(data[:mb*1_000_000-2], '"', '}')
	}
	for _, n := range []int{100, 1000, 10000} {
		for _, mode := range []string{"disabled", "saturated", "fastest", "mixed"} {
			b.Run(fmt.Sprintf("%s/%d", mode, n), func(b *testing.B) {
				benchmarkRequestBurst(b, bodies, n, mode)
			})
		}
	}
}

// benchmarkRequestBurst times Apply per caller. The burst duration also
// includes scheduler wakeups from the start signal until the last return.
func benchmarkRequestBurst(b *testing.B, bodies map[int][]byte, n int, mode string) {
	pool := newRequestEncoderPool(runtime.GOMAXPROCS(0))
	if mode == "saturated" {
		for range pool.limit {
			lease, status := pool.tryAcquire(1, 1)
			if status != 0 {
				b.Fatal(status)
			}
			defer lease.release()
		}
	}
	type sample struct {
		status  telemetry.CompressionStatus
		elapsed time.Duration
	}
	samples := make([]sample, n)
	base := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	base.Header.Set("Content-Type", "application/json")
	var compressed, busy, memory int
	var passthrough, encoding []time.Duration
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		var ready, done sync.WaitGroup
		ready.Add(n)
		gate := make(chan struct{})
		for i := range n {
			body := bodies[2]
			policy := RequestZstd{MinBytes: 2_000_000, Level: 1}
			if mode == "disabled" {
				policy.MinBytes = 0
			}
			if mode == "mixed" {
				body = bodies[[]int{2, 5, 20}[i%3]]
				policy.Level = []int{1, 3, 6, 10}[i%4]
			}
			req := base.Clone(b.Context())
			req.Body = io.NopCloser(bytes.NewReader(body))
			req.ContentLength = int64(len(body))
			done.Go(func() {
				ready.Done()
				<-gate
				start := time.Now()
				out := policy.apply(req, body, pool)
				took := time.Since(start)
				obs := telemetry.RequestCompressionFromContext(out.Context())
				samples[i] = sample{obs.Status, took}
				if obs.WireBytes != out.ContentLength || (out.Header.Get("Content-Encoding") == "zstd") != (obs.Status == telemetry.CompressionApplied) {
					b.Error("inconsistent encoding observation")
				}
			})
		}
		ready.Wait()
		b.StartTimer()
		close(gate)
		done.Wait()
		b.StopTimer()
		for _, s := range samples {
			switch s.status {
			case telemetry.CompressionApplied:
				compressed++
				encoding = append(encoding, s.elapsed)
				continue
			case telemetry.CompressionBusy:
				busy++
			case telemetry.CompressionMemoryLimit:
				memory++
			case telemetry.CompressionDisabled:
			default:
				b.Fatal(s.status)
			}
			passthrough = append(passthrough, s.elapsed)
		}
		if mode != "saturated" && (pool.active != 0 || pool.inputBytes != 0 || pool.workspace > maxEncoderWorkspace) {
			b.Fatal("encoder reservations not balanced")
		}
	}
	if (mode == "saturated" && busy != b.N*n) || (mode == "disabled" && busy+compressed+memory != 0) ||
		((mode == "mixed" || mode == "fastest") && compressed == 0) {
		b.Fatal("unexpected burst decisions")
	}
	for _, group := range []struct {
		name      string
		durations []time.Duration
	}{{"raw", passthrough}, {"zstd", encoding}} {
		if len(group.durations) == 0 {
			continue
		}
		slices.Sort(group.durations)
		for _, pct := range []int{50, 95, 99, 100} {
			d := group.durations[(pct*len(group.durations)-1)/100]
			b.ReportMetric(float64(d.Nanoseconds())/1000, fmt.Sprintf("%s_p%d_us", group.name, pct))
		}
	}
	b.ReportMetric(float64(compressed)/float64(b.N), "encoded/burst")
	b.ReportMetric(float64(busy)/float64(b.N), "busy/burst")
	b.ReportMetric(float64(memory)/float64(b.N), "memory_limit/burst")
	b.ReportMetric(float64(pool.workspace)/(1<<20), "workspace_MiB")
}

func requireEncodedBody(t *testing.T, body io.ReadCloser) *encodedBody {
	t.Helper()
	frame, ok := body.(*encodedBody)
	require.True(t, ok, "expected an encoded request reader, got %T", body)
	return frame
}

// TestRequestZstdRedirectLifetime checks both redirect replay and the release
// boundary before an SSE response or retained request goes out of scope.
func TestRequestZstdRedirectLifetime(t *testing.T) {
	body := bytes.Repeat([]byte("test payload"), 8192)
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := make(chan []byte, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wire, err := io.ReadAll(r.Body)
				if !assertWire(t, r, wire, body, err) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				calls <- wire
				if r.URL.Path == "/start" {
					w.Header().Set("Location", "/final")
					w.WriteHeader(status)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
					return
				}
				<-r.Context().Done()
			}))
			defer server.Close()
			pool := NewUpstreamPool()
			defer pool.CloseIdleConnections()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/start", bytes.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			policy := RequestZstd{MinBytes: 1, Level: 1}
			req = policy.Apply(req, body)
			resp, err := pool.Do(req, UpstreamRequestOptions{ProviderID: 1})
			require.NoError(t, err)
			defer func() { require.NoError(t, resp.Body.Close()) }()
			require.Equal(t, 200, resp.StatusCode)
			require.Len(t, calls, 2)
			require.Equal(t, <-calls, <-calls)
			_, err = req.GetBody()
			require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
			require.Nil(t, requireEncodedBody(t, req.Body).reader.Load())
			require.Nil(t, requireEncodedBody(t, resp.Request.Body).reader.Load())
		})
	}
}

// TestRequestZstdUploadOutlivesHeaders exercises an early response while a
// transport is still consuming the original request or a replay cursor.
func TestRequestZstdUploadOutlivesHeaders(t *testing.T) {
	body := bytes.Repeat([]byte("shared frame"), 8192)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://example.test/v1/responses", bytes.NewReader(body))
	require.NoError(t, err)
	policy := RequestZstd{MinBytes: 1, Level: 1}
	req = policy.Apply(req, body)
	replay, err := req.GetBody()
	require.NoError(t, err)
	requireEncodedBody(t, req.Body).replay.Store(nil)
	for _, r := range []io.ReadCloser{req.Body, replay} {
		wire, err := io.ReadAll(r)
		require.NoError(t, err)
		require.Equal(t, req.ContentLength, int64(len(wire)))
		require.NoError(t, r.Close())
		require.Nil(t, requireEncodedBody(t, r).reader.Load())
	}
}
