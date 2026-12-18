package images

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// outputs_test.go verifies that IR, task delivery and billing share a receipt
// and that retries are limited to downloading existing outputs.

// creativeDownloadRequests validates download URLs and rejects generation-only
// request operations.
type creativeDownloadRequests struct{}

// creativeDownloadTransport delegates image downloads to a caller-supplied
// assertion callback.
type creativeDownloadTransport struct {
	// asserted download transport callback
	do func(*http.Request, string, int64, int) (*http.Response, error)
}

// TestImageReceiptProjection retains the URL fallback and uses actual output
// dimensions. Explicit modality details must not be added to the input total.
func TestImageReceiptProjection(t *testing.T) {
	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mPk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	require.NoError(t, err)
	response := upstream.NewImageResponse(protocol.ImageLimits{})
	doc, raw, err := response.InspectImages([]byte(`{"created":42,"model":"actual","size":"1024x1024","data":[{"url":"https://cdn.example.com/result.png","quality":"high","revised_prompt":"upstream"}]}`))
	require.NoError(t, err)
	require.Empty(t, raw)
	var diag AttemptDiagnostics
	err = diag.consumeImageOutputs(t.Context(), doc, response, func(_ context.Context, rawURL string) ([]byte, error) {
		require.True(t, strings.HasPrefix(rawURL, "https://cdn.example.com/"))
		return png, nil
	})
	require.NoError(t, err)
	diag.observeImagesResult(upstream.AttemptResult{
		ObservedImages: 1, HasUsage: true,
		Usage: protocol.TokenUsage{
			InputTokens: 80, CacheReadInputTokens: 10, CacheCreationInputTokens: 5, OutputTokens: 90,
			ImageInputTokens: 32, ImageCacheReadTokens: 7, ImageOutputTokens: 84,
		},
	})
	require.NoError(t, ir.ValidateResponse(diag.Response))
	require.Equal(t, "actual", diag.Response.Model)
	require.EqualValues(t, 42, diag.Response.CreatedAt)
	require.Equal(t, []string{"1x1"}, diag.ImageOutputSizes)
	require.Equal(t, "high", diag.ServedImageQuality)
	require.Len(t, diag.Response.Parts, 1)
	require.Equal(t, png, diag.Response.Parts[0].Media.Bytes)
	media := diag.Response.Parts[0].Media
	require.Equal(t, "upstream", media.RevisedPrompt)
	require.Equal(t, "1x1", media.Size)
	require.Equal(t, ir.MediaSourceBytes, media.Source)
	require.EqualValues(t, 80, diag.Response.Usage.InclusiveInputTokens())
	require.Same(t, diag.Usage, diag.Response.Usage)
	u := diag.creativeUsage()
	require.Equal(t, 65, u.InputTokens)
	require.Equal(t, 10, u.CacheReadTokens)
	require.Equal(t, 32, u.ImageInputTokens)
	require.Equal(t, 7, u.ImageCacheReadTokens)
	require.Equal(t, 84, u.ImageOutputTokens)
	require.Equal(t, 90, u.OutputTokens)
}

// TestImageReceiptUsagePresence distinguishes no usage from all-zero usage
// and preserves Gemini's already disjoint cache accounting.
func TestImageReceiptUsagePresence(t *testing.T) {
	for _, reported := range []bool{false, true} {
		var diag AttemptDiagnostics
		diag.acceptImage(upstream.ImageOutput{Bytes: []byte("img"), Mime: "image/png"}, images.Item{}, 0)
		diag.observeImagesResult(upstream.AttemptResult{ObservedImages: 1, HasUsage: reported})
		require.Equal(t, reported, diag.creativeUsage().HasUsage)
		require.Equal(t, reported, diag.Response.Usage != nil)
	}
	var diag AttemptDiagnostics
	diag.projectResult(&ir.Usage{Input: 7, CacheRead: 4, ImageCacheRead: 3})
	require.Equal(t, 7, diag.creativeUsage().InputTokens)
	require.Equal(t, 3, diag.creativeUsage().ImageCacheReadTokens)
}

// TestImageReceiptDownloadFailure preserves settlement evidence without
// publishing a successful image when all protected download attempts fail.
func TestImageReceiptDownloadFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var diag AttemptDiagnostics
		response := upstream.NewImageResponse(protocol.ImageLimits{})
		doc, _, err := response.InspectImages([]byte(`{"data":[{"url":"https://cdn.example.com/result.png"}]}`))
		require.NoError(t, err)
		downloads := 0
		err = diag.consumeImageOutputs(t.Context(), doc, response, func(context.Context, string) ([]byte, error) {
			downloads++
			return nil, errors.New("expired")
		})
		require.Equal(t, upstream.ImageDownloadFailure(), err)
		diag.observeImagesResult(upstream.AttemptResult{
			ObservedImages: 1, HasUsage: true,
			Usage: protocol.TokenUsage{InputTokens: 7, CacheCreationInputTokens: 3, OutputTokens: 11},
		})
		require.Equal(t, 3, downloads)
		require.Equal(t, 1, diag.ObservedImages)
		require.EqualValues(t, 11, diag.Usage.Output)
		require.EqualValues(t, 3, diag.Usage.CacheWrite)
		require.EqualValues(t, 4, diag.Usage.Input)
		require.Nil(t, diag.Response)
	})
}

// ValidateBaseURL validates a fixture URL using egress URL-format rules with
// HTTP disabled. It returns the validated URL or the validation error to the
// image download path.
func (creativeDownloadRequests) ValidateBaseURL(raw string) (string, error) {
	return egress.ValidateURLFormat(raw, false)
}

// ImagesURL rejects generation URL lookup by panicking when invoked. Download
// tests supply this fixture to require the public image fetch path, so
// generation request preparation cannot silently run during an assertion.
func (creativeDownloadRequests) ImagesURL(*gatewayprovider.ExecutionProvider, string) (string, error) {
	panic("unexpected generation URL lookup")
}

// TLSProfile rejects a generation TLS-profile lookup by panicking when
// invoked. The download fixture expects ordinary public image transport, so
// this failure exposes an accidental transition to the generation request
// path.
func (creativeDownloadRequests) TLSProfile(*gatewayprovider.ExecutionProvider, ...egress.TLSFingerprintRouterMatchResult) *tlsfingerprint.Profile {
	panic("unexpected generation TLS lookup")
}

// Do passes the request and provider isolation parameters to the configured
// callback.
func (t creativeDownloadTransport) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	return t.do(req, proxy, id, concurrency)
}

// DoWithTLS rejects generation transport by panicking on any invocation.
// Image-download tests expect Do to receive their assertions, so the panic
// identifies an unexpected path before transport parameters escape
// observation.
func (creativeDownloadTransport) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	panic("unexpected generation transport")
}

// TestCreativeImageDownloadBinding fetches a signed public image URL through a
// provider carrying credentials and a proxy. Assertions cover the exact URL,
// proxy and isolation parameters, credential-free headers, public-host
// marking, and returned Base64 bytes.
func TestCreativeImageDownloadBinding(t *testing.T) {
	proxyID := int64(3)
	value := &gatewayprovider.ExecutionProvider{Record: provider.Record{
		ID: 7, Platform: "openai", Type: "apikey", Concurrency: 1,
		Credentials: map[string]any{"api_key": "secret"},
		ProxyID:     &proxyID,
		Proxy:       &egress.Proxy{Protocol: "http", Host: "proxy.example.com", Port: 8080},
	}}
	image := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	rawURL := "https://cdn.example.com/a%2Fb/?sig=abc%2B123"
	calls := 0
	targets := &Dependencies{
		Requests: creativeDownloadRequests{},
		Transport: creativeDownloadTransport{do: func(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
			calls++
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, rawURL, req.URL.String())
			require.Equal(t, value.Record.Proxy.URL(), proxy)
			require.Equal(t, int64(7), id)
			require.Equal(t, 1, concurrency)
			require.True(t, upstream.HTTPUpstreamPublicHostsOnly(req.Context()))
			require.Empty(t, req.Header.Get("Authorization"))
			require.Empty(t, req.Header.Get("Cookie"))
			require.Equal(t, http.Header{"Accept": []string{"image/*,*/*;q=0.8"}}, req.Header)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(image))}, nil
		}},
	}
	encoded, err := OutputDownloader(value, targets.Requests, targets.Transport).FetchBase64(context.Background(), rawURL)
	require.NoError(t, err)
	require.Equal(t, base64.StdEncoding.EncodeToString(image), encoded)
	require.Equal(t, 1, calls)
}

// TestCreativeImageDownloadRejectsUnsafeResults supplies private-address and
// file URLs, then a public URL returning HTML. Unsafe URLs fail before
// transport, and the fetched HTML is rejected as a disallowed image format.
func TestCreativeImageDownloadRejectsUnsafeResults(t *testing.T) {
	value := &gatewayprovider.ExecutionProvider{Record: provider.Record{ID: 7, Platform: "openai", Type: "apikey"}}
	calls := 0
	targets := &Dependencies{
		Requests: creativeDownloadRequests{},
		Transport: creativeDownloadTransport{do: func(*http.Request, string, int64, int) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("<html>not an image</html>"))}, nil
		}},
	}
	fetch := OutputDownloader(value, targets.Requests, targets.Transport).FetchBase64
	for _, raw := range []string{"https://127.0.0.1/image.png", "https://10.0.0.1/image.png", "https://[::1]/image.png", "file:///etc/passwd"} {
		_, err := fetch(context.Background(), raw)
		require.Error(t, err)
	}
	require.Zero(t, calls)
	_, err := fetch(context.Background(), "https://cdn.example.com/image.png")
	require.ErrorContains(t, err, "not an allowed image format")
	require.Equal(t, 1, calls)
}

// TestExecuteIRImageReceipts supplies repeated results and URL-only replies.
// The single admitted image is the only output billed, and URL retrieval
// uses an isolated GET even when generation itself requires authentication.
func TestExecuteIRImageReceipts(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	const inline = `{"url":"data:image/jpeg;base64,` + png + `"}`
	const duplicate = `{"b64_json":"` + png + `","size":"2048x2048"}`
	const remote = "https://cdn.example.com/asset.png?sig=opaque"
	decoded, err := base64.StdEncoding.DecodeString(png)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, platform, items string
		downloads             int
	}{
		{"padded_inline", "openai", inline, 0},
		{"grok_inline", "grok", inline, 0},
		{"grok_remote", "grok", `{"url":"` + remote + `"}`, 1},
		{"openai_duplicate", "openai", duplicate + "," + duplicate, 0},
		{"grok_duplicate", "grok", duplicate + "," + duplicate, 0},
		{"skip_invalid", "openai", `{"b64_json":"SGVsbG8="},` + duplicate, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := gatewayprovider.NewExecutionProvider(&provider.Record{
				ID: 1, Platform: tc.platform, Type: "apikey", Credentials: map[string]any{"api_key": "fixture"},
			})
			downloads, generations := 0, 0
			transport := &fakeImageTransport{handlers: map[int64]func(*http.Request) (*http.Response, error){
				1: func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodGet {
						downloads++
						require.Equal(t, remote, req.URL.String())
						require.Empty(t, req.Header.Get("Authorization"))
						require.True(t, upstream.HTTPUpstreamPublicHostsOnly(req.Context()))
						return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(decoded))}, nil
					}
					generations++
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[` + tc.items + `],"usage":{"output_tokens":25}}`))}, nil
				},
			}}
			d := Dependencies{Requests: fakeImageRequests{}, Credentials: &provider.OpenAIExecutionCredentials{}, Transport: transport}
			model := "gpt-image-2"
			if tc.platform == "grok" {
				model = "grok-imagine-image"
			}
			req := &ir.Request{Model: model, Image: &ir.ImageOptions{Operation: "generate", N: 1}, Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "draw"}}}}}
			diag := d.ExecuteIR(t.Context(), selectedImageTarget(t, target, req, model), req)
			require.NoError(t, diag.TerminalErr)
			require.NoError(t, diag.FailoverErr)
			require.Equal(t, 1, generations)
			require.Equal(t, tc.downloads, downloads)
			require.Equal(t, 1, diag.ObservedImages)
			require.Equal(t, []string{"1x1"}, diag.ImageOutputSizes)
			require.Len(t, diag.Response.Parts, 1)
			require.Equal(t, "image/png", diag.Response.Parts[0].Media.MIME)
			require.Equal(t, decoded, diag.Response.Parts[0].Media.Bytes)
			require.EqualValues(t, 25, diag.Usage.Output)
		})
	}
}

// TestCompletedImageClosesRetryWindow simulates a deadline while waiting
// for the last event. An earlier completion must survive as billing evidence
// without allowing the worker to generate a second image.
func TestCompletedImageClosesRetryWindow(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	const completion = "data: " + `{"type":"image_generation.completed","b64_json":"` + png + `","usage":{"output_tokens":55}}` + "\n\n"
	target := gatewayprovider.NewExecutionProvider(&provider.Record{
		ID: 1, Platform: "openai", Type: "apikey",
		Credentials: map[string]any{"api_key": "fixture", "images_generations_mode": "streaming"},
	})
	for _, tc := range []struct {
		name, stream string
		count        int
	}{
		{"before", "", 0},
		{"after", completion, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &fakeImageTransport{handlers: map[int64]func(*http.Request) (*http.Response, error){
				1: func(*http.Request) (*http.Response, error) {
					body := io.MultiReader(strings.NewReader(tc.stream), iotest.ErrReader(context.DeadlineExceeded))
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
				},
			}}
			d := Dependencies{Requests: fakeImageRequests{}, Credentials: &provider.OpenAIExecutionCredentials{}, Transport: tr}
			req := gatewayimage.ConstructIR(creative.CreativeRun{Operation: "generate", Model: "gpt-image-2"}, creative.CreativeRunPayload{Prompt: "draw"})
			diag := d.ExecuteIR(t.Context(), selectedImageTarget(t, target, req, req.Model), req)
			require.Error(t, diag.TerminalErr)
			require.NoError(t, diag.FailoverErr)
			require.Equal(t, tc.count, diag.ObservedImages)
			require.Equal(t, tc.count == 0, diag.Retryable)
			require.Equal(t, tc.count == 0, creative.IsRetryableCreativeError(diag.TerminalErr))
			require.Nil(t, diag.Response)
			require.Len(t, tr.calls, 1)
			if tc.count > 0 {
				require.EqualValues(t, 55, diag.Usage.Output)
			}
		})
	}
}

// TestConvertedImageIdleBudget checks that the public Gemini path passes
// the configured image budget through to a streaming-only Images endpoint.
func TestConvertedImageIdleBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "openai", Type: "apikey", Credentials: map[string]any{"api_key": "fixture", "images_generations_mode": "streaming"}})
		reader, writer := io.Pipe()
		defer func() { _ = writer.Close() }()
		tr := &fakeImageTransport{handlers: map[int64]func(*http.Request) (*http.Response, error){
			1: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader, ContentLength: -1}, nil
			},
		}}
		d := Dependencies{Requests: fakeImageRequests{}, Credentials: &provider.OpenAIExecutionCredentials{}, Transport: tr, StreamIdleTimeout: time.Second}
		req := gatewayimage.ConstructIR(creative.CreativeRun{Operation: "generate", Model: "gpt-image-2"}, creative.CreativeRunPayload{Prompt: "draw"})
		start := time.Now()
		diag := d.ExecuteIR(t.Context(), selectedImageTarget(t, target, req, req.Model), req)
		require.Error(t, diag.TerminalErr)
		require.Zero(t, diag.ObservedImages)
		require.Equal(t, time.Second, time.Since(start))
	})
}

// TestGrokImageEmptyFailover distinguishes an empty response from malformed
// or undeliverable output on the shared conversion and Studio execution path.
func TestGrokImageEmptyFailover(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		retry      bool
	}{
		{"empty", `{"data":[]}`, true},
		{"missing", `{}`, false},
		{"malformed", `{"data":[]`, false},
		{"invalid_usage", `{"data":[],"usage":"broken"}`, false},
		{"damaged", `{"data":[{"b64_json":"Zm9v"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := gatewayprovider.NewExecutionProvider(&provider.Record{ID: 1, Platform: "grok", Type: "apikey", Credentials: map[string]any{"api_key": "fixture"}})
			transport := &fakeImageTransport{handlers: map[int64]func(*http.Request) (*http.Response, error){
				1: func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				},
			}}
			d := Dependencies{Requests: fakeImageRequests{}, Credentials: &provider.OpenAIExecutionCredentials{}, Transport: transport}
			req := &ir.Request{Model: "grok-imagine-image", Image: &ir.ImageOptions{Operation: "generate", N: 1}, Messages: []ir.Message{{Role: ir.RoleUser, Parts: []ir.Part{{Kind: ir.PartText, Text: "draw"}}}}}
			diag := d.ExecuteIR(t.Context(), selectedImageTarget(t, target, req, req.Model), req)
			require.Equal(t, tc.retry, diag.FailoverErr != nil)
			require.Equal(t, !tc.retry, diag.TerminalErr != nil)
			require.Zero(t, diag.ObservedImages)
		})
	}
}
