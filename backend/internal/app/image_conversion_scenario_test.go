package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// image_conversion_scenario_test.go exercises public entry admission, image
// intent, actual upstream wire shape and usage submission through the lab.

const labImagePNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

// TestProtocolLabImageConversion verifies real HTTP through the two entry
// families, including edit selection from an earlier model response.
func TestProtocolLabImageConversion(t *testing.T) {
	const png = labImagePNG
	for _, target := range []struct{ platform, kind, model string }{
		{capability.PlatformGemini, capability.ProviderTypeAPIKey, "gemini-2.5-flash-image"},
		{capability.PlatformOpenAI, capability.ProviderTypeAPIKey, "gpt-image-2"},
		{capability.PlatformOpenAI, capability.ProviderTypeOAuth, "gpt-image-2"},
		{capability.PlatformGrok, capability.ProviderTypeAPIKey, "grok-imagine-image"},
	} {
		for _, edit := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s_%s/edit_%t/stream_%t", target.platform, target.kind, edit, stream), func(t *testing.T) {
					var calls atomic.Int32
					var upstreamProtocol protocol.ProtocolID
					fromImages := target.platform == capability.PlatformGemini
					imagesProtocol := protocol.ProtocolImagesGenerations
					if edit {
						imagesProtocol = protocol.ProtocolImagesEdits
					}
					upstreamProtocol = imagesProtocol
					if fromImages {
						upstreamProtocol = protocol.ProtocolGeminiGenerateContent
					} else if target.kind == capability.ProviderTypeOAuth {
						upstreamProtocol = protocol.ProtocolOpenAIResponses
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						b, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
							return
						}
						if !strings.Contains(string(b), "draw") {
							t.Error("lost user prompt")
						}
						w.Header().Set("Content-Type", "application/json")
						switch upstreamProtocol {
						case protocol.ProtocolGeminiGenerateContent:
							if !strings.Contains(r.URL.Path, ":generateContent") || !strings.Contains(gjson.GetBytes(b, "generationConfig.responseModalities").String(), "IMAGE") {
								t.Errorf("unexpected Gemini payload %s %s", r.URL.Path, b)
							}
							if edit && gjson.GetBytes(b, "contents.0.parts.1.inlineData.data").String() != png {
								t.Error("lost reference")
							}
							_, _ = fmt.Fprintf(w, `{"modelVersion":"gemini-2.5-flash-image","candidates":[{"content":{"role":"model","parts":[{"thought":true,"inlineData":{"data":"cHJpdmF0ZQ==","mimeType":"image/png"}},{"inlineData":{"data":"%s","mimeType":"image/png"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":42,"totalTokenCount":49}}`, png)
						case protocol.ProtocolOpenAIResponses:
							if gjson.GetBytes(b, "tools.0.type").String() != "image_generation" || gjson.GetBytes(b, "tools.0.model").String() != target.model || (gjson.GetBytes(b, "tools.0.action").String() == "edit") != edit {
								t.Errorf("wrong hosted image request %s", b)
							}
							w.Header().Set("Content-Type", "text/event-stream")
							_, _ = fmt.Fprintf(w, "data: "+`{"type":"response.completed","response":{"output":[{"type":"image_generation_call","result":"%s"}],"usage":{"input_tokens":7,"output_tokens":42}}}`+"\n\n", png)
						default:
							if strings.HasSuffix(r.URL.Path, "/edits") != edit {
								t.Errorf("wrong images endpoint %s", r.URL.Path)
							}
							if edit && target.platform == capability.PlatformOpenAI && !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
								t.Error("missing multipart")
							}
							if edit && target.platform == capability.PlatformGrok && !strings.HasSuffix(gjson.GetBytes(b, "image.url").String(), png) {
								t.Error("missing xAI reference")
							}
							_, _ = fmt.Fprintf(w, `{"created":1713833628,"data":[{"b64_json":"%s"}],"usage":{"input_tokens":7,"output_tokens":42,"total_tokens":49}}`, png)
						}
					}))
					defer server.Close()
					source := protocol.ProtocolGeminiGenerateContent
					path := "/v1beta/models/art:generateContent"
					if stream {
						path = "/v1beta/models/art:streamGenerateContent?alt=sse"
					}
					history := ""
					if edit {
						history = fmt.Sprintf(`{"role":"user","parts":[{"text":"initial"}]},{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"%s"}}]},`, png)
					}
					body := fmt.Sprintf(`{"contents":[%s{"role":"user","parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"],"imageConfig":{"aspectRatio":"1:1","imageSize":"1K"}}}`, history)
					if fromImages {
						source = imagesProtocol
						path = "/v1/images/generations"
						images := ""
						if edit {
							path = "/v1/images/edits"
							images = fmt.Sprintf(`,"images":[{"image_url":"data:image/png;base64,%s"}]`, png)
						}
						body = fmt.Sprintf(`{"model":"art","prompt":"draw","size":"1024x1024","stream":%t%s}`, stream, images)
					}
					lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: []protocol.ProtocolID{source}, Providers: []labProvider{{ID: 101, Platform: target.platform, Type: target.kind, ModelMapping: map[string]string{"art": target.model}, Model: "art", BaseURL: server.URL, EnabledProtocols: []protocol.ProtocolID{upstreamProtocol}}}})
					gw := httptest.NewServer(lab)
					defer gw.Close()
					req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gw.URL+path, strings.NewReader(body))
					require.NoError(t, err)
					req.Header.Set("Authorization", "Bearer lab-api-key")
					req.Header.Set("Content-Type", "application/json")
					resp, err := gw.Client().Do(req)
					require.NoError(t, err)
					data, err := io.ReadAll(resp.Body)
					require.NoError(t, resp.Body.Close())
					require.NoError(t, err)
					require.Equal(t, 200, resp.StatusCode, string(data))
					require.Contains(t, string(data), png)
					require.NotContains(t, string(data), "cHJpdmF0ZQ==")
					require.NotContains(t, string(data), "![image]")
					require.Equal(t, int32(1), calls.Load())
					if stream {
						require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
					}
					if fromImages {
						require.Contains(t, string(data), "b64_json")
						if stream {
							require.Contains(t, string(data), "[DONE]")
						}
					} else {
						require.Contains(t, string(data), "inlineData")
					}
					require.Eventually(t, func() bool { return len(lab.UsageLogs()) > 0 }, 2*time.Second, time.Millisecond*10)
					logs := lab.UsageLogs()
					require.Len(t, logs, 1)
					require.EqualValues(t, 1, logs[0].ImageCount)
					require.NotNil(t, logs[0].ProtocolConversion)
					require.Equal(t, string(source), logs[0].ProtocolConversion.ClientProtocol)
					require.Equal(t, string(upstreamProtocol), logs[0].ProtocolConversion.UpstreamProtocol)
					require.Equal(t, 7, logs[0].InputTokens)
					require.Equal(t, 42, logs[0].OutputTokens)
				})
			}
		}
	}
}

// TestProtocolLabImageConstraints prevents local capability failures from
// becoming billable calls, text fallbacks or duplicate generation attempts.
func TestProtocolLabImageConstraints(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		source, target   protocol.ProtocolID
	}{
		{"remote", "/v1/images/edits", `{"model":"art","prompt":"draw","images":[{"image_url":"https://example.invalid/source.png"}]}`, protocol.ProtocolImagesEdits, protocol.ProtocolGeminiGenerateContent},
		{"mask", "/v1/images/edits", `{"model":"art","prompt":"draw","images":[{"image_url":"data:image/png;base64,b2s="}],"mask":{"image_url":"data:image/png;base64,b2s="}}`, protocol.ProtocolImagesEdits, protocol.ProtocolGeminiGenerateContent},
		{"count", "/v1/images/generations", `{"model":"art","prompt":"draw","n":2}`, protocol.ProtocolImagesGenerations, protocol.ProtocolGeminiGenerateContent},
		{"preview", "/v1/images/generations", `{"model":"art","prompt":"draw","stream":true,"partial_images":1}`, protocol.ProtocolImagesGenerations, protocol.ProtocolGeminiGenerateContent},
		{"candidate_count", "/v1beta/models/art:generateContent", `{"contents":[{"parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["IMAGE"],"candidateCount":2}}`, protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesGenerations},
		{"file", "/v1beta/models/art:generateContent", `{"contents":[{"parts":[{"text":"draw"},{"fileData":{"mimeType":"image/png","fileUri":"gs://test/image"}}]}],"generationConfig":{"imageConfig":{}}}`, protocol.ProtocolGeminiGenerateContent, protocol.ProtocolImagesEdits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500) }))
			defer server.Close()
			platform, model := capability.PlatformGemini, "gemini-2.5-flash-image"
			if tc.source == protocol.ProtocolGeminiGenerateContent {
				platform, model = capability.PlatformOpenAI, "gpt-image-2"
			}
			lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: []protocol.ProtocolID{tc.source}, Providers: []labProvider{{ID: 101, Platform: platform, Type: capability.ProviderTypeAPIKey, ModelMapping: map[string]string{"art": model}, Model: "art", BaseURL: server.URL, EnabledProtocols: []protocol.ProtocolID{tc.target}}}})
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer lab-api-key")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			lab.ServeHTTP(rec, req)
			require.Zero(t, calls.Load())
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Empty(t, lab.UsageLogs())
		})
	}
}

// TestProtocolLabImageRetryBoundary checks that a rejected provider can be
// replaced before generation and that a broken delivered file is terminal.
func TestProtocolLabImageRetryBoundary(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	for _, tc := range []struct {
		name    string
		status  int
		payload string
		want    int
	}{
		{"before_output", 503, `{"error":{"code":503,"message":"unavailable"}}`, 200},
		{"damaged_file", 200, `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"!!!"}}]}}]}`, 502},
		{"safety", 200, `{"candidates":[{"finishReason":"IMAGE_SAFETY"}]}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first, second atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				first.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.payload)
			}))
			defer primary.Close()
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				second.Add(1)
				b, err := io.ReadAll(r.Body)
				if err != nil || gjson.GetBytes(b, "model").String() != "gpt-image-2" || gjson.GetBytes(b, "size").String() != "1024x1024" {
					t.Errorf("native retry lost original controls: %s, %v", b, err)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, png)
			}))
			defer backup.Close()
			lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}, MaxProviderSwitches: 2, Providers: []labProvider{
				{ID: 101, Priority: 1, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey, BaseURL: primary.URL, Model: "art", ModelMapping: map[string]string{"art": "gemini-2.5-flash-image"}},
				{ID: 202, Priority: 2, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, BaseURL: backup.URL, Model: "art", ModelMapping: map[string]string{"art": "gpt-image-2"}},
			}})
			req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"art","size":"1024x1024","prompt":"draw"}`))
			req.Header.Set("Authorization", "Bearer lab-api-key")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			lab.ServeHTTP(rec, req)
			require.Equal(t, int32(1), first.Load(), rec.Body.String())
			require.Equal(t, tc.want, rec.Code, rec.Body.String())
			if tc.want == http.StatusOK {
				require.Equal(t, int32(1), second.Load())
				require.Contains(t, rec.Body.String(), png)
				require.Eventually(t, func() bool { return len(lab.UsageLogs()) == 1 }, 2*time.Second, 10*time.Millisecond)
				require.Nil(t, lab.UsageLogs()[0].ProtocolConversion)
			} else {
				require.Zero(t, second.Load())
				require.NotContains(t, rec.Body.String(), "draw")
			}
		})
	}
}

// TestProtocolLabImageAdmission shares one slot between native Images,
// explicitly requested Gemini images, and image-only model inference.
func TestProtocolLabImageAdmission(t *testing.T) {
	const gemini = "/v1beta/models/art:generateContent"
	const images = "/v1/images/generations"
	const text = `{"contents":[{"parts":[{"text":"describe this"}]}],"generationConfig":{"responseModalities":["TEXT"]}}`
	const inferred = `{"contents":[{"parts":[{"text":"draw"}]}]}`
	const explicit = `{"contents":[{"parts":[{"text":"draw"}]}],"generation_config":{"response_modalities":["IMAGE"]}}`
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
			case <-time.After(6 * time.Second):
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, labImagePNG)
	}))
	defer s.Close()
	lab := newProtocolLabRouter(t, labOptions{
		Images:           config.GatewayImagesConfig{Concurrency: config.ImageConcurrencyConfig{Enabled: true, MaxConcurrentRequests: 1, OverflowMode: "reject"}},
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolGeminiGenerateContent},
		Providers:        []labProvider{{ID: 101, Concurrency: 8, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Model: "art", ModelMapping: map[string]string{"art": "gpt-image-2"}, BaseURL: s.URL, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}}},
	})
	send := func(path, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer lab-api-key")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		lab.ServeHTTP(rec, req)
		return rec.Code
	}
	// The image endpoint is the only available target. An explicit non-image
	// request must fail locally instead of incurring a charge.
	require.GreaterOrEqual(t, send(gemini, text), 400)
	require.Zero(t, calls.Load())
	done := make(chan int, 1)
	go func() { done <- send(images, `{"model":"art","prompt":"draw"}`) }()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("initial image did not reach upstream")
	}
	require.Equal(t, http.StatusTooManyRequests, send(gemini, explicit))
	require.Equal(t, http.StatusTooManyRequests, send(gemini, inferred))
	require.Equal(t, int32(1), calls.Load())
	unblock()
	require.Equal(t, http.StatusOK, <-done)
	require.Equal(t, http.StatusOK, send(gemini, inferred))
	require.Equal(t, http.StatusOK, send(gemini, explicit))
	require.Equal(t, int32(3), calls.Load())
}
