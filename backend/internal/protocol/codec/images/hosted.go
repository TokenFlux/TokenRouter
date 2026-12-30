package images

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// hosted.go projects IR media to the Images wire format used by hosted
// tools. The public receipt is independent of normalized accounting usage.

type hostedMetadata struct {
	Background string         `json:"background,omitzero"`
	Format     string         `json:"output_format,omitzero"`
	Model      string         `json:"model,omitzero"`
	Size       string         `json:"size,omitzero"`
	Quality    string         `json:"quality,omitzero"`
	Usage      jsontext.Value `json:"usage,omitzero"`
}

type hostedDocument struct {
	hostedMetadata
	Created int64       `json:"created"`
	Data    []imageFile `json:"data"`
}

type hostedEvent struct {
	hostedMetadata
	Type    string             `json:"type"`
	Created int64              `json:"created_at"`
	Index   *int64             `json:"partial_image_index,omitzero"`
	B64     protocol.ImageData `json:"b64_json"`
	URL     string             `json:"url,omitzero"`
}

func metadata(out *ir.ImageOutput, m *ir.Media) hostedMetadata {
	return hostedMetadata{Background: out.Background, Format: out.Format, Model: out.Model, Size: m.Size, Quality: m.Quality, Usage: out.ToolUsage}
}

// EncodeHostedResponse puts display metadata on the JSON envelope and
// exposes exactly one representation per image.
func EncodeHostedResponse(out *ir.ImageOutput, format string, rt ir.Runtime) ([]byte, error) {
	if len(out.Parts) == 0 {
		return nil, errors.New("no image results")
	}
	doc := hostedDocument{Created: out.CreatedAt}
	if doc.Created <= 0 {
		doc.Created = rt.NowUnix()
	}
	url := strings.EqualFold(strings.TrimSpace(format), "url")
	for i, p := range out.Parts {
		if p.Media == nil || p.Media.Stage != "" {
			return nil, errors.New("invalid hosted image")
		}
		m := *p.Media
		gif := strings.HasPrefix(m.Data, "R0lGOD")
		if gif {
			m.MIME = "image/gif"
		}
		if i == 0 {
			doc.hostedMetadata = metadata(out, &m)
			if gif {
				doc.Format = "gif"
			}
		}
		f := projectFile(&m, url, false)
		doc.Data = append(doc.Data, imageFile{B64: f.B64, URL: f.URL, Revised: f.Revised})
	}
	return json.Marshal(doc, json.Deterministic(true))
}

// EncodeHostedEvent emits one preview or completion. Each completion
// carries the entire tool receipt and the last one ends the stream.
func EncodeHostedEvent(out *ir.ImageOutput, index int, prefix, format string, rt ir.Runtime) (sse.Frame, []ir.Loss, error) {
	if index < 0 || index >= len(out.Parts) || out.Parts[index].Media == nil {
		return sse.Frame{}, nil, errors.New("missing hosted image")
	}
	m := out.Parts[index].Media
	f := projectFile(m, strings.EqualFold(format, "url"), true)
	e := hostedEvent{hostedMetadata: metadata(out, m), Type: prefix + ".completed", Created: out.CreatedAt, B64: f.B64, URL: f.URL}
	if e.Created <= 0 {
		e.Created = rt.NowUnix()
	}
	var losses []ir.Loss
	switch m.Stage {
	case ir.ImagePreview:
		e.Type = prefix + ".partial_image"
		e.Index = &out.PreviewIndex
		e.Usage = nil
	case "":
		if m.RevisedPrompt != "" {
			losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: fmt.Sprintf("parts[%d].media.revised_prompt", index)})
		}
	default:
		return sse.Frame{}, nil, errors.New("invalid image stage")
	}
	data, err := json.Marshal(e, json.Deterministic(true))
	return sse.Frame{Event: e.Type, Data: data, Semantic: true, Terminal: m.Stage == "" && index == len(out.Parts)-1}, losses, err
}
