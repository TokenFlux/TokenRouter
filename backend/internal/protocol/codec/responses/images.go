package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// images.go decodes Responses image-tool events without invoking the text
// stream decoder. The transport retains ownership of byte and file limits.

// imageResult skips structured results of unrelated tools without making
// a second copy of each large image string.
type imageResult string

type imageSeconds int64

type imageItem struct {
	ID         string      `json:"id"`
	Type       string      `json:"type"`
	Model      string      `json:"model"`
	Format     string      `json:"output_format"`
	Background string      `json:"background"`
	Size       string      `json:"size"`
	Quality    string      `json:"quality"`
	Revised    string      `json:"revised_prompt"`
	Result     imageResult `json:"result"`
}

type imageEvent struct {
	Type       string    `json:"type"`
	Index      int64     `json:"partial_image_index"`
	Preview    string    `json:"partial_image_b64"`
	Format     string    `json:"output_format"`
	Background string    `json:"background"`
	Item       imageItem `json:"item"`
	Response   struct {
		Created imageSeconds `json:"created_at"`
		Tools   []imageItem  `json:"tools"`
		Output  []imageItem  `json:"output"`
		Usage   struct {
			Images jsontext.Value `json:"image_gen"`
		} `json:"tool_usage"`
	} `json:"response"`
}

// ImageEvent holds the changes from one frame. A terminal snapshot may
// repeat completed items, omit them, or supply the first image.
type ImageEvent struct {
	Terminal                                 bool
	CreatedAt                                int64
	Model, Background, Format, Size, Quality string
	PreviewIndex                             int64
	Parts                                    []ir.Part
	ToolUsage                                jsontext.Value
}

// UnmarshalJSONFrom accepts only JSON strings as inline image data.
func (r *imageResult) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() != '"' {
		return dec.SkipValue()
	}
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}
	*r = imageResult(strings.TrimSpace(token.String()))
	return nil
}

// UnmarshalJSONFrom projects a Responses number to whole Images seconds.
// Truncate ordinary decimals before parsing so a near-second fraction does
// not round up through float64. Exponent notation requires a scaled value.
func (s *imageSeconds) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	raw, err := dec.ReadValue()
	if err != nil {
		return err
	}
	if raw.Kind() == 'n' {
		*s = 0
		return nil
	}
	if raw.Kind() != '0' {
		return strconv.ErrSyntax
	}
	if bytes.ContainsAny(raw, "eE") {
		value, err := strconv.ParseFloat(string(raw), 64)
		if err != nil {
			return err
		}
		if value >= 1<<63 || value < -(1<<63) {
			return strconv.ErrRange
		}
		*s = imageSeconds(value)
		return nil
	}
	whole, _, _ := bytes.Cut(raw, []byte("."))
	value, err := strconv.ParseInt(string(whole), 10, 64)
	if err != nil {
		return err
	}
	*s = imageSeconds(value)
	return nil
}

// DecodeImageEvent reads a single complete data payload. Non-image tool
// results may have arbitrary shapes and do not count as completed images.
func DecodeImageEvent(data []byte) (ImageEvent, error) {
	var raw imageEvent
	if err := json.Unmarshal(data, &raw); err != nil {
		return ImageEvent{}, err
	}
	var e ImageEvent
	switch raw.Type {
	case "response.image_generation_call.partial_image":
		if data := strings.TrimSpace(raw.Preview); data != "" {
			e.PreviewIndex = raw.Index
			e.Format = strings.TrimSpace(raw.Format)
			e.Background = strings.TrimSpace(raw.Background)
			e.Parts = []ir.Part{{Kind: ir.PartMedia, Media: &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBase64, Data: data, Stage: ir.ImagePreview}}}
		}
	case "response.output_item.done":
		e.add(raw.Item)
	case "response.created", "response.in_progress", "response.completed":
		e.CreatedAt = int64(raw.Response.Created)
		if len(raw.Response.Tools) > 0 {
			tool := raw.Response.Tools[0]
			e.Model = strings.TrimSpace(tool.Model)
			e.Format = strings.TrimSpace(tool.Format)
			e.Background = strings.TrimSpace(tool.Background)
			e.Size = strings.TrimSpace(tool.Size)
			e.Quality = strings.TrimSpace(tool.Quality)
		}
		if raw.Type == "response.completed" {
			e.Terminal = true
			if raw.Response.Usage.Images.Kind() == '{' {
				e.ToolUsage = raw.Response.Usage.Images
			}
			for _, item := range raw.Response.Output {
				e.add(item)
			}
		}
	}
	return e, nil
}

func (e *ImageEvent) add(item imageItem) {
	if item.Type != "image_generation_call" || item.Result == "" {
		return
	}
	format := strings.TrimSpace(item.Format)
	if len(e.Parts) == 0 {
		if format != "" {
			e.Format = format
		}
		if v := strings.TrimSpace(item.Background); v != "" {
			e.Background = v
		}
	}
	m := &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBase64, Data: string(item.Result), Size: strings.TrimSpace(item.Size), Quality: strings.TrimSpace(item.Quality), RevisedPrompt: strings.TrimSpace(item.Revised)}
	if format != "" {
		m.MIME = ir.ImageMIME(format)
	}
	e.Parts = append(e.Parts, ir.Part{Kind: ir.PartMedia, ID: strings.TrimSpace(item.ID), Media: m})
}
