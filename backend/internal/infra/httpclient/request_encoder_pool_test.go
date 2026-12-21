package httpclient

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
)

// request_encoder_pool_test.go verifies process-wide admission, per-level
// ownership, workspace reclamation, and immediate passthrough under overload.

func TestRequestEncoderPoolLimits(t *testing.T) {
	for procs, want := range map[int]int{1: 1, 4: 1, 7: 1, 8: 2, 18: 4, 32: 8, 128: 8} {
		require.Equal(t, want, newRequestEncoderPool(procs).limit)
	}
	pool := newRequestEncoderPool(32)
	first, status := pool.tryAcquire(10, 20<<20)
	require.Zero(t, status)
	second, status := pool.tryAcquire(10, 20<<20)
	require.Zero(t, status)
	_, status = pool.tryAcquire(10, 1)
	require.Equal(t, telemetry.CompressionMemoryLimit, status)
	third, status := pool.tryAcquire(1, 24<<20)
	require.Zero(t, status)
	_, status = pool.tryAcquire(1, 1)
	require.Equal(t, telemetry.CompressionMemoryLimit, status)
	require.Equal(t, maxEncodingBytes, pool.inputBytes)
	first.release()
	second.release()
	third.release()
	require.Zero(t, pool.active)
	require.Zero(t, pool.inputBytes)
	require.Zero(t, pool.workspace)
	_, status = pool.tryAcquire(1, maxEncodingBytes+1)
	require.Equal(t, telemetry.CompressionMemoryLimit, status)
}

func TestRequestEncoderPoolReuseAndEviction(t *testing.T) {
	pool := newRequestEncoderPool(32)
	body := bytes.Repeat([]byte("response"), 512)
	// Populate all eight slots of a single preset without returning one
	// until every reservation has an independently initialized encoder.
	leases := make([]encoderLease, pool.limit)
	for i := range leases {
		lease, status := pool.tryAcquire(6, len(body))
		require.Zero(t, status)
		_, err := lease.encode(body)
		require.NoError(t, err)
		if i > 0 {
			require.NotSame(t, leases[i-1].encoder, lease.encoder)
		}
		leases[i] = lease
	}
	for i := range leases {
		leases[i].release()
	}
	require.Equal(t, maxEncoderWorkspace, pool.workspace)
	reused, status := pool.tryAcquire(6, len(body))
	require.Zero(t, status)
	require.Same(t, leases[len(leases)-1].encoder, reused.encoder)
	best, status := pool.tryAcquire(10, len(body))
	require.Zero(t, status)
	require.Equal(t, maxEncoderWorkspace, pool.workspace)
	require.Len(t, pool.presets[6].idle, 4)
	reused.release()
	best.release()
	require.Zero(t, pool.active)
	require.Zero(t, pool.inputBytes)
	require.Equal(t, 5*pool.presets[6].workspace, pool.workspace)
}

// TestRequestZstdSaturatedBurst deliberately keeps the last slot unavailable
// until every caller returns. A regression to waiting cannot pass this test.
func TestRequestZstdSaturatedBurst(t *testing.T) {
	const n = 10_000
	body := bytes.Repeat([]byte("content "), 250_000)
	pool := newRequestEncoderPool(4)
	held, status := pool.tryAcquire(1, len(body))
	require.Zero(t, status)
	policy := RequestZstd{MinBytes: len(body), Level: 1}
	base := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	for range n {
		done.Go(func() {
			req := base.Clone(t.Context())
			req.Body = io.NopCloser(bytes.NewReader(body))
			req.ContentLength = int64(len(body))
			reader := req.Body
			ready.Done()
			<-start
			got := policy.apply(req, body, pool)
			obs := telemetry.RequestCompressionFromContext(got.Context())
			if obs == nil || obs.Status != telemetry.CompressionBusy || obs.Level != 0 || obs.WireBytes != int64(len(body)) || got.Body != reader || got.Header.Get("Content-Encoding") != "" {
				t.Error("busy encoder changed the original HTTP request")
			}
		})
	}
	ready.Wait()
	complete := make(chan struct{})
	go func() { done.Wait(); close(complete) }()
	close(start)
	select {
	case <-complete:
		held.release()
	case <-time.After(10 * time.Second):
		held.release()
		t.Fatal("requests waited for encoder availability")
	}
	require.Zero(t, pool.active)
	require.Zero(t, pool.inputBytes)
	require.Zero(t, pool.workspace)
	require.False(t, pool.full.Load())
}

func TestRequestZstdSkipReasons(t *testing.T) {
	pool := newRequestEncoderPool(8)
	body := bytes.Repeat([]byte("hello"), 128)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	policy := RequestZstd{MinBytes: 1, Level: 1}
	check := func(req *http.Request, want telemetry.CompressionStatus) {
		t.Helper()
		got := policy.apply(req, body, pool)
		obs := telemetry.RequestCompressionFromContext(got.Context())
		require.Equal(t, want, obs.Status)
		require.Equal(t, req.ContentLength, obs.WireBytes)
		require.Zero(t, obs.Elapsed)
		require.Zero(t, obs.Level)
	}
	held, status := pool.tryAcquire(3, maxEncodingBytes)
	require.Zero(t, status)
	check(req, telemetry.CompressionMemoryLimit)
	held.release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(req.WithContext(ctx), telemetry.CompressionCanceled)
	pool.mu.Lock()
	check(req, telemetry.CompressionBusy)
	pool.mu.Unlock()
	require.Zero(t, pool.active)
	require.Zero(t, pool.workspace)
	got := policy.apply(req, body, pool)
	require.Equal(t, "zstd", got.Header.Get("Content-Encoding"))
	// Resources are already available while the first HTTP body is still live.
	require.Zero(t, pool.active)
	require.Zero(t, pool.inputBytes)
	runtime.KeepAlive(got)
}
