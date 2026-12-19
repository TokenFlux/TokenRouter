//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/creative/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// creative_large_images_integration_test.go measures synthetic PNG delivery
// through native JSON parsing, incremental Base64 decoding and isolated Redis.
// Run individual benchmark cases with -benchtime=1x for process peak measurements.

// TestCreativeSegmentedOutput checks atomic visibility, cleanup and mid-download expiry.
func TestCreativeSegmentedOutput(t *testing.T) {
	client := rediscontainer.New(t)
	store := rediscache.NewCreativeTransientStore(client, nil)
	ctx := t.Context()
	raw := bytes.Repeat([]byte{0x5b}, 2*creative.CreativeOutputChunkBytes+11)
	raw[len(raw)-1] = 0x13
	const key = "creative:output:run:0"
	require.NoError(t, store.SaveOutput(ctx, "run", 0, raw, time.Minute))
	require.Positive(t, client.PTTL(ctx, key).Val())
	require.EqualValues(t, len(raw), client.StrLen(ctx, key).Val())
	content, err := store.OpenOutput(ctx, "run", 0)
	require.NoError(t, err)
	hash := sha256.New()
	_, err = io.Copy(hash, content.Content)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	require.Equal(t, sum[:], hash.Sum(nil))
	content, err = store.OpenOutput(ctx, "run", 0)
	require.NoError(t, err)
	_, err = io.CopyN(io.Discard, content.Content, creative.CreativeOutputChunkBytes)
	require.NoError(t, err)
	require.NoError(t, store.DeleteOutput(ctx, "run", 0))
	_, err = io.Copy(io.Discard, content.Content)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.NoError(t, store.DeleteOutput(ctx, "run", 0))
	require.Empty(t, client.Keys(ctx, key+"*").Val())
}

// largeImageFixture generates incompressible-size RGBA PNGs without committing media.
func largeImageFixture(t testing.TB, height int) ([]byte, []byte) {
	t.Helper()
	var doc bytes.Buffer
	doc.Grow(8192*height*4/3*4 + 2<<20)
	_, _ = doc.WriteString(`{"data":[{"b64_json":"`)
	encoder := base64.NewEncoder(base64.StdEncoding, &doc)
	digest := sha256.New()
	img := image.NewNRGBA(image.Rect(0, 0, 8192, height))
	pngEncoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, pngEncoder.Encode(io.MultiWriter(encoder, digest), img))
	require.NoError(t, encoder.Close())
	_, _ = doc.WriteString(`"}],"usage":{"output_tokens":42}}`)
	require.Greater(t, doc.Len(), 128<<20)
	return doc.Bytes(), digest.Sum(nil)
}

// readLargeImage exercises the production non-streaming consumer synchronously.
func readLargeImage(body []byte) ([]byte, error) {
	response := upstream.NewImageResponse(protocol.ImageLimits{})
	var file []byte
	opts := openai.ImageResponseOptions{Response: response, Consume: func(doc *images.Document) error {
		decoded, err := response.DecodeOutput(doc.Items[0].Encoded)
		file = decoded.Bytes
		return err
	}}
	resp := &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}
	usage, n, _, err := openai.ReadImagesNonStreaming(resp, nil, opts)
	if err != nil {
		return nil, err
	}
	if n != 1 || usage.OutputTokens != 42 {
		return nil, fmt.Errorf("accounting mismatch %d/%d", n, usage.OutputTokens)
	}
	return file, nil
}

// BenchmarkCreative8K covers the original landscape request and the square worst case.
func BenchmarkCreative8K(b *testing.B) {
	for _, height := range []int{4608, 8192} {
		b.Run(strconv.Itoa(height), func(b *testing.B) {
			for _, n := range []int{1, 2, 4, 8} {
				b.Run(strconv.Itoa(n), func(b *testing.B) {
					ctx := b.Context()
					container, err := rediscontainer.Run(ctx, rediscontainer.DefaultImage)
					require.NoError(b, err)
					defer func() { require.NoError(b, container.Terminate(context.Background())) }()
					addr, err := container.ConnectionString(ctx)
					require.NoError(b, err)
					opts, err := redis.ParseURL(addr)
					require.NoError(b, err)
					client := redis.NewClient(opts)
					defer func() { require.NoError(b, client.Close()) }()
					store := rediscache.NewCreativeTransientStore(client, nil)
					body, want := largeImageFixture(b, height)
					runtime.GC()
					var before, after runtime.MemStats
					runtime.ReadMemStats(&before)
					peakHeap := make(chan uint64)
					stop := make(chan struct{})
					defer close(stop)
					go func() {
						samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
						tick := time.NewTicker(25 * time.Millisecond)
						defer tick.Stop()
						var peak uint64
						for {
							select {
							case <-tick.C:
								metrics.Read(samples)
								peak = max(peak, samples[0].Value.Uint64())
							case <-stop:
								return
							case peakHeap <- peak:
								return
							}
						}
					}()
					b.ResetTimer()
					for range b.N {
						files := make([][]byte, n)
						failures := make([]error, n)
						var wg sync.WaitGroup
						for i := range n {
							wg.Go(func() { files[i], failures[i] = readLargeImage(body) })
						}
						wg.Wait()
						for _, failure := range failures {
							require.NoError(b, failure)
						}
						b.ReportMetric(float64(len(files[0]))/(1<<20), "MiB/file")
						b.ReportMetric(float64(len(body))/(1<<20), "MiB/JSON")
						started := time.Now()
						for i := range n {
							wg.Go(func() { failures[i] = store.SaveOutput(ctx, strconv.Itoa(i), 0, files[i], time.Minute) })
						}
						wg.Wait()
						for _, failure := range failures {
							require.NoError(b, failure)
						}
						b.ReportMetric(time.Since(started).Seconds(), "s/save")
						clear(files)
						info, err := client.Info(ctx, "memory").Result()
						require.NoError(b, err)
						for line := range strings.SplitSeq(info, "\r\n") {
							if s, ok := strings.CutPrefix(line, "used_memory_peak:"); ok {
								peak, err := strconv.ParseInt(s, 10, 64)
								require.NoError(b, err)
								b.ReportMetric(float64(peak)/(1<<20), "MiB/redis")
							}
						}
						started = time.Now()
						for i := range n {
							wg.Go(func() {
								content, err := store.OpenOutput(ctx, strconv.Itoa(i), 0)
								if err != nil {
									failures[i] = err
									return
								}
								hash := sha256.New()
								_, err = io.Copy(hash, content.Content)
								if err == nil && !bytes.Equal(hash.Sum(nil), want) {
									err = fmt.Errorf("download digest differs for %d", i)
								}
								failures[i] = err
							})
						}
						wg.Wait()
						for _, failure := range failures {
							require.NoError(b, failure)
						}
						b.ReportMetric(time.Since(started).Seconds(), "s/download")
					}
					b.StopTimer()
					b.ReportMetric(float64(<-peakHeap)/(1<<20), "MiB/heap-peak")
					runtime.ReadMemStats(&after)
					b.ReportMetric(float64(after.NumGC-before.NumGC), "GCs")
					b.ReportMetric(float64(after.HeapAlloc)/(1<<20), "MiB/heap-end")
					b.ReportMetric(float64(after.TotalAlloc-before.TotalAlloc)/(1<<20), "MiB/allocated")
				})
			}
		})
	}
}
