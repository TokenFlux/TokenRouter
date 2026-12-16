package imageforward

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// outputs.go projects one image exchange into IR and Creative Studio results.
// Both views borrow the same decoded file. Receipt counters survive a local
// delivery error, so a failed download cannot trigger another generation.

// consumeImageOutputs selects the first usable inline output before trying a
// protected download. Only the download may be retried.
func (diag *AttemptDiagnostics) consumeImageOutputs(ctx context.Context, doc *upstream.ImageDocument, response *upstream.ImageResponse, fetchImage func(context.Context, string) (string, error)) error {
	diag.ModelVersion = doc.Model
	for _, item := range doc.Items {
		if item.Decoded != nil {
			diag.acceptImage(*item.Decoded, item, doc.CreatedAt)
			return nil
		}
		if len(item.Encoded) == 0 {
			continue
		}
		decoded, err := response.Decode(item.Encoded)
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
		for attempt := 0; fetchImage != nil && attempt < 3 && ctx.Err() == nil; attempt++ {
			encoded, err := fetchImage(ctx, rawURL)
			if err == nil {
				decoded, decodeErr := response.Decode([]byte(encoded))
				if failure, ok := errors.AsType[*upstream.ImageFailure](decodeErr); ok && failure.Code == upstream.ImageOutputTooLarge {
					return decodeErr
				}
				if decodeErr == nil {
					diag.acceptImage(decoded, item, doc.CreatedAt)
					return nil
				}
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

// acceptImage records one final image. A readable file header supersedes
// advisory dimensions supplied by a provider or compatible relay.
func (diag *AttemptDiagnostics) acceptImage(decoded upstream.DecodedImage, item upstream.ImageItem, createdAt int64) {
	size := item.Size
	if w, h, err := creative.CreativeImageDimensions(decoded.Bytes, decoded.Mime); err == nil && w > 0 && h > 0 {
		size = creative.FormatPixelDimensions(w, h)
	}
	diag.ServedImageQuality = strings.ToLower(strings.TrimSpace(item.Quality))
	media := &ir.Media{
		Type: ir.MediaImage, Source: ir.MediaSourceBytes, MIME: decoded.Mime, Bytes: decoded.Bytes,
		Size: size, Quality: diag.ServedImageQuality, RevisedPrompt: item.RevisedPrompt, FrameCount: item.FrameCount,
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
	diag.ObservedImages = result.ObservedImages
	diag.ImageOutputSizes = result.ImageOutputSizes
	diag.ImageFrameCount = result.ImageFrameCount
	var usage *ir.Usage
	if result.HasUsage {
		u := ir.UsageFromTokenUsage(result.Usage)
		u.Input = max(u.Input-u.CacheRead-u.CacheWrite, 0)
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
	diag.Outputs = []creative.CreativeOutput{{Bytes: image.Bytes, Mime: image.MIME}}
	diag.ObservedImages = max(diag.ObservedImages, 1)
	if image.MIME == "image/gif" && diag.ObservedImages == 1 {
		image.FrameCount = diag.ImageFrameCount
	}
	if image.Size != "" && diag.ObservedImages == 1 {
		diag.ImageOutputSizes = []string{image.Size}
	}
}

// creativeUsage projects the disjoint receipt only when a task is settled.
func (diag *AttemptDiagnostics) creativeUsage() creative.CreativeTokenUsage {
	u := diag.Usage.ToTokenUsage()
	return creative.CreativeTokenUsage{
		InputTokens:          u.InputTokens,
		OutputTokens:         u.OutputTokens,
		CacheReadTokens:      u.CacheReadInputTokens,
		ImageInputTokens:     u.ImageInputTokens,
		ImageOutputTokens:    u.ImageOutputTokens,
		ImageCacheReadTokens: u.ImageCacheReadTokens,
		HasUsage:             diag.Usage != nil,
	}
}
