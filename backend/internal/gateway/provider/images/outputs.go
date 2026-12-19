package images

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// outputs.go retains one verified IR response for both delivery paths.
// Receipt counters survive a local
// delivery error, so a failed download cannot trigger another generation.

// OutputDownloader binds only the selected proxy and public target policy.
// Generated output downloads must not inherit generation credentials or
// request-body capture. Inline data URLs need no transport.
// @project-doc docs/interfaces/openai_upstream.md#images_url_backfill
func OutputDownloader(target *gatewayprovider.ExecutionProvider, requests RequestBuilderServices, transport httpclient.UpstreamTransport) openai.ImageBackfillOptions {
	if requests == nil || transport == nil || target == nil {
		return openai.ImageBackfillOptions{}
	}
	proxyURL := providerProxyURL(target)
	return openai.ImageBackfillOptions{
		ValidateURL: requests.ValidateBaseURL,
		Do: func(req *http.Request) (*http.Response, error) {
			req = req.WithContext(telemetry.WithoutRequestCapture(req.Context()))
			return transport.Do(req, proxyURL, target.Record.ID, target.Record.Concurrency)
		},
	}
}

// consumeImageOutputs selects the first usable inline output before trying a
// protected download. Only the download may be retried.
func (diag *AttemptDiagnostics) consumeImageOutputs(ctx context.Context, doc *images.Document, response *upstream.ImageResponse, fetchImage func(context.Context, string) ([]byte, error)) error {
	diag.ModelVersion = doc.Model
	for _, item := range doc.Items {
		if item.Decoded != nil {
			diag.acceptImage(*item.Decoded, item, doc.CreatedAt)
			return nil
		}
		if len(item.Encoded) == 0 {
			continue
		}
		decoded, err := response.DecodeOutput(item.Encoded)
		if err != nil {
			if failure, ok := errors.AsType[*upstream.ImageFailure](err); ok && failure.Code == upstream.ImageOutputTooLarge {
				return err
			}
			continue
		}
		diag.acceptImage(decoded, item, doc.CreatedAt)
		return nil
	}
	for _, item := range doc.Items {
		if len(item.URL) == 0 {
			continue
		}
		rawURL := string(item.URL)
		inline := len(rawURL) >= len("data:") && strings.EqualFold(rawURL[:len("data:")], "data:")
		for attempt := 0; fetchImage != nil && attempt < 3 && ctx.Err() == nil; attempt++ {
			data, err := fetchImage(ctx, rawURL)
			if err == nil {
				decoded, decodeErr := response.ValidateOutput(data)
				if failure, ok := errors.AsType[*upstream.ImageFailure](decodeErr); ok && failure.Code == upstream.ImageOutputTooLarge {
					return decodeErr
				}
				if decodeErr == nil {
					diag.acceptImage(decoded, item, doc.CreatedAt)
					return nil
				}
			}
			// An inline data URL is the final file, so retrying it cannot
			// recover malformed bytes or establish a billable download.
			if inline {
				return upstream.InvalidImageOutput("Invalid inline image URL")
			}
			if attempt < 2 {
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
			}
		}
		return upstream.ImageDownloadFailure()
	}
	return upstream.InvalidImageOutput("Upstream image data could not be decoded")
}

// acceptImage uses verified media metadata. GIFs checked by the streaming
// reader already carry their measured size and frame count on the item.
func (diag *AttemptDiagnostics) acceptImage(decoded upstream.ImageOutput, item images.Item, createdAt int64) {
	if decoded.Size != "" {
		item.Size = decoded.Size
		item.FrameCount = decoded.FrameCount
	}
	diag.ServedImageQuality = strings.ToLower(strings.TrimSpace(item.Quality))
	media := &ir.Media{
		Type: ir.MediaImage, Source: ir.MediaSourceBytes, MIME: decoded.Mime, Bytes: decoded.Bytes,
		Size: item.Size, Quality: diag.ServedImageQuality, RevisedPrompt: item.RevisedPrompt, FrameCount: item.FrameCount,
	}
	diag.Response = &ir.Response{
		Model: diag.ModelVersion, CreatedAt: createdAt,
		Parts:  []ir.Part{{Kind: ir.PartMedia, Media: media}},
		Finish: ir.Finish{Reason: ir.FinishStop},
	}
}

// observeImagesResult handles OpenAI and Grok receipts. Their prompt totals
// include read and write tokens. Gemini has already separated those buckets.
func (diag *AttemptDiagnostics) observeImagesResult(result upstream.AttemptResult) {
	// ExecuteIR accepts only single-output requests. A relay can repeat a
	// completed image, including when its URL subsequently fails to download.
	diag.ObservedImages = min(result.ObservedImages, 1)
	if len(result.ImageOutputSizes) > 0 {
		diag.ImageOutputSizes = result.ImageOutputSizes[:1]
	}
	var usage *ir.Usage
	if result.HasUsage {
		u := ir.UsageFromInclusiveTokenUsage(result.Usage)
		usage = &u
	}
	diag.projectResult(usage)
}

// projectResult preserves absent versus explicitly zero usage. Only successful
// decoding provides output bytes, while observed usage survives delivery errors.
func (diag *AttemptDiagnostics) projectResult(usage *ir.Usage) {
	diag.Usage = usage
	if diag.Response == nil {
		return
	}
	diag.Response.Usage = usage
	diag.Response.ServiceTier = diag.ServiceTier
	image := diag.Response.Parts[0].Media
	diag.ObservedImages = len(diag.Response.Parts)
	diag.ImageFrameCount = image.FrameCount
	if image.Size != "" {
		diag.ImageOutputSizes = []string{image.Size}
	}
}

// creativeUsage projects the disjoint receipt only when a task is settled.
func (diag *AttemptDiagnostics) creativeUsage() gatewayimage.TokenUsage {
	u := diag.Usage.ToTokenUsage()
	return gatewayimage.TokenUsage{
		InputTokens:          u.InputTokens,
		OutputTokens:         u.OutputTokens,
		CacheReadTokens:      u.CacheReadInputTokens,
		ImageInputTokens:     u.ImageInputTokens,
		ImageOutputTokens:    u.ImageOutputTokens,
		ImageCacheReadTokens: u.ImageCacheReadTokens,
		HasUsage:             diag.Usage != nil,
	}
}
