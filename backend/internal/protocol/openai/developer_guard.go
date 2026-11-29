package openai

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"strings"
)

// developer_guard.go inserts leading developer guard messages into raw
// Responses JSON request bodies without re-decoding existing items.
// Converted Claude Code bridges onto non-Codex Responses upstreams attach
// task-tracking guidance immediately after leading developer instructions while
// keeping the full conversation history intact.
//
// Operating on raw jsontext.Value slices preserves top-level field ordering,
// structured array outputs on function_call_output items, unmodeled Extra
// extensions, 64-bit integer precision, and invalid UTF-8 sequences that typed
// ResponsesInputItem round trips would discard or coerce. Duplicate injection
// is prevented by checking raw and decoded string tokens against caller-supplied
// guard markers before mutating the input array.

// rawResponsesObjectMember holds one top-level JSON object member's decoded
// name and raw value slice for lossless reassembly.
type rawResponsesObjectMember struct {
	name  string         // decoded member name for key lookup and emission
	value jsontext.Value // original raw JSON member value bytes
}

// responsesGuardItemHeader captures the string discriminators and raw content
// bytes needed to detect leading developer messages and existing guard markers.
type responsesGuardItemHeader struct {
	itemType   string         // item "type" field value
	role       string         // item "role" field value
	contentRaw jsontext.Value // raw "content" field value when present
}

// compatDeveloperGuardPart serializes the single input_text part inside an
// injected developer guard message.
type compatDeveloperGuardPart struct {
	Type string `json:"type"` // literal "input_text" content part discriminator
	Text string `json:"text"` // injected developer guard guidance text
}

// compatDeveloperGuardItem serializes an injected developer message item for
// Responses input arrays.
type compatDeveloperGuardItem struct {
	Type    string                     `json:"type"`    // literal "message" input item discriminator
	Role    string                     `json:"role"`    // literal "developer" role value
	Content []compatDeveloperGuardPart `json:"content"` // single-element input_text content array
}

// InsertResponsesLeadingDeveloperGuardBytes inserts a developer message carrying
// guardText immediately after leading developer message items in body's input
// array. Malformed JSON, empty guardText, absent or empty array input, or an
// existing item whose content contains any non-blank marker return body
// unchanged with false.
//
// Leading item detection trims string type and role fields so whitespace-padded
// developer messages stay ahead of the injected guard while subsequent user,
// reasoning, and tool history keeps its exact order and raw JSON bytes.
func InsertResponsesLeadingDeveloperGuardBytes(body []byte, guardText string, markers ...string) ([]byte, bool) {
	if len(body) == 0 || guardText == "" {
		return body, false
	}

	members, inputIdx, ok := readResponsesTopLevelMembers(body)
	if !ok || inputIdx < 0 {
		return body, false
	}

	items, ok := readResponsesRawJSONArray(members[inputIdx].value)
	if !ok || len(items) == 0 {
		return body, false
	}

	headers := make([]responsesGuardItemHeader, len(items))
	for i, item := range items {
		headers[i] = inspectResponsesGuardItem(item)
		for _, marker := range markers {
			trimmedMarker := strings.TrimSpace(marker)
			if trimmedMarker != "" && rawContentContainsNeedle(headers[i].contentRaw, trimmedMarker) {
				return body, false
			}
		}
	}

	guardRaw, err := jsonv2.Marshal(compatDeveloperGuardItem{
		Type: "message",
		Role: "developer",
		Content: []compatDeveloperGuardPart{{
			Type: "input_text",
			Text: guardText,
		}},
	}, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		// Leave the caller's request untouched when guard marshaling fails rather
		// than mutating the input list with an empty element.
		return body, false
	}

	// Place the injected guard after initial developer instructions so task
	// guidance stays grouped with the leading instruction prefix.
	insertAt := 0
	for insertAt < len(headers) &&
		strings.TrimSpace(headers[insertAt].itemType) == "message" &&
		strings.TrimSpace(headers[insertAt].role) == "developer" {
		insertAt++
	}

	nextItems := make([]jsontext.Value, 0, len(items)+1)
	nextItems = append(nextItems, items[:insertAt]...)
	nextItems = append(nextItems, jsontext.Value(guardRaw))
	nextItems = append(nextItems, items[insertAt:]...)

	encodedInput, err := encodeResponsesRawJSONArray(nextItems)
	if err != nil {
		// Preserve the untouched input document if array assembly fails so the
		// caller can still forward the unguarded request safely.
		return body, false
	}
	members[inputIdx].value = encodedInput
	updated, err := encodeResponsesTopLevelMembers(members)
	if err != nil {
		// Return the original byte slice if top-level object re-encoding fails so
		// downstream stages never observe a half-written payload.
		return body, false
	}
	return updated, true
}

// readResponsesTopLevelMembers parses a root JSON object into ordered raw
// members and records the last top-level input member index when present.
// Non-object payloads, syntax errors, or trailing tokens after the root object
// return nil, -1, and false.
func readResponsesTopLevelMembers(body []byte) ([]rawResponsesObjectMember, int, bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return nil, -1, false
	}

	var members []rawResponsesObjectMember
	inputIdx := -1
	for dec.PeekKind() != '}' {
		nameTok, err := dec.ReadToken()
		if err != nil || nameTok.Kind() != '"' {
			return nil, -1, false
		}
		name := nameTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return nil, -1, false
		}
		if name == "input" {
			inputIdx = len(members)
		}
		members = append(members, rawResponsesObjectMember{
			name:  name,
			value: bytes.Clone(val),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, -1, false
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, -1, false
	}
	return members, inputIdx, true
}

// readResponsesRawJSONArray splits a raw JSON array value into independent
// cloned element slices while permitting invalid UTF-8 bytes. Non-array JSON
// values or malformed elements return nil and false.
func readResponsesRawJSONArray(raw jsontext.Value) ([]jsontext.Value, bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '[' {
		return nil, false
	}
	var items []jsontext.Value
	for dec.PeekKind() != ']' {
		val, err := dec.ReadValue()
		if err != nil {
			return nil, false
		}
		items = append(items, bytes.Clone(val))
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, false
	}
	return items, true
}

// inspectResponsesGuardItem reads top-level type, role, and cloned raw content
// members from one raw Responses input item object. Non-object items or
// malformed JSON tokens return a zero-valued header without failing.
func inspectResponsesGuardItem(rawItem jsontext.Value) responsesGuardItemHeader {
	dec := jsontext.NewDecoder(bytes.NewReader(rawItem), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return responsesGuardItemHeader{}
	}

	var hdr responsesGuardItemHeader
	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil {
			return responsesGuardItemHeader{}
		}
		key := keyTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return responsesGuardItemHeader{}
		}
		switch key {
		case "type":
			_ = jsonv2.Unmarshal(val, &hdr.itemType, jsontext.AllowInvalidUTF8(true))
		case "role":
			_ = jsonv2.Unmarshal(val, &hdr.role, jsontext.AllowInvalidUTF8(true))
		case "content":
			hdr.contentRaw = bytes.Clone(val)
		}
	}
	return hdr
}

// rawContentContainsNeedle reports whether rawContent contains needle either in
// raw UTF-8 bytes or inside any decoded JSON string token within rawContent.
// Empty rawContent slices or blank needle strings return false immediately.
func rawContentContainsNeedle(rawContent jsontext.Value, needle string) bool {
	if len(rawContent) == 0 || needle == "" {
		return false
	}
	if bytes.Contains(rawContent, []byte(needle)) {
		return true
	}
	dec := jsontext.NewDecoder(bytes.NewReader(rawContent), jsontext.AllowInvalidUTF8(true))
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return false
		}
		if tok.Kind() == '"' && strings.Contains(tok.String(), needle) {
			return true
		}
	}
}

// encodeResponsesRawJSONArray writes cloned raw JSON element values into a
// compact JSON array while preserving invalid UTF-8 sequences. Write errors
// return nil alongside the failing jsontext error.
func encodeResponsesRawJSONArray(items []jsontext.Value) (jsontext.Value, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
	if err := enc.WriteToken(jsontext.BeginArray); err != nil {
		return nil, err
	}
	for _, item := range items {
		if err := enc.WriteValue(item); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndArray); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// encodeResponsesTopLevelMembers writes ordered raw JSON object members into
// compact root object bytes without re-decoding member values. Write errors
// return nil alongside the failing jsontext error.
func encodeResponsesTopLevelMembers(members []rawResponsesObjectMember) ([]byte, error) {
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
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
