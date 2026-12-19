package creative

import (
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// execution_values.go validates and deduplicates generated images before
// selecting the retained creative output.
// A creative execution delivers one retained image even when an upstream
// returns several outputs. Empty byte slices and repeated byte hashes are
// removed, but the size of every nonempty candidate is checked before the
// first retained image is selected. An oversized later image therefore fails
// the complete normalization instead of being hidden by the single-output
// limit.
//
// The returned output structs receive fresh sequential indexes while retaining
// their supplied byte slices and MIME labels. This step establishes the worker
// output count and indexes; image signature detection and provider-specific
// decoding take place in the platform adapters before normalization. Callers
// keep the retained bytes stable while result delivery consumes them.

// normalizeCreativeOutputs enforces the same limit for adapter and callback outputs.
func normalizeCreativeOutputs(outputs []images.Output, limit int64) ([]images.Output, error) {
	if limit <= 0 {
		limit = protocol.DefaultImageOutputBytes
	}
	if len(outputs) == 0 {
		return nil, image.NonRetryableError("platform returned no image output")
	}
	seen := make(map[string]struct{}, len(outputs))
	out := make([]images.Output, 0, len(outputs))
	for _, output := range outputs {
		if len(output.Bytes) == 0 {
			continue
		}
		// Validate every nonempty candidate before narrowing the
		// result, so a later
		// oversized image cannot escape the worker size limit behind an
		// earlier one.
		if int64(len(output.Bytes)) > limit {
			return nil, CreativeImageResultError(upstream.ImageOutputTooLarge, "")
		}
		// Provider indexes and MIME labels can differ for identical
		// bytes. Use the
		// byte hash as the duplicate identity before assigning the
		// worker delivery index.
		sum := Sha256Hex(output.Bytes)
		if _, ok := seen[sum]; ok {
			continue
		}
		if output.Mime == "image/gif" {
			if _, err := protocol.ParseGIFMetadata(output.Bytes); err != nil {
				return nil, CreativeImageResultError(upstream.InvalidImageResponseCode, "platform returned an incomplete GIF")
			}
		}
		seen[sum] = struct{}{}
		out = append(out, output)
	}
	if len(out) == 0 {
		return nil, image.NonRetryableError("platform returned no usable image output")
	}
	// Worker delivery uses one indexed output per execution. Narrow the validated
	// candidates here so provider surplus images do not increase captured output
	// count or create additional delivery indexes.
	if len(out) > 1 {
		out = out[:1]
	}
	for index := range out {
		out[index].Index = index
	}
	return out, nil
}
