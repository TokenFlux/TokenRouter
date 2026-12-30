package convert

import (
	"cmp"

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
	seen          imageIndex
	terminal      bool
}

// imageIndex tracks stable item identifiers and the encoded payload itself.
// A format or quality update never makes a second billable image.
type imageIndex struct {
	byID   map[string]int
	byData map[string]int
}

// remember returns the position of the first matching receipt. Explicit
// buffered output arrays may contain separate identical files, so they
// use only the item ID. Event streams also need the content fallback.
func (seen *imageIndex) remember(p ir.Part, next int, matchData bool) (int, bool) {
	if p.ID != "" {
		if i, ok := seen.byID[p.ID]; ok {
			return i, true
		}
	}
	if matchData {
		if i, ok := seen.byData[p.Media.Data]; ok {
			return i, true
		}
		if seen.byData == nil {
			seen.byData = make(map[string]int)
		}
		seen.byData[p.Media.Data] = next
	}
	if p.ID != "" {
		if seen.byID == nil {
			seen.byID = make(map[string]int)
		}
		seen.byID[p.ID] = next
	}
	return next, false
}

// Generated is upstream evidence, separate from client output and charges.
func (h *HostedImages) Generated() bool { return len(h.pending) > 0 || len(h.Output.Parts) > 0 }

// Terminal reports a completed response, including empty results.
func (h *HostedImages) Terminal() bool { return h.terminal }

// Consume returns a preview immediately. A new pending item is reported
// separately so the reader can enforce its retained-byte budget.
func (h *HostedImages) Consume(data []byte) (preview *ir.ImageOutput, retained *ir.Media, err error) {
	if h.terminal && len(h.Output.Parts) > 0 {
		return nil, nil, nil
	}
	e, err := responses.DecodeImageEvent(data)
	// Some relays flush an empty terminal before the completed image items.
	// Keep only late image evidence, ignoring previews and malformed trailers.
	if h.terminal && (err != nil || len(e.Parts) == 0 || e.Parts[0].Media.Stage != "") {
		return nil, nil, nil
	}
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
		if i, duplicate := h.seen.remember(e.Parts[0], len(h.pending), true); duplicate {
			prior := &h.pending[i]
			if prior.ID == "" {
				prior.ID = e.Parts[0].ID
			}
			if prior.Media.Data == m.Data && m.MIME != "" {
				prior.Media.MIME = m.MIME
				if i == 0 {
					out.Format = e.Format
				}
			}
			return nil, nil, nil
		}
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
	if len(e.ToolUsage) > 0 {
		out.ToolUsage = e.ToolUsage
	}
	out.Parts = e.Parts
	if h.Generated() {
		h.Finish()
	}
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
	h.seen = imageIndex{}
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
	// Terminal entries precede pending items. A terminal correction wins
	// over its provisional copy even if the format or the payload changed.
	if len(out.Parts) > 1 {
		var seen imageIndex
		kept := out.Parts[:0]
		for _, p := range out.Parts {
			if _, duplicate := seen.remember(p, len(kept), h.Progressive); !duplicate {
				kept = append(kept, p)
			}
		}
		clear(out.Parts[len(kept):])
		out.Parts = kept
	}
	out.Finish.Reason = ir.FinishStop
}

func (h *HostedImages) apply(m *ir.Media) {
	m.Size = cmp.Or(m.Size, h.size)
	m.Quality = cmp.Or(m.Quality, h.quality)
}
