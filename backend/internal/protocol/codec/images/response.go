package images

import (
	"encoding/json/jsontext"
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
	Created int64          `json:"created"`
	Data    []imageFile    `json:"data"`
	Usage   *imageUsage    `json:"usage,omitzero"`
	Error   jsontext.Value `json:"error,omitzero"`
}

// imageUsage keeps inclusive totals separate from their modality breakdown.
type imageUsage struct {
	Input   int64         `json:"input_tokens"`
	Output  int64         `json:"output_tokens"`
	Total   int64         `json:"total_tokens"`
	Inputs  tokenDetails  `json:"input_tokens_details"`
	Outputs *tokenDetails `json:"output_tokens_details,omitzero"`
}

// tokenDetails contains subsets of one inclusive token count. A missing image
// detail on a sparse input update leaves the preceding observation intact.
type tokenDetails struct {
	Image         *int64        `json:"image_tokens,omitzero"`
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
			Image: new(u.ImageInput), Text: max(input-u.ImageInput, 0),
			Cached: u.CacheRead, CacheWrite: u.EffectiveCacheWrite(),
		},
		Outputs: &tokenDetails{Image: new(u.ImageOutput), Text: max(u.Output-u.ImageOutput, 0)},
	}
	if u.ImageCacheRead > 0 {
		raw.Inputs.CachedDetails = &cachedTokens{Image: u.ImageCacheRead}
	}
	return raw
}

// usage merges a cumulative snapshot before subtracting cache buckets. Missing
// usage stays nil, while an explicitly reported zero snapshot is observable.
func (u *imageUsage) usage(prev *ir.Usage) (*ir.Usage, error) {
	if u == nil {
		return nil, nil
	}
	if u.Input < 0 || u.Output < 0 || u.Inputs.Cached < 0 || u.Inputs.CacheWrite < 0 {
		return nil, errors.New("negative image usage")
	}
	var result ir.Usage
	input := u.Input
	if prev != nil {
		result = *prev
		if input == 0 {
			input = prev.InclusiveInputTokens()
		}
	}
	if u.Inputs.Cached > 0 {
		result.CacheRead = u.Inputs.Cached
	}
	if u.Inputs.CacheWrite > 0 {
		result.CacheWrite = u.Inputs.CacheWrite
	}
	result.Input = max(input-result.CacheRead-result.CacheWrite, 0)
	if u.Inputs.Image != nil {
		result.ImageInput = *u.Inputs.Image
	}
	if u.Inputs.CachedDetails != nil {
		result.ImageCacheRead = u.Inputs.CachedDetails.Image
	}
	result.ImageCacheRead = min(result.ImageCacheRead, result.CacheRead)
	// A native Images receipt without output details attributes all reported
	// output to image generation. A details object, including zero, overrides it.
	if u.Output > 0 {
		result.Output = u.Output
		result.ImageOutput = u.Output
	}
	if u.Outputs != nil {
		result.ImageOutput = 0
		if u.Outputs.Image != nil {
			result.ImageOutput = *u.Outputs.Image
		}
	}
	if result.ImageInput < 0 || result.ImageCacheRead < 0 || result.ImageOutput < 0 {
		return nil, errors.New("negative image modality usage")
	}
	return &result, nil
}

// part preserves remote URLs for the transport's isolated downloader.
func (f imageFile) part() (ir.Part, error) {
	format := strings.ToLower(f.Format)
	if format == "" {
		format = "png"
	}
	m := ir.ImageReference(f.URL)
	if f.B64.Encoded != "" {
		m = &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBase64, MIME: "image/" + format, Data: f.B64.Encoded}
	}
	if m.Data == "" {
		return ir.Part{}, errors.New("empty image result")
	}
	m.RevisedPrompt, m.Size, m.Quality = f.Revised, f.Size, f.Quality
	return ir.Part{Kind: ir.PartMedia, Media: m}, nil
}

// DecodeResponse parses a complete Images JSON reply.
func (Codec) DecodeResponse(body []byte) (*ir.Response, error) {
	var raw imageResponse
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	if len(raw.Data) == 0 || len(raw.Error) != 0 && string(raw.Error) != "null" {
		return nil, errors.New("images response has no usable result")
	}
	usage, err := raw.Usage.usage(nil)
	if err != nil {
		return nil, err
	}
	r := &ir.Response{CreatedAt: raw.Created, Usage: usage, Finish: ir.Finish{Reason: ir.FinishStop}}
	for _, f := range raw.Data {
		p, err := f.part()
		if err != nil {
			return nil, err
		}
		r.Parts = append(r.Parts, p)
	}
	return r, ir.ValidateResponse(r)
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
			f.B64 = protocol.ImageData{}
		}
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
