package generatecontent

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// stream_decode.go incrementally decodes Google Gemini GenerateContent SSE
// frames into canonical sequential IR Event streams. Gemini SSE frames carry
// full GenerateContentResponse envelopes rather than start/delta/stop block
// markers, and compatible relays may send cumulative text prefixes, batch-replay
// earlier functionCall arrays (2435ab3f5), emit multiple unnamed parallel calls
// to the same function (d91aacd8e), or send a sparse usageMetadata tail frame
// within the five-second window after finishReason.
//
// StreamDecoder reconciles text and thought channels separately through
// computeGeminiTextDelta, deduplicates replayed tool snapshots via toolRecord
// without merging unnamed parallel calls, merges non-null usageMetadata fields
// across frames, and defers EventResponseEnd until Close(nil) so post-finish
// usage tail frames emit valid EventUsage updates before stream termination.

const (
	// openNone through openTool classify the single active open part tracked by StreamDecoder.
	openNone    openChannelKind = iota // no part is currently open
	openText                           // open PartText accumulating visible text deltas
	openThought                        // open PartReasoning accumulating thought deltas
	openTool                           // open PartToolCall accumulating arguments or signatures
)

// openChannelKind identifies the currently open streaming part inside StreamDecoder.
type openChannelKind uint8

// toolRecord stores a closed or active Gemini streaming functionCall snapshot
// for cumulative batch-replay prefix deduplication.
type toolRecord struct {
	rawID       string                    // wire functionCall.id ("" when omitted upstream)
	callID      string                    // assigned non-empty IR CallID
	name        string                    // FunctionDeclaration name
	args        string                    // accumulated JSON object or string fragments
	sig         string                    // latest non-empty thoughtSignature
	fragmented  bool                      // true when args arrived as JSON string fragments
	partUnknown map[string]jsontext.Value // preserved outer Part.Extra members
	callUnknown map[string]jsontext.Value // preserved nested functionCall Extra members
}

// StreamDecoder decodes upstream Google Gemini GenerateContent SSE frames into
// sequential canonical IR events enforcing all seven invariants of section 3.5.
type StreamDecoder struct {
	seq             ir.Sequencer              // enforces single-open-part sequential event emission
	runtime         ir.Runtime                // optional ID generator for nameless tool calls
	usage           streamUsageTracker        // merges sparse non-null usageMetadata observations
	grounding       groundingState            // captures first non-empty grounding queries and chunks
	started         bool                      // whether EventResponseStart has been emitted
	terminated      bool                      // whether EventResponseEnd or EventError was emitted
	sawFinish       bool                      // whether candidates[0].finishReason arrived
	finishReason    string                    // recorded terminal Gemini FinishReason enum
	sawToolCall     bool                      // whether any PartToolCall was emitted in this stream
	namelessCallSeq int                       // monotonic counter for unnamed functionCall IDs
	nextSlot        int                       // next upstream slot key allocated for Sequencer
	activeSlot      int                       // slot key of currently open part in Sequencer
	openKind        openChannelKind           // kind of the currently open part
	seenText        string                    // cumulative text observed across open PartText deltas
	seenThinking    string                    // cumulative text observed across open PartReasoning deltas
	openSig         string                    // pending thoughtSignature for open text or thought part
	openUnknown     map[string]jsontext.Value // pending Extra members for open text or thought part
	activeTool      *toolRecord               // currently open tool call awaiting completion
	closedTools     []toolRecord              // previously closed tool calls for batch replay trimming
}

// NewStreamDecoder allocates a fresh stateful StreamDecoder for one upstream
// Gemini SSE stream attempt. Callers must not share a decoder across streams.
func NewStreamDecoder() *StreamDecoder {
	return &StreamDecoder{}
}

// NewStreamDecoderWithRuntime allocates a fresh StreamDecoder using rt to
// synthesize CallID values when upstream Gemini functionCall parts omit IDs.
func NewStreamDecoderWithRuntime(rt ir.Runtime) *StreamDecoder {
	return &StreamDecoder{runtime: rt}
}

// Decode parses one upstream Gemini SSE frame into zero or more sequential IR
// events. Blank keepalives, compatible [DONE] sentinels, or frames arriving
// after terminal error events return (nil, nil), whereas malformed JSON,
// post-finish content parts, or invalid usage counters return an error.
//
// Observing candidates[0].finishReason records the completion reason without
// immediately emitting EventResponseEnd so trailing usageMetadata frames during
// the upstream five-second tail window still emit valid EventUsage snapshots
// before Close(nil) finalizes the stream.
func (d *StreamDecoder) Decode(frame sse.Frame) ([]ir.Event, error) {
	if d.terminated {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	// Compatible Gemini proxies occasionally append an OpenAI-style [DONE]
	// sentinel; treat it as an explicit end-of-stream marker when frames preceded it.
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		if d.started && !d.sawFinish {
			d.sawFinish = true
			d.finishReason = "STOP"
		}
		return nil, nil
	}

	var env wireResponse
	if err := unmarshalJSONObject(trimmed, &env); err != nil {
		return nil, fmt.Errorf("decode gemini sse frame: %w", err)
	}

	var events []ir.Event
	if se := decodeStreamError(env.Error); se != nil {
		d.ensureStarted(&events, env.ResponseID, env.ModelVersion)
		d.abortOpenPartForError(&events)
		events = append(events, d.seq.Push(ir.Event{
			Kind: ir.EventError,
			Err:  se,
		})...)
		d.terminated = true
		return events, nil
	}

	usageSnap, hasUsage, err := d.usage.observe(trimmed, env.UsageMetadata)
	if err != nil {
		return nil, fmt.Errorf("decode gemini sse usage: %w", err)
	}

	if len(env.Candidates) == 0 && !hasUsage {
		// Empty keepalive envelopes carrying neither candidates nor usageMetadata
		// start the response header only when responseId or modelVersion is present.
		if env.ResponseID != "" || env.ModelVersion != "" {
			d.ensureStarted(&events, env.ResponseID, env.ModelVersion)
		}
		return events, nil
	}

	d.ensureStarted(&events, env.ResponseID, env.ModelVersion)

	if len(env.Candidates) > 0 {
		cand := env.Candidates[0]
		if cand.Content != nil {
			role := strings.TrimSpace(cand.Content.Role)
			if role != "" && role != geminiRoleModel {
				return nil, fmt.Errorf("decode gemini sse frame: candidate content.role = %q, want %q", cand.Content.Role, geminiRoleModel)
			}
			if d.sawFinish && len(cand.Content.Parts) > 0 {
				return nil, errors.New("decode gemini sse frame: candidate content parts arrived after finishReason")
			}
			if err := d.decodeCandidateParts(&events, cand.Content.Parts); err != nil {
				return nil, err
			}
		}
		d.grounding.observe(cand.GroundingMetadata)
		if isTerminalFinishReason(cand.FinishReason) {
			d.sawFinish = true
			d.finishReason = cand.FinishReason
		}
	}

	if hasUsage {
		events = append(events, d.seq.Push(ir.Event{
			Kind:  ir.EventUsage,
			Usage: usageSnap,
		})...)
	}
	return events, nil
}

// Close finalizes the stream when the upstream SSE reader reaches EOF (cause==nil)
// or aborts with a transport error (cause!=nil). When finishReason was recorded
// and cause is nil, Close flushes any pending grounding footer, closes the open
// part (validating completed tool arguments), and emits EventResponseEnd;
// otherwise Close aborts open parts and emits a terminal EventError.
func (d *StreamDecoder) Close(cause error) []ir.Event {
	if d.terminated {
		return nil
	}
	d.terminated = true

	var events []ir.Event
	if cause != nil || !d.started || !d.sawFinish {
		d.ensureStarted(&events, "", "")
		d.abortOpenPartForError(&events)
		events = append(events, d.seq.Push(ir.Event{
			Kind: ir.EventError,
			Err:  truncatedStreamError(cause),
		})...)
		return events
	}

	if err := d.flushNormalCompletion(&events); err != nil {
		d.abortOpenPartForError(&events)
		events = append(events, d.seq.Push(ir.Event{
			Kind: ir.EventError,
			Err: &ir.StreamError{
				Type:    "api_error",
				Code:    "invalid_tool_arguments",
				Message: err.Error(),
			},
		})...)
		return events
	}

	fin := decodeFinishReason(d.finishReason, d.sawToolCall)
	events = append(events, d.seq.Push(ir.Event{
		Kind:   ir.EventResponseEnd,
		Finish: &fin,
	})...)
	return events
}

// ensureStarted emits EventResponseStart once before any part, usage, or terminal event.
func (d *StreamDecoder) ensureStarted(events *[]ir.Event, respID, model string) {
	if d.started {
		return
	}
	d.started = true
	*events = append(*events, d.seq.Push(ir.Event{
		Kind: ir.EventResponseStart,
		Response: &ir.ResponseMeta{
			ID:    respID,
			Model: model,
		},
	})...)
}

// allocatePartSlot reserves and returns the next contiguous slot index for Sequencer.
func (d *StreamDecoder) allocatePartSlot() int {
	slot := d.nextSlot
	d.nextSlot++
	d.activeSlot = slot
	return slot
}

// pushAtomicPart opens and immediately closes p on a fresh Sequencer slot.
func (d *StreamDecoder) pushAtomicPart(events *[]ir.Event, skeleton, complete ir.Part) {
	slot := d.allocatePartSlot()
	*events = append(*events, d.seq.Push(
		ir.Event{Kind: ir.EventPartStart, Index: slot, Part: &skeleton},
		ir.Event{Kind: ir.EventPartEnd, Index: slot, Part: &complete},
	)...)
}

// decodeCandidateParts processes candidates[0].content.parts for one SSE frame,
// trimming cumulative tool-call batch replays before dispatching individual parts.
func (d *StreamDecoder) decodeCandidateParts(events *[]ir.Event, rawParts []jsontext.Value) error {
	if len(rawParts) == 0 {
		return nil
	}

	parsed := make([]wirePart, len(rawParts))
	rawTrimmed := make([][]byte, len(rawParts))
	allFunctionCalls := true
	for i, rp := range rawParts {
		trimmed := bytes.TrimSpace(rp)
		rawTrimmed[i] = trimmed
		if err := unmarshalJSONObject(trimmed, &parsed[i]); err != nil {
			return fmt.Errorf("candidates[0].content.parts[%d]: %w", i, err)
		}
		if parsed[i].FunctionCall == nil || parsed[i].Text != nil || parsed[i].InlineData != nil || parsed[i].FileData != nil || parsed[i].FunctionResponse != nil || parsed[i].Thought {
			allFunctionCalls = false
		}
	}

	startIdx := 0
	// Cumulative batch-replay frames resend every closed functionCall at the front
	// of parts before appending new calls (2435ab3f5); trim matching closed prefixes.
	if allFunctionCalls && len(d.closedTools) > 0 && len(parsed) >= len(d.closedTools) {
		if d.matchesClosedPrefix(parsed[:len(d.closedTools)]) {
			for i := range d.closedTools {
				if parsed[i].ThoughtSignature != "" && d.closedTools[i].sig == "" {
					d.closedTools[i].sig = parsed[i].ThoughtSignature
				}
			}
			startIdx = len(d.closedTools)
		}
	}

	for i := startIdx; i < len(parsed); i++ {
		if err := d.processSingleStreamPart(events, parsed[i], rawTrimmed[i], i == startIdx); err != nil {
			return fmt.Errorf("candidates[0].content.parts[%d]: %w", i, err)
		}
	}
	return nil
}

// matchesClosedPrefix reports whether prefix matches d.closedTools entry-for-entry
// by wire ID (when non-empty) or function name plus canonical JSON arguments.
func (d *StreamDecoder) matchesClosedPrefix(prefix []wirePart) bool {
	for i, wp := range prefix {
		fc := wp.FunctionCall
		if fc == nil {
			return false
		}
		rec := d.closedTools[i]
		if fc.ID != "" || rec.rawID != "" {
			if fc.ID != rec.rawID || fc.Name != rec.name {
				return false
			}
			continue
		}
		if fc.Name != rec.name {
			return false
		}
		argStr, isFrag, err := extractStreamCallArgs(fc.Args)
		if err != nil || isFrag || argStr != rec.args {
			return false
		}
	}
	return true
}

// processSingleStreamPart advances d's open part state for one validated wirePart.
func (d *StreamDecoder) processSingleStreamPart(
	events *[]ir.Event,
	wp wirePart,
	trimmed []byte,
	firstAfterClosedTrim bool,
) error {
	branches := 0
	if wp.Text != nil {
		branches++
	}
	if wp.InlineData != nil {
		branches++
	}
	if wp.FileData != nil {
		branches++
	}
	if wp.FunctionCall != nil {
		branches++
	}
	if wp.FunctionResponse != nil {
		return errors.New("functionResponse is not allowed in model stream output")
	}
	if branches > 1 {
		return errors.New("stream part must not set multiple content union branches")
	}

	if branches == 0 {
		if wp.Thought {
			empty := ""
			wp.Text = &empty
			return d.processStreamThought(events, wp)
		}
		if err := d.closeCurrentOpenPart(events); err != nil {
			return err
		}
		p, _, err := decodeOpaquePart(trimmed, wp.Unknown)
		if err != nil {
			return err
		}
		d.pushAtomicPart(events, p, p)
		return nil
	}

	switch {
	case wp.Text != nil && wp.Thought:
		return d.processStreamThought(events, wp)

	case wp.Text != nil:
		return d.processStreamText(events, wp)

	case wp.FunctionCall != nil:
		if wp.Thought {
			return errors.New("functionCall part cannot set thought=true")
		}
		return d.processStreamFunctionCall(events, wp, firstAfterClosedTrim)

	case wp.InlineData != nil:
		if err := d.closeCurrentOpenPart(events); err != nil {
			return err
		}
		p, err := decodeInlineDataPart(wp)
		if err != nil {
			return err
		}
		skeleton := ir.Part{
			Kind: ir.PartMedia,
			Media: &ir.Media{
				Type:   p.Media.Type,
				MIME:   p.Media.MIME,
				Source: p.Media.Source,
			},
		}
		d.pushAtomicPart(events, skeleton, p)
		return nil

	case wp.FileData != nil:
		if err := d.closeCurrentOpenPart(events); err != nil {
			return err
		}
		p, err := decodeFileDataPart(wp)
		if err != nil {
			return err
		}
		skeleton := ir.Part{
			Kind: ir.PartMedia,
			Media: &ir.Media{
				Type:   p.Media.Type,
				MIME:   p.Media.MIME,
				Source: p.Media.Source,
			},
		}
		d.pushAtomicPart(events, skeleton, p)
		return nil

	default:
		return errors.New("unreachable stream part branch")
	}
}

// processStreamThought appends incremental thought deltas onto an open
// PartReasoning part or opens a fresh PartReasoning when switching channels.
func (d *StreamDecoder) processStreamThought(events *[]ir.Event, wp wirePart) error {
	if d.openKind != openThought {
		if err := d.closeCurrentOpenPart(events); err != nil {
			return err
		}
		d.openKind = openThought
		d.seenThinking = ""
		d.openSig = ""
		d.openUnknown = nil
		slot := d.allocatePartSlot()
		startPart := ir.Part{
			Kind:      ir.PartReasoning,
			Reasoning: &ir.Reasoning{Summary: true},
		}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartStart,
			Index: slot,
			Part:  &startPart,
		})...)
	}

	delta, updatedSeen := computeGeminiTextDelta(d.seenThinking, *wp.Text)
	d.seenThinking = updatedSeen
	if wp.ThoughtSignature != "" {
		d.openSig = wp.ThoughtSignature
	}
	if len(wp.Unknown) > 0 && len(d.openUnknown) == 0 {
		d.openUnknown = cloneValueMap(wp.Unknown)
	}
	if delta != "" {
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartDelta,
			Index: d.activeSlot,
			Delta: &ir.Delta{Text: delta},
		})...)
	}
	return nil
}

// processStreamText appends incremental visible text deltas onto an open
// PartText part or opens a fresh PartText when switching channels.
func (d *StreamDecoder) processStreamText(events *[]ir.Event, wp wirePart) error {
	if d.openKind != openText {
		if err := d.closeCurrentOpenPart(events); err != nil {
			return err
		}
		d.openKind = openText
		d.seenText = ""
		d.openSig = ""
		d.openUnknown = nil
		slot := d.allocatePartSlot()
		startPart := ir.Part{Kind: ir.PartText}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartStart,
			Index: slot,
			Part:  &startPart,
		})...)
	}

	delta, updatedSeen := computeGeminiTextDelta(d.seenText, *wp.Text)
	d.seenText = updatedSeen
	if wp.ThoughtSignature != "" {
		d.openSig = wp.ThoughtSignature
	}
	if len(wp.Unknown) > 0 && len(d.openUnknown) == 0 {
		d.openUnknown = cloneValueMap(wp.Unknown)
	}
	if delta != "" {
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartDelta,
			Index: d.activeSlot,
			Delta: &ir.Delta{Text: delta},
		})...)
	}
	return nil
}

// processStreamFunctionCall reconciles incoming functionCall frames against
// d.activeTool so cumulative replays and string-fragmented arguments merge cleanly
// while unnamed parallel calls to the same function stay distinct (d91aacd8e).
func (d *StreamDecoder) processStreamFunctionCall(
	events *[]ir.Event,
	wp wirePart,
	firstAfterClosedTrim bool,
) error {
	fc := wp.FunctionCall
	if strings.TrimSpace(fc.Name) == "" {
		return errors.New("functionCall requires non-empty name")
	}
	argChunk, isFrag, err := extractStreamCallArgs(fc.Args)
	if err != nil {
		return err
	}

	if d.openKind == openTool && d.activeTool != nil {
		if d.continuesActiveTool(fc, argChunk, isFrag, firstAfterClosedTrim) {
			delta := computeToolArgDelta(d.activeTool, argChunk, isFrag)
			if wp.ThoughtSignature != "" {
				d.activeTool.sig = wp.ThoughtSignature
			}
			if delta != "" {
				*events = append(*events, d.seq.Push(ir.Event{
					Kind:  ir.EventPartDelta,
					Index: d.activeSlot,
					Delta: &ir.Delta{Arguments: delta},
				})...)
			}
			return nil
		}
	}

	if err := d.closeCurrentOpenPart(events); err != nil {
		return err
	}

	callID := fc.ID
	if callID == "" {
		d.namelessCallSeq++
		callID = d.runtime.NextID("call_", fmt.Sprintf("call_%d", d.namelessCallSeq))
	}
	partUnknown := cloneValueMap(wp.Unknown)
	callUnknown := cloneValueMap(fc.Unknown)

	d.openKind = openTool
	d.sawToolCall = true
	d.activeTool = &toolRecord{
		rawID:       fc.ID,
		callID:      callID,
		name:        fc.Name,
		args:        argChunk,
		sig:         wp.ThoughtSignature,
		fragmented:  isFrag,
		partUnknown: partUnknown,
		callUnknown: callUnknown,
	}

	slot := d.allocatePartSlot()
	startPart := ir.Part{
		Kind: ir.PartToolCall,
		Call: &ir.ToolCall{
			CallID: callID,
			Tool:   ir.ToolRef{Kind: ir.ToolFunction, Name: fc.Name},
		},
	}
	*events = append(*events, d.seq.Push(ir.Event{
		Kind:  ir.EventPartStart,
		Index: slot,
		Part:  &startPart,
	})...)
	if argChunk != "" {
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartDelta,
			Index: slot,
			Delta: &ir.Delta{Arguments: argChunk},
		})...)
	}
	return nil
}

// continuesActiveTool reports whether fc extends or replays d.activeTool rather
// than starting a distinct parallel tool invocation.
func (d *StreamDecoder) continuesActiveTool(
	fc *wireFunctionCall,
	argChunk string,
	isFrag bool,
	firstAfterClosedTrim bool,
) bool {
	act := d.activeTool
	if fc.ID != "" || act.rawID != "" {
		return fc.ID == act.rawID && fc.Name == act.name
	}
	if fc.Name != act.name {
		return false
	}
	// String-fragmented args extend the active nameless call across frames.
	if act.fragmented || isFrag {
		return true
	}
	// Only the leading nameless call of a new frame can replay the open snapshot;
	// subsequent nameless calls in the same frame are distinct parallel calls (d91aacd8e).
	return firstAfterClosedTrim && argChunk == act.args
}

// computeToolArgDelta updates rec.args with incomingChunk and returns only the
// newly arrived argument characters to emit on EventPartDelta.
func computeToolArgDelta(rec *toolRecord, incomingChunk string, isFrag bool) string {
	if isFrag {
		rec.fragmented = true
		rec.args += incomingChunk
		return incomingChunk
	}
	if incomingChunk == "" || incomingChunk == rec.args {
		return ""
	}
	if rec.args == "" {
		rec.args = incomingChunk
		return incomingChunk
	}
	if strings.HasPrefix(incomingChunk, rec.args) {
		delta := incomingChunk[len(rec.args):]
		rec.args = incomingChunk
		return delta
	}
	return ""
}

// extractStreamCallArgs parses rawArgs as omitted ("", false), a JSON string
// fragment (frag, true), or a compacted JSON object (obj, false). Arrays, numbers,
// booleans, or malformed JSON values return an error immediately.
func extractStreamCallArgs(rawArgs jsontext.Value) (string, bool, error) {
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false, nil
	}
	if trimmed[0] == '"' {
		var frag string
		if err := unmarshalJSONValue(trimmed, &frag); err != nil {
			return "", false, fmt.Errorf("decode streamed functionCall.args string: %w", err)
		}
		return frag, true, nil
	}
	if !isValidSingleJSONObject(trimmed) {
		return "", false, errors.New("functionCall.args must be a JSON object or streamed JSON string")
	}
	return string(compactRawJSON(trimmed)), false, nil
}

// flushNormalCompletion appends any pending grounding footer and closes the
// active part prior to emitting EventResponseEnd.
func (d *StreamDecoder) flushNormalCompletion(events *[]ir.Event) error {
	footer, anns := d.grounding.format()
	if footer != "" || len(anns) > 0 {
		if d.openKind == openText {
			if footer != "" {
				d.seenText += footer
				*events = append(*events, d.seq.Push(ir.Event{
					Kind:  ir.EventPartDelta,
					Index: d.activeSlot,
					Delta: &ir.Delta{Text: footer},
				})...)
			}
			return d.closeTextPartWithAnnotations(events, anns)
		}
		if err := d.closeCurrentOpenPart(events); err != nil {
			return err
		}
		slot := d.allocatePartSlot()
		startPart := ir.Part{Kind: ir.PartText}
		endPart := ir.Part{
			Kind:        ir.PartText,
			Text:        footer,
			Annotations: anns,
		}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartStart,
			Index: slot,
			Part:  &startPart,
		})...)
		if footer != "" {
			*events = append(*events, d.seq.Push(ir.Event{
				Kind:  ir.EventPartDelta,
				Index: slot,
				Delta: &ir.Delta{Text: footer},
			})...)
		}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartEnd,
			Index: slot,
			Part:  &endPart,
		})...)
		return nil
	}
	return d.closeCurrentOpenPart(events)
}

// closeCurrentOpenPart finalizes d's currently open text, thought, or tool part
// and validates that completed tool arguments form a single JSON object.
func (d *StreamDecoder) closeCurrentOpenPart(events *[]ir.Event) error {
	switch d.openKind {
	case openNone:
		return nil

	case openText:
		return d.closeTextPartWithAnnotations(events, nil)

	case openThought:
		var segs []string
		if d.seenThinking != "" {
			segs = []string{d.seenThinking}
		}
		var tok *ir.ReplayToken
		if d.openSig != "" {
			tok = &ir.ReplayToken{Data: d.openSig}
		}
		endPart := ir.Part{
			Kind: ir.PartReasoning,
			Reasoning: &ir.Reasoning{
				Segments: segs,
				Summary:  true,
				Token:    tok,
			},
			Extra: toExtra(d.openUnknown),
		}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartEnd,
			Index: d.activeSlot,
			Part:  &endPart,
		})...)
		d.openKind = openNone
		d.seenThinking = ""
		d.openSig = ""
		d.openUnknown = nil
		return nil

	case openTool:
		rec := d.activeTool
		slot := d.activeSlot
		d.openKind = openNone
		d.activeTool = nil
		if rec == nil {
			return nil
		}
		finalArgs := rec.args
		if strings.TrimSpace(finalArgs) == "" {
			finalArgs = "{}"
		} else if !isValidSingleJSONObject([]byte(finalArgs)) {
			// Close the open Sequencer slot as Incomplete=true before returning an
			// error so Close(nil) or Decode error paths leave Sequencer consistent.
			d.reopenAndCloseIncompleteTool(events, slot, rec)
			return errors.New("streamed functionCall.args is not a valid JSON object")
		} else if !rec.fragmented {
			finalArgs = string(compactRawJSON(jsontext.Value(finalArgs)))
		}
		rec.args = finalArgs
		d.closedTools = append(d.closedTools, *rec)

		var tok *ir.ReplayToken
		if rec.sig != "" {
			tok = &ir.ReplayToken{Data: rec.sig}
		}
		unknown, err := mergeNestedPartUnknown(rec.partUnknown, "", "functionCall", rec.callUnknown)
		if err != nil {
			return err
		}
		endPart := ir.Part{
			Kind: ir.PartToolCall,
			Call: &ir.ToolCall{
				CallID:    rec.callID,
				Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: rec.name},
				Arguments: finalArgs,
				Token:     tok,
			},
			Extra: toExtra(unknown),
		}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartEnd,
			Index: slot,
			Part:  &endPart,
		})...)
		return nil

	default:
		d.openKind = openNone
		return nil
	}
}

// reopenAndCloseIncompleteTool closes slot inside d.seq as an Incomplete tool call
// when fragmented JSON argument validation fails or the stream aborts mid-call.
func (d *StreamDecoder) reopenAndCloseIncompleteTool(events *[]ir.Event, slot int, rec *toolRecord) {
	if !d.seq.HasOpenParts() {
		return
	}
	var tok *ir.ReplayToken
	if rec.sig != "" {
		tok = &ir.ReplayToken{Data: rec.sig}
	}
	endPart := ir.Part{
		Kind: ir.PartToolCall,
		Call: &ir.ToolCall{
			CallID:     rec.callID,
			Tool:       ir.ToolRef{Kind: ir.ToolFunction, Name: rec.name},
			Arguments:  rec.args,
			Token:      tok,
			Incomplete: true,
		},
	}
	*events = append(*events, d.seq.Push(ir.Event{
		Kind:  ir.EventPartEnd,
		Index: slot,
		Part:  &endPart,
	})...)
}

// closeTextPartWithAnnotations closes the open PartText with optional grounding annotations.
func (d *StreamDecoder) closeTextPartWithAnnotations(events *[]ir.Event, anns []ir.Annotation) error {
	unknown := cloneValueMap(d.openUnknown)
	if d.openSig != "" {
		sigRaw, err := marshalDeterministic(d.openSig)
		if err != nil {
			return err
		}
		unknown = insertRawMember(unknown, "thoughtSignature", jsontext.Value(sigRaw))
	}
	endPart := ir.Part{
		Kind:        ir.PartText,
		Text:        d.seenText,
		Annotations: anns,
		Extra:       toExtra(unknown),
	}
	*events = append(*events, d.seq.Push(ir.Event{
		Kind:  ir.EventPartEnd,
		Index: d.activeSlot,
		Part:  &endPart,
	})...)
	d.openKind = openNone
	d.seenText = ""
	d.openSig = ""
	d.openUnknown = nil
	return nil
}

// abortOpenPartForError closes any open part inside d.seq before emitting a
// terminal EventError, marking interrupted tool calls with Incomplete=true.
func (d *StreamDecoder) abortOpenPartForError(events *[]ir.Event) {
	if !d.seq.HasOpenParts() {
		d.openKind = openNone
		d.activeTool = nil
		return
	}
	switch d.openKind {
	case openText:
		_ = d.closeTextPartWithAnnotations(events, nil)
	case openThought:
		var segs []string
		if d.seenThinking != "" {
			segs = []string{d.seenThinking}
		}
		var tok *ir.ReplayToken
		if d.openSig != "" {
			tok = &ir.ReplayToken{Data: d.openSig}
		}
		endPart := ir.Part{
			Kind: ir.PartReasoning,
			Reasoning: &ir.Reasoning{
				Segments: segs,
				Summary:  true,
				Token:    tok,
			},
			Extra: toExtra(d.openUnknown),
		}
		*events = append(*events, d.seq.Push(ir.Event{
			Kind:  ir.EventPartEnd,
			Index: d.activeSlot,
			Part:  &endPart,
		})...)
	case openTool:
		if d.activeTool != nil {
			d.reopenAndCloseIncompleteTool(events, d.activeSlot, d.activeTool)
		}
	}
	d.openKind = openNone
	d.activeTool = nil
}

// computeGeminiTextDelta ports NativeComputeGeminiTextDelta: stripping trailing
// NUL padding bytes, suppressing exact cumulative replays, extracting suffixes
// when incoming extends seen as a cumulative snapshot, and treating disjoint
// chunks as incremental text additions.
func computeGeminiTextDelta(seen, incoming string) (string, string) {
	cleaned := strings.TrimRight(incoming, "\x00")
	if cleaned == "" {
		return "", seen
	}
	if seen == "" {
		return cleaned, cleaned
	}
	if cleaned == seen {
		return "", seen
	}
	if strings.HasPrefix(cleaned, seen) {
		return cleaned[len(seen):], cleaned
	}
	// Duplicate leading snapshots shrunk by compatible proxies emit no new text
	// without regressing the already emitted seen prefix.
	if strings.HasPrefix(seen, cleaned) && len(cleaned) >= 16 {
		return "", seen
	}
	return cleaned, seen + cleaned
}
