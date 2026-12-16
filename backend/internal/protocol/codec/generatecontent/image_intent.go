package generatecontent

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// image_intent.go inspects only routing metadata before provider selection.
// Text, inline bytes, signatures, tools and schemas stay in the original body.
// The same modality decision and IR reference selection drive full conversion.

type imageConfigHint struct {
	Modalities []string `json:"responseModalities,case:ignore"`
	Image      *struct {
		Size string `json:"imageSize,case:ignore"`
	} `json:"imageConfig,case:ignore"`
	Count int64 `json:"candidateCount,case:ignore"`
}

type imagePartHint struct {
	Thought bool      `json:"thought"`
	Tool    *struct{} `json:"functionResponse,case:ignore"`
	Inline  *struct {
		MIME string `json:"mimeType,case:ignore"`
	} `json:"inlineData,case:ignore"`
	File *struct {
		MIME string `json:"mimeType,case:ignore"`
		URI  string `json:"fileUri,case:ignore"`
	} `json:"fileData,case:ignore"`
}

// imageOutput gives a declared modality list priority over all other hints.
// Only omitted modalities and omitted imageConfig allow model-based inference.
func imageOutput(modalities []string, config bool) (explicit, infer bool) {
	if modalities != nil {
		return slices.ContainsFunc(modalities, func(v string) bool { return strings.EqualFold(v, "IMAGE") }), false
	}
	return config, !config
}

// InspectImageIntent reads payload-free routing facts for a GenerateContent
// action. Plain text without image controls requires no JSON materialization.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func InspectImageIntent(body []byte) (protocol.ImageIntent, error) {
	var hints struct {
		Config   imageConfigHint `json:"generationConfig,case:ignore"`
		Contents []struct {
			Role  string          `json:"role"`
			Parts []imagePartHint `json:"parts"`
		} `json:"contents"`
	}
	if bytes.Contains(body, []byte("Modalities")) || bytes.Contains(body, []byte("modalities")) ||
		bytes.Contains(body, []byte("imageConfig")) || bytes.Contains(body, []byte("image_config")) ||
		bytes.Contains(body, []byte("candidateCount")) || bytes.Contains(body, []byte("candidate_count")) ||
		bytes.Contains(body, []byte("inlineData")) || bytes.Contains(body, []byte("inline_data")) ||
		bytes.Contains(body, []byte("fileData")) || bytes.Contains(body, []byte("file_data")) || bytes.Contains(body, []byte("\\u")) {
		if err := json.Unmarshal(body, &hints); err != nil {
			return protocol.ImageIntent{}, err
		}
	}
	cfg := hints.Config
	explicit, infer := imageOutput(cfg.Modalities, cfg.Image != nil)
	if !explicit && !infer {
		return protocol.ImageIntent{}, nil
	}
	var req ir.Request
	for _, turn := range hints.Contents {
		model := strings.TrimSpace(turn.Role) == geminiRoleModel
		var msg *ir.Message
		for _, p := range turn.Parts {
			if p.Tool != nil {
				msg = nil
				continue
			}
			if msg == nil {
				role := ir.RoleUser
				if model {
					role = ir.RoleAssistant
				}
				req.Messages = append(req.Messages, ir.Message{Role: role})
				msg = &req.Messages[len(req.Messages)-1]
			}
			if p.Thought {
				continue
			}
			var m ir.Media
			switch {
			case p.Inline != nil:
				m.Type = classifyMimeModality(p.Inline.MIME, "")
				m.Source = ir.MediaSourceBase64
			case p.File != nil:
				m = fileMedia(p.File.MIME, p.File.URI)
			default:
				continue
			}
			msg.Parts = append(msg.Parts, ir.Part{Kind: ir.PartMedia, Media: &m})
		}
	}
	in := req.ImageIntent()
	in.Count = max(1, int(cfg.Count))
	in.Explicit, in.Infer = explicit, infer
	return in, nil
}

// DecodeImageRequest is only called for a selected image route. Omitted
// output controls then inherit the resolved image-only model's modality.
func DecodeImageRequest(body []byte) (*ir.Request, error) {
	req, err := decodeRequest(body, true)
	if err == nil && req.Image == nil {
		return nil, errors.New("image output is not requested")
	}
	return req, err
}

// ImageInputSize extracts only the request size for native and converted
// Gemini billing, including the snake_case spelling. Payloads remain borrowed.
func ImageInputSize(body []byte) string {
	if !bytes.Contains(body, []byte("imageSize")) && !bytes.Contains(body, []byte("image_size")) && !bytes.Contains(body, []byte("\\u")) {
		return ""
	}
	var hint struct {
		Config imageConfigHint `json:"generationConfig,case:ignore"`
	}
	if json.Unmarshal(body, &hint) != nil || hint.Config.Image == nil {
		return ""
	}
	return strings.TrimSpace(hint.Config.Image.Size)
}
