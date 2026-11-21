package ir

import (
	"slices"
	"strings"
)

// sequencer.go serializes interleaved upstream part events into a canonical
// single-open-part IR stream with contiguous zero-based indices and complete
// part_end snapshots. OpenAI Chat Completions and compatible upstreams can
// interleave argument chunks across multiple parallel tool calls by index,
// whereas Anthropic Messages and OpenAI Responses stream encoders require one
// contiguous block or item lifecycle at a time.
//
// The first opened slot streams immediately without buffering latency so plain
// text and sequential tool calls reach the client chunk by chunk. Concurrent
// slots arriving while an active part remains open buffer their skeleton,
// deltas, and completion state in slot-index order until the active part
// closes. Normal completion flushes unclosed slots cleanly before response_end,
// whereas abnormal error termination marks unfinished tool calls Incomplete
// before emitting the terminal error event.

// Sequencer reorders interleaved upstream slot events into canonical IR stream order.
// Its zero value is ready for use without calling NewSequencer.
type Sequencer struct {
	started    bool             // whether EventResponseStart has been emitted
	terminated bool             // whether EventResponseEnd or EventError was emitted
	nextIndex  int              // next canonical sequential Event.Index to assign
	arrivalSeq int              // monotonic counter preserving tie-break arrival order
	active     *seqSlot         // currently open canonical output part, or nil
	pending    []*seqSlot       // buffered slots waiting for active to close
	openByKey  map[int]*seqSlot // currently unended slots keyed by upstream Index
}

// seqSlot holds the buffered skeleton, deltas, and accumulated snapshot for one part.
type seqSlot struct {
	key            int             // caller-supplied upstream slot key
	seq            int             // monotonic arrival ordinal for tie-breaking
	canonicalIndex int             // assigned output Event.Index once promoted
	base           Part            // initial skeleton Part captured at part_start
	deltas         []Delta         // buffered fragments while waiting in pending
	textBuf        strings.Builder // accumulated Delta.Text fragments
	argsBuf        strings.Builder // accumulated Delta.Arguments fragments
	finalPart      Part            // complete Part snapshot materialized on finalize
	ended          bool            // true once finalized via part_end, flush, or abort
}

// NewSequencer constructs an empty Sequencer ready to serialize upstream stream events.
func NewSequencer() *Sequencer {
	return &Sequencer{}
}

// Push ingests one or more upstream Events whose Index fields identify upstream
// part slots and returns canonical sequential Events ready for downstream
// transforms, client encoders, and ValidateStream. Events pushed after a
// terminal EventResponseEnd or EventError produce no further output.
//
// Active-slot starts and non-empty deltas emit immediately, while non-active
// slots buffer in ascending upstream slot order and drain automatically as soon
// as the active slot closes. Pushing EventResponseEnd flushes any remaining open
// slots normally before emitting response_end; pushing EventError closes
// unfinished slots first, marking unended tool calls Incomplete, before emitting
// the terminal error event.
func (s *Sequencer) Push(events ...Event) []Event {
	var out []Event
	for _, ev := range events {
		if s.terminated {
			break
		}
		switch ev.Kind {
		case EventResponseStart:
			if s.started {
				continue
			}
			s.started = true
			meta := &ResponseMeta{}
			if ev.Response != nil {
				cp := *ev.Response
				meta = &cp
			}
			out = append(out, Event{
				Kind:     EventResponseStart,
				Response: meta,
			})

		case EventPartStart:
			if ev.Part == nil {
				continue
			}
			s.ensureStarted(&out)
			s.startSlot(ev.Index, ev.Part.Clone(), &out)

		case EventPartDelta:
			if ev.Delta == nil || (ev.Delta.Text == "" && ev.Delta.Arguments == "") {
				continue
			}
			s.ensureStarted(&out)
			s.deltaSlot(ev.Index, *ev.Delta, &out)

		case EventPartEnd:
			if ev.Part == nil {
				s.ensureStarted(&out)
				s.endSlot(ev.Index, nil, false, &out)
				continue
			}
			s.ensureStarted(&out)
			endCopy := ev.Part.Clone()
			s.endSlot(ev.Index, &endCopy, false, &out)

		case EventUsage:
			if ev.Usage == nil {
				continue
			}
			s.ensureStarted(&out)
			out = append(out, Event{
				Kind:  EventUsage,
				Usage: ev.Usage.Clone(),
			})

		case EventResponseEnd:
			s.ensureStarted(&out)
			s.closeAllOpen(false, &out)
			fin := &Finish{Reason: FinishStop}
			if ev.Finish != nil {
				cp := *ev.Finish
				fin = &cp
			}
			out = append(out, Event{
				Kind:        EventResponseEnd,
				Finish:      fin,
				ServiceTier: ev.ServiceTier,
			})
			s.terminated = true

		case EventError:
			s.ensureStarted(&out)
			s.closeAllOpen(true, &out)
			se := &StreamError{Message: "stream error"}
			if ev.Err != nil {
				cp := *ev.Err
				if strings.TrimSpace(cp.Message) == "" {
					cp.Message = "stream error"
				}
				se = &cp
			}
			out = append(out, Event{
				Kind: EventError,
				Err:  se,
			})
			s.terminated = true
		}
	}
	return out
}

// FlushOpenParts closes the active part and drains all buffered pending parts
// as normal completions while leaving the stream open for later parts, trailing
// usage snapshots, or terminal events. Terminated sequencers return nil.
func (s *Sequencer) FlushOpenParts() []Event {
	if s.terminated || !s.HasOpenParts() {
		return nil
	}
	var out []Event
	s.ensureStarted(&out)
	s.closeAllOpen(false, &out)
	return out
}

// HasOpenParts reports whether an active part is open or any buffered slot is pending.
func (s *Sequencer) HasOpenParts() bool {
	return s.active != nil || len(s.pending) > 0
}

// Started reports whether EventResponseStart has been emitted.
func (s *Sequencer) Started() bool {
	return s.started
}

// Terminated reports whether a terminal EventResponseEnd or EventError has been emitted.
func (s *Sequencer) Terminated() bool {
	return s.terminated
}

// ensureStarted synthesizes an empty leading EventResponseStart when a caller
// pushes content, usage, or a frame-zero error before an explicit start event.
func (s *Sequencer) ensureStarted(out *[]Event) {
	if s.started {
		return
	}
	s.started = true
	*out = append(*out, Event{
		Kind:     EventResponseStart,
		Response: &ResponseMeta{},
	})
}

// startSlot opens a new slot for key, closing any unended prior slot at the same key first.
func (s *Sequencer) startSlot(key int, startPart Part, out *[]Event) {
	if s.openByKey == nil {
		s.openByKey = make(map[int]*seqSlot)
	}
	if prev, exists := s.openByKey[key]; exists && !prev.ended {
		s.endSlot(key, nil, false, out)
	}

	s.arrivalSeq++
	slot := &seqSlot{
		key:  key,
		seq:  s.arrivalSeq,
		base: startPart,
	}
	s.openByKey[key] = slot

	if s.active == nil {
		s.promoteSlot(slot, out)
		return
	}
	s.enqueuePending(slot)
}

// deltaSlot appends d to an open or pending slot for key, auto-opening a text
// skeleton if a non-empty text delta arrives without an earlier part_start.
func (s *Sequencer) deltaSlot(key int, d Delta, out *[]Event) {
	var slot *seqSlot
	if s.openByKey != nil {
		slot = s.openByKey[key]
	}
	if slot == nil {
		// Check buffered pending slots that closed early before promotion so late
		// interleaved chunks still merge into their unreleased part snapshot.
		for _, pendingSlot := range slices.Backward(s.pending) {
			if pendingSlot.key == key {
				slot = pendingSlot
				break
			}
		}
	}
	if slot == nil {
		if d.Text == "" {
			return
		}
		s.startSlot(key, Part{Kind: PartText}, out)
		slot = s.openByKey[key]
	}

	if d.Text != "" {
		_, _ = slot.textBuf.WriteString(d.Text)
	}
	if d.Arguments != "" {
		_, _ = slot.argsBuf.WriteString(d.Arguments)
	}

	if slot == s.active {
		cp := d
		*out = append(*out, Event{
			Kind:  EventPartDelta,
			Index: slot.canonicalIndex,
			Delta: &cp,
		})
		return
	}
	slot.deltas = append(slot.deltas, d)
	if slot.ended {
		// Recompute finalPart when a late delta arrived while the slot remained buffered.
		slot.finalize(nil, false)
	}
}

// endSlot finalizes the slot identified by key and drains pending slots if it was active.
// Unopened keys receiving a complete endPart synthesize a matching start skeleton first.
func (s *Sequencer) endSlot(key int, endPart *Part, incomplete bool, out *[]Event) {
	var slot *seqSlot
	if s.openByKey != nil {
		slot = s.openByKey[key]
	}
	if slot == nil {
		if endPart == nil {
			return
		}
		s.startSlot(key, skeletonFromCompletePart(*endPart), out)
		slot = s.openByKey[key]
	}

	slot.finalize(endPart, incomplete)
	delete(s.openByKey, key)

	if slot == s.active {
		snap := slot.finalPart.Clone()
		*out = append(*out, Event{
			Kind:  EventPartEnd,
			Index: slot.canonicalIndex,
			Part:  &snap,
		})
		s.active = nil
		s.drainPending(out)
	}
}

// closeAllOpen finalizes active and unended pending slots and drains all buffered events.
func (s *Sequencer) closeAllOpen(incomplete bool, out *[]Event) {
	if s.active != nil && !s.active.ended {
		s.active.finalize(nil, incomplete)
		delete(s.openByKey, s.active.key)
		snap := s.active.finalPart.Clone()
		*out = append(*out, Event{
			Kind:  EventPartEnd,
			Index: s.active.canonicalIndex,
			Part:  &snap,
		})
		s.active = nil
	}
	for _, slot := range s.pending {
		if !slot.ended {
			slot.finalize(nil, incomplete)
			delete(s.openByKey, slot.key)
		}
	}
	s.drainPending(out)
}

// drainPending promotes and emits buffered slots while no active slot blocks output.
func (s *Sequencer) drainPending(out *[]Event) {
	for s.active == nil && len(s.pending) > 0 {
		next := s.pending[0]
		s.pending = s.pending[1:]
		s.promoteSlot(next, out)
	}
}

// promoteSlot makes slot the active canonical part and flushes its buffered deltas and end state.
func (s *Sequencer) promoteSlot(slot *seqSlot, out *[]Event) {
	slot.canonicalIndex = s.nextIndex
	s.nextIndex++
	s.active = slot

	startCopy := slot.base.Clone()
	*out = append(*out, Event{
		Kind:  EventPartStart,
		Index: slot.canonicalIndex,
		Part:  &startCopy,
	})
	for _, d := range slot.deltas {
		dCopy := d
		*out = append(*out, Event{
			Kind:  EventPartDelta,
			Index: slot.canonicalIndex,
			Delta: &dCopy,
		})
	}
	slot.deltas = nil

	if slot.ended {
		endCopy := slot.finalPart.Clone()
		*out = append(*out, Event{
			Kind:  EventPartEnd,
			Index: slot.canonicalIndex,
			Part:  &endCopy,
		})
		s.active = nil
	}
}

// enqueuePending inserts slot into s.pending ordered by upstream slot key then arrival ordinal.
func (s *Sequencer) enqueuePending(slot *seqSlot) {
	s.pending = append(s.pending, slot)
	slices.SortStableFunc(s.pending, func(a, b *seqSlot) int {
		if a.key != b.key {
			if a.key < b.key {
				return -1
			}
			return 1
		}
		if a.seq < b.seq {
			return -1
		}
		if a.seq > b.seq {
			return 1
		}
		return 0
	})
}

// finalize merges base skeleton fields, accumulated deltas, and optional endPart overrides.
func (slot *seqSlot) finalize(endPart *Part, incomplete bool) {
	snap := slot.base.Clone()
	if endPart != nil {
		if endPart.ID != "" {
			snap.ID = endPart.ID
		}
		if len(endPart.Annotations) > 0 {
			snap.Annotations = endPart.Clone().Annotations
		}
		if endPart.Cache != nil {
			snap.Cache = cloneCacheMark(endPart.Cache)
		}
		if !endPart.Extra.IsZero() {
			snap.Extra = endPart.Extra.Clone()
		}
	}

	switch snap.Kind {
	case PartText, PartRefusal:
		accumulated := slot.base.Text + slot.textBuf.String()
		if endPart != nil && endPart.Text != "" {
			snap.Text = endPart.Text
		} else {
			snap.Text = accumulated
		}

	case PartReasoning:
		if snap.Reasoning == nil {
			snap.Reasoning = &Reasoning{}
		}
		if endPart != nil && endPart.Reasoning != nil {
			snap.Reasoning.Summary = snap.Reasoning.Summary || endPart.Reasoning.Summary
			snap.Reasoning.Redacted = snap.Reasoning.Redacted || endPart.Reasoning.Redacted
			if endPart.Reasoning.Token != nil {
				snap.Reasoning.Token = cloneReplayToken(endPart.Reasoning.Token)
			}
			if len(endPart.Reasoning.Segments) > 0 {
				snap.Reasoning.Segments = cloneNonEmpty(endPart.Reasoning.Segments)
			}
		}
		if slot.textBuf.Len() > 0 {
			if len(snap.Reasoning.Segments) == 0 {
				snap.Reasoning.Segments = []string{slot.textBuf.String()}
			} else if endPart == nil || endPart.Reasoning == nil || len(endPart.Reasoning.Segments) == 0 {
				last := len(snap.Reasoning.Segments) - 1
				snap.Reasoning.Segments[last] += slot.textBuf.String()
			}
		}

	case PartToolCall:
		if snap.Call == nil {
			snap.Call = &ToolCall{}
		}
		var baseArgs string
		if slot.base.Call != nil {
			baseArgs = slot.base.Call.Arguments
		}
		accumulated := baseArgs + slot.argsBuf.String()
		if endPart != nil && endPart.Call != nil {
			if endPart.Call.CallID != "" {
				snap.Call.CallID = endPart.Call.CallID
			}
			if isNonZeroToolRef(endPart.Call.Tool) {
				snap.Call.Tool = endPart.Call.Tool
			}
			if endPart.Call.Token != nil {
				snap.Call.Token = cloneReplayToken(endPart.Call.Token)
			}
			snap.Call.Unsigned = snap.Call.Unsigned || endPart.Call.Unsigned
			snap.Call.Incomplete = snap.Call.Incomplete || endPart.Call.Incomplete
			if endPart.Call.Arguments != "" {
				snap.Call.Arguments = endPart.Call.Arguments
			} else {
				snap.Call.Arguments = accumulated
			}
		} else {
			snap.Call.Arguments = accumulated
		}
		if incomplete {
			snap.Call.Incomplete = true
		}

	case PartMedia:
		if endPart != nil && endPart.Media != nil {
			med := *endPart.Media
			snap.Media = &med
		}

	case PartOpaque:
		if endPart != nil && endPart.Opaque != nil {
			snap.Opaque = cloneOpaqueItem(endPart.Opaque)
		}
	}

	slot.finalPart = snap
	slot.ended = true
}

// skeletonFromCompletePart builds a minimal EventPartStart skeleton for one-shot complete parts.
func skeletonFromCompletePart(full Part) Part {
	skel := Part{
		Kind: full.Kind,
		ID:   full.ID,
	}
	switch full.Kind {
	case PartReasoning:
		rs := &Reasoning{}
		if full.Reasoning != nil {
			rs.Summary = full.Reasoning.Summary
			rs.Redacted = full.Reasoning.Redacted
		}
		skel.Reasoning = rs
	case PartToolCall:
		call := &ToolCall{}
		if full.Call != nil {
			call.CallID = full.Call.CallID
			call.Tool = full.Call.Tool
			call.Unsigned = full.Call.Unsigned
		}
		skel.Call = call
	case PartMedia:
		if full.Media != nil {
			med := *full.Media
			skel.Media = &med
		}
	case PartOpaque:
		skel.Opaque = cloneOpaqueItem(full.Opaque)
	}
	return skel
}
