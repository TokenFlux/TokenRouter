package images

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// stream.go turns complete, distinct image events into IR parts. A downstream
// stream waits for the usage tail before sending the last completed image.

// imageEvent is a completion or intermediate preview.
type imageEvent struct {
	imageFile
	Type    string      `json:"type"`
	Created int64       `json:"created_at,omitzero"`
	Usage   *imageUsage `json:"usage,omitzero"`
}

// StreamDecoder tracks completed images separately from previews.
type StreamDecoder struct {
	started bool
	done    bool
	seen    map[[32]byte]bool
	usage   *ir.Usage
}

// StreamEncoder folds upstream events before producing final-only frames.
type StreamEncoder struct {
	View     ir.ClientView
	Protocol protocol.ProtocolID
	acc      ir.Accumulator
}

// Decode validates complete SSE payloads and ignores unbillable previews.
func (d *StreamDecoder) Decode(frame sse.Frame) ([]ir.Event, error) {
	if d.done || len(bytes.TrimSpace(frame.Data)) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(frame.Data), []byte("[DONE]")) {
		return d.Close(nil), nil
	}
	var raw imageEvent
	if err := json.Unmarshal(frame.Data, &raw); err != nil {
		return nil, err
	}
	if raw.Type == "" {
		raw.Type = frame.Event
	}
	if raw.Type == "error" {
		return d.Close(errors.New("upstream image stream failed")), nil
	}
	if strings.HasSuffix(raw.Type, ".partial_image") {
		return nil, nil
	}
	if !strings.HasSuffix(raw.Type, ".completed") {
		return nil, errors.New("invalid image event")
	}
	part, err := raw.part()
	if err != nil {
		return nil, err
	}
	usage, err := raw.Usage.usage(d.usage)
	if err != nil {
		return nil, err
	}
	var events []ir.Event
	if !d.started {
		d.started = true
		d.seen = make(map[[32]byte]bool)
		events = append(events, ir.Event{Kind: ir.EventResponseStart, Response: &ir.ResponseMeta{CreatedAt: raw.Created}})
	}
	digest := sha256.Sum256([]byte(part.Media.Data))
	if !d.seen[digest] {
		idx := len(d.seen)
		d.seen[digest] = true
		start := part.Clone()
		start.Media.Data = ""
		events = append(events, ir.Event{Kind: ir.EventPartStart, Index: idx, Part: &start}, ir.Event{Kind: ir.EventPartEnd, Index: idx, Part: &part})
	}
	if usage != nil {
		d.usage = usage.Clone()
		events = append(events, ir.Event{Kind: ir.EventUsage, Usage: usage})
	}
	return events, nil
}

// Close emits a single terminal event, even on an empty or interrupted stream.
func (d *StreamDecoder) Close(cause error) []ir.Event {
	if d.done {
		return nil
	}
	d.done = true
	var out []ir.Event
	if !d.started {
		out = append(out, ir.Event{Kind: ir.EventResponseStart, Response: &ir.ResponseMeta{}})
	}
	if cause != nil || len(d.seen) == 0 {
		return append(out, ir.Event{Kind: ir.EventError, Err: &ir.StreamError{Message: "image stream ended without a complete result", Type: "upstream_error", Status: 502}})
	}
	return append(out, ir.Event{Kind: ir.EventResponseEnd, Finish: &ir.Finish{Reason: ir.FinishStop}})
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
