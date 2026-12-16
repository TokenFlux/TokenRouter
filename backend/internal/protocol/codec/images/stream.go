package images

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"strconv"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// stream.go identifies completed images, previews, failures and usage in SSE.
// Downstream delivery waits for final usage before sending the last image.

// eventFields includes both flat image metadata and supported event wrappers.
var eventFields = append(imageFields, "type", "error", "item", "output", "usage", "created_at")

// imageEvent carries an encoded final result for the client.
type imageEvent struct {
	imageFile
	Type    string      `json:"type"`
	Created int64       `json:"created_at,omitzero"`
	Usage   *imageUsage `json:"usage,omitzero"`
}

// StreamDecoder accumulates native receipt evidence before handing files to
// the transport. Each observation borrows its input until delivery.
type StreamDecoder struct {
	Document                                  // native observation and any transport-retained items
	Counter  *openai.OpenAIImageOutputCounter // unique completed files
}

// Observation describes one validated event. Raw item bytes are borrowed from
// the frame. Missing types and nested items can be flattened for native output.
type Observation struct {
	Name      string // resolved event label
	Item      Item   // completed or deliverable preview payload
	Done      bool   // upstream sent [DONE]
	Failure   bool   // authoritative error envelope or failure event
	Preview   bool   // never contributes to completion evidence
	Duplicate bool   // accounted already, usage observation retained
	Nested    bool   // item or output wrapper
	NeedsType bool   // event label supplied outside JSON
}

// StreamEncoder folds upstream events before producing final-only frames.
type StreamEncoder struct {
	View     ir.ClientView
	Protocol protocol.ProtocolID
	acc      ir.Accumulator
}

// Decode interprets one complete data frame. The optional byte-budget
// callback runs before counting a file. URL expansion belongs to the caller
// and must occur after counting, so delivery errors preserve the receipt.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func (d *StreamDecoder) Decode(frame sse.Frame, check func([]byte) (int, error), previews bool) (Observation, error) {
	var event Observation
	payload := bytes.TrimSpace(frame.Data)
	if bytes.Equal(payload, []byte("[DONE]")) {
		event.Done = true
		return event, nil
	}
	fields, err := wirejson.Fields(payload, eventFields...)
	if err != nil {
		return event, errors.New("upstream image stream contains invalid JSON")
	}
	event.Name = string(wirejson.StringBytes(fields["type"]))
	if event.Name == "" {
		event.Name = frame.Event
		event.NeedsType = frame.Event != ""
	}
	// The SSE error label remains authoritative when a provider names its
	// error category in the payload's type field.
	if frame.Event == "error" {
		event.Name = "error"
	}
	reported, err := openai.MergeImageResponseUsage(&d.Usage, payload)
	if err != nil {
		return event, err
	}
	d.HasUsage = d.HasUsage || reported
	if v := fields["usage"]; len(v) > 0 && v[0] == '{' {
		d.UsageRaw = bytes.Clone(v)
	}
	if v := fields["error"]; len(v) > 0 && v[0] == '{' {
		event.Failure = true
		return event, nil
	}
	switch event.Name {
	case "error", "response.failed", "response.incomplete":
		event.Failure = true
		return event, nil
	case "image_generation.partial_image", "image_edit.partial_image":
		event.Preview = true
	case "image_generation.completed", "image_edit.completed":
	default:
		return event, nil
	}
	created := fields["created_at"]
	raw := payload
	for _, key := range []string{"item", "output"} {
		if member := fields[key]; len(member) > 0 && member[0] == '{' {
			raw = member
			fields, err = wirejson.Fields(raw, imageFields...)
			if err != nil {
				return event, err
			}
			event.Nested = true
			break
		}
	}
	if check != nil {
		if _, err := check(wirejson.StringBytes(fields["b64_json"])); err != nil {
			return event, err
		}
	}
	if event.Preview && !previews {
		return event, nil
	}
	event.Item, err = decodeItem(raw, fields)
	if err != nil {
		return event, err
	}
	if !event.Preview {
		if d.Counter == nil {
			d.Counter = openai.NewOpenAIImageOutputCounter()
		}
		event.Duplicate = !d.Counter.AddCompletedImage(wirejson.ParseView(raw))
		if !event.Duplicate && d.CreatedAt == 0 {
			d.CreatedAt, _ = strconv.ParseInt(string(created), 10, 64)
		}
	}
	return event, nil
}

// Encode emits real completion frames with usage on the final image only.
func (e *StreamEncoder) Encode(event ir.Event) ([]sse.Frame, []ir.Loss, error) {
	if e.acc.Finished() {
		return nil, nil, nil
	}
	e.acc.Add(event)
	if event.Kind == ir.EventError {
		return []sse.Frame{{Event: "error", Data: []byte(`{"type":"error","message":"Image generation failed"}`), Terminal: true}}, nil, nil
	}
	if event.Kind != ir.EventResponseEnd {
		return nil, nil, nil
	}
	raw, losses, err := projectImages(e.acc.Response(), e.View)
	if err != nil {
		return nil, losses, err
	}
	name := "image_generation.completed"
	if e.Protocol == protocol.ProtocolImagesEdits {
		name = "image_edit.completed"
	}
	var frames []sse.Frame
	for i, f := range raw.Data {
		item := imageEvent{Type: name, imageFile: f, Created: raw.Created}
		if i == len(raw.Data)-1 {
			item.Usage = raw.Usage
		}
		payload, err := json.Marshal(item, json.Deterministic(true))
		if err != nil {
			return nil, losses, err
		}
		frames = append(frames, sse.Frame{Event: name, Data: payload, Semantic: true})
	}
	return append(frames, sse.Frame{Data: []byte("[DONE]"), Terminal: true}), losses, nil
}
