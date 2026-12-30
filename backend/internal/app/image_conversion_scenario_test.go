package app

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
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
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// image_conversion_scenario_test.go exercises public entry admission, image
// intent, actual upstream wire shape and usage submission through the lab.

const labImagePNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

// disconnectedImageClient fails only when the gateway attempts to deliver the image.
type disconnectedImageClient struct {
	*httptest.ResponseRecorder
	attempted bool
}

func (c *disconnectedImageClient) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte(labImagePNG)) {
		c.attempted = true
		return 0, io.ErrClosedPipe
	}
	return c.ResponseRecorder.Write(data)
}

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
					require.NotNil(t, logs[0].ImageSize)
					require.Equal(t, "1K", *logs[0].ImageSize)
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
	require.GreaterOrEqual(t, send(gemini, strings.Replace(text, `"responseModalities"`, `"imageConfig":{},"responseModalities"`, 1)), 400)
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

// TestProtocolLabImageReceipts drives the real reader with JSON and event
// streams. A duplicate can carry the final usage, but never a second charge.
func TestProtocolLabImageReceipts(t *testing.T) {
	document, err := testkit.ReadTestdataFile("images/receipt.json")
	require.NoError(t, err)
	events, err := testkit.ReadTestdataFile("images/receipt.sse")
	require.NoError(t, err)
	const source = protocol.ProtocolGeminiGenerateContent
	for _, mode := range []string{"streaming", "non_streaming"} {
		for _, action := range []string{"generateContent", "streamGenerateContent"} {
			t.Run(mode+"/"+action, func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || gjson.GetBytes(body, "model").String() != "gpt-image-2" || !strings.HasSuffix(r.URL.Path, "/images/generations") {
						t.Errorf("unexpected upstream route %s, %v", r.URL.Path, err)
					}
					if mode == "streaming" {
						if !gjson.GetBytes(body, "stream").Bool() {
							t.Error("upstream streaming mode not honored")
						}
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = w.Write(events)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(document)
				}))
				defer server.Close()
				lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: []protocol.ProtocolID{source}, Providers: []labProvider{{ID: 101, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, BaseURL: server.URL, Model: "art", ModelMapping: map[string]string{"art": "gpt-image-2", "gpt-image-2": "forbidden-second-hop"}, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}, Credentials: map[string]any{"images_generations_mode": mode}}}})
				req := httptest.NewRequest(http.MethodPost, "/v1beta/models/art:"+action, strings.NewReader(`{"contents":[{"parts":[{"text":"draw"}]}],"generation_config":{"image_config":{}}}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer lab-api-key")
				rec := httptest.NewRecorder()
				lab.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.EqualValues(t, 1, calls.Load())
				require.Equal(t, 1, strings.Count(rec.Body.String(), labImagePNG))
				require.NotContains(t, rec.Body.String(), "cHJldmlldw==")
				require.Contains(t, rec.Body.String(), `"promptTokenCount":19`)
				require.Eventually(t, func() bool { return len(lab.UsageLogs()) > 0 }, 2*time.Second, 10*time.Millisecond)
				logs := lab.UsageLogs()
				require.Len(t, logs, 1)
				log := logs[0]
				require.Equal(t, 1, log.ImageCount)
				require.Equal(t, []int{13, 6, 9, 4, 42, 39}, []int{log.InputTokens, log.CacheReadTokens, log.ImageInputTokens, log.ImageCacheReadTokens, log.OutputTokens, log.ImageOutputTokens})
			})
		}
	}
}

// TestProtocolLabImageDeliveryFailure verifies that an image receipt alone
// triggers one settlement even when the converted response cannot be written.
func TestProtocolLabImageDeliveryFailure(t *testing.T) {
	for _, action := range []string{"generateContent", "streamGenerateContent"} {
		t.Run(action, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, labImagePNG)
			}))
			defer server.Close()
			opts := labOptions{AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}, MaxProviderSwitches: 1}
			for _, id := range []int64{101, 102} {
				opts.Providers = append(opts.Providers, labProvider{
					ID: id, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
					Model: "gpt-image-2", BaseURL: server.URL, EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations},
				})
			}
			lab := newProtocolLabRouter(t, opts)
			req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gpt-image-2:"+action, strings.NewReader(`{"contents":[{"parts":[{"text":"draw"}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+lab.APIKey)
			client := &disconnectedImageClient{ResponseRecorder: httptest.NewRecorder()}
			lab.ServeHTTP(client, req)
			require.True(t, client.attempted, client.Body.String())
			require.EqualValues(t, 1, calls.Load())
			require.Eventually(t, func() bool { return len(lab.UsageLogs()) > 0 }, 2*time.Second, 10*time.Millisecond)
			logs := lab.UsageLogs()
			require.Len(t, logs, 1)
			require.Equal(t, 1, logs[0].ImageCount)
			require.Zero(t, logs[0].InputTokens)
			require.Zero(t, logs[0].OutputTokens)
			lab.settlements.mu.Lock()
			defer lab.settlements.mu.Unlock()
			require.Len(t, lab.settlements.commands, 1)
		})
	}
}

// TestProtocolLabImageEditIngress checks that a late prompt and a binary
// source produce the same target document as a JSON data URL.
func TestProtocolLabImageEditIngress(t *testing.T) {
	received := make(chan []byte, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		received <- body
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/images/edits") {
			_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, labImagePNG)
			return
		}
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"data":"%s","mimeType":"image/png"}}]},"finishReason":"STOP"}]}`, labImagePNG)
	}))
	defer server.Close()
	lab := newProtocolLabRouter(t, labOptions{AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesEdits}, Providers: []labProvider{{ID: 101, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey, Model: "art", ModelMapping: map[string]string{"art": "gemini-2.5-flash-image"}, BaseURL: server.URL}}})
	send := func(body io.Reader, contentType string) {
		req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", body)
		req.Header.Set("Authorization", "Bearer lab-api-key")
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		lab.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, labImagePNG, gjson.GetBytes(rec.Body.Bytes(), "data.0.b64_json").String())
	}
	send(strings.NewReader(`{"prompt":"draw","model":"art","images":[{"image_url":"data:image/png;base64,`+labImagePNG+`"}]}`), "application/json")
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	file, err := form.CreateFormFile("image", "img.png")
	require.NoError(t, err)
	png, err := base64.StdEncoding.DecodeString(labImagePNG)
	require.NoError(t, err)
	_, err = file.Write(png)
	require.NoError(t, err)
	require.NoError(t, form.WriteField("model", "art"))
	require.NoError(t, form.WriteField("prompt", "draw"))
	require.NoError(t, form.Close())
	send(bytes.NewReader(buf.Bytes()), form.FormDataContentType())
	require.Len(t, received, 2)
	first, second := <-received, <-received
	require.JSONEq(t, string(first), string(second))
	require.Equal(t, labImagePNG, gjson.GetBytes(second, "contents.0.parts.1.inlineData.data").String())
	// Native xAI editing needs the same uploaded file but consumes JSON.
	lab = newProtocolLabRouter(t, labOptions{
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesEdits},
		Providers: []labProvider{{
			ID: 102, Platform: capability.PlatformGrok, Type: capability.ProviderTypeAPIKey, Model: "art",
			ModelMapping: map[string]string{"art": "grok-imagine-image"}, BaseURL: server.URL,
		}},
	})
	send(bytes.NewReader(buf.Bytes()), form.FormDataContentType())
	require.Len(t, received, 1)
	edit := <-received
	require.Equal(t, "grok-imagine-image", gjson.GetBytes(edit, "model").String())
	require.Equal(t, "data:image/png;base64,"+labImagePNG, gjson.GetBytes(edit, "image.url").String())
	require.Eventually(t, func() bool { return len(lab.UsageLogs()) == 1 }, 2*time.Second, 10*time.Millisecond)
	log := lab.UsageLogs()[0]
	require.NotNil(t, log.ImageUsage)
	require.Equal(t, 1, log.ImageUsage.Inputs)
	require.Equal(t, 1, log.ImageCount)
}

// TestProtocolLabImageNativeGemini preserves unknown fields and reads the
// submitted image-size hint from a native snake_case request for settlement.
func TestProtocolLabImageNativeGemini(t *testing.T) {
	const model = "gemini-3-pro-image-preview"
	const path = "/v1beta/models/" + model + ":generateContent"
	const body = `{"contents":[{"parts":[{"text":"draw"}]}],"generation_config":{"response_modalities":["IMAGE"],"image_config":{"image_size":"4K"}},"vendorControl":{"id":9007199254740993}}`
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil || gjson.GetBytes(raw, "vendorControl.id").Raw != "9007199254740993" {
			t.Error("native extension was lost or rounded")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"data":"%s","mimeType":"image/png"}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":23}}`, labImagePNG)
	}))
	defer server.Close()
	source := protocol.ProtocolGeminiGenerateContent
	lab := newProtocolLabRouter(t, labOptions{
		AllowedProtocols:  []protocol.ProtocolID{source},
		ProtocolFallbacks: map[protocol.ProtocolID][]protocol.ProtocolID{source: {}},
		Providers:         []labProvider{{ID: 102, Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey, Model: model, BaseURL: server.URL}},
	})
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer lab-api-key")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	lab.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.EqualValues(t, 1, calls.Load())
	require.Contains(t, rec.Body.String(), labImagePNG)
	require.Eventually(t, func() bool { return len(lab.UsageLogs()) == 1 }, 2*time.Second, 10*time.Millisecond)
	log := lab.UsageLogs()[0]
	require.Equal(t, 1, log.ImageCount)
	require.Equal(t, new("4K"), log.ImageInputSize)
}

// TestProtocolLabGrokImageQuality rejects an undeclared variant before the
// upstream can produce an image for which no quality price is available.
func TestProtocolLabGrokImageQuality(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer server.Close()
	lab := newProtocolLabRouter(t, labOptions{
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations},
		Providers:        []labProvider{{ID: 101, Platform: "grok", Type: "apikey", Model: "grok-imagine-image-2.0", BaseURL: server.URL}},
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"grok-imagine-image-2.0","quality":"high","prompt":"test"}`))
	req.Header.Set("Authorization", "Bearer "+lab.APIKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	lab.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "MODEL_CAPABILITY_UNSUPPORTED")
	require.Zero(t, calls.Load())
	require.Empty(t, lab.UsageLogs())
}

// TestProtocolLabHostedImageInterrupted checks both retries independently
// of the completion policy. A framed tool result makes generation irreversible,
// even if the connection ends before any client-visible bytes.
func TestProtocolLabHostedImageInterrupted(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name, ending      string
			late, interrupted bool
		}{
			{"unframed", "", false, true},
			{"framed", "\n\n", false, true},
			{"mixed_delimiter", "\n\r\n", false, true},
			{"late_after_empty", "\n\n", true, false},
			{"late_after_empty_cr", "\r", true, false},
			{"late_then_interrupted", "\n\r\n", true, true},
		} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, tc.name), func(t *testing.T) {
				var first, second atomic.Int32
				primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					first.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					if tc.interrupted {
						w.Header().Set("Content-Length", "65536")
					}
					if tc.late {
						_, _ = io.WriteString(w, "data: "+`{"type":"response.completed","response":{"output":[],"created_at":1750000000.25,"usage":{"input_tokens":2,"output_tokens":5}}}`+"\n\n")
					}
					_, _ = fmt.Fprintf(w, `data: {"type":"response.output_item.done","item":{"type":"image_generation_call","result":"%s"}}%s`, labImagePNG, tc.ending)
				}))
				defer primary.Close()
				backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					second.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"data":[{"b64_json":"%s"}]}`, labImagePNG)
				}))
				defer backup.Close()
				lab := newProtocolLabRouter(t, labOptions{MaxProviderSwitches: 2, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}, Providers: []labProvider{
					{ID: 101, Priority: 1, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth, BaseURL: primary.URL, Model: "gpt-image-2", EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses}},
					{ID: 202, Priority: 2, Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, BaseURL: backup.URL, Model: "gpt-image-2"},
				}})
				body := fmt.Sprintf(`{"model":"gpt-image-2","prompt":"draw","stream":%t}`, stream)
				req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
				req.Header.Set("Authorization", "Bearer "+lab.APIKey)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				lab.ServeHTTP(rec, req)
				require.Positive(t, first.Load(), rec.Body.String())
				if tc.ending != "" {
					require.EqualValues(t, 1, first.Load())
					require.Zero(t, second.Load())
					if !tc.interrupted {
						require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
						require.Contains(t, rec.Body.String(), labImagePNG)
						require.Contains(t, rec.Body.String(), "1750000000")
						require.Len(t, lab.UsageLogs(), 1)
						require.Equal(t, 1, lab.UsageLogs()[0].ImageCount)
						require.Equal(t, 5, lab.UsageLogs()[0].OutputTokens)
						return
					}
					require.Empty(t, lab.UsageLogs())
					require.NotContains(t, rec.Body.String(), labImagePNG)
					require.Contains(t, rec.Body.String(), "error")
				} else {
					require.EqualValues(t, 1, second.Load(), rec.Body.String())
					require.Contains(t, rec.Body.String(), labImagePNG)
					require.Len(t, lab.UsageLogs(), 1)
					require.Nil(t, lab.UsageLogs()[0].ProtocolConversion)
				}
			})
		}
	}
}
