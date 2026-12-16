package openai

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images_gif.go validates animated results before image delivery and records
// frame billing units independently of output file counts. A requested GIF
// must contain an actual GIF container; upstream format labels and requested
// frame counts do not substitute for returned bytes.
//
// URL results use the caller's protected download callback, including when
// optional ordinary image backfill is disabled. Signed remote URLs are retained
// while downloaded bytes are added for delivery. Data URLs keep one encoded
// payload and receive the MIME label established by their validated bytes.
// Download or container failure is a terminal result error, so consumers must
// not submit another generation after the provider has produced its response.
// A response-level size is derived only from uniformly sized GIF results;
// otherwise each item retains its own dimensions without a shared size claim.

// validateGIFImagesResponse charges expanded GIF metadata against the caller's envelope.
func validateGIFImagesResponse(doc *images.Document, options ImageResponseOptions) ([]byte, int, error) {
	body := doc.Body
	expected, fetch := options.ExpectedGIF, options.FetchImage
	if !expected && !doc.HasGIF {
		return body, 0, nil
	}
	budget := options.response()
	if int64(len(body)) > budget.ResponseLimitBytes {
		return nil, 0, upstream.ImageOverflow("convert")
	}
	items := doc.Items
	doc.Sizes = nil
	frames := 0
	gifCount := 0
	commonSize := ""
	for index := range items {
		item := &items[index]
		encoded := item.InlineData()
		dataURI := bytes.HasPrefix(item.URL, []byte("data:image/"))
		if !expected && !item.GIF && !strings.EqualFold(item.Format, "gif") && !bytes.HasPrefix(encoded, []byte("R0lGOD")) {
			frames++
			if item.Size != "" {
				doc.Sizes = append(doc.Sizes, item.Size)
			}
			continue
		}
		if len(encoded) == 0 && len(item.URL) > 0 && !dataURI && fetch != nil {
			image, err := fetch(string(item.URL))
			if err != nil {
				return nil, frames, upstream.ImageDownloadFailure()
			}
			encoded = []byte(image)
		}
		file, err := budget.DecodeOutput(encoded)
		if err != nil {
			return nil, frames, err
		}
		if file.Mime != "image/gif" {
			return nil, frames, upstream.InvalidImageOutput("Upstream did not return valid GIF output")
		}

		gifCount++
		frames += file.FrameCount
		size := file.Size
		item.Size, item.FrameCount = size, file.FrameCount
		doc.Sizes = append(doc.Sizes, size)
		if options.Consume != nil {
			item.Decoded = &file
			continue
		}
		if gifCount == 1 {
			commonSize = size
		} else if size != commonSize {
			commonSize = ""
		}
		// Keep the signed URL while adding verified bytes. Subsequent delivery and
		// frame accounting then refer to the same downloaded animation representation.
		prefix := "data." + strconv.Itoa(index) + "."
		if !dataURI && len(item.Encoded) == 0 {
			item.Encoded = encoded
			body, err = sjson.SetBytes(body, prefix+"b64_json", string(encoded))
			if err != nil {
				return nil, frames, err
			}
		}
		if int64(len(body)) > budget.ResponseLimitBytes {
			return nil, frames, upstream.ImageOverflow("convert")
		}
		// Decoded container dimensions and format are authoritative for GIFs,
		// including data URLs whose absent upstream format previously defaulted to PNG.
		body, err = sjson.SetBytes(body, prefix+"size", size)
		if err != nil {
			return nil, frames, err
		}
		body, err = sjson.SetBytes(body, prefix+"output_format", "gif")
		if err != nil {
			return nil, frames, err
		}
		if dataURI {
			body, err = sjson.SetBytes(body, prefix+"url", "data:image/gif;base64,"+string(encoded))
			if err != nil {
				return nil, frames, err
			}
		}
		body, err = sjson.SetBytes(body, prefix+"frame_count", file.FrameCount)
		if err != nil {
			return nil, frames, err
		}
	}
	if options.Consume != nil {
		return nil, frames, nil
	}
	if gifCount == 0 {
		return body, 0, nil
	}
	if gifCount == len(items) {
		var err error
		body, err = sjson.SetBytes(body, "output_format", "gif")
		if err != nil {
			return nil, frames, err
		}
	}
	// A requested or upstream-reported canvas can differ from the returned GIF.
	// Publish a shared size only when every result verifies the same dimensions.
	var err error
	if gifCount == len(items) && commonSize != "" {
		body, err = sjson.SetBytes(body, "size", commonSize)
	} else {
		body, err = sjson.DeleteBytes(body, "size")
	}
	if err != nil {
		return nil, frames, err
	}
	// Expanded encoded bytes and their metadata share the native response limit.
	if int64(len(body)) > budget.ResponseLimitBytes {
		return nil, frames, upstream.ImageOverflow("convert")
	}
	return body, frames, nil
}

// consumeImages checks animated receipts once before transferring borrowed
// items. Only an HTTP client needs a rewritten JSON representation.
func (o ImageResponseOptions) consumeImages(doc *images.Document, usage *wire.ForwardUsage) error {
	if o.ExpectedGIF || doc.HasGIF {
		_, frames, err := validateGIFImagesResponse(doc, o)
		usage.ImageFrameCount = frames
		if err != nil {
			return err
		}
	}
	return o.Consume(doc)
}
