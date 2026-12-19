package wirejson

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"slices"
)

// ordered_object.go provides lossless, order-preserving JSON object and raw
// array editing backed by encoding/json/jsontext. Protocol adapters and replay
// repairs inspect, update, insert, or remove selected fields without decoding
// untouched numbers through float64, escaping HTML characters, or reordering
// sibling keys.
//
// Decoding and encoding permit invalid UTF-8 bytes by default while preserving
// jsontext's default duplicate-key rejection; callers may override either
// behavior by supplying explicit jsontext.Options. All parsed member and array
// element values are cloned so returned slices do not alias caller input.

var (
	// defaultOrderedJSONOptions enables invalid UTF-8 tolerance once without
	// allocating a per-call options slice when callers pass no overrides.
	defaultOrderedJSONOptions = []jsontext.Options{jsontext.AllowInvalidUTF8(true)}

	errExpectedJSONObject   = errors.New("expected JSON object")
	errExpectedJSONArray    = errors.New("expected JSON array")
	errTrailingJSONDocument = errors.New("unexpected trailing JSON data")
)

// Member pairs one decoded JSON object key with its verbatim raw JSON value.
type Member struct {
	Name  string         // decoded JSON object member key
	Value jsontext.Value // verbatim raw JSON value bytes
}

// OrderedObject holds a JSON object's members in wire encounter order.
// Methods that modify membership return a new slice rather than mutating the
// caller's backing array, keeping untouched sibling values intact.
type OrderedObject []Member

// ParseOrderedObject parses raw as a single JSON object into encounter-ordered
// members with cloned raw values. Duplicate keys are rejected and invalid UTF-8
// bytes are tolerated unless overridden by opts. Non-object roots, truncated
// tokens, or trailing data after the closing brace return an error.
func ParseOrderedObject(raw []byte, opts ...jsontext.Options) (OrderedObject, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(slices.Clip(raw)), withPermissiveUTF8(opts)...)
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '{' {
		return nil, errExpectedJSONObject
	}
	var members OrderedObject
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
		members = append(members, Member{
			Name:  key,
			Value: jsontext.Value(bytes.Clone(val)),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		if err == nil {
			return nil, errTrailingJSONDocument
		}
		return nil, err
	}
	return members, nil
}

// ParseRawArray parses raw as a single JSON array of cloned raw element values.
// Invalid UTF-8 bytes are tolerated unless overridden by opts. Non-array roots,
// malformed elements, or trailing data after the closing bracket return an error.
func ParseRawArray(raw []byte, opts ...jsontext.Options) ([]jsontext.Value, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(slices.Clip(raw)), withPermissiveUTF8(opts)...)
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '[' {
		return nil, errExpectedJSONArray
	}
	var elems []jsontext.Value
	for dec.PeekKind() != ']' {
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return nil, vErr
		}
		elems = append(elems, jsontext.Value(bytes.Clone(val)))
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		if err == nil {
			return nil, errTrailingJSONDocument
		}
		return nil, err
	}
	return elems, nil
}

// EncodeRawArray serializes raw JSON elements into a compact JSON array without
// a trailing newline, emitting [] when elems is empty.
func EncodeRawArray(elems []jsontext.Value, opts ...jsontext.Options) (jsontext.Value, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, withPermissiveUTF8(opts)...)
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

// MarshalString encodes s as a JSON string literal with invalid UTF-8 tolerated
// and HTML characters preserved unescaped.
func MarshalString(s string) jsontext.Value {
	raw, _ := jsonv2.Marshal(s, jsontext.AllowInvalidUTF8(true))
	return jsontext.Value(raw)
}

// Encode serializes o into a compact JSON object in exact slice order without a
// trailing newline. Invalid UTF-8 bytes are tolerated unless overridden by opts.
func (o OrderedObject) Encode(opts ...jsontext.Options) (jsontext.Value, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, withPermissiveUTF8(opts)...)
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return nil, err
	}
	for _, m := range o {
		if err := enc.WriteToken(jsontext.String(m.Name)); err != nil {
			return nil, err
		}
		if err := enc.WriteValue(m.Value); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndObject); err != nil {
		return nil, err
	}
	return jsontext.Value(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// Find returns the raw value of the first member named name and whether it was present.
func (o OrderedObject) Find(name string) (jsontext.Value, bool) {
	for _, m := range o {
		if m.Name == name {
			return m.Value, true
		}
	}
	return nil, false
}

// FindLast returns the raw value of the last member named name and whether it was present.
func (o OrderedObject) FindLast(name string) (jsontext.Value, bool) {
	for _, m := range slices.Backward(o) {
		if m.Name == name {
			return m.Value, true
		}
	}
	return nil, false
}

// IndexLast returns the slice index of the last member named name, or -1 when absent.
func (o OrderedObject) IndexLast(name string) int {
	for i, m := range slices.Backward(o) {
		if m.Name == name {
			return i
		}
	}
	return -1
}

// String decodes the first string-typed member named name with invalid UTF-8
// tolerated. Absent keys or non-string values return "" and false.
func (o OrderedObject) String(name string) (string, bool) {
	raw, ok := o.Find(name)
	return decodeMemberString(raw, ok)
}

// LastString decodes the last string-typed member named name with invalid UTF-8
// tolerated. Absent keys or non-string values return "" and false.
func (o OrderedObject) LastString(name string) (string, bool) {
	raw, ok := o.FindLast(name)
	return decodeMemberString(raw, ok)
}

// Set returns a new OrderedObject where the first member named name is replaced
// in place with val and any later duplicates of name are dropped. When name is
// absent, the new member is appended at the end.
func (o OrderedObject) Set(name string, val jsontext.Value) OrderedObject {
	out := make(OrderedObject, 0, len(o)+1)
	replaced := false
	for _, m := range o {
		if m.Name == name {
			if !replaced {
				out = append(out, Member{Name: name, Value: val})
				replaced = true
			}
			continue
		}
		out = append(out, m)
	}
	if !replaced {
		out = append(out, Member{Name: name, Value: val})
	}
	return out
}

// SetString marshals value into a JSON string literal and sets name via Set.
func (o OrderedObject) SetString(name, value string) OrderedObject {
	return o.Set(name, MarshalString(value))
}

// Delete returns a new OrderedObject omitting every member named name while
// preserving the relative order of all remaining members.
func (o OrderedObject) Delete(name string) OrderedObject {
	out := make(OrderedObject, 0, len(o))
	for _, m := range o {
		if m.Name != name {
			out = append(out, m)
		}
	}
	return out
}

// withPermissiveUTF8 prepends jsontext.AllowInvalidUTF8(true) ahead of opts so
// caller-supplied options take precedence while default calls avoid allocation.
func withPermissiveUTF8(opts []jsontext.Options) []jsontext.Options {
	if len(opts) == 0 {
		return defaultOrderedJSONOptions
	}
	merged := make([]jsontext.Options, 1, 1+len(opts))
	merged[0] = jsontext.AllowInvalidUTF8(true)
	return append(merged, opts...)
}

// decodeMemberString decodes raw as a JSON string literal when present and string-typed.
func decodeMemberString(raw jsontext.Value, ok bool) (string, bool) {
	if !ok || len(raw) == 0 || raw.Kind() != '"' {
		return "", false
	}
	var s string
	if err := jsonv2.Unmarshal(raw, &s, jsontext.AllowInvalidUTF8(true)); err != nil {
		return "", false
	}
	return s, true
}
