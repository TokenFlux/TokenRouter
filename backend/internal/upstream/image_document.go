package upstream

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"strconv"
)

// image_document.go indexes image fields as borrowed byte spans so the
// common Base64 path never materializes a second document-sized string.
// All spans live only through synchronous delivery of the backing body.

// ImageDocument holds a validated Images envelope for one model response.
type ImageDocument struct {
	HasAdditionalOutput bool        // Responses-shaped fields also contribute to native usage
	Body                []byte      // borrowed native JSON, absent for collected events
	Items               []ImageItem // validated data array
	Sizes               []string    // explicit sizes for accounting
	HasGIF              bool        // GIF bytes or format metadata require frame validation
	Model               string      // observed image model
	ServiceTier         string      // reported processing tier
	CreatedAt           int64       // image creation time, if present
}

// ImageItem references one image in its original encoding.
type ImageItem struct {
	Encoded       []byte        // unescaped Base64 field
	URL           []byte        // URL or data URI
	Raw           []byte        // original JSON object
	Size          string        // reported or validated dimensions
	Quality       string        // reported quality
	RevisedPrompt string        // reported prompt revision
	GIF           bool          // explicit animation format
	FrameCount    int           // validated animation frames
	Decoded       *DecodedImage // GIF bytes already decoded for container validation
}

// ImageJSONFields selects the first occurrence of each requested member.
// The decoder aliases the bytes.Buffer and validates skipped nested values.
func ImageJSONFields(body []byte, keys ...string) (map[string][]byte, error) {
	fields := make(map[string][]byte, len(keys))
	err := walkImageJSON(body, '{', func(key string, raw []byte) error {
		for _, wanted := range keys {
			if key == wanted && fields[key] == nil {
				fields[key] = raw
				break
			}
		}
		return nil
	})
	return fields, err
}

// ImageJSONArray returns immutable element spans for a validated array.
func ImageJSONArray(body []byte) ([][]byte, error) {
	var out [][]byte
	err := walkImageJSON(body, '[', func(_ string, raw []byte) error {
		out = append(out, raw)
		return nil
	})
	return out, err
}

// walkImageJSON rejects truncated values and trailing documents before delivery.
func walkImageJSON(body []byte, kind jsontext.Kind, visit func(string, []byte) error) error {
	dec := jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	invalid := InvalidImageResponse("Upstream image response contains invalid JSON")
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != kind {
		return invalid
	}
	for dec.PeekKind() != '}' && dec.PeekKind() != ']' {
		var key string
		if kind == '{' {
			k, err := dec.ReadToken()
			if err != nil || k.Kind() != '"' {
				return invalid
			}
			key = k.String()
		}
		start := dec.InputOffset()
		if err := dec.SkipValue(); err != nil {
			return invalid
		}
		span := bytes.TrimLeft(body[start:dec.InputOffset()], " \r\t\n,:")
		if err := visit(key, span); err != nil {
			return err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return invalid
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return invalid
	}
	return nil
}

// ImageJSONString returns unescaped JSON text, borrowing unescaped spans.
func ImageJSONString(raw []byte) []byte {
	if len(raw) < 2 || raw[0] != '"' {
		return nil
	}
	v := raw[1 : len(raw)-1]
	if !bytes.Contains(v, []byte{'\\'}) {
		return bytes.TrimSpace(v)
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return bytes.TrimSpace([]byte(s))
}

// InspectImages validates a native document before reporting any completion.
// Error envelopes are returned separately for provider-specific classification.
func (r *ImageResponse) InspectImages(body []byte) (*ImageDocument, []byte, error) {
	if int64(len(body)) > r.ResponseLimitBytes {
		return nil, nil, ImageOverflow("convert")
	}
	root, err := ImageJSONFields(body, "data", "usage", "error", "output_format", "output", "response", "model", "created", "service_tier", "quality", "size")
	if err != nil {
		return nil, nil, err
	}
	if raw := root["error"]; raw != nil && !bytes.Equal(raw, []byte("null")) {
		return nil, raw, nil
	}
	if raw := root["usage"]; len(raw) > 0 && raw[0] != '{' && !bytes.Equal(raw, []byte("null")) {
		return nil, nil, InvalidImageResponse("Upstream image usage must be a JSON object")
	}
	created, _ := strconv.ParseInt(string(root["created"]), 10, 64)
	doc := &ImageDocument{
		Body: body, HasAdditionalOutput: root["output"] != nil || root["response"] != nil,
		Model: string(ImageJSONString(root["model"])), CreatedAt: created,
		ServiceTier: string(ImageJSONString(root["service_tier"])),
		HasGIF:      bytes.EqualFold(ImageJSONString(root["output_format"]), []byte("gif")),
	}
	defaultSize := string(ImageJSONString(root["size"]))
	defaultQuality := string(ImageJSONString(root["quality"]))
	err = walkImageJSON(root["data"], '[', func(_ string, item []byte) error {
		fields, err := ImageJSONFields(item, "b64_json", "url", "size", "output_format", "quality", "revised_prompt")
		if err != nil {
			return err
		}
		for _, key := range []string{"b64_json", "url"} {
			if raw := fields[key]; len(raw) > 0 && raw[0] != '"' && !bytes.Equal(raw, []byte("null")) {
				return InvalidImageResponse("Upstream image data entries require a string url or b64_json")
			}
		}
		entry := ImageItemFromFields(fields)
		encoded, url := entry.Encoded, entry.URL
		if len(encoded) == 0 && len(url) == 0 {
			return InvalidImageResponse("Upstream image data entries require a string url or b64_json")
		}
		if entry.Size != "" {
			doc.Sizes = append(doc.Sizes, entry.Size)
		}
		entry.Raw = item
		entry.Size = cmp.Or(entry.Size, defaultSize)
		entry.Quality = cmp.Or(entry.Quality, defaultQuality)
		doc.Items = append(doc.Items, entry)
		if len(encoded) == 0 && bytes.HasPrefix(url, []byte("data:image/")) {
			if header, payload, ok := bytes.Cut(url, []byte(",")); ok && bytes.HasSuffix(header, []byte(";base64")) {
				encoded = payload
			}
		}
		if _, err := r.CheckEncoded(encoded); err != nil {
			return err
		}
		doc.HasGIF = doc.HasGIF || entry.GIF || bytes.HasPrefix(encoded, []byte("R0lGOD"))
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(doc.Items) == 0 {
		return nil, nil, InvalidImageResponse("Upstream image JSON response must contain a nonempty data array")
	}
	return doc, nil, nil
}

// ImageItemFromFields projects a native response item or a completed Images
// event, borrowing the Base64 payload from its validated backing document.
func ImageItemFromFields(fields map[string][]byte) ImageItem {
	return ImageItem{
		Encoded:       ImageJSONString(fields["b64_json"]),
		URL:           ImageJSONString(fields["url"]),
		Size:          string(ImageJSONString(fields["size"])),
		Quality:       string(ImageJSONString(fields["quality"])),
		RevisedPrompt: string(ImageJSONString(fields["revised_prompt"])),
		GIF:           bytes.EqualFold(ImageJSONString(fields["output_format"]), []byte("gif")),
	}
}
