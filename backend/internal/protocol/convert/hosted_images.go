package convert

import (
	"cmp"
	"slices"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/responses"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// hosted_images.go reconciles image tool receipts before client presentation.
// Completed items close recovery immediately, even if the client needs to
// wait for the terminal usage or image order.

// HostedImages belongs to one Responses attempt. Progressive delivery
// appends results missing from the terminal snapshot. Buffered delivery
// uses pending items only if the snapshot has no images.
// @project-doc docs/architecture/protocol_conversion.md#hosted_images
type HostedImages struct {
	Progressive   bool
	Output        ir.ImageOutput
	size, quality string
	pending       []ir.Part
	seen          map[imageIdentity]struct{}
	terminal      bool
}

type imageIdentity struct{ mime, data string }

// Generated is upstream evidence, separate from client output and charges.
func (h *HostedImages) Generated() bool { return len(h.pending) > 0 || len(h.Output.Parts) > 0 }

// Terminal reports a completed response, including empty results.
func (h *HostedImages) Terminal() bool { return h.terminal }

// Consume returns a preview immediately. A new pending item is reported
// separately so the reader can enforce its retained-byte budget.
func (h *HostedImages) Consume(data []byte) (preview *ir.ImageOutput, retained *ir.Media, err error) {
	if h.terminal {
		return nil, nil, nil
	}
	e, err := responses.DecodeImageEvent(data)
	if err != nil {
		return nil, nil, err
	}
	out := &h.Output
	if len(e.Parts) > 0 && e.Parts[0].Media.Stage == ir.ImagePreview {
		value := *out
		value.Parts = e.Parts
		value.PreviewIndex = e.PreviewIndex
		value.Background = cmp.Or(e.Background, out.Background)
		value.Format = cmp.Or(e.Format, out.Format)
		m := value.Parts[0].Media
		m.Size, m.Quality, m.MIME = h.size, h.quality, ir.ImageMIME(value.Format)
		return &value, nil, nil
	}
	if e.CreatedAt > 0 {
		out.CreatedAt = e.CreatedAt
	}
	out.Model = cmp.Or(e.Model, out.Model)
	h.size = cmp.Or(e.Size, h.size)
	h.quality = cmp.Or(e.Quality, h.quality)
	if !e.Terminal && len(e.Parts) > 0 {
		m := e.Parts[0].Media
		if h.Progressive {
			h.size = cmp.Or(m.Size, h.size)
			h.quality = cmp.Or(m.Quality, h.quality)
		}
		h.apply(m)
		if h.seen == nil {
			h.seen = make(map[imageIdentity]struct{})
		}
		id := imageIdentity{cmp.Or(m.MIME, ir.ImageMIME(e.Format)), m.Data}
		if _, exists := h.seen[id]; exists {
			return nil, nil, nil
		}
		h.seen[id] = struct{}{}
		h.pending = append(h.pending, e.Parts[0])
		retained = m
		if !h.Progressive && len(h.pending) > 1 {
			return nil, m, nil
		}
	}
	out.Background = cmp.Or(e.Background, out.Background)
	out.Format = cmp.Or(e.Format, out.Format)
	if !e.Terminal {
		return nil, retained, nil
	}
	h.terminal = true
	out.ToolUsage = e.ToolUsage
	out.Parts = e.Parts
	h.Finish()
	return nil, nil, nil
}

// Finish selects final results on terminal completion or clean EOF. A
// transport failure must never promote an incomplete stream to success.
func (h *HostedImages) Finish() {
	out := &h.Output
	if h.Progressive || len(out.Parts) == 0 {
		out.Parts = append(out.Parts, h.pending...)
	}
	h.pending = nil
	h.seen = nil
	if len(out.Parts) > 0 && h.Progressive {
		h.size = cmp.Or(out.Parts[0].Media.Size, h.size)
		h.quality = cmp.Or(out.Parts[0].Media.Quality, h.quality)
	}
	for _, part := range out.Parts {
		h.apply(part.Media)
		if part.Media.MIME == "" {
			part.Media.MIME = ir.ImageMIME(out.Format)
		}
	}
	// Only a progressive reply joins two sources of completions. In a
	// buffered reply the terminal array itself determines cardinality, even
	// when two independently requested outputs happen to have identical bytes.
	if h.Progressive && len(out.Parts) > 1 {
		seen := make(map[imageIdentity]struct{}, len(out.Parts))
		out.Parts = slices.DeleteFunc(out.Parts, func(p ir.Part) bool {
			id := imageIdentity{p.Media.MIME, p.Media.Data}
			_, exists := seen[id]
			seen[id] = struct{}{}
			return exists
		})
	}
	out.Finish.Reason = ir.FinishStop
}

func (h *HostedImages) apply(m *ir.Media) {
	m.Size = cmp.Or(m.Size, h.size)
	m.Quality = cmp.Or(m.Quality, h.quality)
}
