package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// tools_responses_stream.go restores lowered custom, search, and namespaced
// tool calls across native OpenAI Responses SSE frames while keeping contiguous
// sequence_number values and hosted-tool intermediate events intact.

// ResponsesToolStream restores lowered custom, search, and namespaced tool
// calls across native OpenAI Responses SSE frames while maintaining contiguous
// sequence_number values and hosted-tool intermediate events.
type ResponsesToolStream struct {
	tools       *ToolMap                             // immutable lowered tool identity map
	seenSeq     bool                                 // whether initial sequence_number was observed
	nextSeq     int64                                // next contiguous sequence_number to emit
	hasSeq      bool                                 // whether incoming events carry sequence_number
	calls       map[string]*responsesActiveProxyCall // item_id or call_id -> active proxy call
	byOutput    map[int]*responsesActiveProxyCall    // output_index -> active proxy call
	active      []*responsesActiveProxyCall          // open proxy calls in registration order
	semByOutput map[int]bool                         // output_index slots that already emitted Semantic=true
	semByItemID map[string]bool                      // item IDs that already emitted Semantic=true
}

// responsesActiveProxyCall tracks buffered arguments and client identity for
// one open custom or tool_search proxy output item.
type responsesActiveProxyCall struct {
	kind             string          // "custom" or "tool_search"
	upstreamName     string          // upstream proxy function name
	clientName       string          // restored client custom tool name
	clientNamespace  string          // restored client namespace when scoped
	callID           string          // correlation call identifier string
	itemID           string          // upstream output item ID
	clientItemID     string          // retyped ctc_ or tsc_ client item ID
	outputIdx        int             // output_index inside response.output
	hasOutputIdx     bool            // whether output_index was explicitly present
	sawAdded         bool            // whether response.output_item.added was emitted
	emittedInputDone bool            // whether custom_tool_call_input.done was emitted
	argBuf           strings.Builder // accumulated function argument fragments
}

// NewResponsesToolStream allocates a stateful native Responses SSE restorer
// initialized with a detached clone of tools. Nil or restoration-free tool maps
// pass incoming frames through while preserving Semantic and Terminal annotations.
func NewResponsesToolStream(tools *ToolMap) *ResponsesToolStream {
	return &ResponsesToolStream{
		tools:       tools.Clone(),
		calls:       make(map[string]*responsesActiveProxyCall),
		byOutput:    make(map[int]*responsesActiveProxyCall),
		semByOutput: make(map[int]bool),
		semByItemID: make(map[string]bool),
	}
}

// Write restores one native Responses SSE frame into zero, one, or multiple
// client SSE frames with updated Event headers and Semantic or Terminal flags.
// Blank lines return nil, while non-object keepalive or sentinel frames pass
// through as independent byte clones without failing stream translation.
//
// Proxy function_call_arguments deltas stay buffered until item closure, while
// unrelated output items, one-shot output_item.done payloads, and hosted-tool
// intermediate events retain exact Semantic flags and sequence_number values.
func (s *ResponsesToolStream) Write(frame sse.Frame) ([]sse.Frame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	// Pass [DONE] sentinels, non-JSON-object keepalive lines, and streams with no
	// active restorations through directly while stamping Semantic and Terminal flags.
	if bytes.Equal(trimmed, []byte("[DONE]")) || trimmed[0] != '{' || !isPermissiveJSONObject(trimmed) ||
		s == nil || !s.tools.HasRestorations() {
		evType, sem, term := s.annotateFrameSemantic(frame.Data, frame.Event)
		outEvent := frame.Event
		if strings.TrimSpace(outEvent) != "" && evType != "" {
			outEvent = evType
		}
		return []sse.Frame{{
			Event:    outEvent,
			Data:     bytes.Clone(frame.Data),
			Semantic: sem,
			Terminal: term,
		}}, nil
	}

	payloads, _, err := s.restorePayloadWithEvent(frame.Data, frame.Event)
	if err != nil {
		return nil, err
	}
	if len(payloads) == 0 {
		return nil, nil
	}

	hadEventHeader := strings.TrimSpace(frame.Event) != ""
	out := make([]sse.Frame, 0, len(payloads))
	for _, p := range payloads {
		evType, sem, term := s.annotateFrameSemantic(p, frame.Event)
		hdr := ""
		if hadEventHeader {
			if evType != "" {
				hdr = evType
			} else {
				hdr = strings.TrimSpace(frame.Event)
			}
		}
		out = append(out, sse.Frame{
			Event:    hdr,
			Data:     p,
			Semantic: sem,
			Terminal: term,
		})
	}
	return out, nil
}

// annotateFrameSemantic classifies payload with fallbackEvent and tracks which
// output items already emitted at least one Semantic=true frame. Unannounced
// one-shot response.output_item.done payloads carrying visible message,
// reasoning, or callable tool content promote to Semantic=true when no earlier
// frame for that item was marked semantic.
func (s *ResponsesToolStream) annotateFrameSemantic(payload []byte, fallbackEvent string) (string, bool, bool) {
	evType, sem, term := classifyResponsesWireFrameWithEvent(payload, fallbackEvent)
	if s == nil {
		return evType, sem, term
	}
	if sem {
		outIdx, hasOutIdx, itemID, _ := inspectResponsesStreamFrameItem(payload)
		if hasOutIdx {
			s.semByOutput[outIdx] = true
		}
		if itemID != "" {
			s.semByItemID[itemID] = true
		}
		return evType, true, term
	}
	if evType == "response.output_item.done" {
		outIdx, hasOutIdx, itemID, itemHasSem := inspectResponsesStreamFrameItem(payload)
		alreadySaw := (hasOutIdx && s.semByOutput[outIdx]) || (itemID != "" && s.semByItemID[itemID])
		if !alreadySaw && itemHasSem {
			if hasOutIdx {
				s.semByOutput[outIdx] = true
			}
			if itemID != "" {
				s.semByItemID[itemID] = true
			}
			return evType, true, term
		}
	}
	return evType, false, term
}

// Close finalizes s at upstream stream completion or transport error. Native
// Responses streams emit terminal frames directly on upstream events, so Close
// clears buffered proxy state without synthesizing extra frames when cause is nil.
func (s *ResponsesToolStream) Close(_ error) ([]sse.Frame, error) {
	if s != nil {
		clear(s.calls)
		clear(s.byOutput)
		clear(s.semByOutput)
		clear(s.semByItemID)
		s.active = s.active[:0]
	}
	return nil, nil
}

// RestorePayload restores one raw JSON Responses stream event payload into zero
// or more client event payloads and reports whether any wire bytes changed.
// Empty payloads return nil, and streams with no active restorations return an
// independent clone of payload without re-encoding untouched members.
func (s *ResponsesToolStream) RestorePayload(payload []byte) ([][]byte, bool, error) {
	return s.restorePayloadWithEvent(payload, "")
}

// restorePayloadWithEvent restores one raw JSON Responses stream event payload,
// falling back to fallbackEvent when the JSON object omits a top-level type
// discriminator. Empty payloads return nil, and streams with no active
// restorations return a detached clone without re-encoding untouched members.
//
// Initial sequence_number state anchors on the first parsed event so downstream
// frames stay contiguous after proxy argument deltas are buffered or expanded.
func (s *ResponsesToolStream) restorePayloadWithEvent(
	payload []byte,
	fallbackEvent string,
) ([][]byte, bool, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil, false, nil
	}
	if s == nil || !s.tools.HasRestorations() {
		return [][]byte{bytes.Clone(payload)}, false, nil
	}

	members, err := parseOrderedObject(payload)
	if err != nil {
		return nil, false, fmt.Errorf("restore responses stream event: %w", err)
	}

	evType, _ := readMemberString(members, "type")
	evType = strings.TrimSpace(evType)
	if evType == "" && strings.TrimSpace(fallbackEvent) != "" {
		evType = strings.TrimSpace(fallbackEvent)
	}
	inSeq, hasInSeq := readMemberInt64(members, "sequence_number")
	if !s.seenSeq {
		s.seenSeq = true
		s.hasSeq = hasInSeq
		s.nextSeq = inSeq
	}

	objTag, _ := readMemberString(members, "object")
	// Compatible upstreams occasionally emit a bare response envelope on SSE
	// without a top-level event type; restore its embedded output[] items too.
	if isResponsesTerminalStreamType(evType) || (evType == "" && strings.TrimSpace(objTag) == "response") {
		restored, changed, err := restoreResponsesEnvelopeMembers(members, s.tools)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			return s.emitRawOrResequence(payload, members, inSeq, hasInSeq, false)
		}
		rebuilt, err := encodeOrderedObject(restored)
		if err != nil {
			return nil, false, err
		}
		return s.emitRawOrResequence(rebuilt, restored, inSeq, hasInSeq, true)
	}

	switch evType {
	case "response.output_item.added":
		return s.handleOutputItemAdded(payload, members, inSeq, hasInSeq)
	case "response.function_call_arguments.delta":
		return s.handleFunctionArgsDelta(payload, members, inSeq, hasInSeq)
	case "response.function_call_arguments.done":
		return s.handleFunctionArgsDone(payload, members, inSeq, hasInSeq)
	case "response.output_item.done":
		return s.handleOutputItemDone(payload, members, inSeq, hasInSeq)
	default:
		return s.emitRawOrResequence(payload, members, inSeq, hasInSeq, false)
	}
}

// handleOutputItemAdded restores custom_tool_call, tool_search_call, or
// namespaced function_call headers on response.output_item.added and registers
// active proxy calls for downstream delta buffering. Non-function or unmapped
// items pass through unchanged aside from optional sequence renumbering.
func (s *ResponsesToolStream) handleOutputItemAdded(
	origPayload []byte,
	members []rawMember,
	inSeq int64,
	hasInSeq bool,
) ([][]byte, bool, error) {
	rawItem, ok := findRawMember(members, "item")
	if !ok || rawItem.Kind() != '{' {
		return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
	}
	iMembers, err := parseOrderedObject(rawItem)
	if err != nil {
		return nil, false, err
	}
	iType, _ := readMemberString(iMembers, "type")
	if iType != "function_call" {
		return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
	}

	name, _ := readMemberString(iMembers, "name")
	ns, _ := readMemberString(iMembers, "namespace")
	itemID, _ := readMemberString(iMembers, "id")
	callID, _ := readMemberString(iMembers, "call_id")
	outIdx64, hasOutIdx := readMemberInt64(members, "output_index")
	outIdx := int(outIdx64)

	origCustom, isCustom := s.tools.LookupCustomCall(ns, name)
	switch {
	case isCustom:
		call := s.registerProxyCall("custom", name, origCustom.Name, origCustom.Namespace, itemID, callID, outIdx, hasOutIdx, iMembers)
		call.sawAdded = true
		iMembers = setStringMember(iMembers, "type", "custom_tool_call")
		if call.clientItemID != "" {
			iMembers = setStringMember(iMembers, "id", call.clientItemID)
		}
		iMembers = setStringMember(iMembers, "name", origCustom.Name)
		iMembers = setStringMember(iMembers, "input", "")
		iMembers = deleteRawMember(iMembers, "arguments")
		if origCustom.Namespace == "" {
			iMembers = deleteRawMember(iMembers, "namespace")
		} else {
			iMembers = setStringMember(iMembers, "namespace", origCustom.Namespace)
		}
		encItem, err := encodeOrderedObject(iMembers)
		if err != nil {
			return nil, false, err
		}
		members = setRawMember(members, "item", encItem)
		return s.emitModifiedEvent(members, hasInSeq)

	case s.tools.IsToolSearchProxyCall(ns, name):
		call := s.registerProxyCall("tool_search", name, "", "", itemID, callID, outIdx, hasOutIdx, iMembers)
		call.sawAdded = true
		iMembers = setStringMember(iMembers, "type", "tool_search_call")
		if call.clientItemID != "" {
			iMembers = setStringMember(iMembers, "id", call.clientItemID)
		}
		iMembers = setStringMember(iMembers, "execution", "client")
		iMembers = setRawMember(iMembers, "arguments", jsontext.Value("{}"))
		iMembers = deleteRawMember(iMembers, "name")
		iMembers = deleteRawMember(iMembers, "namespace")
		encItem, err := encodeOrderedObject(iMembers)
		if err != nil {
			return nil, false, err
		}
		members = setRawMember(members, "item", encItem)
		return s.emitModifiedEvent(members, hasInSeq)

	default:
		trimmedNS := strings.TrimSpace(ns)
		if trimmedNS == "" || trimmedNS == defaultFunctionsNamespace {
			if pair, ok := s.tools.LookupNamespaceTool(name); ok {
				updatedItem, itemChanged := applyRestoredNamespaceMembers(iMembers, name, pair)
				if itemChanged {
					encItem, err := encodeOrderedObject(updatedItem)
					if err != nil {
						return nil, false, err
					}
					members = setRawMember(members, "item", encItem)
					return s.emitModifiedEvent(members, hasInSeq)
				}
			}
		}
		return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
	}
}

// handleFunctionArgsDelta buffers incoming JSON wrapper fragments for active
// custom or tool_search proxy calls without advancing sequence_number, or
// restores bare function names on namespaced calls. Unmapped calls pass through.
func (s *ResponsesToolStream) handleFunctionArgsDelta(
	origPayload []byte,
	members []rawMember,
	inSeq int64,
	hasInSeq bool,
) ([][]byte, bool, error) {
	if call := s.lookupActiveProxyCall(members); call != nil {
		delta, _ := readMemberString(members, "delta")
		_, _ = call.argBuf.WriteString(delta)
		// Suppress proxy function argument deltas without advancing nextSeq so
		// custom JSON wrappers can be unwrapped atomically once complete.
		return nil, true, nil
	}
	if name, ok := readMemberString(members, "name"); ok {
		if pair, found := s.tools.LookupNamespaceTool(name); found && name != pair.Name {
			members = setStringMember(members, "name", pair.Name)
			return s.emitModifiedEvent(members, hasInSeq)
		}
	}
	return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
}

// handleFunctionArgsDone unwraps buffered JSON wrappers for custom proxy calls
// into response.custom_tool_call_input.delta and done frames, and suppresses
// function_call_arguments.done on tool_search proxy calls. Namespaced and
// unmapped function calls emit their restored or original completion event.
func (s *ResponsesToolStream) handleFunctionArgsDone(
	origPayload []byte,
	members []rawMember,
	inSeq int64,
	hasInSeq bool,
) ([][]byte, bool, error) {
	if call := s.lookupActiveProxyCall(members); call != nil {
		if args, ok := readMemberString(members, "arguments"); ok && args != "" {
			call.argBuf.Reset()
			_, _ = call.argBuf.WriteString(args)
		}
		call.emittedInputDone = true
		if call.kind != "custom" {
			return nil, true, nil
		}
		batch, err := s.emitCustomInputEvents(call, unwrapCustomToolInput(call.argBuf.String()), hasInSeq)
		if err != nil {
			return nil, false, err
		}
		return batch, true, nil
	}
	if name, ok := readMemberString(members, "name"); ok {
		if pair, found := s.tools.LookupNamespaceTool(name); found && name != pair.Name {
			members = setStringMember(members, "name", pair.Name)
			return s.emitModifiedEvent(members, hasInSeq)
		}
	}
	return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
}

// handleOutputItemDone rewrites completed function_call items on
// response.output_item.done back into custom_tool_call, tool_search_call, or
// namespaced function_call items and removes completed proxy calls from active
// lookup indices. Unmapped function calls and non-function items pass through
// unchanged aside from optional sequence_number alignment.
//
// When a compatible upstream opened a custom proxy item via output_item.added
// without sending function_call_arguments.done, handleOutputItemDone flushes
// synthesized custom_tool_call_input.delta and done frames ahead of item closure.
func (s *ResponsesToolStream) handleOutputItemDone(
	origPayload []byte,
	members []rawMember,
	inSeq int64,
	hasInSeq bool,
) ([][]byte, bool, error) {
	rawItem, ok := findRawMember(members, "item")
	if !ok || rawItem.Kind() != '{' {
		return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
	}
	iMembers, err := parseOrderedObject(rawItem)
	if err != nil {
		return nil, false, err
	}
	iType, _ := readMemberString(iMembers, "type")
	if iType != "function_call" {
		return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
	}

	name, _ := readMemberString(iMembers, "name")
	ns, _ := readMemberString(iMembers, "namespace")
	itemID, _ := readMemberString(iMembers, "id")
	callID, _ := readMemberString(iMembers, "call_id")
	outIdx64, hasOutIdx := readMemberInt64(members, "output_index")
	outIdx := int(outIdx64)

	var kind string
	var origCustom NamespacedName
	if orig, ok := s.tools.LookupCustomCall(ns, name); ok {
		kind = "custom"
		origCustom = orig
	} else if s.tools.IsToolSearchProxyCall(ns, name) {
		kind = "tool_search"
	}
	if kind != "" {
		call := s.registerProxyCall(kind, name, origCustom.Name, origCustom.Namespace, itemID, callID, outIdx, hasOutIdx, iMembers)
		s.removeProxyCall(call)

		var outBatch [][]byte
		if kind == "custom" {
			unwrapped := unwrapCustomToolInput(call.argBuf.String())
			if call.sawAdded && !call.emittedInputDone {
				// Compatible upstreams may close a function_call item without sending
				// function_call_arguments.done; flush custom input events before item.done.
				synth, synthErr := s.emitCustomInputEvents(call, unwrapped, hasInSeq)
				if synthErr != nil {
					return nil, false, synthErr
				}
				outBatch = append(outBatch, synth...)
			}
			iMembers = setStringMember(iMembers, "type", "custom_tool_call")
			if call.clientItemID != "" {
				iMembers = setStringMember(iMembers, "id", call.clientItemID)
			}
			iMembers = setStringMember(iMembers, "name", call.clientName)
			iMembers = setStringMember(iMembers, "input", unwrapped)
			iMembers = deleteRawMember(iMembers, "arguments")
			if call.clientNamespace == "" {
				iMembers = deleteRawMember(iMembers, "namespace")
			} else {
				iMembers = setStringMember(iMembers, "namespace", call.clientNamespace)
			}
		} else {
			iMembers = setStringMember(iMembers, "type", "tool_search_call")
			if call.clientItemID != "" {
				iMembers = setStringMember(iMembers, "id", call.clientItemID)
			}
			iMembers = setStringMember(iMembers, "execution", "client")
			iMembers = setRawMember(iMembers, "arguments", normalizeSearchArgumentsRaw(call.argBuf.String()))
			iMembers = deleteRawMember(iMembers, "name")
			iMembers = deleteRawMember(iMembers, "namespace")
		}
		encItem, err := encodeOrderedObject(iMembers)
		if err != nil {
			return nil, false, err
		}
		members = setRawMember(members, "item", encItem)
		donePayloads, _, err := s.emitModifiedEvent(members, hasInSeq)
		if err != nil {
			return nil, false, err
		}
		outBatch = append(outBatch, donePayloads...)
		return outBatch, true, nil
	}

	trimmedNS := strings.TrimSpace(ns)
	if trimmedNS == "" || trimmedNS == defaultFunctionsNamespace {
		if pair, found := s.tools.LookupNamespaceTool(name); found {
			updatedItem, itemChanged := applyRestoredNamespaceMembers(iMembers, name, pair)
			if itemChanged {
				encItem, err := encodeOrderedObject(updatedItem)
				if err != nil {
					return nil, false, err
				}
				members = setRawMember(members, "item", encItem)
				return s.emitModifiedEvent(members, hasInSeq)
			}
		}
	}
	return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
}

// emitCustomInputEvents constructs and encodes incremental custom tool input
// payloads (response.custom_tool_call_input.delta followed by
// response.custom_tool_call_input.done) for an open proxy call. Empty
// unwrapped input strings skip the delta event and emit only the terminal done payload.
func (s *ResponsesToolStream) emitCustomInputEvents(
	call *responsesActiveProxyCall,
	unwrapped string,
	hasInSeq bool,
) ([][]byte, error) {
	var batch [][]byte
	if unwrapped != "" {
		deltaMembers := buildCustomInputDeltaMembers(call, unwrapped, s.claimSeq(hasInSeq))
		rawDelta, err := encodeOrderedObject(deltaMembers)
		if err != nil {
			return nil, err
		}
		batch = append(batch, rawDelta)
	}
	doneMembers := buildCustomInputDoneMembers(call, unwrapped, s.claimSeq(hasInSeq))
	rawDone, err := encodeOrderedObject(doneMembers)
	if err != nil {
		return nil, err
	}
	batch = append(batch, rawDone)
	return batch, nil
}

// registerProxyCall finds an open responsesActiveProxyCall by item_id, call_id,
// or explicit output_index, or allocates and indexes a new record for
// downstream delta correlation. Non-empty arguments on iMembers overwrite the
// accumulated buffer so one-shot output_item.done events unwrap final text.
func (s *ResponsesToolStream) registerProxyCall(
	kind, upstreamName, clientName, clientNamespace, itemID, callID string,
	outIdx int,
	hasOutIdx bool,
	iMembers []rawMember,
) *responsesActiveProxyCall {
	var call *responsesActiveProxyCall
	if itemID != "" {
		call = s.calls[itemID]
	}
	if call == nil && callID != "" {
		call = s.calls[callID]
	}
	if call == nil && hasOutIdx {
		call = s.byOutput[outIdx]
	}
	if call == nil {
		targetType := "tool_search_call"
		if kind == "custom" {
			targetType = "custom_tool_call"
			if clientName == "" {
				clientName = upstreamName
			}
		}
		call = &responsesActiveProxyCall{
			kind:            kind,
			upstreamName:    upstreamName,
			clientName:      clientName,
			clientNamespace: clientNamespace,
			callID:          callID,
			itemID:          itemID,
			clientItemID:    retypeToolCallItemID(itemID, targetType),
			outputIdx:       outIdx,
			hasOutputIdx:    hasOutIdx,
		}
		if itemID != "" {
			s.calls[itemID] = call
		}
		if callID != "" {
			s.calls[callID] = call
		}
		if hasOutIdx {
			s.byOutput[outIdx] = call
		}
		s.active = append(s.active, call)
	}
	if args, ok := readMemberString(iMembers, "arguments"); ok && args != "" {
		call.argBuf.Reset()
		_, _ = call.argBuf.WriteString(args)
	}
	return call
}

// removeProxyCall deletes call from the item_id, call_id, output_index, and
// registration-order tracking tables once response.output_item.done closes the
// item. Nil call pointers return immediately without mutating active maps.
func (s *ResponsesToolStream) removeProxyCall(call *responsesActiveProxyCall) {
	if call == nil {
		return
	}
	if call.itemID != "" {
		delete(s.calls, call.itemID)
	}
	if call.callID != "" {
		delete(s.calls, call.callID)
	}
	if call.hasOutputIdx {
		delete(s.byOutput, call.outputIdx)
	}
	s.active = slices.DeleteFunc(s.active, func(c *responsesActiveProxyCall) bool {
		return c == call
	})
}

// lookupActiveProxyCall locates an active proxy call from event item_id,
// output_index, or call_id, returning nil when no open custom or tool_search
// call matches. When item_id is omitted, it falls back to scanning open proxy
// calls in deterministic registration order by upstream function name.
func (s *ResponsesToolStream) lookupActiveProxyCall(members []rawMember) *responsesActiveProxyCall {
	itemID, _ := readMemberString(members, "item_id")
	if itemID != "" {
		if call := s.calls[itemID]; call != nil {
			return call
		}
	}
	if outIdx, hasIdx := readMemberInt64(members, "output_index"); hasIdx {
		if call := s.byOutput[int(outIdx)]; call != nil {
			return call
		}
	}
	callID, _ := readMemberString(members, "call_id")
	if callID != "" {
		if call := s.calls[callID]; call != nil {
			return call
		}
	}
	if itemID == "" {
		// Compatible upstreams may omit item_id, output_index, and call_id on
		// argument deltas; match the earliest open proxy call sharing name.
		if name, _ := readMemberString(members, "name"); name != "" {
			for _, call := range s.active {
				if call.upstreamName == name {
					return call
				}
			}
		}
	}
	return nil
}

// claimSeq allocates the next contiguous sequence_number for synthesized custom
// input events when the stream already observed numbered upstream frames.
// Numberless streams return nil so synthetic payloads omit sequence_number too.
func (s *ResponsesToolStream) claimSeq(hasInSeq bool) *int64 {
	if !s.hasSeq && !hasInSeq {
		return nil
	}
	s.hasSeq = true
	seq := s.nextSeq
	s.nextSeq++
	return &seq
}

// emitModifiedEvent encodes members into a single event payload, updating
// sequence_number only when the incoming upstream event carried hasInSeq.
// Unnumbered upstream events omit sequence_number without advancing nextSeq.
func (s *ResponsesToolStream) emitModifiedEvent(members []rawMember, hasInSeq bool) ([][]byte, bool, error) {
	if hasInSeq {
		s.hasSeq = true
		want := s.nextSeq
		s.nextSeq++
		members = setRawMember(members, "sequence_number", jsontext.Value(strconv.FormatInt(want, 10)))
	}
	encoded, err := encodeOrderedObject(members)
	if err != nil {
		return nil, false, err
	}
	return [][]byte{encoded}, true, nil
}

// emitRawOrResequence returns a detached clone of payload when sequence_number
// aligns or is absent, and rewrites only sequence_number via ordered members
// when buffered deltas shifted numbering. Keepalive or ping events that omit
// sequence_number pass through untouched without advancing s.nextSeq.
func (s *ResponsesToolStream) emitRawOrResequence(
	payload []byte,
	members []rawMember,
	inSeq int64,
	hasInSeq bool,
	alreadyChanged bool,
) ([][]byte, bool, error) {
	if !hasInSeq {
		// Upstream keepalive or cost-ping frames omit sequence_number even on
		// numbered streams; leave them unnumbered so heartbeat filtering never
		// creates sequence gaps on subsequent Responses events.
		return [][]byte{bytes.Clone(payload)}, alreadyChanged, nil
	}
	s.hasSeq = true
	want := s.nextSeq
	s.nextSeq++
	if inSeq == want && !alreadyChanged {
		return [][]byte{bytes.Clone(payload)}, false, nil
	}
	members = setRawMember(members, "sequence_number", jsontext.Value(strconv.FormatInt(want, 10)))
	encoded, err := encodeOrderedObject(members)
	if err != nil {
		return nil, false, err
	}
	return [][]byte{encoded}, true, nil
}

// applyRestoredNamespaceMembers updates name and namespace on iMembers when
// they differ from pair and reports whether any JSON member changed. Bare
// default-scope functions that already omit namespace return changed=false so
// callers preserve original raw bytes.
func applyRestoredNamespaceMembers(
	iMembers []rawMember,
	curName string,
	pair NamespacedName,
) ([]rawMember, bool) {
	changed := false
	if curName != pair.Name {
		iMembers = setStringMember(iMembers, "name", pair.Name)
		changed = true
	}
	if pair.Namespace == "" {
		if _, hasNS := findRawMember(iMembers, "namespace"); hasNS {
			iMembers = deleteRawMember(iMembers, "namespace")
			changed = true
		}
	} else {
		curNS, hasNS := readMemberString(iMembers, "namespace")
		if !hasNS || curNS != pair.Namespace {
			iMembers = setStringMember(iMembers, "namespace", pair.Namespace)
			changed = true
		}
	}
	return iMembers, changed
}

// buildCustomInputDeltaMembers constructs ordered JSON object members for a
// response.custom_tool_call_input.delta event on call. Non-nil seq pointers
// insert sequence_number immediately after the event type discriminator.
func buildCustomInputDeltaMembers(call *responsesActiveProxyCall, delta string, seq *int64) []rawMember {
	out := []rawMember{
		{name: "type", value: mustMarshalString("response.custom_tool_call_input.delta")},
	}
	if seq != nil {
		out = append(out, rawMember{name: "sequence_number", value: jsontext.Value(strconv.FormatInt(*seq, 10))})
	}
	out = append(out,
		rawMember{name: "output_index", value: jsontext.Value(strconv.Itoa(call.outputIdx))},
		rawMember{name: "item_id", value: mustMarshalString(call.clientItemID)},
		rawMember{name: "delta", value: mustMarshalString(delta)},
	)
	return out
}

// buildCustomInputDoneMembers constructs ordered JSON object members for a
// response.custom_tool_call_input.done event carrying the restored client tool
// name. Optional sequence_number, call_id, and name fields are omitted when absent on call.
func buildCustomInputDoneMembers(call *responsesActiveProxyCall, input string, seq *int64) []rawMember {
	out := []rawMember{
		{name: "type", value: mustMarshalString("response.custom_tool_call_input.done")},
	}
	if seq != nil {
		out = append(out, rawMember{name: "sequence_number", value: jsontext.Value(strconv.FormatInt(*seq, 10))})
	}
	out = append(out,
		rawMember{name: "output_index", value: jsontext.Value(strconv.Itoa(call.outputIdx))},
		rawMember{name: "item_id", value: mustMarshalString(call.clientItemID)},
	)
	if call.callID != "" {
		out = append(out, rawMember{name: "call_id", value: mustMarshalString(call.callID)})
	}
	if call.clientName != "" {
		out = append(out, rawMember{name: "name", value: mustMarshalString(call.clientName)})
	}
	out = append(out, rawMember{name: "input", value: mustMarshalString(input)})
	return out
}

// isResponsesTerminalStreamType reports whether evType is a terminal Responses lifecycle event.
func isResponsesTerminalStreamType(evType string) bool {
	switch evType {
	case "response.completed", "response.done", "response.incomplete",
		"response.failed", "response.cancelled", "response.canceled":
		return true
	default:
		return false
	}
}
