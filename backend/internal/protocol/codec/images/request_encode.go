package images

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
)

// request_encode.go serializes an image operation directly into its selected
// wire shape. Geometry and model choices arrive resolved. Multipart file bytes
// remain borrowed until written and never pass through an intermediate JSON body.

// EncodeRequest returns the complete request, including the matching multipart
// boundary when applicable. The caller owns endpoint and authentication policy.
func EncodeRequest(req *ir.Request, dialect ir.Dialect) ([]byte, string, []ir.Loss, error) {
	if req == nil || req.Image == nil {
		return nil, "", nil, errors.New("image options are required")
	}
	prompt, refs := req.ImageInputs()
	if prompt == "" {
		return nil, "", nil, errors.New("prompt is required")
	}
	o, d := req.Image, dialect.Image
	edit := o.Operation == "edit" || o.Operation == "inpaint"
	if edit && len(refs) == 0 {
		return nil, "", nil, errors.New("image input is required")
	}
	if d.Grok && (o.Mask != nil || o.Operation == "inpaint" || len(refs) > 3) {
		return nil, "", nil, errors.New("image editing on Grok accepts up to three references without a mask")
	}
	var losses []ir.Loss
	fields := map[string]any{"model": strings.TrimSpace(req.Model)}
	if !req.Extra.IsZero() {
		// Only JSON generations can round-trip arbitrary unmodeled JSON fields.
		// Multipart edits use the original bytes on a native gateway route.
		if req.Extra.Origin == protocol.ProtocolImagesGenerations && !edit && !d.Grok && !d.OAuth {
			for key, value := range req.Extra.Members {
				fields[key] = value
			}
		} else {
			losses = append(losses, ir.Loss{Kind: ir.LossExtraDropped})
		}
	}
	// Both the image tool and the native endpoint use these scalar settings.
	// Preserve explicit zeros and report options that the selected dialect drops.
	set := func(name string, value any, allowed bool) {
		switch v := value.(type) {
		case string:
			value = strings.TrimSpace(v)
			if value == "" {
				return
			}
		case *int:
			if v == nil {
				return
			}
			value = *v
		}
		if !allowed {
			losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "image." + name})
			return
		}
		fields[name] = value
	}
	if !d.OAuth || o.N > 1 && d.PassN {
		fields["n"] = max(1, o.N)
	} else if o.N > 1 {
		set("n", o.N, false)
	}
	set("quality", o.Quality, true)
	set("thinking_level", o.ThinkingLevel, false)
	set("style", o.Style, !d.Grok)
	set("moderation", o.Moderation, !d.Grok)
	set("input_fidelity", o.InputFidelity, edit && !d.OAuth && !d.Grok)
	set("partial_images", o.PartialImages, !d.Grok && (req.Stream || d.OAuth))
	modern := !d.DallE && !d.Grok
	set("background", o.Background, modern)
	set("complexity", o.Complexity, modern)
	set("output_format", o.OutputFormat, modern)
	set("output_compression", o.OutputCompression, modern && (o.OutputFormat == "webp" || o.OutputFormat == "jpeg" || d.OAuth))
	set("frame_count", o.FrameCount, modern)
	set("frame_duration_ms", o.FrameDurationMS, modern)
	if d.Grok {
		set("resolution", strings.ToLower(o.Size), true)
		set("aspect_ratio", o.AspectRatio, true)
	} else {
		set("size", o.Size, true)
	}
	if d.OAuth {
		body, err := encodeImageTool(fields, d.MainModel, prompt, refs, o.Mask, edit)
		return body, "application/json", losses, err
	}
	fields["prompt"] = prompt
	if d.DallE || d.Grok {
		fields["response_format"] = "b64_json"
	} else if o.ResponseFormat != "" {
		fields["response_format"] = o.ResponseFormat
	}
	if req.Stream && !d.Grok {
		fields["stream"] = true
	}
	if d.Grok {
		images := make([]map[string]string, 0, len(refs))
		for _, ref := range refs {
			url, err := imageReferenceURL(ref)
			if err != nil {
				return nil, "", losses, err
			}
			images = append(images, map[string]string{"type": "image_url", "url": url})
		}
		if len(images) == 1 {
			fields["image"] = images[0]
		} else if len(images) > 1 {
			fields["images"] = images
		}
	} else if edit {
		body, contentType, err := encodeMultipart(fields, refs, o.Mask)
		return body, contentType, losses, err
	} else if len(refs) > 0 || o.Mask != nil {
		return nil, "", losses, errors.New("image references require an editing endpoint")
	}
	body, err := json.Marshal(fields, json.Deterministic(true))
	return body, "application/json", losses, err
}

// encodeImageTool keeps the text driver's identity independent of the image
// model and owns all Responses controls, including the forced streaming mode.
func encodeImageTool(tool map[string]any, mainModel, prompt string, refs []ir.Media, mask *ir.Media, edit bool) ([]byte, error) {
	if strings.TrimSpace(mainModel) == "" {
		return nil, errors.New("image Responses main model is required")
	}
	tool["type"] = "image_generation"
	tool["action"] = "generate"
	if edit {
		tool["action"] = "edit"
	}
	content := []map[string]string{{"type": "input_text", "text": prompt}}
	for _, ref := range refs {
		url, err := imageReferenceURL(ref)
		if err != nil {
			return nil, err
		}
		content = append(content, map[string]string{"type": "input_image", "image_url": url})
	}
	if mask != nil {
		url, err := imageReferenceURL(*mask)
		if err != nil {
			return nil, err
		}
		tool["input_image_mask"] = map[string]string{"image_url": url}
	}
	return json.Marshal(map[string]any{
		"model":               strings.TrimSpace(mainModel),
		"instructions":        openai.ImagesVerbatimPromptInstructions,
		"input":               []map[string]any{{"type": "message", "role": "user", "content": content}},
		"tools":               []map[string]any{tool},
		"tool_choice":         map[string]string{"type": "image_generation"},
		"stream":              true,
		"store":               false,
		"parallel_tool_calls": true,
		"reasoning":           map[string]string{"effort": "medium", "summary": "auto"},
		"include":             []string{"reasoning.encrypted_content"},
	}, json.Deterministic(true))
}

// imageReferenceURL preserves URL references without fetching them and encodes
// binary uploads only when the selected wire representation requires it.
func imageReferenceURL(m ir.Media) (string, error) {
	mime := strings.TrimSpace(m.MIME)
	if mime == "" {
		mime = "image/png"
	}
	switch m.Source {
	case ir.MediaSourceURL:
		if url := strings.TrimSpace(m.Data); url != "" {
			return url, nil
		}
	case ir.MediaSourceBase64:
		if m.Data != "" {
			return "data:" + mime + ";base64," + m.Data, nil
		}
	case ir.MediaSourceBytes:
		if len(m.Bytes) > 0 {
			return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(m.Bytes), nil
		}
	}
	return "", errors.New("image reference is empty or unsupported")
}

// encodeMultipart uses a content-derived boundary and fixed field order so
// retrying a prepared edit reproduces its bytes, including every file part.
func encodeMultipart(fields map[string]any, refs []ir.Media, mask *ir.Media) ([]byte, string, error) {
	keys := slices.Sorted(maps.Keys(fields))
	hash := sha256.New()
	for _, key := range keys {
		_, _ = fmt.Fprintf(hash, "%s=%v\x00", key, fields[key])
	}
	files := refs
	if mask != nil {
		files = append(slices.Clip(refs), *mask)
	}
	for _, m := range files {
		_, _ = hash.Write(m.Bytes)
		_, _ = io.WriteString(hash, m.Data)
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.SetBoundary(fmt.Sprintf("tr-%x", hash.Sum(nil))); err != nil {
		return nil, "", err
	}
	for i, m := range files {
		field, name := "image", fmt.Sprintf("source_%d", i)
		if i == len(refs) {
			field, name = "mask", "mask"
		}
		ext := ".png"
		switch strings.ToLower(m.MIME) {
		case "image/jpeg", "image/jpg":
			ext = ".jpg"
		case "image/webp":
			ext = ".webp"
		case "image/gif":
			ext = ".gif"
		}
		part, err := w.CreateFormFile(field, name+ext)
		if err != nil {
			return nil, "", err
		}
		switch m.Source {
		case ir.MediaSourceBytes:
			if len(m.Bytes) == 0 {
				return nil, "", errors.New("empty image upload")
			}
			_, err = part.Write(m.Bytes)
		case ir.MediaSourceBase64, ir.MediaSourceURL:
			data := m.Data
			if m.Source == ir.MediaSourceURL {
				header, payload, ok := strings.Cut(data, ",")
				if !ok || !strings.HasPrefix(strings.ToLower(header), "data:image/") || !strings.HasSuffix(strings.ToLower(header), ";base64") {
					return nil, "", errors.New("multipart image edits require inline images")
				}
				data = payload
			}
			if data == "" {
				return nil, "", errors.New("empty image upload")
			}
			_, err = io.Copy(part, base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
		default:
			return nil, "", errors.New("unsupported image upload")
		}
		if err != nil {
			return nil, "", err
		}
	}
	for _, key := range keys {
		if err := w.WriteField(key, fmt.Sprint(fields[key])); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), w.FormDataContentType(), nil
}
