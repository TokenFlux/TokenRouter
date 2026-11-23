package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// tools_responses.go implements same-protocol OpenAI Responses client-tool
// lowering and response restoration without full IR round-tripping. Function-only
// Responses endpoints (OpenAI API Key, DeepSeek, Grok, and WS HTTP bridges)
// reject custom grammar tools, scoped namespaces, and built-in tool_search
// items while still requiring unrelated request fields, item-level
// prompt_cache_breakpoint markers, compaction items, and hosted-tool streaming
// events to pass through untouched.
//
// Ordered raw JSON member manipulation rewrites only tools[], tool_choice, and
// tool call/output items while preserving exact numeric tokens and unknown
// fields, carries LoweredTools across WS warmup turns that omit tools[], and
// resequences native SSE streams when proxy argument deltas are buffered.

// ResponsesToolStream restores lowered custom, search, and namespaced tool
// calls across native OpenAI Responses SSE frames while maintaining contiguous
// sequence_number values and hosted-tool intermediate events.
type ResponsesToolStream struct {
	tools    *ToolMap                             // immutable lowered tool identity map
	seenSeq  bool                                 // whether initial sequence_number was observed
	nextSeq  int64                                // next contiguous sequence_number to emit
	hasSeq   bool                                 // whether incoming events carry sequence_number
	calls    map[string]*responsesActiveProxyCall // item_id or call_id -> active proxy call
	byOutput map[int]*responsesActiveProxyCall    // output_index -> active proxy call
}

// responsesActiveProxyCall tracks buffered arguments for one open custom or tool_search proxy item.
type responsesActiveProxyCall struct {
	kind         string          // "custom" or "tool_search"
	name         string          // upstream proxy function name
	callID       string          // correlation call identifier string
	itemID       string          // upstream output item ID
	clientItemID string          // retyped ctc_ or tsc_ client item ID
	outputIdx    int             // output_index inside response.output
	argBuf       strings.Builder // accumulated function argument fragments
}

// NewResponsesToolStream allocates a stateful native Responses SSE restorer
// initialized with a detached clone of tools. Nil or restoration-free tool maps
// pass incoming frames through while preserving Semantic and Terminal annotations.
func NewResponsesToolStream(tools *ToolMap) *ResponsesToolStream {
	return &ResponsesToolStream{
		tools:    tools.Clone(),
		calls:    make(map[string]*responsesActiveProxyCall),
		byOutput: make(map[int]*responsesActiveProxyCall),
	}
}

// Write restores one native Responses SSE frame into zero, one, or multiple
// client SSE frames with updated Event headers and Semantic/Terminal flags.
// Proxy function_call_arguments deltas stay buffered until item closure, while
// unrelated output items and hosted-tool intermediate events pass through with
// contiguous sequence_number values.
func (s *ResponsesToolStream) Write(frame sse.Frame) ([]sse.Frame, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) || s == nil || !s.tools.HasRestorations() {
		evType, sem, term := classifyResponsesWireFrame(frame.Data)
		outEvent := frame.Event
		if outEvent != "" && evType != "" {
			outEvent = evType
		}
		return []sse.Frame{{
			Event:    outEvent,
			Data:     bytes.Clone(frame.Data),
			Semantic: sem,
			Terminal: term,
		}}, nil
	}

	payloads, _, err := s.RestorePayload(frame.Data)
	if err != nil {
		return nil, err
	}
	if len(payloads) == 0 {
		return nil, nil
	}

	hadEventHeader := strings.TrimSpace(frame.Event) != ""
	out := make([]sse.Frame, 0, len(payloads))
	for _, p := range payloads {
		evType, sem, term := classifyResponsesWireFrame(p)
		hdr := ""
		if hadEventHeader {
			if evType != "" {
				hdr = evType
			} else {
				hdr = frame.Event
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

// Close finalizes s at upstream stream completion or transport error. Native
// Responses streams emit terminal frames directly on upstream events, so Close
// clears buffered proxy state without synthesizing extra frames when cause is nil.
func (s *ResponsesToolStream) Close(_ error) ([]sse.Frame, error) {
	if s != nil {
		clear(s.calls)
		clear(s.byOutput)
	}
	return nil, nil
}

// RestorePayload restores one raw JSON Responses stream event payload into zero
// or more client event payloads and reports whether any wire bytes changed.
// Empty payloads return nil, and streams with no active restorations return an
// independent clone of payload without re-encoding untouched members.
func (s *ResponsesToolStream) RestorePayload(payload []byte) ([][]byte, bool, error) {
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
	inSeq, hasInSeq := readMemberInt64(members, "sequence_number")
	if !s.seenSeq {
		s.seenSeq = true
		s.hasSeq = hasInSeq
		s.nextSeq = inSeq
	}

	if isResponsesTerminalStreamType(evType) {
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
	itemID, _ := readMemberString(iMembers, "id")
	callID, _ := readMemberString(iMembers, "call_id")
	outIdx64, _ := readMemberInt64(members, "output_index")
	outIdx := int(outIdx64)

	switch {
	case s.tools.IsCustomTool(name):
		orig, _ := s.tools.LookupCustomTool(name)
		call := s.registerProxyCall("custom", name, itemID, callID, outIdx, iMembers)
		iMembers = setStringMember(iMembers, "type", "custom_tool_call")
		if call.clientItemID != "" {
			iMembers = setStringMember(iMembers, "id", call.clientItemID)
		}
		iMembers = setStringMember(iMembers, "name", orig.Name)
		iMembers = setStringMember(iMembers, "input", "")
		iMembers = deleteRawMember(iMembers, "arguments")
		if orig.Namespace == "" {
			iMembers = deleteRawMember(iMembers, "namespace")
		} else {
			iMembers = setStringMember(iMembers, "namespace", orig.Namespace)
		}
		encItem, err := encodeOrderedObject(iMembers)
		if err != nil {
			return nil, false, err
		}
		members = setRawMember(members, "item", encItem)
		return s.emitModifiedEvent(members, hasInSeq)

	case s.tools.IsToolSearchProxy(name):
		call := s.registerProxyCall("tool_search", name, itemID, callID, outIdx, iMembers)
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
		if pair, ok := s.tools.LookupNamespaceTool(name); ok {
			iMembers = setStringMember(iMembers, "name", pair.Name)
			if pair.Namespace == "" {
				iMembers = deleteRawMember(iMembers, "namespace")
			} else {
				iMembers = setStringMember(iMembers, "namespace", pair.Namespace)
			}
			encItem, err := encodeOrderedObject(iMembers)
			if err != nil {
				return nil, false, err
			}
			members = setRawMember(members, "item", encItem)
			return s.emitModifiedEvent(members, hasInSeq)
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
		// Suppress proxy function argument deltas without advancing nextSeq.
		return nil, true, nil
	}
	if name, ok := readMemberString(members, "name"); ok {
		if pair, found := s.tools.LookupNamespaceTool(name); found {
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
		if call.kind != "custom" {
			return nil, true, nil
		}
		unwrapped := unwrapCustomToolInput(call.argBuf.String())
		var batch [][]byte
		if unwrapped != "" {
			deltaMembers := buildCustomInputDeltaMembers(call, unwrapped, s.claimSeq(hasInSeq))
			rawDelta, err := encodeOrderedObject(deltaMembers)
			if err != nil {
				return nil, false, err
			}
			batch = append(batch, rawDelta)
		}
		doneMembers := buildCustomInputDoneMembers(call, unwrapped, s.claimSeq(hasInSeq))
		rawDone, err := encodeOrderedObject(doneMembers)
		if err != nil {
			return nil, false, err
		}
		batch = append(batch, rawDone)
		return batch, true, nil
	}
	if name, ok := readMemberString(members, "name"); ok {
		if pair, found := s.tools.LookupNamespaceTool(name); found {
			members = setStringMember(members, "name", pair.Name)
			return s.emitModifiedEvent(members, hasInSeq)
		}
	}
	return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
}

// handleOutputItemDone rewrites completed function_call items on
// response.output_item.done back into custom_tool_call, tool_search_call, or
// namespaced function_call items, synthesizing input deltas when args.done was
// omitted. Non-function or unmapped items pass through with sequence continuity.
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
	itemID, _ := readMemberString(iMembers, "id")
	callID, _ := readMemberString(iMembers, "call_id")
	outIdx64, _ := readMemberInt64(members, "output_index")
	outIdx := int(outIdx64)

	var kind string
	if s.tools.IsCustomTool(name) {
		kind = "custom"
	} else if s.tools.IsToolSearchProxy(name) {
		kind = "tool_search"
	}
	if kind != "" {
		call := s.registerProxyCall(kind, name, itemID, callID, outIdx, iMembers)
		delete(s.calls, call.itemID)
		delete(s.calls, call.callID)
		delete(s.byOutput, call.outputIdx)

		if kind == "custom" {
			orig, _ := s.tools.LookupCustomTool(name)
			iMembers = setStringMember(iMembers, "type", "custom_tool_call")
			if call.clientItemID != "" {
				iMembers = setStringMember(iMembers, "id", call.clientItemID)
			}
			iMembers = setStringMember(iMembers, "name", orig.Name)
			iMembers = setStringMember(iMembers, "input", unwrapCustomToolInput(call.argBuf.String()))
			iMembers = deleteRawMember(iMembers, "arguments")
			if orig.Namespace == "" {
				iMembers = deleteRawMember(iMembers, "namespace")
			} else {
				iMembers = setStringMember(iMembers, "namespace", orig.Namespace)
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
		return s.emitModifiedEvent(members, hasInSeq)
	}

	if pair, found := s.tools.LookupNamespaceTool(name); found {
		iMembers = setStringMember(iMembers, "name", pair.Name)
		if pair.Namespace == "" {
			iMembers = deleteRawMember(iMembers, "namespace")
		} else {
			iMembers = setStringMember(iMembers, "namespace", pair.Namespace)
		}
		encItem, err := encodeOrderedObject(iMembers)
		if err != nil {
			return nil, false, err
		}
		members = setRawMember(members, "item", encItem)
		return s.emitModifiedEvent(members, hasInSeq)
	}
	return s.emitRawOrResequence(origPayload, members, inSeq, hasInSeq, false)
}

// registerProxyCall finds or creates a responsesActiveProxyCall record and updates buffered arguments.
func (s *ResponsesToolStream) registerProxyCall(
	kind, name, itemID, callID string,
	outIdx int,
	iMembers []rawMember,
) *responsesActiveProxyCall {
	key := itemID
	if key == "" {
		key = callID
	}
	call := s.calls[key]
	if call == nil {
		targetType := "tool_search_call"
		if kind == "custom" {
			targetType = "custom_tool_call"
		}
		call = &responsesActiveProxyCall{
			kind:         kind,
			name:         name,
			callID:       callID,
			itemID:       itemID,
			clientItemID: retypeToolCallItemID(itemID, targetType),
			outputIdx:    outIdx,
		}
		if key != "" {
			s.calls[key] = call
		}
		if callID != "" {
			s.calls[callID] = call
		}
		s.byOutput[outIdx] = call
	}
	if args, ok := readMemberString(iMembers, "arguments"); ok && args != "" {
		call.argBuf.Reset()
		_, _ = call.argBuf.WriteString(args)
	}
	return call
}

// lookupActiveProxyCall locates an active proxy call from event item_id, output_index, or call_id.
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
	return nil
}

// claimSeq returns a pointer to the next sequence_number when the stream uses sequence numbers.
func (s *ResponsesToolStream) claimSeq(hasInSeq bool) *int64 {
	if !s.hasSeq && !hasInSeq {
		return nil
	}
	s.hasSeq = true
	seq := s.nextSeq
	s.nextSeq++
	return &seq
}

// emitModifiedEvent assigns the next sequence_number onto members and encodes a single payload.
func (s *ResponsesToolStream) emitModifiedEvent(members []rawMember, hasInSeq bool) ([][]byte, bool, error) {
	if seqPtr := s.claimSeq(hasInSeq); seqPtr != nil {
		members = setRawMember(members, "sequence_number", jsontext.Value(strconv.FormatInt(*seqPtr, 10)))
	}
	encoded, err := encodeOrderedObject(members)
	if err != nil {
		return nil, false, err
	}
	return [][]byte{encoded}, true, nil
}

// emitRawOrResequence returns payload verbatim when sequence_number still
// aligns, or rewrites only sequence_number via ordered members when shifted.
func (s *ResponsesToolStream) emitRawOrResequence(
	payload []byte,
	members []rawMember,
	inSeq int64,
	hasInSeq bool,
	alreadyChanged bool,
) ([][]byte, bool, error) {
	if !s.hasSeq && !hasInSeq {
		return [][]byte{bytes.Clone(payload)}, alreadyChanged, nil
	}
	s.hasSeq = true
	want := s.nextSeq
	s.nextSeq++
	if hasInSeq && inSeq == want && !alreadyChanged {
		return [][]byte{bytes.Clone(payload)}, false, nil
	}
	members = setRawMember(members, "sequence_number", jsontext.Value(strconv.FormatInt(want, 10)))
	encoded, err := encodeOrderedObject(members)
	if err != nil {
		return nil, false, err
	}
	return [][]byte{encoded}, true, nil
}

// buildCustomInputDeltaMembers constructs ordered JSON members for a response.custom_tool_call_input.delta event.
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

// buildCustomInputDoneMembers constructs ordered JSON members for a response.custom_tool_call_input.done event.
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
	if call.name != "" {
		out = append(out, rawMember{name: "name", value: mustMarshalString(call.name)})
	}
	out = append(out, rawMember{name: "input", value: mustMarshalString(input)})
	return out
}

// NeedsResponsesToolAdaptation reports whether a same-protocol OpenAI Responses
// HTTP or WebSocket request requires client-tool lowering under dialect.
// Requests carrying non-empty inherited mappings always return true so WS
// continuation, explicit tools: [] reset, and tool-replacement turns update
// session state cleanly, whereas WS frames other than response.create return false.
func NeedsResponsesToolAdaptation(dialect Dialect, clientBody []byte, inherited *ToolMap) bool {
	eff := resolveEffectiveDialect(Route{
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Dialect:  dialect,
	})
	needCustom := !eff.Tools.Has(ToolSupportCustom)
	needNamespace := !eff.Tools.Has(ToolSupportNamespace)
	needSearch := !eff.Tools.Has(ToolSupportClientSearch)
	if !needCustom && !needNamespace && !needSearch {
		return false
	}

	root, err := parseOrderedObject(clientBody)
	if err != nil {
		return false
	}
	scope, ok := selectResponsesAdaptationScope(root)
	if !ok {
		return false
	}

	if inherited != nil && (!inherited.IsEmpty() || len(inherited.LoweredTools) > 0) {
		return true
	}

	if rawTools, ok := findRawMember(scope, "tools"); ok && rawTools.Kind() == '[' {
		if elems, err := parseRawArray(rawTools); err == nil {
			for _, el := range elems {
				if el.Kind() != '{' {
					continue
				}
				m, err := parseOrderedObject(el)
				if err != nil {
					continue
				}
				typ, _ := readMemberString(m, "type")
				typ = strings.TrimSpace(typ)
				if (needCustom && typ == "custom") ||
					(needSearch && (typ == "tool_search" || readMemberBoolPtr(m, "defer_loading") != nil)) ||
					(needNamespace && typ == "namespace") {
					return true
				}
			}
		}
	}

	if rawInput, ok := findRawMember(scope, "input"); ok && rawInput.Kind() == '[' {
		if items, err := parseRawArray(rawInput); err == nil {
			for _, item := range items {
				if item.Kind() != '{' {
					continue
				}
				m, err := parseOrderedObject(item)
				if err != nil {
					continue
				}
				typ, _ := readMemberString(m, "type")
				typ = strings.TrimSpace(typ)
				switch typ {
				case "custom_tool_call", "custom_tool_call_output":
					if needCustom {
						return true
					}
				case "tool_search_call", "tool_search_output":
					if needSearch {
						return true
					}
				case "additional_tools":
					if needNamespace || needCustom || needSearch {
						return true
					}
				case "function_call":
					if needNamespace {
						if ns, _ := readMemberString(m, "namespace"); strings.TrimSpace(ns) != "" {
							return true
						}
					}
				}
			}
		}
	}

	if rawTC, ok := findRawMember(scope, "tool_choice"); ok && rawTC.Kind() == '{' {
		if m, err := parseOrderedObject(rawTC); err == nil {
			typ, _ := readMemberString(m, "type")
			typ = strings.TrimSpace(typ)
			ns, _ := readMemberString(m, "namespace")
			if (needCustom && typ == "custom") ||
				(needSearch && typ == "tool_search") ||
				(needNamespace && (typ == "namespace" || strings.TrimSpace(ns) != "")) {
				return true
			}
		}
	}
	return false
}

// AdaptResponsesTools lowers unsupported custom, namespace, and tool_search
// declarations and history items inside a same-protocol Responses HTTP or WS
// request body in place while preserving unrelated fields, item-level cache
// breakpoints, compaction items, and large integers.
//
// Payloads that require no changes return clientBody unchanged alongside a
// detached clone of inherited. When tools are lowered, the returned ToolMap
// retains serialized LoweredTools declarations so subsequent WS continuation
// turns omitting tools[] still supply the lowered list upstream.
func AdaptResponsesTools(
	clientBody []byte,
	dialect Dialect,
	inherited *ToolMap,
) ([]byte, *ToolMap, []ir.Loss, error) {
	eff := resolveEffectiveDialect(Route{
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Dialect:  dialect,
	})
	needCustom := !eff.Tools.Has(ToolSupportCustom)
	needNamespace := !eff.Tools.Has(ToolSupportNamespace)
	needSearch := !eff.Tools.Has(ToolSupportClientSearch)
	if !needCustom && !needNamespace && !needSearch {
		return clientBody, inherited.Clone(), nil, nil
	}

	root, err := parseOrderedObject(clientBody)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("adapt responses tools: %w", err)
	}

	if rawType, hasType := findRawMember(root, "type"); hasType {
		var frameType string
		if err := unmarshalPermissive(rawType, &frameType); err == nil {
			trimmed := strings.TrimSpace(frameType)
			if trimmed != "" && trimmed != "response.create" {
				return clientBody, inherited.Clone(), nil, nil
			}
		}
	}

	nestedScope := false
	scope := root
	if _, hasRootTools := findRawMember(root, "tools"); !hasRootTools {
		if _, hasRootInput := findRawMember(root, "input"); !hasRootInput {
			if rawResp, hasResp := findRawMember(root, "response"); hasResp && rawResp.Kind() == '{' {
				parsedResp, err := parseOrderedObject(rawResp)
				if err != nil {
					return nil, nil, nil, fmt.Errorf("adapt responses tools nested response: %w", err)
				}
				scope = parsedResp
				nestedScope = true
			}
		}
	}

	rebuiltScope, tm, losses, changed, err := adaptResponsesScopeMembers(
		scope,
		eff,
		needCustom,
		needNamespace,
		needSearch,
		inherited,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	if !changed {
		return clientBody, tm, nil, nil
	}

	if nestedScope {
		encNested, err := encodeOrderedObject(rebuiltScope)
		if err != nil {
			return nil, nil, nil, err
		}
		root = setRawMember(root, "response", encNested)
	} else {
		root = rebuiltScope
	}
	outBytes, err := encodeOrderedObject(root)
	if err != nil {
		return nil, nil, nil, err
	}
	return outBytes, tm, losses, nil
}

// RestoreResponsesTools restores lowered custom, search, and namespaced tool
// calls inside a buffered Responses JSON response body without re-parsing
// unrelated numeric or extension fields through float64. Empty bodies, nil
// mappings, or payloads with no lowered call items return upstreamBody unchanged.
func RestoreResponsesTools(upstreamBody []byte, tools *ToolMap) ([]byte, error) {
	if len(bytes.TrimSpace(upstreamBody)) == 0 || !tools.HasRestorations() {
		return upstreamBody, nil
	}
	root, err := parseOrderedObject(upstreamBody)
	if err != nil {
		return nil, fmt.Errorf("restore responses tools: %w", err)
	}
	restored, changed, err := restoreResponsesEnvelopeMembers(root, tools)
	if err != nil {
		return nil, err
	}
	if !changed {
		return upstreamBody, nil
	}
	out, err := encodeOrderedObject(restored)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// selectResponsesAdaptationScope returns the target member slice for HTTP or WS frames.
func selectResponsesAdaptationScope(root []rawMember) ([]rawMember, bool) {
	if rawType, hasType := findRawMember(root, "type"); hasType {
		var frameType string
		if err := unmarshalPermissive(rawType, &frameType); err == nil {
			trimmed := strings.TrimSpace(frameType)
			if trimmed != "" && trimmed != "response.create" {
				return nil, false
			}
		}
	}
	if _, hasTools := findRawMember(root, "tools"); !hasTools {
		if _, hasInput := findRawMember(root, "input"); !hasInput {
			if rawResp, hasResp := findRawMember(root, "response"); hasResp && rawResp.Kind() == '{' {
				if nested, err := parseOrderedObject(rawResp); err == nil {
					return nested, true
				}
			}
		}
	}
	return root, true
}

// adaptResponsesScopeMembers adapts tools, input, and tool_choice on scope.
func adaptResponsesScopeMembers(
	scope []rawMember,
	dialect Dialect,
	needCustom, needNamespace, needSearch bool,
	inherited *ToolMap,
) ([]rawMember, *ToolMap, []ir.Loss, bool, error) {
	maxBytes := dialect.ToolNameMaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultOpenAIToolNameMaxBytes
	}

	rawToolsVal, toolsPresent := findRawMember(scope, "tools")
	var toolElems []jsontext.Value
	toolsReset := false
	injectedFromInherited := false

	if toolsPresent {
		if rawToolsVal.Kind() == '[' {
			parsed, err := parseRawArray(rawToolsVal)
			if err != nil {
				return nil, nil, nil, false, err
			}
			toolElems = parsed
			if len(toolElems) == 0 {
				toolsReset = true
			}
		} else {
			toolsReset = true
		}
	} else if inherited != nil && len(inherited.LoweredTools) > 0 {
		rebuilt, err := rebuildClientToolsFromInherited(inherited.LoweredTools, inherited)
		if err != nil {
			return nil, nil, nil, false, err
		}
		toolElems = rebuilt
		injectedFromInherited = true
	}

	var inputElems []jsontext.Value
	hasInputArray := false
	if rawInputVal, ok := findRawMember(scope, "input"); ok && rawInputVal.Kind() == '[' {
		parsed, err := parseRawArray(rawInputVal)
		if err != nil {
			return nil, nil, nil, false, err
		}
		inputElems = parsed
		hasInputArray = true
	}

	changed := injectedFromInherited
	var losses []ir.Loss

	// Lift additional_tools entries from input[] into toolElems unless tools was explicitly reset.
	if !toolsReset && hasInputArray && (needNamespace || needCustom || needSearch) {
		filteredInput := make([]jsontext.Value, 0, len(inputElems))
		for _, item := range inputElems {
			if item.Kind() == '{' {
				if m, err := parseOrderedObject(item); err == nil {
					if typ, _ := readMemberString(m, "type"); strings.TrimSpace(typ) == "additional_tools" {
						addToolsRaw, ok := findRawMember(m, "tools")
						if !ok || addToolsRaw.Kind() != '[' {
							return nil, nil, nil, false, fmt.Errorf("additional_tools tools must be an array")
						}
						addElems, err := parseRawArray(addToolsRaw)
						if err != nil {
							return nil, nil, nil, false, err
						}
						toolElems = append(toolElems, addElems...)
						changed = true
						continue
					}
				}
			}
			filteredInput = append(filteredInput, item)
		}
		inputElems = filteredInput
	}

	if toolsReset || len(toolElems) == 0 {
		var effInherited *ToolMap
		if inherited != nil {
			effInherited = inherited.Clone()
		}
		histTM, err := collectResponsesInputHistoryMap(inputElems, effInherited, maxBytes)
		if err != nil {
			return nil, nil, nil, false, err
		}
		if hasInputArray {
			rebuiltIn, inChanged, inLosses, err := rewriteResponsesRawInputItems(
				inputElems,
				histTM,
				maxBytes,
				needCustom,
				needNamespace,
				needSearch,
			)
			if err != nil {
				return nil, nil, nil, false, err
			}
			if inChanged {
				encIn, err := encodeRawArray(rebuiltIn)
				if err != nil {
					return nil, nil, nil, false, err
				}
				scope = setRawMember(scope, "input", encIn)
				changed = true
				losses = append(losses, inLosses...)
			}
		}
		if !toolsReset {
			tcUpdated, tcChanged, err := rewriteResponsesRawToolChoice(scope, histTM, maxBytes, needCustom, needNamespace, needSearch, &losses)
			if err != nil {
				return nil, nil, nil, false, err
			}
			if tcChanged {
				scope = tcUpdated
				changed = true
			}
		}
		if toolsReset {
			return scope, nil, losses, changed, nil
		}
		return scope, effInherited, losses, changed, nil
	}

	irTools, irNamespaces, passthroughIdx, err := parseRawResponsesToolsForLowering(toolElems)
	if err != nil {
		return nil, nil, nil, false, err
	}

	syntheticReq := &ir.Request{
		Model:      "gpt-5",
		Tools:      irTools,
		Namespaces: irNamespaces,
		Messages:   extractToolSearchMessagesFromRawInput(inputElems),
	}
	coords := newSourceCoords(syntheticReq)
	var inheritedForMap *ToolMap
	if !toolsPresent || injectedFromInherited {
		inheritedForMap = inherited
	}
	tm, toolLosses, err := lowerTools(
		syntheticReq,
		coords,
		Route{
			Client:   protocol.ProtocolOpenAIResponses,
			Upstream: protocol.ProtocolOpenAIResponses,
			Dialect:  dialect,
		},
		inheritedForMap,
	)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if tm == nil {
		tm = &ToolMap{}
	}

	if len(toolLosses) > 0 || len(syntheticReq.Tools) != len(irTools) || (needNamespace && len(irNamespaces) > 0) {
		changed = true
		losses = append(losses, toolLosses...)
	}

	// Merge historical tool_search_output / additional_tools evidence from input[] into tm.
	if err := mergeRawHistoryIdentityEvidence(tm, inputElems, maxBytes); err != nil {
		return nil, nil, nil, false, err
	}

	rebuiltTools, toolsRewritten, err := serializeAdaptedResponsesTools(
		toolElems,
		passthroughIdx,
		syntheticReq.Tools,
		tm,
		maxBytes,
		needCustom,
		needNamespace,
		needSearch,
	)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if toolsRewritten || injectedFromInherited {
		encTools, err := encodeRawArray(rebuiltTools)
		if err != nil {
			return nil, nil, nil, false, err
		}
		scope = setRawMember(scope, "tools", encTools)
		changed = true
	}

	// Merge non-conflicting inherited mappings into inputTM when explicit tools[]
	// replaced an earlier turn's session tools so historical calls in input[]
	// still lower cleanly while returned tm tracks only the active turn's tools.
	inputTM := tm
	if toolsPresent && !injectedFromInherited && inherited != nil {
		inputTM = mergeInheritedForHistoryRewrite(tm, inherited)
	}

	if hasInputArray {
		rebuiltIn, inChanged, inLosses, err := rewriteResponsesRawInputItems(
			inputElems,
			inputTM,
			maxBytes,
			needCustom,
			needNamespace,
			needSearch,
		)
		if err != nil {
			return nil, nil, nil, false, err
		}
		if inChanged || changed {
			encIn, err := encodeRawArray(rebuiltIn)
			if err != nil {
				return nil, nil, nil, false, err
			}
			if inChanged || !bytes.Equal(encIn, mustFindMember(scope, "input")) {
				scope = setRawMember(scope, "input", encIn)
				changed = true
			}
			losses = append(losses, inLosses...)
		}
	}

	tcUpdated, tcChanged, err := rewriteResponsesRawToolChoice(scope, tm, maxBytes, needCustom, needNamespace, needSearch, &losses)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if tcChanged {
		scope = tcUpdated
		changed = true
	}

	if !tm.HasRestorations() && len(tm.DeclaredNamespaces) == 0 {
		return scope, nil, losses, changed, nil
	}
	tm.LoweredTools = cloneRawValueSlice(rebuiltTools)
	return scope, tm, losses, changed, nil
}

// mergeInheritedForHistoryRewrite returns a detached ToolMap combining active
// declarations with non-conflicting inherited namespace and custom call mappings.
func mergeInheritedForHistoryRewrite(active, inherited *ToolMap) *ToolMap {
	merged := active.Clone()
	if merged == nil {
		merged = &ToolMap{}
	}
	if inherited == nil {
		return merged
	}
	if merged.CustomTools == nil && len(inherited.CustomTools) > 0 {
		merged.CustomTools = make(map[string]bool, len(inherited.CustomTools))
	}
	for k, v := range inherited.CustomTools {
		if !merged.FunctionTools[k] {
			merged.CustomTools[k] = v
		}
	}
	if merged.CallNames == nil && len(inherited.CallNames) > 0 {
		merged.CallNames = make(map[NamespacedName]string, len(inherited.CallNames))
	}
	for ident, up := range inherited.CallNames {
		if _, exists := merged.CallNames[ident]; !exists && !merged.FunctionTools[up] {
			merged.CallNames[ident] = up
		}
	}
	if merged.NamespaceTools == nil && len(inherited.NamespaceTools) > 0 {
		merged.NamespaceTools = make(map[string]NamespacedName, len(inherited.NamespaceTools))
	}
	for up, ident := range inherited.NamespaceTools {
		if _, exists := merged.NamespaceTools[up]; !exists && !merged.FunctionTools[up] {
			merged.NamespaceTools[up] = ident
		}
	}
	return merged
}

// rebuildClientToolsFromInherited reconstructs client-shaped tool JSON items
// from inherited.LoweredTools and inherited identity maps for WS continuation turns.
func rebuildClientToolsFromInherited(lowered []jsontext.Value, inherited *ToolMap) ([]jsontext.Value, error) {
	out := make([]jsontext.Value, 0, len(lowered))
	for _, raw := range lowered {
		if raw.Kind() != '{' {
			out = append(out, jsontext.Value(bytes.Clone(raw)))
			continue
		}
		m, err := parseOrderedObject(raw)
		if err != nil {
			return nil, err
		}
		name, _ := readMemberString(m, "name")
		name = strings.TrimSpace(name)
		switch {
		case inherited.IsToolSearchProxy(name):
			tsMembers := []rawMember{{name: "type", value: mustMarshalString("tool_search")}}
			if rawDesc, hasDesc := findRawMember(m, "description"); hasDesc {
				tsMembers = append(tsMembers, rawMember{name: "description", value: rawDesc})
			}
			ts, err := encodeOrderedObject(tsMembers)
			if err != nil {
				return nil, err
			}
			out = append(out, ts)
		case inherited.IsCustomTool(name):
			m = setStringMember(m, "type", "custom")
			m = deleteRawMember(m, "parameters")
			enc, err := encodeOrderedObject(m)
			if err != nil {
				return nil, err
			}
			out = append(out, enc)
		case inherited.NamespaceTools[name].Namespace != "" && !inherited.FunctionTools[name]:
			ident := inherited.NamespaceTools[name]
			m = setStringMember(m, "type", "function")
			m = setStringMember(m, "name", ident.Name)
			childEnc, err := encodeOrderedObject(m)
			if err != nil {
				return nil, err
			}
			childArr, err := encodeRawArray([]jsontext.Value{childEnc})
			if err != nil {
				return nil, err
			}
			nsObj, err := encodeOrderedObject([]rawMember{
				{name: "type", value: mustMarshalString("namespace")},
				{name: "name", value: mustMarshalString(ident.Namespace)},
				{name: "tools", value: childArr},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, nsObj)
		default:
			out = append(out, jsontext.Value(bytes.Clone(raw)))
		}
	}
	return out, nil
}

// parseRawResponsesToolsForLowering extracts IR Tool and Namespace slices from raw tools[].
func parseRawResponsesToolsForLowering(
	rawTools []jsontext.Value,
) ([]ir.Tool, []ir.Namespace, map[int]jsontext.Value, error) {
	var tools []ir.Tool
	var namespaces []ir.Namespace
	passthrough := make(map[int]jsontext.Value)

	for _, raw := range rawTools {
		if raw.Kind() != '{' {
			idx := len(tools)
			passthrough[idx] = raw
			tools = append(tools, ir.Tool{Kind: ir.ToolHosted, Hosted: &ir.OpaqueItem{Origin: protocol.ProtocolOpenAIResponses, Raw: raw}})
			continue
		}
		m, err := parseOrderedObject(raw)
		if err != nil {
			return nil, nil, nil, err
		}
		typ, _ := readMemberString(m, "type")
		typ = strings.TrimSpace(typ)
		name, _ := readMemberString(m, "name")
		name = strings.TrimSpace(name)
		desc, _ := readMemberString(m, "description")
		deferPtr := readMemberBoolPtr(m, "defer_loading")
		strictPtr := readMemberBoolPtr(m, "strict")

		switch typ {
		case "function":
			params, _ := findRawMember(m, "parameters")
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolFunction,
				Name:         name,
				Description:  desc,
				InputSchema:  params,
				Strict:       strictPtr,
				DeferLoading: deferPtr,
			})
		case "custom":
			format, _ := findRawMember(m, "format")
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolCustom,
				Name:         name,
				Description:  desc,
				Format:       format,
				DeferLoading: deferPtr,
			})
		case "tool_search":
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolClientSearch,
				Name:         name,
				Description:  desc,
				Strict:       strictPtr,
				DeferLoading: deferPtr,
			})
		case "namespace":
			if name != "" {
				namespaces = append(namespaces, ir.Namespace{
					Name:         name,
					Description:  desc,
					DeferLoading: deferPtr,
				})
			}
			childrenRaw, hasTools := findRawMember(m, "tools")
			if !hasTools || childrenRaw.Kind() != '[' {
				childrenRaw, _ = findRawMember(m, "children")
			}
			if len(childrenRaw) > 0 && childrenRaw.Kind() == '[' {
				chElems, err := parseRawArray(childrenRaw)
				if err != nil {
					return nil, nil, nil, err
				}
				for _, ch := range chElems {
					if ch.Kind() != '{' {
						continue
					}
					cm, err := parseOrderedObject(ch)
					if err != nil {
						return nil, nil, nil, err
					}
					cType, _ := readMemberString(cm, "type")
					cName, _ := readMemberString(cm, "name")
					cName = strings.TrimSpace(cName)
					cDesc, _ := readMemberString(cm, "description")
					cDefer := readMemberBoolPtr(cm, "defer_loading")
					cStrict := readMemberBoolPtr(cm, "strict")
					switch strings.TrimSpace(cType) {
					case "function":
						cParams, _ := findRawMember(cm, "parameters")
						tools = append(tools, ir.Tool{
							Kind:         ir.ToolFunction,
							Namespace:    name,
							Name:         cName,
							Description:  cDesc,
							InputSchema:  cParams,
							Strict:       cStrict,
							DeferLoading: cDefer,
						})
					case "custom":
						cFmt, _ := findRawMember(cm, "format")
						tools = append(tools, ir.Tool{
							Kind:         ir.ToolCustom,
							Namespace:    name,
							Name:         cName,
							Description:  cDesc,
							Format:       cFmt,
							DeferLoading: cDefer,
						})
					}
				}
			}
		default:
			idx := len(tools)
			passthrough[idx] = raw
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolHosted,
				Name:         name,
				DeferLoading: deferPtr,
				Hosted:       &ir.OpaqueItem{Origin: protocol.ProtocolOpenAIResponses, Type: typ, Raw: raw},
			})
		}
	}
	return tools, namespaces, passthrough, nil
}

// extractToolSearchMessagesFromRawInput extracts completed tool_search_output
// arrays into synthetic RoleTool messages so lowerTools promotes discoveries.
func extractToolSearchMessagesFromRawInput(inputElems []jsontext.Value) []ir.Message {
	var msgs []ir.Message
	for _, item := range inputElems {
		if item.Kind() != '{' {
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			continue
		}
		typ, _ := readMemberString(m, "type")
		if strings.TrimSpace(typ) != "tool_search_output" {
			continue
		}
		if rawStatus, hasStatus := findRawMember(m, "status"); hasStatus {
			statusStr, ok := readMemberString(m, "status")
			if !ok || strings.TrimSpace(statusStr) != "completed" {
				_ = rawStatus
				continue
			}
		}
		rawDisc, ok := findRawMember(m, "tools")
		if !ok || rawDisc.Kind() != '[' {
			continue
		}
		callID, _ := readMemberString(m, "call_id")
		msgs = append(msgs, ir.Message{
			Role: ir.RoleTool,
			Parts: []ir.Part{{
				Kind: ir.PartToolResult,
				Result: &ir.ToolResult{
					CallID:  callID,
					Tool:    ir.ToolRef{Kind: ir.ToolClientSearch},
					Content: []ir.Part{{Kind: ir.PartText, Text: string(rawDisc)}},
				},
			}},
		})
	}
	return msgs
}

// serializeAdaptedResponsesTools serializes lowered tools while keeping
// untouched function and hosted tool JSON bytes verbatim when unmodified.
func serializeAdaptedResponsesTools(
	origTools []jsontext.Value,
	passthrough map[int]jsontext.Value,
	loweredIR []ir.Tool,
	_ *ToolMap,
	maxBytes int,
	needCustom, _, needSearch bool,
) ([]jsontext.Value, bool, error) {
	needStripDefer := needSearch && !hasClientSearchTool(loweredIR)
	changed := len(loweredIR) != len(origTools)
	out := make([]jsontext.Value, 0, len(loweredIR))

	// Fast path when original tools align 1-to-1 and no namespace expansion occurred.
	sameLen := len(loweredIR) == len(origTools)
	for i, lt := range loweredIR {
		if rawHosted, ok := passthrough[i]; ok && lt.Kind == ir.ToolHosted {
			if needStripDefer && rawHosted.Kind() == '{' {
				if m, err := parseOrderedObject(rawHosted); err == nil {
					if _, hasD := findRawMember(m, "defer_loading"); hasD {
						m = deleteRawMember(m, "defer_loading")
						enc, err := encodeOrderedObject(m)
						if err != nil {
							return nil, false, err
						}
						out = append(out, enc)
						changed = true
						continue
					}
				}
			}
			out = append(out, rawHosted)
			continue
		}

		if sameLen && i < len(origTools) && origTools[i].Kind() == '{' {
			m, err := parseOrderedObject(origTools[i])
			if err == nil {
				origType, _ := readMemberString(m, "type")
				origType = strings.TrimSpace(origType)
				origName, _ := readMemberString(m, "name")
				origName = strings.TrimSpace(origName)

				switch {
				case origType == "function" && lt.Kind == ir.ToolFunction && lt.Name == origName:
					if needStripDefer {
						if _, hasD := findRawMember(m, "defer_loading"); hasD {
							m = deleteRawMember(m, "defer_loading")
							enc, err := encodeOrderedObject(m)
							if err != nil {
								return nil, false, err
							}
							out = append(out, enc)
							changed = true
							continue
						}
					}
					out = append(out, origTools[i])
					continue

				case origType == "custom" && needCustom && lt.Kind == ir.ToolFunction:
					m = setStringMember(m, "type", "function")
					m = setStringMember(m, "name", lt.Name)
					m = setRawMember(m, "parameters", jsontext.Value(customToolInputSchema))
					m = deleteRawMember(m, "format")
					if needStripDefer {
						m = deleteRawMember(m, "defer_loading")
					}
					enc, err := encodeOrderedObject(m)
					if err != nil {
						return nil, false, err
					}
					out = append(out, enc)
					changed = true
					continue

				case origType == "custom" && !needCustom:
					if needStripDefer {
						if _, hasD := findRawMember(m, "defer_loading"); hasD {
							m = deleteRawMember(m, "defer_loading")
							enc, err := encodeOrderedObject(m)
							if err != nil {
								return nil, false, err
							}
							out = append(out, enc)
							changed = true
							continue
						}
					}
					out = append(out, origTools[i])
					continue

				case origType == "tool_search" && !needSearch:
					out = append(out, origTools[i])
					continue
				}
			}
		}

		changed = true
		enc, err := marshalIRToolAsResponsesWire(lt, maxBytes)
		if err != nil {
			return nil, false, err
		}
		out = append(out, enc)
	}
	return out, changed, nil
}

// marshalIRToolAsResponsesWire serializes one lowered ir.Tool into a Responses tools[] object.
func marshalIRToolAsResponsesWire(t ir.Tool, maxBytes int) (jsontext.Value, error) {
	if t.Kind == ir.ToolHosted && t.Hosted != nil && len(t.Hosted.Raw) > 0 {
		return jsontext.Value(bytes.Clone(t.Hosted.Raw)), nil
	}
	name := t.Name
	if t.Namespace != "" {
		name = flattenNamespaceToolName(t.Namespace, name, maxBytes)
	}
	switch t.Kind {
	case ir.ToolCustom:
		members := []rawMember{
			{name: "type", value: mustMarshalString("custom")},
			{name: "name", value: mustMarshalString(name)},
		}
		if t.Description != "" {
			members = append(members, rawMember{name: "description", value: mustMarshalString(t.Description)})
		}
		if len(t.Format) > 0 {
			members = append(members, rawMember{name: "format", value: t.Format})
		}
		if t.DeferLoading != nil {
			members = append(members, rawMember{name: "defer_loading", value: marshalBoolRaw(*t.DeferLoading)})
		}
		return encodeOrderedObject(members)

	case ir.ToolClientSearch:
		return encodeOrderedObject([]rawMember{
			{name: "type", value: mustMarshalString("tool_search")},
		})

	default:
		members := []rawMember{
			{name: "type", value: mustMarshalString("function")},
			{name: "name", value: mustMarshalString(name)},
		}
		if t.Description != "" {
			members = append(members, rawMember{name: "description", value: mustMarshalString(t.Description)})
		}
		if len(t.InputSchema) > 0 {
			members = append(members, rawMember{name: "parameters", value: t.InputSchema})
		}
		if t.Strict != nil {
			members = append(members, rawMember{name: "strict", value: marshalBoolRaw(*t.Strict)})
		}
		if t.DeferLoading != nil {
			members = append(members, rawMember{name: "defer_loading", value: marshalBoolRaw(*t.DeferLoading)})
		}
		return encodeOrderedObject(members)
	}
}

// collectResponsesInputHistoryMap extracts declaration evidence from
// additional_tools and tool_search_output items when tools[] is absent or reset.
func collectResponsesInputHistoryMap(
	inputElems []jsontext.Value,
	inherited *ToolMap,
	maxBytes int,
) (*ToolMap, error) {
	tm := &ToolMap{
		CustomTools:        make(map[string]bool),
		NamespaceTools:     make(map[string]NamespacedName),
		CallNames:          make(map[NamespacedName]string),
		FunctionTools:      make(map[string]bool),
		DeclaredNamespaces: make(map[string]bool),
	}
	if err := mergeRawHistoryIdentityEvidence(tm, inputElems, maxBytes); err != nil {
		return nil, err
	}
	if inherited != nil {
		maps.Copy(tm.CustomTools, inherited.CustomTools)
		if inherited.ToolSearch {
			tm.ToolSearch = true
		}
		for ident, up := range inherited.CallNames {
			if cur, exists := tm.CallNames[ident]; exists && cur != up {
				return nil, fmt.Errorf("historical tool identity conflicts with inherited mapping")
			}
			tm.CallNames[ident] = up
		}
		for up, ident := range inherited.NamespaceTools {
			if cur, exists := tm.NamespaceTools[up]; exists && cur != ident {
				return nil, fmt.Errorf("historical upstream tool name conflicts with inherited mapping")
			}
			tm.NamespaceTools[up] = ident
		}
		maps.Copy(tm.DeclaredNamespaces, inherited.DeclaredNamespaces)
	}
	return tm, nil
}

// mergeRawHistoryIdentityEvidence registers tool declarations embedded in
// historical tool_search_output and additional_tools items into tm.
func mergeRawHistoryIdentityEvidence(tm *ToolMap, inputElems []jsontext.Value, maxBytes int) error {
	for _, item := range inputElems {
		if item.Kind() != '{' {
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			continue
		}
		typ, _ := readMemberString(m, "type")
		typ = strings.TrimSpace(typ)
		if typ != "tool_search_output" && typ != "additional_tools" {
			continue
		}
		if typ == "tool_search_output" {
			if _, hasStatus := findRawMember(m, "status"); hasStatus {
				st, ok := readMemberString(m, "status")
				if !ok || strings.TrimSpace(st) != "completed" {
					continue
				}
			}
		}
		rawTools, ok := findRawMember(m, "tools")
		if !ok || rawTools.Kind() == 'n' {
			continue
		}
		if rawTools.Kind() != '[' {
			return fmt.Errorf("%s tools must be an array", typ)
		}
		var histTools []wireDiscoveredTool
		if err := unmarshalPermissive(rawTools, &histTools); err != nil {
			return err
		}
		for _, ht := range histTools {
			htType := strings.TrimSpace(ht.Type)
			htName := strings.TrimSpace(ht.Name)
			switch htType {
			case "namespace":
				if htName == "" {
					continue
				}
				tm.DeclaredNamespaces[htName] = true
				children := ht.Tools
				if len(children) == 0 {
					children = ht.Children
				}
				for _, ch := range children {
					if strings.TrimSpace(ch.Type) != "function" {
						continue
					}
					cName := strings.TrimSpace(ch.Name)
					if cName == "" {
						continue
					}
					up := flattenNamespaceToolName(htName, cName, maxBytes)
					canon := NamespacedName{Namespace: htName, Name: cName}
					if canon.Namespace == defaultFunctionsNamespace {
						canon.Namespace = ""
					}
					tm.CallNames[NamespacedName{Namespace: htName, Name: cName}] = up
					tm.NamespaceTools[up] = canon
				}
			case "function":
				if htName != "" {
					tm.CallNames[NamespacedName{Name: htName}] = htName
					tm.CallNames[NamespacedName{Namespace: defaultFunctionsNamespace, Name: htName}] = htName
					if tm.FunctionTools[htName] && htName != defaultFunctionsNamespace {
						ident := NamespacedName{Namespace: htName, Name: htName}
						tm.CallNames[ident] = htName
						tm.NamespaceTools[htName] = ident
					}
				}
			case "custom":
				if htName != "" {
					tm.CallNames[NamespacedName{Name: htName}] = htName
				}
			}
		}
	}
	return nil
}

// rewriteResponsesRawInputItems lowers custom, search, and namespaced call and
// output items in inputElems while keeping all other items (such as compaction
// and prompt_cache_breakpoint) byte-for-byte unchanged. It reports whether any
// element changed alongside input[i] LossToolLowered entries, and returns an
// error when historical replay names collide or tool_search_output omits a
// non-empty string call_id.
func rewriteResponsesRawInputItems(
	inputElems []jsontext.Value,
	tm *ToolMap,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
) ([]jsontext.Value, bool, []ir.Loss, error) {
	var syntheticMsgs []ir.Message
	for _, item := range inputElems {
		if item.Kind() != '{' {
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			continue
		}
		typ, _ := readMemberString(m, "type")
		switch strings.TrimSpace(typ) {
		case "function_call":
			ns, _ := readMemberString(m, "namespace")
			name, _ := readMemberString(m, "name")
			syntheticMsgs = append(syntheticMsgs, ir.Message{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{Tool: ir.ToolRef{Kind: ir.ToolFunction, Namespace: ns, Name: name}},
				}},
			})
		case "custom_tool_call":
			name, _ := readMemberString(m, "name")
			syntheticMsgs = append(syntheticMsgs, ir.Message{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{Tool: ir.ToolRef{Kind: ir.ToolCustom, Name: name}},
				}},
			})
		}
	}
	historyNames, err := allocateIRHistoryNames(syntheticMsgs, tm, maxBytes, needNamespace, false)
	if err != nil {
		return nil, false, nil, err
	}

	var losses []ir.Loss
	changed := false
	out := make([]jsontext.Value, len(inputElems))

	for idx, item := range inputElems {
		if item.Kind() != '{' {
			out[idx] = item
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			return nil, false, nil, err
		}
		typ, _ := readMemberString(m, "type")
		typ = strings.TrimSpace(typ)
		iPath := fmt.Sprintf("input[%d]", idx)

		switch typ {
		case "custom_tool_call":
			if needCustom {
				name, _ := readMemberString(m, "name")
				trimmedName := strings.TrimSpace(name)
				ns, _ := readMemberString(m, "namespace")
				trimmedNS := strings.TrimSpace(ns)
				targetName := trimmedName
				if needNamespace && trimmedNS != "" {
					targetName = flattenNamespaceToolName(trimmedNS, targetName, maxBytes)
					m = deleteRawMember(m, "namespace")
				}
				sanitized, _ := sanitizeExecutableToolName(targetName, maxBytes)
				inStr, _ := readMemberString(m, "input")
				m = setStringMember(m, "type", "function_call")
				m = setStringMember(m, "name", sanitized)
				m = setStringMember(m, "arguments", wrapCustomToolInput(inStr))
				m = deleteRawMember(m, "input")
				m = normalizeRawItemIDMember(m)
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "custom_tool_call_output":
			if needCustom {
				m = setStringMember(m, "type", "function_call_output")
				m = normalizeRawItemIDMember(m)
				m = normalizeRawToolOutputMember(m)
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "tool_search_call":
			if needSearch {
				argsStr := extractRawArgumentsAsString(m)
				m = setStringMember(m, "type", "function_call")
				m = setStringMember(m, "name", toolSearchProxyName)
				m = setStringMember(m, "arguments", argsStr)
				m = deleteRawMember(m, "execution")
				m = normalizeRawItemIDMember(m)
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "tool_search_output":
			if needSearch {
				callID, _ := readMemberString(m, "call_id")
				if strings.TrimSpace(callID) == "" {
					return nil, false, nil, fmt.Errorf("tool_search_output requires non-empty string call_id")
				}
				m = setStringMember(m, "type", "function_call_output")
				m = normalizeRawItemIDMember(m)
				if _, hasOut := findRawMember(m, "output"); !hasOut {
					if rawDisc, hasDisc := findRawMember(m, "tools"); hasDisc {
						m = setRawMember(m, "output", rawDisc)
					}
				}
				m = normalizeRawToolOutputMember(m)
				m = deleteRawMember(m, "tools")
				m = deleteRawMember(m, "status")
				m = deleteRawMember(m, "execution")
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "function_call":
			if needNamespace {
				ns, hasNS := readMemberString(m, "namespace")
				name, _ := readMemberString(m, "name")
				if hasNS || ns != "" {
					resolved := name
					if ns != "" && ns != defaultFunctionsNamespace {
						var ok bool
						resolved, ok = historyNames[NamespacedName{Namespace: ns, Name: name}]
						if !ok {
							return nil, false, nil, fmt.Errorf("cannot convert historical tool call %q in namespace %q", name, ns)
						}
					}
					itemChanged := false
					if resolved != name {
						m = setStringMember(m, "name", resolved)
						itemChanged = true
					}
					if _, present := findRawMember(m, "namespace"); present {
						m = deleteRawMember(m, "namespace")
						itemChanged = true
					}
					if itemChanged {
						enc, err := encodeOrderedObject(m)
						if err != nil {
							return nil, false, nil, err
						}
						out[idx] = enc
						changed = true
						if ns != "" && ns != defaultFunctionsNamespace {
							losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
						}
						continue
					}
				}
			}
			out[idx] = item

		default:
			out[idx] = item
		}
	}
	return out, changed, losses, nil
}

// rewriteResponsesRawToolChoice lowers custom, search, and namespace tool_choice objects on scope.
func rewriteResponsesRawToolChoice(
	scope []rawMember,
	tm *ToolMap,
	_ int,
	needCustom, needNamespace, needSearch bool,
	losses *[]ir.Loss,
) ([]rawMember, bool, error) {
	rawTC, ok := findRawMember(scope, "tool_choice")
	if !ok || rawTC.Kind() != '{' {
		return scope, false, nil
	}
	m, err := parseOrderedObject(rawTC)
	if err != nil {
		return nil, false, err
	}
	typ, _ := readMemberString(m, "type")
	typ = strings.TrimSpace(typ)
	name, _ := readMemberString(m, "name")
	name = strings.TrimSpace(name)
	ns, _ := readMemberString(m, "namespace")

	if needNamespace && typ == "namespace" {
		if tm != nil && (tm.DeclaredNamespaces[name] || hasNamespaceInToolMap(tm, name)) {
			scope = setRawMember(scope, "tool_choice", jsontext.Value(`"auto"`))
			*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
			return scope, true, nil
		}
		return nil, false, fmt.Errorf("cannot convert namespace choice %q without a declared group", name)
	}

	tcChanged := false
	if needNamespace && ns != "" {
		targetName := name
		useNestedFn := false
		if targetName == "" {
			if rawFn, hasFn := findRawMember(m, "function"); hasFn && rawFn.Kind() == '{' {
				if fnMembers, err := parseOrderedObject(rawFn); err == nil {
					targetName, _ = readMemberString(fnMembers, "name")
					useNestedFn = true
				}
			}
		}
		resolved, err := tm.ResolveCallName(ns, targetName)
		if err != nil {
			return nil, false, err
		}
		if useNestedFn {
			rawFn, _ := findRawMember(m, "function")
			fnMembers, _ := parseOrderedObject(rawFn)
			fnMembers = setStringMember(fnMembers, "name", resolved)
			encFn, err := encodeOrderedObject(fnMembers)
			if err != nil {
				return nil, false, err
			}
			m = setRawMember(m, "function", encFn)
		} else {
			m = setStringMember(m, "name", resolved)
		}
		m = deleteRawMember(m, "namespace")
		name = resolved
		tcChanged = true
	}

	if needCustom && typ == "custom" && tm.IsCustomTool(name) {
		m = setStringMember(m, "type", "function")
		tcChanged = true
	} else if needSearch && typ == "tool_search" && tm != nil && tm.ToolSearch {
		m = []rawMember{
			{name: "type", value: mustMarshalString("function")},
			{name: "name", value: mustMarshalString(toolSearchProxyName)},
		}
		tcChanged = true
	}

	if !tcChanged {
		return scope, false, nil
	}
	encTC, err := encodeOrderedObject(m)
	if err != nil {
		return nil, false, err
	}
	scope = setRawMember(scope, "tool_choice", encTC)
	*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
	return scope, true, nil
}

// restoreResponsesEnvelopeMembers restores output[] items on a buffered response
// or terminal SSE event envelope.
func restoreResponsesEnvelopeMembers(members []rawMember, tools *ToolMap) ([]rawMember, bool, error) {
	changed := false
	if rawOut, ok := findRawMember(members, "output"); ok && rawOut.Kind() == '[' {
		rebuilt, outChanged, err := restoreResponsesOutputArray(rawOut, tools)
		if err != nil {
			return nil, false, err
		}
		if outChanged {
			members = setRawMember(members, "output", rebuilt)
			changed = true
		}
	}
	if rawResp, ok := findRawMember(members, "response"); ok && rawResp.Kind() == '{' {
		rMembers, err := parseOrderedObject(rawResp)
		if err != nil {
			return nil, false, err
		}
		if nestedOut, hasOut := findRawMember(rMembers, "output"); hasOut && nestedOut.Kind() == '[' {
			rebuilt, nChanged, err := restoreResponsesOutputArray(nestedOut, tools)
			if err != nil {
				return nil, false, err
			}
			if nChanged {
				rMembers = setRawMember(rMembers, "output", rebuilt)
				encResp, err := encodeOrderedObject(rMembers)
				if err != nil {
					return nil, false, err
				}
				members = setRawMember(members, "response", encResp)
				changed = true
			}
		}
	}
	return members, changed, nil
}

// restoreResponsesOutputArray restores function_call items inside output[] matching tools.
func restoreResponsesOutputArray(rawOutput jsontext.Value, tools *ToolMap) (jsontext.Value, bool, error) {
	items, err := parseRawArray(rawOutput)
	if err != nil {
		return nil, false, err
	}
	changed := false
	out := make([]jsontext.Value, len(items))
	for i, item := range items {
		if item.Kind() != '{' {
			out[i] = item
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			return nil, false, err
		}
		typ, _ := readMemberString(m, "type")
		if strings.TrimSpace(typ) != "function_call" {
			out[i] = item
			continue
		}
		name, _ := readMemberString(m, "name")
		trimmedName := strings.TrimSpace(name)
		itemID, _ := readMemberString(m, "id")

		switch {
		case tools.IsCustomTool(trimmedName):
			orig, _ := tools.LookupCustomTool(trimmedName)
			args := extractRawArgumentsAsString(m)
			m = setStringMember(m, "type", "custom_tool_call")
			if retyped := retypeToolCallItemID(strings.TrimSpace(itemID), "custom_tool_call"); retyped != itemID && itemID != "" {
				m = setStringMember(m, "id", retyped)
			}
			m = setStringMember(m, "name", orig.Name)
			m = setStringMember(m, "input", unwrapCustomToolInput(args))
			m = deleteRawMember(m, "arguments")
			if orig.Namespace == "" {
				m = deleteRawMember(m, "namespace")
			} else {
				m = setStringMember(m, "namespace", orig.Namespace)
			}
			enc, err := encodeOrderedObject(m)
			if err != nil {
				return nil, false, err
			}
			out[i] = enc
			changed = true

		case tools.IsToolSearchProxy(trimmedName):
			args := extractRawArgumentsAsString(m)
			m = setStringMember(m, "type", "tool_search_call")
			if retyped := retypeToolCallItemID(strings.TrimSpace(itemID), "tool_search_call"); retyped != itemID && itemID != "" {
				m = setStringMember(m, "id", retyped)
			}
			m = setStringMember(m, "execution", "client")
			m = setRawMember(m, "arguments", normalizeSearchArgumentsRaw(args))
			m = deleteRawMember(m, "name")
			m = deleteRawMember(m, "namespace")
			enc, err := encodeOrderedObject(m)
			if err != nil {
				return nil, false, err
			}
			out[i] = enc
			changed = true

		default:
			if pair, found := tools.LookupNamespaceTool(trimmedName); found {
				itemChanged := false
				if name != pair.Name {
					m = setStringMember(m, "name", pair.Name)
					itemChanged = true
				}
				if pair.Namespace == "" {
					if _, hasNS := findRawMember(m, "namespace"); hasNS {
						m = deleteRawMember(m, "namespace")
						itemChanged = true
					}
				} else {
					curNS, _ := readMemberString(m, "namespace")
					if curNS != pair.Namespace {
						m = setStringMember(m, "namespace", pair.Namespace)
						itemChanged = true
					}
				}
				if itemChanged {
					enc, err := encodeOrderedObject(m)
					if err != nil {
						return nil, false, err
					}
					out[i] = enc
					changed = true
					continue
				}
			}
			out[i] = item
		}
	}
	if !changed {
		return rawOutput, false, nil
	}
	enc, err := encodeRawArray(out)
	if err != nil {
		return nil, false, err
	}
	return enc, true, nil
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

// normalizeRawItemIDMember retypes ctc_/tsc_ item IDs to fc_ or removes incompatible non-empty IDs.
func normalizeRawItemIDMember(members []rawMember) []rawMember {
	id, ok := readMemberString(members, "id")
	if !ok {
		return members
	}
	norm, changed := normalizeLoweredItemID(id)
	if !changed {
		return members
	}
	if norm == "" {
		return deleteRawMember(members, "id")
	}
	return setStringMember(members, "id", norm)
}

// normalizeRawToolOutputMember keeps string or supported content-array outputs and stringifies others.
func normalizeRawToolOutputMember(members []rawMember) []rawMember {
	rawOut, ok := findRawMember(members, "output")
	if !ok || rawOut.Kind() == '"' {
		return members
	}
	if rawOut.Kind() == 'n' {
		return setStringMember(members, "output", "")
	}
	if rawOut.Kind() == '[' && isSupportedResponsesOutputPartArray(rawOut) {
		return members
	}
	return setStringMember(members, "output", string(bytes.TrimSpace(rawOut)))
}

// isSupportedResponsesOutputPartArray reports whether rawArr is a non-empty array of input_text/input_image/input_file blocks.
func isSupportedResponsesOutputPartArray(rawArr jsontext.Value) bool {
	elems, err := parseRawArray(rawArr)
	if err != nil || len(elems) == 0 {
		return false
	}
	for _, el := range elems {
		if el.Kind() != '{' {
			return false
		}
		m, err := parseOrderedObject(el)
		if err != nil {
			return false
		}
		typ, _ := readMemberString(m, "type")
		switch typ {
		case "input_text", "input_image", "input_file":
		default:
			return false
		}
	}
	return true
}

// extractRawArgumentsAsString extracts string or raw JSON "arguments" from members.
func extractRawArgumentsAsString(members []rawMember) string {
	rawArgs, ok := findRawMember(members, "arguments")
	if !ok || len(rawArgs) == 0 {
		return "{}"
	}
	if rawArgs.Kind() == '"' {
		var s string
		if err := unmarshalPermissive(rawArgs, &s); err == nil {
			return s
		}
	}
	return string(bytes.TrimSpace(rawArgs))
}

// normalizeSearchArgumentsRaw converts arguments text into a valid JSON value for tool_search_call.arguments.
func normalizeSearchArgumentsRaw(args string) jsontext.Value {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return jsontext.Value("{}")
	}
	dec := jsontext.NewDecoder(strings.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	val, err := dec.ReadValue()
	if err == nil {
		// Clone val before calling ReadToken because jsontext.Decoder reuses its
		// internal token buffer on the subsequent EOF probe.
		cloned := bytes.Clone(val)
		if _, tailErr := dec.ReadToken(); errors.Is(tailErr, io.EOF) {
			return jsontext.Value(cloned)
		}
	}
	return mustMarshalString(trimmed)
}

// hasNamespaceInToolMap reports whether tm has any registered tool belonging to ns.
func hasNamespaceInToolMap(tm *ToolMap, ns string) bool {
	for ident := range tm.CallNames {
		if ident.Namespace == ns {
			return true
		}
	}
	for _, ident := range tm.NamespaceTools {
		if ident.Namespace == ns {
			return true
		}
	}
	return false
}

// readMemberInt64 decodes an integer JSON member from members.
func readMemberInt64(members []rawMember, key string) (int64, bool) {
	raw, ok := findRawMember(members, key)
	if !ok || len(raw) == 0 || raw.Kind() != '0' {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// readMemberBoolPtr decodes an optional boolean JSON member from members.
func readMemberBoolPtr(members []rawMember, key string) *bool {
	raw, ok := findRawMember(members, key)
	if !ok || len(raw) == 0 {
		return nil
	}
	switch raw.Kind() {
	case 't':
		v := true
		return &v
	case 'f':
		v := false
		return &v
	default:
		return nil
	}
}

// marshalBoolRaw returns the JSON literal bytes for v.
func marshalBoolRaw(v bool) jsontext.Value {
	if v {
		return jsontext.Value("true")
	}
	return jsontext.Value("false")
}

// mustFindMember returns key's raw value or nil when absent.
func mustFindMember(members []rawMember, key string) jsontext.Value {
	v, _ := findRawMember(members, key)
	return v
}

// cloneRawValueSlice returns an independent deep copy of each jsontext.Value element in in.
func cloneRawValueSlice(in []jsontext.Value) []jsontext.Value {
	if len(in) == 0 {
		return nil
	}
	out := make([]jsontext.Value, len(in))
	for i, v := range in {
		out[i] = jsontext.Value(bytes.Clone(v))
	}
	return out
}
