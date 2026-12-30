package images

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// response.go maps validated output images and disjoint counters into JSON.
// The same file projection is used for completed SSE events.

// imageFile carries a single deliverable result.
type imageFile struct {
	B64     protocol.ImageData `json:"b64_json,omitzero"`
	URL     string             `json:"url,omitzero"`
	Revised string             `json:"revised_prompt,omitzero"`
	Size    string             `json:"size,omitzero"`
	Quality string             `json:"quality,omitzero"`
	Format  string             `json:"output_format,omitzero"`
}

// imageResponse is the buffered client document.
type imageResponse struct {
	Created int64       `json:"created"`
	Data    []imageFile `json:"data"`
	Usage   *imageUsage `json:"usage,omitzero"`
}

// imageUsage keeps inclusive totals separate from their modality breakdown.
type imageUsage struct {
	Input   int64        `json:"input_tokens"`
	Output  int64        `json:"output_tokens"`
	Total   int64        `json:"total_tokens"`
	Inputs  tokenDetails `json:"input_tokens_details"`
	Outputs tokenDetails `json:"output_tokens_details"`
}

// tokenDetails exposes the image and text subsets of one inclusive total.
type tokenDetails struct {
	Image         int64         `json:"image_tokens"`
	Text          int64         `json:"text_tokens"`
	Cached        int64         `json:"cached_tokens,omitzero"`
	CacheWrite    int64         `json:"cache_write_tokens,omitzero"`
	CachedDetails *cachedTokens `json:"cached_tokens_details,omitzero"`
}

// cachedTokens holds explicitly attributed cache hits only.
type cachedTokens struct {
	Image int64 `json:"image_tokens"`
}

// usageForOutput includes cached tokens exactly once.
func usageForOutput(u *ir.Usage) *imageUsage {
	if u == nil {
		return nil
	}
	input := u.InclusiveInputTokens()
	raw := &imageUsage{
		Input: input, Output: u.Output, Total: u.TotalTokens(),
		Inputs: tokenDetails{
			Image: u.ImageInput, Text: max(input-u.ImageInput, 0),
			Cached: u.CacheRead, CacheWrite: u.EffectiveCacheWrite(),
		},
		Outputs: tokenDetails{Image: u.ImageOutput, Text: max(u.Output-u.ImageOutput, 0)},
	}
	if u.ImageCacheRead > 0 {
		raw.Inputs.CachedDetails = &cachedTokens{Image: u.ImageCacheRead}
	}
	return raw
}

// projectImages exposes final images only. Do not emit reasoning or previews.
func projectImages(resp *ir.Response, view ir.ClientView) (imageResponse, []ir.Loss, error) {
	var raw imageResponse
	if resp == nil {
		return raw, nil, errors.New("missing image response")
	}
	raw.Created = resp.CreatedAt
	if raw.Created == 0 {
		raw.Created = view.Runtime.NowUnix()
	}
	raw.Usage = usageForOutput(resp.Usage)
	url := view.Request != nil && view.Request.Image != nil && view.Request.Image.ResponseFormat == "url"
	var losses []ir.Loss
	for i, p := range resp.Parts {
		m := p.Media
		if m == nil || m.Type != ir.MediaImage || m.Stage != "" {
			losses = append(losses, ir.Loss{Kind: ir.LossMediaUnsupported, Path: fmt.Sprintf("parts[%d]", i)})
			continue
		}
		f := projectFile(m, url, false)
		if f.B64.IsZero() && f.URL == "" {
			return raw, losses, errors.New("empty image result")
		}
		raw.Data = append(raw.Data, f)
	}
	if len(raw.Data) == 0 {
		return raw, losses, errors.New("no final image returned")
	}
	return raw, losses, nil
}

// EncodeResponse writes a buffered Images JSON reply from the IR.
func (Codec) EncodeResponse(resp *ir.Response, view ir.ClientView) ([]byte, []ir.Loss, error) {
	raw, losses, err := projectImages(resp, view)
	if err != nil {
		return nil, losses, err
	}
	data, err := json.Marshal(raw, json.Deterministic(true))
	return data, losses, err
}

// projectFile preserves the original encoded form when present. Hosted
// URL previews and completions also carry the Base64 field.
func projectFile(m *ir.Media, url, keepBase64 bool) imageFile {
	f := imageFile{Size: m.Size, Quality: m.Quality, Revised: m.RevisedPrompt, Format: strings.TrimPrefix(m.MIME, "image/")}
	switch m.Source {
	case ir.MediaSourceBytes:
		f.B64.Bytes = m.Bytes
	case ir.MediaSourceBase64:
		f.B64.Encoded = m.Data
	case ir.MediaSourceURL:
		f.URL = m.Data
	}
	if url && !f.B64.IsZero() {
		f.URL = f.B64.DataURL(m.MIME)
		if !keepBase64 {
			f.B64 = protocol.ImageData{}
		}
	}
	return f
}
