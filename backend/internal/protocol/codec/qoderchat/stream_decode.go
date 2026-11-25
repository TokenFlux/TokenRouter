package qoderchat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// stream_decode.go decodes wrapped Qoder SSE frames and buffered JSON
// envelopes into canonical sequential IR event streams and ir.Response values.
// Qoder SSE payloads wrap stringified JSON bodies inside outer status envelopes,
// mixing OpenAI choice deltas, Anthropic-shaped content_block_delta and
// tool_use_* envelopes, text-encoded XML/JSON/DSML tool calls, drifted parallel
// tool indices, and replaceable "{}" argument placeholders.
//
// Validating outer status envelopes and wirejson usage trees before mutating
// decoder state ensures failed frames return typed *qoder.APIError or syntax
// errors without leaving dangling open IR parts. Active tool call fragments
// coalesce inside toolCallAccumulator until visible text, reasoning, usage
// completion, or stream closure flushes completed sequential PartToolCall events
// satisfying all seven ir.ValidateStream invariants.

const (
	// maxSparseToolIndex caps pre-allocated tool call slots when an upstream
	// frame supplies an explicit non-sequential index, falling back to compact
	// slot binding above this threshold so adversarial indices cannot exhaust memory.
	maxSparseToolIndex = 64
)

// toolCallSlotState holds merged identity and JSON arguments for one accumulated tool call slot.
type toolCallSlotState struct {
	id        string // resolved or synthesized call identifier
	toolType  string // normalized tool kind ("function")
	name      string // normalized function name
	arguments string // merged JSON argument text
}

// toolCallAccumulator merges incremental tool call fragments across index drift,
// reused wire indices, unindexed parallel completions, and "{}" placeholders.
type toolCallAccumulator struct {
	calls               []toolCallSlotState // ordered accumulated call slots
	slotByUpstreamIndex map[int]int         // latest upstream index -> calls slot index
}

// StreamDecoder incrementally translates upstream Qoder SSE frames into
// sequential ir.Event slices satisfying ir.ValidateStream.
type StreamDecoder struct {
	textTransformer textToolCallTransformer // stateful XML/JSON/DSML text-call recognizer
	toolAcc         toolCallAccumulator     // stateful parallel tool call assembler
	started         bool                    // whether EventResponseStart has been emitted
	sawTermination  bool                    // whether [DONE], message_stop, or finish_reason arrived
	done            bool                    // whether a terminal IR event has been emitted
	nextPartIndex   int                     // next sequential zero-based IR part index
	openKind        ir.PartKind             // active open part kind ("", PartText, or PartReasoning)
	openText        strings.Builder         // accumulated text for the currently open part
	finishReason    ir.FinishReason         // mapped finish reason from choice finish_reason
	emittedToolCall bool                    // whether at least one PartToolCall was emitted
	mergedUsage     *ir.Usage               // latest monotonically merged usage snapshot
}

// NewStreamDecoder allocates an isolated stateful StreamDecoder for one Qoder SSE stream.
func NewStreamDecoder() *StreamDecoder {
	return &StreamDecoder{}
}

// NewStreamDecoder allocates a fresh Qoder StreamDecoder on Codec.
func (Codec) NewStreamDecoder() *StreamDecoder {
	return NewStreamDecoder()
}

// DecodeResponse parses either a multi-frame Qoder SSE byte buffer or a single
// wrapped/unwrapped Qoder JSON response body into a validated *ir.Response.
// Wrapped upstream error statuses, malformed JSON, or truncated tool arguments
// return a non-nil error.
func DecodeResponse(body []byte) (*ir.Response, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("qoderchat: empty response body")
	}

	if looksLikeSSEStream(trimmed) {
		return decodeSSEBytesToResponse(trimmed)
	}

	innerBytes, err := unwrapBufferedJSONBody(trimmed)
	if err != nil {
		return nil, err
	}
	wrappedFrame, err := marshalDeterministic(wireSSEWrapper{Body: string(innerBytes)})
	if err != nil {
		return nil, err
	}

	dec := NewStreamDecoder()
	var acc ir.Accumulator
	events, err := dec.Decode(sse.Frame{Data: wrappedFrame})
	if err != nil {
		return nil, err
	}
	acc.Add(events...)
	doneEvents, err := dec.Decode(sse.Frame{Data: []byte("[DONE]")})
	if err != nil {
		return nil, err
	}
	acc.Add(doneEvents...)
	acc.Add(dec.Close(nil)...)

	if streamErr := acc.StreamError(); streamErr != nil {
		return nil, fmt.Errorf("qoderchat: %s", streamErr.Message)
	}
	resp := acc.Response()
	if err := ir.ValidateResponse(resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// DecodeResponse delegates to the package-level DecodeResponse function on Codec.
func (Codec) DecodeResponse(body []byte) (*ir.Response, error) {
	return DecodeResponse(body)
}

// MergeToolArguments combines incremental Qoder tool argument fragments while
// treating an empty JSON object "{}" on either side as a replaceable setup
// placeholder rather than concatenating "{}{...}". Blank deltas leave existing
// arguments unchanged, and non-placeholder fragments concatenate in arrival order.
func MergeToolArguments(existing, delta string) string {
	if delta == "" {
		return existing
	}
	if existing == "" {
		return delta
	}
	if strings.TrimSpace(delta) == "{}" {
		return existing
	}
	if strings.TrimSpace(existing) == "{}" {
		return delta
	}
	return existing + delta
}

// Decode parses one Qoder SSE frame into zero or more sequential IR events.
// Empty heartbeat frames or frames arriving after stream termination return
// (nil, nil).
//
// Outer status envelopes and wirejson usage trees validate before any open part
// or tool accumulator state mutates on d. Malformed JSON, duplicate usage keys,
// or wrapped HTTP >= 400 error payloads therefore return an error (including
// *qoder.APIError) while leaving d ready for a clean terminal Close(err) flush.
func (d *StreamDecoder) Decode(frame sse.Frame) ([]ir.Event, error) {
	if d.done {
		return nil, nil
	}
	trimmed := bytes.TrimSpace(frame.Data)
	// Empty SSE data lines represent Qoder keepalive heartbeats rather than malformed
	// envelopes, so consume them silently without interrupting active stream state.
	if len(trimmed) == 0 {
		return nil, nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		d.sawTermination = true
		return d.finalizeNormal(), nil
	}

	var wrapper wireSSEWrapper
	if err := unmarshalPermissive(trimmed, &wrapper); err != nil {
		return nil, fmt.Errorf("qoderchat: decode SSE wrapper: %w", err)
	}
	if statusCode := parseWrapperStatus(wrapper); statusCode >= 400 {
		return nil, parseWrappedAPIError(wrapper, statusCode)
	}
	if wrapper.Body == "" {
		return nil, nil
	}
	if wrapper.Body == "[DONE]" {
		d.sawTermination = true
		return d.finalizeNormal(), nil
	}

	bodyBytes := []byte(wrapper.Body)
	if err := wirejson.ValidateUsageEnvelope(bodyBytes); err != nil {
		return nil, fmt.Errorf("qoderchat: invalid SSE inner JSON: %w", err)
	}
	var inner wireSSEInner
	if err := unmarshalPermissive(bodyBytes, &inner); err != nil {
		return nil, fmt.Errorf("qoderchat: decode SSE inner: %w", err)
	}

	rawObs, sawFinish, finishReason := extractInnerObservations(inner)
	if sawFinish {
		d.sawTermination = true
		d.finishReason = finishReason
	}

	var events []ir.Event
	for _, raw := range rawObs {
		normalized := d.textTransformer.append(raw)
		for _, obs := range normalized {
			if d.done {
				break
			}
			events = append(events, d.applyObservation(obs)...)
		}
		if d.done {
			break
		}
	}
	return events, nil
}

// Close flushes buffered text-tool suffixes, open text/reasoning parts, and
// accumulated tool calls at SSE stream EOF. Repeated calls after a terminal
// event return nil immediately.
//
// When cause is nil and an explicit [DONE], message_stop, or choice finish_reason
// arrived with syntactically valid tool arguments, Close emits EventResponseEnd.
// Silent truncation before any protocol termination marker or non-nil transport
// causes close open parts (marking unfinished tool calls Incomplete=true) before
// appending a terminal EventError.
func (d *StreamDecoder) Close(cause error) []ir.Event {
	if d.done {
		return nil
	}
	if cause == nil && d.sawTermination {
		return d.finalizeNormal()
	}

	var events []ir.Event
	for _, obs := range d.textTransformer.flush() {
		if obs.kind == obsDone {
			continue
		}
		events = append(events, d.applyObservation(obs)...)
	}
	events = append(events, d.ensureStarted()...)
	events = append(events, d.closeOpenPart()...)
	toolEvents, _ := d.flushToolCalls(true)
	events = append(events, toolEvents...)

	msg := "qoder stream ended before terminal marker"
	if cause != nil {
		msg = cause.Error()
		if strings.TrimSpace(msg) == "" {
			msg = "qoder stream read error"
		}
	}
	events = append(events, ir.Event{
		Kind: ir.EventError,
		Err: &ir.StreamError{
			Code:    "stream_error",
			Message: msg,
		},
	})
	d.done = true
	return events
}

// finalizeNormal flushes remaining buffered text and tool calls on normal
// protocol completion, emitting EventError if any assembled tool call carries
// malformed or truncated JSON arguments and EventResponseEnd otherwise.
func (d *StreamDecoder) finalizeNormal() []ir.Event {
	if d.done {
		return nil
	}
	var events []ir.Event
	for _, obs := range d.textTransformer.flush() {
		if obs.kind == obsDone {
			continue
		}
		events = append(events, d.applyObservation(obs)...)
	}
	events = append(events, d.ensureStarted()...)
	events = append(events, d.closeOpenPart()...)

	toolEvents, hasInvalidTool := d.flushToolCalls(false)
	events = append(events, toolEvents...)
	if hasInvalidTool {
		events = append(events, ir.Event{
			Kind: ir.EventError,
			Err: &ir.StreamError{
				Code:    "malformed_tool_arguments",
				Message: "malformed qoder tool arguments",
			},
		})
		d.done = true
		return events
	}

	reason := d.finishReason
	if reason == "" {
		reason = ir.FinishStop
	}
	if d.emittedToolCall {
		reason = ir.FinishToolCalls
	}
	events = append(events, ir.Event{
		Kind:   ir.EventResponseEnd,
		Finish: &ir.Finish{Reason: reason},
	})
	d.done = true
	return events
}

// applyObservation advances d's open part, tool accumulator, or usage state for
// one normalized observation and returns any immediately ready IR events.
func (d *StreamDecoder) applyObservation(obs rawObservation) []ir.Event {
	switch obs.kind {
	case obsText:
		if obs.text == "" {
			return nil
		}
		var events []ir.Event
		events = append(events, d.ensureStarted()...)
		if d.toolAcc.hasPending() {
			toolEvents, invalid := d.flushToolCalls(false)
			events = append(events, toolEvents...)
			if invalid {
				events = append(events, ir.Event{
					Kind: ir.EventError,
					Err: &ir.StreamError{
						Code:    "malformed_tool_arguments",
						Message: "malformed qoder tool arguments",
					},
				})
				d.done = true
				return events
			}
		}
		if d.openKind != ir.PartText {
			events = append(events, d.closeOpenPart()...)
			events = append(events, ir.Event{
				Kind:  ir.EventPartStart,
				Index: d.nextPartIndex,
				Part:  &ir.Part{Kind: ir.PartText},
			})
			d.openKind = ir.PartText
			d.openText.Reset()
		}
		_, _ = d.openText.WriteString(obs.text)
		events = append(events, ir.Event{
			Kind:  ir.EventPartDelta,
			Index: d.nextPartIndex,
			Delta: &ir.Delta{Text: obs.text},
		})
		return events

	case obsReasoning:
		if obs.text == "" {
			return nil
		}
		var events []ir.Event
		events = append(events, d.ensureStarted()...)
		if d.toolAcc.hasPending() {
			toolEvents, invalid := d.flushToolCalls(false)
			events = append(events, toolEvents...)
			if invalid {
				events = append(events, ir.Event{
					Kind: ir.EventError,
					Err: &ir.StreamError{
						Code:    "malformed_tool_arguments",
						Message: "malformed qoder tool arguments",
					},
				})
				d.done = true
				return events
			}
		}
		if d.openKind != ir.PartReasoning {
			events = append(events, d.closeOpenPart()...)
			events = append(events, ir.Event{
				Kind:  ir.EventPartStart,
				Index: d.nextPartIndex,
				Part:  &ir.Part{Kind: ir.PartReasoning, Reasoning: &ir.Reasoning{}},
			})
			d.openKind = ir.PartReasoning
			d.openText.Reset()
		}
		_, _ = d.openText.WriteString(obs.text)
		events = append(events, ir.Event{
			Kind:  ir.EventPartDelta,
			Index: d.nextPartIndex,
			Delta: &ir.Delta{Text: obs.text},
		})
		return events

	case obsToolCall:
		var events []ir.Event
		events = append(events, d.ensureStarted()...)
		events = append(events, d.closeOpenPart()...)
		d.toolAcc.appendDelta(obs)
		return events

	case obsUsage:
		var events []ir.Event
		events = append(events, d.ensureStarted()...)
		merged := mergeUsageSample(d.mergedUsage, obs.usage)
		d.mergedUsage = merged
		events = append(events, ir.Event{
			Kind:  ir.EventUsage,
			Usage: merged.Clone(),
		})
		return events

	case obsDone:
		d.sawTermination = true
		return d.finalizeNormal()

	default:
		return nil
	}
}

// ensureStarted emits the single leading EventResponseStart when not yet sent.
func (d *StreamDecoder) ensureStarted() []ir.Event {
	if d.started {
		return nil
	}
	d.started = true
	return []ir.Event{{
		Kind:     ir.EventResponseStart,
		Response: &ir.ResponseMeta{},
	}}
}

// closeOpenPart closes the currently open PartText or PartReasoning slot and
// advances d.nextPartIndex. When no part is open, it returns nil.
func (d *StreamDecoder) closeOpenPart() []ir.Event {
	switch d.openKind {
	case ir.PartText:
		part := ir.Part{
			Kind: ir.PartText,
			Text: d.openText.String(),
		}
		idx := d.nextPartIndex
		d.openKind = ""
		d.openText.Reset()
		d.nextPartIndex++
		return []ir.Event{{
			Kind:  ir.EventPartEnd,
			Index: idx,
			Part:  &part,
		}}

	case ir.PartReasoning:
		var segs []string
		if txt := d.openText.String(); txt != "" {
			segs = []string{txt}
		}
		part := ir.Part{
			Kind:      ir.PartReasoning,
			Reasoning: &ir.Reasoning{Segments: segs},
		}
		idx := d.nextPartIndex
		d.openKind = ""
		d.openText.Reset()
		d.nextPartIndex++
		return []ir.Event{{
			Kind:  ir.EventPartEnd,
			Index: idx,
			Part:  &part,
		}}

	default:
		return nil
	}
}

// flushToolCalls drains accumulated slots from d.toolAcc into sequential
// PartToolCall start/delta/end triples and resets d.toolAcc. Empty accumulators
// return (nil, false) without advancing d.nextPartIndex.
//
// On normal flushes (forceIncomplete=false), unnamed slots or truncated JSON
// arguments mark the emitted call Incomplete=true and report hasInvalid=true so
// the caller terminates with EventError rather than violating ValidateStream's
// prohibition on incomplete calls inside EventResponseEnd streams.
func (d *StreamDecoder) flushToolCalls(forceIncomplete bool) ([]ir.Event, bool) {
	slots := d.toolAcc.drain()
	if len(slots) == 0 {
		return nil, false
	}

	var events []ir.Event
	hasInvalid := false

	for _, slot := range slots {
		name := strings.TrimSpace(slot.name)
		args := slot.arguments
		if name != "" {
			name, args = NormalizeToolCallNameAndArguments(name, args)
		}

		incomplete := forceIncomplete
		if name == "" {
			name = "unknown"
			incomplete = true
			hasInvalid = true
		}
		if strings.TrimSpace(args) == "" && !incomplete {
			args = "{}"
		}
		if !incomplete {
			if err := validateSingleJSONValue([]byte(args)); err != nil {
				incomplete = true
				hasInvalid = true
			}
		} else if validateSingleJSONValue([]byte(args)) != nil || strings.TrimSpace(slot.name) == "" {
			incomplete = true
		}

		idx := d.nextPartIndex
		d.nextPartIndex++
		callID := strings.TrimSpace(slot.id)
		if callID == "" {
			callID = derivedToolCallID(idx, name, args)
		}

		ref := ir.ToolRef{Kind: ir.ToolFunction, Name: name}
		events = append(events, ir.Event{
			Kind:  ir.EventPartStart,
			Index: idx,
			Part: &ir.Part{
				Kind: ir.PartToolCall,
				Call: &ir.ToolCall{
					CallID: callID,
					Tool:   ref,
				},
			},
		})
		if args != "" {
			events = append(events, ir.Event{
				Kind:  ir.EventPartDelta,
				Index: idx,
				Delta: &ir.Delta{Arguments: args},
			})
		}
		events = append(events, ir.Event{
			Kind:  ir.EventPartEnd,
			Index: idx,
			Part: &ir.Part{
				Kind: ir.PartToolCall,
				Call: &ir.ToolCall{
					CallID:     callID,
					Tool:       ref,
					Arguments:  args,
					Incomplete: incomplete,
				},
			},
		})
		if !incomplete {
			d.emittedToolCall = true
		}
	}
	return events, hasInvalid
}

// derivedToolCallID generates a deterministic "call_<24hex>" identifier when an
// upstream Qoder tool call omits id, tool_call_id, and call_id.
func derivedToolCallID(partIndex int, name, args string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "qoder_call:%d:%s:%s", partIndex, name, args))
	return "call_" + hex.EncodeToString(sum[:12])
}

// hasPending reports whether any non-empty tool call slot is buffered in a.
func (a *toolCallAccumulator) hasPending() bool {
	for _, c := range a.calls {
		if c.id != "" || c.name != "" || c.arguments != "" {
			return true
		}
	}
	return false
}

// drain extracts all non-empty tool call slots in order and resets a.
func (a *toolCallAccumulator) drain() []toolCallSlotState {
	if len(a.calls) == 0 {
		return nil
	}
	out := make([]toolCallSlotState, 0, len(a.calls))
	for _, c := range a.calls {
		if c.id == "" && c.name == "" && c.arguments == "" {
			continue
		}
		out = append(out, c)
	}
	a.calls = nil
	clear(a.slotByUpstreamIndex)
	return out
}

// appendDelta merges one normalized obsToolCall fragment into its resolved slot,
// discarding empty function placeholders and unindexed argument-only fragments
// whose target is ambiguous across multiple active calls.
func (a *toolCallAccumulator) appendDelta(obs rawObservation) {
	if strings.TrimSpace(obs.toolName) != "" {
		obs.toolName, obs.arguments = NormalizeToolCallNameAndArguments(obs.toolName, obs.arguments)
	}
	if obs.toolCallID == "" && obs.toolName == "" && strings.TrimSpace(obs.arguments) == "" && obs.toolType != "" {
		return
	}
	// Discard argument-only fragments lacking ID, index, and name when multiple
	// calls are already active so stray fragments cannot corrupt a parallel call.
	if obs.toolCallID == "" && !obs.hasToolCallIndex && obs.toolName == "" && obs.arguments != "" && len(a.calls) > 1 {
		return
	}

	slot := a.resolveSlot(obs)
	for len(a.calls) <= slot {
		a.calls = append(a.calls, toolCallSlotState{toolType: "function"})
	}
	state := &a.calls[slot]
	if obs.toolCallID != "" {
		state.id = obs.toolCallID
	}
	if obs.toolType != "" {
		state.toolType = obs.toolType
	} else if state.toolType == "" {
		state.toolType = "function"
	}
	if obs.toolName != "" {
		state.name = obs.toolName
	}
	if obs.arguments != "" {
		state.arguments = MergeToolArguments(state.arguments, obs.arguments)
	}
	a.bindIndex(obs, slot)
}

// resolveSlot selects the target slot index for obs before mutating state,
// matching explicit call IDs ahead of bound upstream indices.
//
// Compatible Qoder streams can drift upstream indices across fragments of the
// same call ID or reuse index zero across sequential named parallel calls.
// Searching existing IDs first prevents splitting an established call, while
// completed non-placeholder JSON arguments in a reused slot allocate a fresh
// slot and indices at or above maxSparseToolIndex bind compactly to prevent
// adversarial memory allocation.
func (a *toolCallAccumulator) resolveSlot(obs rawObservation) int {
	if obs.toolCallID != "" {
		for i := range a.calls {
			if a.calls[i].id == obs.toolCallID {
				return i
			}
		}
	}
	if obs.hasToolCallIndex && obs.toolCallIndex >= 0 {
		if bound, ok := a.slotByUpstreamIndex[obs.toolCallIndex]; ok && bound >= 0 && bound < len(a.calls) {
			if obs.toolCallID == "" || a.calls[bound].id == "" || a.calls[bound].id == obs.toolCallID {
				if a.shouldStartNewInSlot(obs, bound) {
					return len(a.calls)
				}
				return bound
			}
			return len(a.calls)
		}
	}
	if obs.hasToolCallIndex && obs.toolCallIndex >= 0 && obs.toolCallID == "" && obs.toolName != "" {
		if obs.toolCallIndex < len(a.calls) {
			if a.shouldStartNewInSlot(obs, obs.toolCallIndex) {
				return len(a.calls)
			}
			return obs.toolCallIndex
		}
		if obs.toolCallIndex < maxSparseToolIndex {
			return obs.toolCallIndex
		}
		return len(a.calls)
	}
	if a.shouldStartImplicitCall(obs) {
		return len(a.calls)
	}
	if len(a.calls) > 0 {
		last := &a.calls[len(a.calls)-1]
		if obs.toolCallID == "" || last.id == "" || last.id == obs.toolCallID {
			return len(a.calls) - 1
		}
	}
	if obs.hasToolCallIndex && obs.toolCallIndex >= 0 && obs.toolCallIndex < maxSparseToolIndex {
		return obs.toolCallIndex
	}
	return len(a.calls)
}

// shouldStartImplicitCall reports whether an unindexed, ID-less named fragment
// begins a new call after a completed call in the final slot.
func (a *toolCallAccumulator) shouldStartImplicitCall(obs rawObservation) bool {
	if len(a.calls) == 0 || obs.toolCallID != "" || obs.hasToolCallIndex {
		return false
	}
	return a.shouldStartNewInSlot(obs, len(a.calls)-1)
}

// shouldStartNewInSlot reports whether obs begins a distinct named tool call
// inside an occupied slot whose prior call already has complete non-placeholder JSON.
func (a *toolCallAccumulator) shouldStartNewInSlot(obs rawObservation, slot int) bool {
	if slot < 0 || slot >= len(a.calls) || obs.toolCallID != "" || obs.toolName == "" {
		return false
	}
	existing := a.calls[slot]
	if existing.id == "" && existing.name == "" && existing.arguments == "" {
		return false
	}
	trimmedArgs := strings.TrimSpace(existing.arguments)
	if trimmedArgs != "" && trimmedArgs != "{}" && validateSingleJSONValue([]byte(trimmedArgs)) == nil {
		return true
	}
	return existing.name != "" && existing.arguments == "" && obs.arguments == ""
}

// bindIndex records the latest mapping from obs.toolCallIndex to slot.
func (a *toolCallAccumulator) bindIndex(obs rawObservation, slot int) {
	if !obs.hasToolCallIndex || obs.toolCallIndex < 0 || slot < 0 || slot >= len(a.calls) {
		return
	}
	if a.slotByUpstreamIndex == nil {
		a.slotByUpstreamIndex = make(map[int]int)
	}
	a.slotByUpstreamIndex[obs.toolCallIndex] = slot
}

// extractInnerObservations converts envelope events, choice deltas/messages, and
// usage objects on inner into ordered rawObservation entries alongside any
// choice finish_reason observation.
func extractInnerObservations(inner wireSSEInner) ([]rawObservation, bool, ir.FinishReason) {
	out := extractEnvelopeObservations(inner)
	hasFinalMessage := false
	sawFinish := false
	var finishReason ir.FinishReason

	for _, choice := range inner.Choices {
		delta := choice.Delta
		if delta.Content != "" {
			out = append(out, rawObservation{kind: obsText, text: delta.Content})
		}
		if delta.ReasoningContent != "" {
			out = append(out, rawObservation{kind: obsReasoning, text: delta.ReasoningContent})
		}
		out = appendWireToolCalls(out, delta.ToolCalls)

		msg := choice.Message
		if txt := extractMessageContentText(msg.Content); txt != "" {
			out = append(out, rawObservation{kind: obsText, text: txt})
		}
		if msg.ReasoningContent != "" {
			out = append(out, rawObservation{kind: obsReasoning, text: msg.ReasoningContent})
		}
		out = appendWireToolCalls(out, msg.ToolCalls)

		if choice.FinishReason != "" {
			sawFinish = true
			finishReason = mapFinishReason(choice.FinishReason)
			if messageHasPayload(msg) {
				hasFinalMessage = true
			}
		}
	}

	if sample, ok := decodeUsageSample(inner.Usage); ok {
		out = append(out, rawObservation{kind: obsUsage, usage: sample})
	}
	if hasFinalMessage {
		out = append(out, rawObservation{kind: obsDone})
	}
	return out, sawFinish, finishReason
}

// extractEnvelopeObservations converts Anthropic-like event/type envelopes on
// inner into rawObservation entries. Malformed optional envelope data is skipped
// so later valid stream observations continue decoding.
func extractEnvelopeObservations(inner wireSSEInner) []rawObservation {
	evType := firstNonEmptyString(inner.Event, inner.Type)
	if evType == "" {
		return nil
	}
	trimmedData := bytes.TrimSpace(inner.Data)

	switch evType {
	case "content_block_delta":
		if len(trimmedData) == 0 || trimmedData[0] != '{' {
			return nil
		}
		var delta wireSSEContentBlockDelta
		// Skip unreadable optional content_block_delta payloads so later valid SSE
		// observations on the stream continue decoding normally.
		if err := unmarshalPermissive(trimmedData, &delta); err != nil || delta.Text == "" {
			return nil
		}
		kind := obsText
		if delta.Type == "thinking_delta" {
			kind = obsReasoning
		}
		return []rawObservation{{kind: kind, text: delta.Text}}

	case "tool_use_start":
		if len(trimmedData) == 0 || trimmedData[0] != '{' {
			return nil
		}
		var start wireSSEToolUseStart
		// Skip unreadable optional tool_use_start payloads rather than aborting
		// subsequent valid text or choice observations in the stream.
		if err := unmarshalPermissive(trimmedData, &start); err != nil {
			return nil
		}
		obs := rawObservation{
			kind:       obsToolCall,
			toolCallID: firstNonEmptyString(start.ID, start.ToolCallID, start.CallID),
			toolType:   normalizeWireToolType(start.Type),
			toolName:   start.Name,
		}
		if idx := firstNonNilInt(start.Index, inner.Index); idx != nil {
			obs.toolCallIndex = *idx
			obs.hasToolCallIndex = true
		}
		return []rawObservation{obs}

	case "tool_use_delta", "tool_call_delta":
		if len(trimmedData) == 0 || trimmedData[0] != '{' {
			return nil
		}
		var delta wireSSEToolUseDelta
		// Skip unreadable optional tool_use_delta payloads so corrupted metadata
		// envelopes cannot overwrite established tool call slots.
		if err := unmarshalPermissive(trimmedData, &delta); err != nil {
			return nil
		}
		args := parseToolArgumentsRaw(delta.Arguments, delta.Input, delta.Parameters)
		obs := rawObservation{
			kind:       obsToolCall,
			toolCallID: firstNonEmptyString(delta.ID, delta.ToolCallID, delta.CallID),
			toolType:   normalizeWireToolType(delta.Type),
			toolName:   firstNonEmptyString(delta.Name, delta.ToolName),
			arguments:  args,
		}
		if obs.toolCallID == "" && obs.toolName == "" && strings.TrimSpace(obs.arguments) == "" && obs.toolType == "function" {
			return nil
		}
		if idx := firstNonNilInt(delta.Index, inner.Index); idx != nil {
			obs.toolCallIndex = *idx
			obs.hasToolCallIndex = true
		}
		return []rawObservation{obs}

	case "message_delta":
		if len(trimmedData) == 0 || trimmedData[0] != '{' {
			return nil
		}
		var delta wireSSEMessageDelta
		// Skip unreadable optional message_delta envelopes when no valid usage
		// sub-object can be extracted for token accounting.
		if err := unmarshalPermissive(trimmedData, &delta); err != nil {
			return nil
		}
		sample, ok := decodeUsageSample(delta.Usage)
		if !ok {
			return nil
		}
		return []rawObservation{{kind: obsUsage, usage: sample}}

	case "message_stop":
		return []rawObservation{{kind: obsDone}}

	default:
		return nil
	}
}

// appendWireToolCalls converts choice delta or message tool_calls entries into
// obsToolCall observations, skipping type-only function placeholders and
// assigning compact synthetic positions when multi-call arrays omit indices.
func appendWireToolCalls(out []rawObservation, calls []wireSSEToolCall) []rawObservation {
	syntheticIdx := 0
	for _, tc := range calls {
		args := parseToolArgumentsRaw(tc.Function.Arguments, tc.Arguments, tc.Input, tc.Parameters)
		id := firstNonEmptyString(tc.ID, tc.ToolCallID, tc.CallID)
		name := firstNonEmptyString(tc.Function.Name, tc.Name, tc.ToolName)
		toolType := normalizeWireToolType(tc.Type)
		if id == "" && name == "" && strings.TrimSpace(args) == "" && (strings.TrimSpace(tc.Type) == "" || toolType == "function") {
			continue
		}
		obs := rawObservation{
			kind:       obsToolCall,
			toolCallID: id,
			toolType:   toolType,
			toolName:   name,
			arguments:  args,
		}
		if tc.Index != nil {
			obs.toolCallIndex = *tc.Index
			obs.hasToolCallIndex = true
		} else if len(calls) > 1 {
			obs.toolCallIndex = syntheticIdx
			obs.hasToolCallIndex = true
		}
		out = append(out, obs)
		syntheticIdx++
	}
	return out
}

// decodeUsageSample parses a non-null Qoder usage JSON value into a
// parsedUsageSample, tolerating malformed detail sub-objects while keeping
// presence of prompt_tokens_details distinct from zero counts.
func decodeUsageSample(raw jsontext.Value) (parsedUsageSample, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return parsedUsageSample{}, false
	}
	var u wireSSEUsage
	// Malformed non-null usage values emit a zero-count observation rather than
	// aborting stream content delivery, matching QoderSSEUsage.UnmarshalJSON.
	if err := unmarshalPermissive(trimmed, &u); err != nil {
		return parsedUsageSample{}, true
	}

	prompt := parseFlexibleInt64(u.PromptTokens)
	if prompt == 0 {
		prompt = parseFlexibleInt64(u.InputTokens)
	}
	completion := parseFlexibleInt64(u.CompletionTokens)
	if completion == 0 {
		completion = parseFlexibleInt64(u.OutputTokens)
	}

	sample := parsedUsageSample{
		promptTokens:     max(prompt, 0),
		completionTokens: max(completion, 0),
	}
	ptTrim := bytes.TrimSpace(u.PromptTokensDetails)
	if len(ptTrim) > 0 && !bytes.Equal(ptTrim, []byte("null")) {
		sample.hasPromptDetails = true
		var pt wirePromptTokensDetails
		// Keep hasPromptDetails=true with zero cachedTokens when prompt_tokens_details
		// is non-object JSON, matching Qoder's detail-presence cache-splitting contract.
		if unmarshalPermissive(ptTrim, &pt) == nil {
			sample.cachedTokens = max(parseFlexibleInt64(pt.CachedTokens), 0)
		}
	}
	ctTrim := bytes.TrimSpace(u.CompletionTokensDetails)
	if len(ctTrim) > 0 && !bytes.Equal(ctTrim, []byte("null")) {
		sample.hasReasoningTokens = true
		var ct wireCompletionTokensDetails
		// Leave reasoningTokens at zero when completion_tokens_details fails object
		// decoding so primary prompt and completion counts still survive.
		if unmarshalPermissive(ctTrim, &ct) == nil {
			sample.reasoningTokens = max(parseFlexibleInt64(ct.ReasoningTokens), 0)
		}
	}
	return sample, true
}

// mergeUsageSample converts sample into disjoint ir.Usage buckets and merges
// sparse trailing observations onto prev without erasing earlier input or
// cache-read counts.
//
// Qoder reports total prompt_tokens inclusive of cached_tokens alongside an
// informational cacheable_tokens field that does not represent cache creation.
// Subtracting cached_tokens from prompt_tokens (clamped at zero) keeps Input and
// CacheRead disjoint with CacheWrite=0, while preserving prior positive prompt
// and cache_read counts when a tail message_delta frame reports output tokens alone.
func mergeUsageSample(prev *ir.Usage, sample parsedUsageSample) *ir.Usage {
	cur := &ir.Usage{
		Output: sample.completionTokens,
	}
	if sample.hasPromptDetails {
		// Qoder prompt_tokens includes cached_tokens; clamp uncached Input at zero
		// while keeping CacheWrite zero because cacheable_tokens is not a write count.
		cur.Input = max(sample.promptTokens-sample.cachedTokens, 0)
		cur.CacheRead = sample.cachedTokens
	} else {
		cur.Input = sample.promptTokens
	}
	if sample.hasReasoningTokens {
		cur.Reasoning = sample.reasoningTokens
	} else if prev != nil && cur.Output > 0 && prev.Reasoning > 0 && prev.Reasoning <= cur.Output {
		cur.Reasoning = prev.Reasoning
	}

	if prev == nil {
		return cur
	}
	if sample.promptTokens == 0 && (!sample.hasPromptDetails || sample.cachedTokens == 0) && cur.HasObservedTokens() {
		// Preserve previously observed prompt and cache_read counts when a trailing
		// message_delta or usage chunk reports completion tokens alone.
		cur.Input = prev.Input
		cur.CacheRead = prev.CacheRead
	} else if prev.CacheRead > 0 && cur.CacheRead == 0 && !sample.hasPromptDetails && cur.HasObservedTokens() {
		// Retain prior cache_read split when a later summary frame omits prompt_tokens_details
		// while repeating total prompt_tokens >= prev.CacheRead.
		if cur.Input >= prev.CacheRead {
			cur.Input -= prev.CacheRead
		}
		cur.CacheRead = prev.CacheRead
	}
	if cur.Output == 0 && prev.Output > 0 && (cur.Input > 0 || cur.CacheRead > 0) {
		cur.Output = prev.Output
		if cur.Reasoning == 0 {
			cur.Reasoning = prev.Reasoning
		}
	}
	return cur
}

// mapFinishReason maps a Qoder choice finish_reason label to its canonical ir.FinishReason.
func mapFinishReason(raw string) ir.FinishReason {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "stop", "end_turn":
		return ir.FinishStop
	case "length", "max_tokens":
		return ir.FinishLength
	case "tool_calls", "tool_use", "function_call":
		return ir.FinishToolCalls
	case "content_filter":
		return ir.FinishContentFilter
	default:
		return ir.FinishOther
	}
}

// looksLikeSSEStream reports whether trimmed begins with an SSE field prefix.
func looksLikeSSEStream(trimmed []byte) bool {
	return bytes.HasPrefix(trimmed, []byte("data:")) ||
		bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.HasPrefix(trimmed, []byte(":")) ||
		bytes.HasPrefix(trimmed, []byte("id:")) ||
		bytes.HasPrefix(trimmed, []byte("retry:"))
}

// decodeSSEBytesToResponse feeds raw SSE bytes through sse.Reader,
// StreamDecoder, and ir.Accumulator to build a validated *ir.Response.
func decodeSSEBytesToResponse(raw []byte) (*ir.Response, error) {
	reader := sse.NewReader(bytes.NewReader(raw))
	dec := NewStreamDecoder()
	var acc ir.Accumulator

	for reader.Scan() {
		events, decErr := dec.Decode(reader.Frame())
		if decErr != nil {
			acc.Add(dec.Close(decErr)...)
			return nil, decErr
		}
		acc.Add(events...)
	}
	if err := reader.Err(); err != nil {
		acc.Add(dec.Close(err)...)
		return nil, err
	}
	acc.Add(dec.Close(nil)...)
	if streamErr := acc.StreamError(); streamErr != nil {
		return nil, fmt.Errorf("qoderchat: %s", streamErr.Message)
	}
	resp := acc.Response()
	if err := ir.ValidateResponse(resp); err != nil {
		return nil, err
	}
	return resp, nil
}

// unwrapBufferedJSONBody resolves a buffered Qoder JSON response envelope,
// returning a *qoder.APIError when its effective status is >= 400 and falling
// back to trimmed raw bytes when no outer body field is present.
func unwrapBufferedJSONBody(trimmed []byte) ([]byte, error) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("qoderchat: response body is not a JSON object")
	}
	var wrapper wireJSONResponseWrapper
	// Buffered callers can supply either an outer {body, statusCode} wrapper or
	// a direct inner Qoder response object; fall back to trimmed when body is absent.
	if err := unmarshalPermissive(trimmed, &wrapper); err == nil && len(bytes.TrimSpace(wrapper.Body)) > 0 {
		statusCode := wrapper.StatusCodeValue
		if statusCode <= 0 {
			statusCode = parseStatusString(wrapper.StatusCode)
		}
		bodyTrim := bytes.TrimSpace(wrapper.Body)
		var innerStr string
		if bodyTrim[0] == '"' {
			if err := unmarshalPermissive(bodyTrim, &innerStr); err != nil {
				return nil, err
			}
		} else {
			innerStr = string(bodyTrim)
		}
		if statusCode >= 400 {
			return nil, parseWrappedAPIError(wireSSEWrapper{
				Body:            innerStr,
				StatusCode:      wrapper.StatusCode,
				StatusCodeValue: statusCode,
			}, statusCode)
		}
		return []byte(innerStr), nil
	}
	return trimmed, nil
}
