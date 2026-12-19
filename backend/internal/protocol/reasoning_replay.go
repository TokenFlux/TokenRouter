package protocol

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"slices"
	"strings"
)

// reasoning_replay.go provides shared lossless JSON rewriting rules for
// disabling Anthropic Messages top-level thinking and stripping OpenAI
// Responses encrypted reasoning replay state. Native carrier replay and
// same-provider recovery retries live in separate pure protocol packages that
// cannot import one another; keeping both rules here gives them a single source
// of truth while preserving member order, arbitrary-precision integers, and
// invalid UTF-8 tolerance via encoding/json/jsontext.
//
// DisableMessagesThinkingBytes removes top-level thinking together with any
// dependent clear_thinking_20251015 context_management edit so Anthropic
// endpoints never reject a downgraded request with an orphaned strategy.
// StripResponsesReasoningReplayState pairs with ResponsesReasoningHasFollower to
// drop encrypted_content and literal null content, omitting reasoning items that
// retain no visible plaintext or lack a following assistant turn or tool call.

const (
	// ClearThinkingStrategyType names the Anthropic Messages context_management
	// edit strategy that upstream rejects when top-level thinking is absent or
	// disabled.
	ClearThinkingStrategyType = "clear_thinking_20251015"

	// DummyThoughtSignature is the Gemini compatibility sentinel used to bypass
	// upstream thoughtSignature validation when replaying unsigned or cross-account
	// history parts.
	DummyThoughtSignature = "skip_thought_signature_validator"

	// RemovedAssistantPlaceholderText fills an assistant or model turn emptied
	// after foreign thinking blocks are stripped on Messages or Gemini replay.
	RemovedAssistantPlaceholderText = "(assistant content removed)"
)

// rawJSONMember pairs one decoded JSON object key with its cloned raw value
// bytes in wire encounter order.
type rawJSONMember struct {
	name  string         // decoded JSON object key
	value jsontext.Value // cloned raw JSON value bytes
}

// DisableMessagesThinkingBytes removes the top-level thinking member and any
// dependent clear_thinking_20251015 entries from context_management.edits while
// streaming untouched members, key order, and 64-bit integer literals verbatim.
// Empty, malformed, duplicate-key, non-object, or trailing-data payloads, as
// well as objects without a top-level thinking member, return body and false
// without mutating context_management.
//
// When removing clear_thinking_20251015 empties context_management.edits, edits
// is deleted if sibling keys remain; otherwise context_management itself is
// omitted instead of emitting an empty object.
func DisableMessagesThinkingBytes(body []byte) ([]byte, bool) {
	if len(body) == 0 || (!bytes.Contains(body, []byte("thinking")) && !bytes.Contains(body, []byte(`\u`))) {
		return body, false
	}
	hasThinking, err := scanMessagesThinkingTopLevel(body)
	if err != nil || !hasThinking {
		return body, false
	}

	dec := newPermissiveJSONDecoder(body)
	if _, err := dec.ReadToken(); err != nil {
		return body, false
	}
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return body, false
	}
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return body, false
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return body, false
		}
		if key == "thinking" {
			continue
		}
		if key == "context_management" && len(val) > 0 && val.Kind() == '{' {
			updatedCM, keepCM, changedCM := stripClearThinkingContextManagement(val)
			if changedCM {
				if !keepCM {
					continue
				}
				val = updatedCM
			}
		}
		if err := enc.WriteToken(jsontext.String(key)); err != nil {
			return body, false
		}
		if err := enc.WriteValue(val); err != nil {
			return body, false
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return body, false
	}
	if err := enc.WriteToken(jsontext.EndObject); err != nil {
		return body, false
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), true
}

// ResponsesReasoningHasFollower reports whether items[start+1:] reaches an
// associated assistant message or tool call item before hitting end-of-slice, a
// non-object element, or a user/tool-output item. Intervening reasoning items
// are skipped, and objects with an empty type and non-empty role are treated as
// messages to match Responses wire shorthand.
func ResponsesReasoningHasFollower(items []jsontext.Value, start int) bool {
	for j := start + 1; j < len(items); j++ {
		if len(items[j]) == 0 || items[j].Kind() != '{' {
			return false
		}
		members, err := parseOrderedJSONObject(items[j])
		if err != nil {
			return false
		}
		typ, _ := readRawJSONMemberString(members, "type")
		role, _ := readRawJSONMemberString(members, "role")
		if typ == "" && role != "" {
			typ = "message"
		}
		if typ == "reasoning" {
			continue
		}
		switch typ {
		case "message":
			return role == "assistant"
		case "function_call", "custom_tool_call", "tool_search_call",
			"web_search_call", "mcp_call", "image_generation_call", "local_shell_call":
			return true
		default:
			return false
		}
	}
	return false
}

// StripResponsesReasoningReplayState removes encrypted_content and literal null
// content from one serialized Responses reasoning item object. When neither
// field is present, elem is returned unchanged with changed false and keep true.
//
// After stripping, the item survives only when hasFollower is true and at least
// one non-empty plaintext summary or content value remains; otherwise it returns
// nil, true, false, nil so callers drop empty or dangling reasoning items. When
// storeFalse is true on a retained item, its synthetic id field is also deleted.
func StripResponsesReasoningReplayState(
	elem jsontext.Value,
	storeFalse bool,
	hasFollower bool,
) (jsontext.Value, bool, bool, error) {
	members, err := parseOrderedJSONObject(elem)
	if err != nil {
		return elem, false, false, err
	}
	changed := false
	if _, hasEnc := findRawJSONMember(members, "encrypted_content"); hasEnc {
		members = deleteRawJSONMember(members, "encrypted_content")
		changed = true
	}
	if rawContent, hasContent := findRawJSONMember(members, "content"); hasContent && bytes.Equal(bytes.TrimSpace(rawContent), []byte("null")) {
		// Drop literal null content alongside stripped ciphertext so Responses
		// upstreams such as xAI do not reject the retained summary item.
		members = deleteRawJSONMember(members, "content")
		changed = true
	}
	if !changed {
		return elem, false, true, nil
	}
	if !hasFollower || !reasoningMembersHaveVisibleBody(members) {
		return nil, true, false, nil
	}
	if storeFalse {
		members = deleteRawJSONMember(members, "id")
	}
	rebuilt, err := encodeOrderedJSONObject(members)
	if err != nil {
		return nil, false, false, err
	}
	return rebuilt, true, true, nil
}

// scanMessagesThinkingTopLevel validates that body is a single JSON object
// without duplicate keys or trailing tokens and reports whether it contains a
// top-level thinking member.
func scanMessagesThinkingTopLevel(body []byte) (bool, error) {
	dec := newPermissiveJSONDecoder(body)
	tok, err := dec.ReadToken()
	if err != nil {
		return false, err
	}
	if tok.Kind() != '{' {
		return false, io.ErrUnexpectedEOF
	}
	hasThinking := false
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return false, kErr
		}
		if kTok.String() == "thinking" {
			hasThinking = true
		}
		if err := dec.SkipValue(); err != nil {
			return false, err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return false, io.ErrUnexpectedEOF
	}
	return hasThinking, nil
}

// stripClearThinkingContextManagement removes clear_thinking_20251015 entries
// from rawCM.edits while preserving unrelated edits and sibling keys verbatim.
// keep is false only when removing edits leaves context_management empty.
func stripClearThinkingContextManagement(rawCM jsontext.Value) (updated jsontext.Value, keep bool, changed bool) {
	cmMembers, err := parseOrderedJSONObject(rawCM)
	if err != nil {
		return rawCM, true, false
	}
	rawEdits, hasEdits := findRawJSONMember(cmMembers, "edits")
	if !hasEdits || len(rawEdits) == 0 || rawEdits.Kind() != '[' {
		return rawCM, true, false
	}
	edits, err := parseRawJSONArray(rawEdits)
	if err != nil {
		return rawCM, true, false
	}
	kept := make([]jsontext.Value, 0, len(edits))
	removed := false
	for _, edit := range edits {
		if len(edit) == 0 || edit.Kind() != '{' {
			kept = append(kept, edit)
			continue
		}
		eMembers, eErr := parseOrderedJSONObject(edit)
		if eErr != nil {
			return rawCM, true, false
		}
		if eType, _ := readRawJSONMemberString(eMembers, "type"); eType == ClearThinkingStrategyType {
			removed = true
			continue
		}
		kept = append(kept, edit)
	}
	if !removed {
		return rawCM, true, false
	}
	if len(kept) == 0 {
		if len(cmMembers) == 1 {
			return nil, false, true
		}
		cmMembers = deleteRawJSONMember(cmMembers, "edits")
		rebuiltCM, encErr := encodeOrderedJSONObject(cmMembers)
		if encErr != nil {
			return rawCM, true, false
		}
		return rebuiltCM, true, true
	}
	encEdits, err := encodeRawJSONArray(kept)
	if err != nil {
		return rawCM, true, false
	}
	cmMembers = setRawJSONMember(cmMembers, "edits", encEdits)
	rebuiltCM, err := encodeOrderedJSONObject(cmMembers)
	if err != nil {
		return rawCM, true, false
	}
	return rebuiltCM, true, true
}

// reasoningMembersHaveVisibleBody reports whether a Responses reasoning object
// retains at least one non-empty plaintext summary or content value.
func reasoningMembersHaveVisibleBody(members []rawJSONMember) bool {
	for _, field := range []string{"summary", "content"} {
		if raw, ok := findRawJSONMember(members, field); ok && isVisibleReasoningJSONValue(raw) {
			return true
		}
	}
	return false
}

// isVisibleReasoningJSONValue reports whether raw is a non-blank JSON string or
// a JSON array containing at least one object with a non-empty text field.
func isVisibleReasoningJSONValue(raw jsontext.Value) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == 'n' {
		return false
	}
	switch trimmed[0] {
	case '[':
		elems, err := parseRawJSONArray(trimmed)
		if err != nil {
			return false
		}
		for _, el := range elems {
			if len(el) == 0 || el.Kind() != '{' {
				continue
			}
			elMembers, err := parseOrderedJSONObject(el)
			if err != nil {
				continue
			}
			if txt, ok := readRawJSONMemberString(elMembers, "text"); ok && txt != "" {
				return true
			}
		}
		return false
	case '"':
		var s string
		return jsonv2.Unmarshal(trimmed, &s, jsontext.AllowInvalidUTF8(true)) == nil && strings.TrimSpace(s) != ""
	default:
		return false
	}
}

// newPermissiveJSONDecoder constructs a jsontext.Decoder over a capacity-clipped
// view of raw with invalid UTF-8 tolerated and duplicate keys rejected.
func newPermissiveJSONDecoder(raw []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewBuffer(slices.Clip(raw)), jsontext.AllowInvalidUTF8(true))
}

// parseOrderedJSONObject decodes raw as a single JSON object into ordered raw
// members with invalid UTF-8 tolerated and duplicate keys rejected.
func parseOrderedJSONObject(raw []byte) ([]rawJSONMember, error) {
	dec := newPermissiveJSONDecoder(raw)
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '{' {
		return nil, io.ErrUnexpectedEOF
	}
	var members []rawJSONMember
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return nil, kErr
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return nil, vErr
		}
		members = append(members, rawJSONMember{
			name:  key,
			value: val.Clone(),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	return members, nil
}

// parseRawJSONArray decodes raw as a JSON array of cloned element values with
// invalid UTF-8 tolerated.
func parseRawJSONArray(raw jsontext.Value) ([]jsontext.Value, error) {
	dec := newPermissiveJSONDecoder(raw)
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '[' {
		return nil, io.ErrUnexpectedEOF
	}
	var elems []jsontext.Value
	for dec.PeekKind() != ']' {
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return nil, vErr
		}
		elems = append(elems, val.Clone())
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	return elems, nil
}

// encodeOrderedJSONObject serializes ordered raw members into a compact JSON
// object preserving member order and tolerating invalid UTF-8 bytes.
func encodeOrderedJSONObject(members []rawJSONMember) (jsontext.Value, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return nil, err
	}
	for _, m := range members {
		if err := enc.WriteToken(jsontext.String(m.name)); err != nil {
			return nil, err
		}
		if err := enc.WriteValue(m.value); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndObject); err != nil {
		return nil, err
	}
	return jsontext.Value(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// encodeRawJSONArray serializes raw JSON elements into a compact JSON array
// tolerating invalid UTF-8 bytes.
func encodeRawJSONArray(elems []jsontext.Value) (jsontext.Value, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
	if err := enc.WriteToken(jsontext.BeginArray); err != nil {
		return nil, err
	}
	for _, el := range elems {
		if err := enc.WriteValue(el); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndArray); err != nil {
		return nil, err
	}
	return jsontext.Value(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// findRawJSONMember returns the raw value for name and whether it was present.
func findRawJSONMember(members []rawJSONMember, name string) (jsontext.Value, bool) {
	for _, m := range members {
		if m.name == name {
			return m.value, true
		}
	}
	return nil, false
}

// readRawJSONMemberString decodes a string member named name with invalid UTF-8
// tolerated. Absent or non-string values return "" and false.
func readRawJSONMemberString(members []rawJSONMember, name string) (string, bool) {
	raw, ok := findRawJSONMember(members, name)
	if !ok || len(raw) == 0 || raw.Kind() != '"' {
		return "", false
	}
	var s string
	if err := jsonv2.Unmarshal(raw, &s, jsontext.AllowInvalidUTF8(true)); err != nil {
		return "", false
	}
	return s, true
}

// setRawJSONMember returns a copy of members with name replaced in place or
// appended when absent.
func setRawJSONMember(members []rawJSONMember, name string, val jsontext.Value) []rawJSONMember {
	out := make([]rawJSONMember, 0, len(members)+1)
	replaced := false
	for _, m := range members {
		if m.name == name {
			if !replaced {
				out = append(out, rawJSONMember{name: name, value: val})
				replaced = true
			}
			continue
		}
		out = append(out, m)
	}
	if !replaced {
		out = append(out, rawJSONMember{name: name, value: val})
	}
	return out
}

// deleteRawJSONMember returns a copy of members omitting every entry matching name.
func deleteRawJSONMember(members []rawJSONMember, name string) []rawJSONMember {
	out := make([]rawJSONMember, 0, len(members))
	for _, m := range members {
		if m.name != name {
			out = append(out, m)
		}
	}
	return out
}
