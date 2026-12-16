package images

import (
	"bytes"
	"cmp"
	"errors"
	"strconv"

	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// document.go decodes native Images JSON and completed-event fields once.
// Body, Raw and unescaped data fields are borrowed until delivery completes.
// Transport code owns limits, file validation and protected URL retrieval.

var (
	// ErrEmptyOutput identifies a valid empty result, distinct from invalid
	// documents, error envelopes and failures after a completed image.
	ErrEmptyOutput = errors.New("upstream image JSON response must contain a nonempty data array")
	imageFields    = []string{"b64_json", "url", "revised_prompt", "size", "background", "output_format", "quality", "model", "safety_identifier"}
)

// Output carries one bounded decoded file. Size and FrameCount are
// populated when its container has been checked for delivery.
type Output struct {
	Index      int    // zero-based output index
	Bytes      []byte // original file bytes
	Mime       string // sniffed image MIME type
	Size       string // measured width and height
	FrameCount int    // validated GIF frames
}

// Document holds a validated Images envelope for one model response.
type Document struct {
	Usage               openai.ForwardUsage // inclusive wire counters
	HasUsage            bool                // explicit zero is distinct from omitted usage
	UsageRaw            []byte              // borrowed canonical usage object for native replay
	HasAdditionalOutput bool                // Responses-shaped fields also contribute to native usage
	Fields              map[string][]byte   // root metadata retained for native replay
	Body                []byte              // borrowed native JSON, absent for collected events
	Items               []Item              // validated data array
	Sizes               []string            // explicit sizes for accounting
	HasGIF              bool                // GIF bytes or format metadata require frame validation
	Model               string              // observed image model
	ServiceTier         string              // reported processing tier
	CreatedAt           int64               // image creation time, if present
}

// Item references one image in its original encoding.
type Item struct {
	Format        string            // declared file type, prior to byte validation
	Fields        map[string][]byte // raw event metadata for native SSE aggregation
	Encoded       []byte            // unescaped Base64 field
	URL           []byte            // URL or data URI
	Raw           []byte            // original JSON object
	Size          string            // reported or validated dimensions
	Quality       string            // reported quality
	RevisedPrompt string            // reported prompt revision
	GIF           bool              // explicit animation format
	FrameCount    int               // validated animation frames
	Decoded       *Output           // GIF bytes already decoded for container validation
}

// DecodeDocument indexes the original envelope and its metadata. A provider
// error is kept separate so HTTP callers retain its status and failure policy.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func DecodeDocument(body []byte) (*Document, []byte, error) {
	root, err := wirejson.Fields(body, "data", "usage", "error", "output_format", "output", "response", "model", "created", "service_tier", "quality", "size", "background")
	if err != nil {
		return nil, nil, errors.New("upstream image response contains invalid JSON")
	}
	if raw := root["error"]; raw != nil && !bytes.Equal(raw, []byte("null")) {
		return nil, raw, nil
	}
	if raw := root["usage"]; len(raw) > 0 && raw[0] != '{' && !bytes.Equal(raw, []byte("null")) {
		return nil, nil, errors.New("upstream image usage must be a JSON object")
	}
	created, _ := strconv.ParseInt(string(root["created"]), 10, 64)
	doc := &Document{
		Fields: root, Body: body, HasAdditionalOutput: root["output"] != nil || root["response"] != nil,
		Model: string(wirejson.StringBytes(root["model"])), CreatedAt: created,
		ServiceTier: string(wirejson.StringBytes(root["service_tier"])),
		HasGIF:      bytes.EqualFold(wirejson.StringBytes(root["output_format"]), []byte("gif")),
	}
	if usage := root["usage"]; len(usage) > 0 && usage[0] == '{' {
		doc.UsageRaw = usage
	}
	defaultSize := string(wirejson.StringBytes(root["size"]))
	defaultQuality := string(wirejson.StringBytes(root["quality"]))
	defaultFormat := string(wirejson.StringBytes(root["output_format"]))
	err = wirejson.Walk(root["data"], '[', func(_ string, raw []byte) error {
		item, err := DecodeItem(raw)
		if err != nil {
			return err
		}
		item.Size = cmp.Or(item.Size, defaultSize)
		if item.Size != "" {
			doc.Sizes = append(doc.Sizes, item.Size)
		}
		item.Quality = cmp.Or(item.Quality, defaultQuality)
		item.Format = cmp.Or(item.Format, defaultFormat)
		doc.Append(item)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	doc.HasUsage, err = openai.MergeImageResponseUsage(&doc.Usage, body)
	if err != nil {
		return nil, nil, err
	}
	if len(doc.Items) == 0 {
		return nil, nil, ErrEmptyOutput
	}
	return doc, nil, nil
}

// Append retains a validated completion after any delivery-only URL expansion.
func (doc *Document) Append(item Item) {
	if len(doc.Items) == 0 && doc.Model == "" {
		doc.Model = string(wirejson.StringBytes(item.Fields["model"]))
	}
	doc.Items = append(doc.Items, item)
	doc.HasGIF = doc.HasGIF || item.GIF || bytes.HasPrefix(item.InlineData(), []byte("R0lGOD"))
}

// InlineData returns the borrowed payload for size checks, including data URLs.
func (item Item) InlineData() []byte {
	if len(item.Encoded) == 0 && bytes.HasPrefix(item.URL, []byte("data:image/")) {
		if header, payload, ok := bytes.Cut(item.URL, []byte(",")); ok && bytes.HasSuffix(header, []byte(";base64")) {
			return payload
		}
	}
	return item.Encoded
}

// DecodeItem checks one JSON data item or a flattened SSE completion.
func DecodeItem(raw []byte) (Item, error) {
	fields, err := wirejson.Fields(raw, imageFields...)
	if err != nil {
		return Item{}, err
	}
	return decodeItem(raw, fields)
}

// decodeItem accepts either a Base64 string or a URL. Retained fields support
// same-protocol replay without reconstructing unknown JSON spellings.
func decodeItem(raw []byte, fields map[string][]byte) (Item, error) {
	for _, key := range []string{"b64_json", "url"} {
		if value := fields[key]; len(value) > 0 && value[0] != '"' && !bytes.Equal(value, []byte("null")) {
			return Item{}, errors.New("upstream image data entries require a string url or b64_json")
		}
	}
	item := Item{
		Raw: raw, Fields: fields,
		Encoded:       wirejson.StringBytes(fields["b64_json"]),
		URL:           wirejson.StringBytes(fields["url"]),
		Size:          string(wirejson.StringBytes(fields["size"])),
		Quality:       string(wirejson.StringBytes(fields["quality"])),
		Format:        string(wirejson.StringBytes(fields["output_format"])),
		RevisedPrompt: string(wirejson.StringBytes(fields["revised_prompt"])),
		GIF:           bytes.EqualFold(wirejson.StringBytes(fields["output_format"]), []byte("gif")),
	}
	if len(item.Encoded) == 0 && len(item.URL) == 0 {
		return Item{}, errors.New("upstream image data entries require a string url or b64_json")
	}
	return item, nil
}
