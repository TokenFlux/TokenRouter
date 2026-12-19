package convert

import (
	"errors"
	"fmt"
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// images.go applies operation-specific restrictions before selecting the
// image wire codec. File acquisition and provider policy stay outside IR.

// imageProtocol recognizes the two public Images operations.
func imageProtocol(p protocol.ProtocolID) bool {
	return p == protocol.ProtocolImagesGenerations || p == protocol.ProtocolImagesEdits
}

// EncodeImageRequest reads one canonical request synchronously. Image
// transports own the response and its file budget, so the encoder can
// borrow all media and skip the mutable text exchange and its deep copies.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func EncodeImageRequest(r *ir.Request, route Route) ([]byte, string, []ir.Loss, error) {
	if r == nil || r.Image == nil {
		return nil, "", nil, errors.New("image options are required")
	}
	if err := ir.Validate(r); err != nil {
		return nil, "", nil, err
	}
	if (route.Upstream == protocol.ProtocolOpenAIResponses) != route.Dialect.Image.OAuth {
		return nil, "", nil, errors.New("image tool requires a Responses route")
	}
	intent := r.ImageIntent()
	if route.Upstream == protocol.ProtocolGeminiGenerateContent {
		if intent.Mask || intent.GIF || intent.Preview || (route.Client != route.Upstream && (intent.Remote || intent.Count > 1)) {
			return nil, "", nil, errors.New("image operation requires a compatible native route")
		}
		body, losses, err := generatecontent.EncodeRequest(r, route.Dialect)
		opts := r.Image
		for _, field := range []struct {
			name string
			set  bool
		}{
			{"quality", opts.Quality != ""},
			{"style", opts.Style != ""},
			{"complexity", opts.Complexity != ""},
			{"input_fidelity", opts.InputFidelity != ""},
			{"output_compression", opts.OutputCompression != nil},
			{"output_format", opts.OutputFormat != "" && opts.OutputFormat != "png"},
			{"moderation", opts.Moderation != ""},
		} {
			if field.set {
				losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "image." + field.name})
			}
		}
		return body, "application/json", losses, err
	}
	if !route.Dialect.Image.OAuth && (!imageProtocol(route.Upstream) || (route.Upstream == protocol.ProtocolImagesEdits) != (r.Image.Operation != "generate")) {
		return nil, "", nil, errors.New("image operation does not match selected route")
	}
	if route.Client == protocol.ProtocolGeminiGenerateContent && (intent.Remote || intent.Count > 1) {
		return nil, "", nil, errors.New("images route cannot preserve this reference or candidate count")
	}
	body, contentType, losses, err := images.EncodeRequest(r, route.Dialect)
	if len(r.Messages) > 1 || len(r.System) > 0 || len(r.Messages) == 1 && !singleImagePrompt(r.Messages[0].Parts) {
		losses = append(losses, ir.Loss{Kind: ir.LossImageHistoryMerged, Path: "messages"})
	}
	if r.MaxOutputTokens != nil {
		losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "max_output_tokens"})
	}
	if r.Reasoning != nil && r.Image.ThinkingLevel == "" {
		losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "reasoning"})
	}
	if r.Output != nil {
		losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "output"})
	}
	for i := range r.Tools {
		losses = append(losses, ir.Loss{Kind: ir.LossHostedToolDropped, Path: fmt.Sprintf("tools[%d]", i)})
	}
	if len(r.Stop) > 0 {
		losses = append(losses, ir.Loss{Kind: ir.LossStopDropped, Path: "stop"})
	}
	if r.Sampling.CandidateCount != nil {
		losses = append(losses, ir.Loss{Kind: ir.LossCandidateCountIgnored, Path: "sampling.candidate_count"})
	}
	if r.Sampling != (ir.Sampling{}) {
		losses = append(losses, ir.Loss{Kind: ir.LossSamplingDropped, Path: "sampling"})
	}
	selected := r.ImageReferences()
	for i, m := range r.Messages {
		for j, p := range m.Parts {
			path := fmt.Sprintf("messages[%d].parts[%d]", i, j)
			if !p.Extra.IsZero() {
				losses = append(losses, ir.Loss{Kind: ir.LossExtraDropped, Path: path})
			}
			if p.Token != nil {
				losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: path})
			}
			switch p.Kind {
			case ir.PartMedia:
				if !slices.Contains(selected, p.Media) {
					losses = append(losses, ir.Loss{Kind: ir.LossMediaUnsupported, Path: path})
				}
			case ir.PartReasoning:
				losses = append(losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: path})
			case ir.PartText:
			default:
				losses = append(losses, ir.Loss{Kind: ir.LossOpaqueItemDropped, Path: path})
			}
		}
	}
	return body, contentType, losses, err
}

// singleImagePrompt matches the Images layout of one text followed by
// ordered references. Multiple text fragments are joined into one prompt.
func singleImagePrompt(parts []ir.Part) bool {
	if len(parts) == 0 || parts[0].Kind != ir.PartText {
		return false
	}
	for _, part := range parts[1:] {
		if part.Kind == ir.PartText {
			return false
		}
	}
	return true
}

// ImageOutput prepares a complete delivery before HTTP commitment. Both modes
// use the registered client codec, and streaming preserves a separate usage
// tail on clients whose grammar requires one.
func ImageOutput(client protocol.ProtocolID, resp *ir.Response, view ir.ClientView) ([]sse.Frame, []ir.Loss, error) {
	if err := ir.ValidateResponse(resp); err != nil {
		return nil, nil, err
	}
	if len(resp.Parts) == 0 {
		return nil, nil, errors.New("empty image response")
	}
	for _, p := range resp.Parts {
		if p.Media == nil || p.Media.Stage != "" || p.Media.Type != ir.MediaImage {
			return nil, nil, errors.New("invalid final image part")
		}
	}
	if view.Request == nil || !view.Request.Stream {
		b, losses, err := EncodeResponse(client, resp, view)
		return []sse.Frame{{Data: b, Semantic: true, Terminal: true}}, losses, err
	}
	enc, err := NewStreamEncoder(client, view)
	if err != nil {
		return nil, nil, err
	}
	events := []ir.Event{{Kind: ir.EventResponseStart, Response: &ir.ResponseMeta{ID: resp.ID, Model: resp.Model, CreatedAt: resp.CreatedAt}}}
	for i, p := range resp.Parts {
		start := p.Clone()
		start.Media.Bytes = nil
		start.Media.Data = ""
		events = append(events, ir.Event{Kind: ir.EventPartStart, Index: i, Part: &start}, ir.Event{Kind: ir.EventPartEnd, Index: i, Part: &p})
	}
	if resp.Usage != nil {
		events = append(events, ir.Event{Kind: ir.EventUsage, Usage: resp.Usage})
	}
	events = append(events, ir.Event{Kind: ir.EventResponseEnd, Finish: &resp.Finish, ServiceTier: resp.ServiceTier})
	if err := ir.ValidateStream(events); err != nil {
		return nil, nil, err
	}
	var frames []sse.Frame
	var losses []ir.Loss
	for _, ev := range events {
		out, l, err := enc.Encode(ev)
		if err != nil {
			return nil, losses, err
		}
		frames = append(frames, out...)
		losses = append(losses, l...)
	}
	return frames, losses, nil
}
