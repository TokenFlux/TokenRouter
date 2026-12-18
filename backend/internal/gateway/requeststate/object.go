package requeststate

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"slices"
)

// object.go applies ordered request edits without decoding unrelated values
// into maps. A member owns its raw JSON bytes.

// rawConvertedMember holds one ordered JSON object member's decoded name and
// cloned raw value slice during lossless request-body patching.
type rawConvertedMember struct {
	name  string         // decoded JSON object key
	value jsontext.Value // cloned raw JSON value bytes
}

// ReadConvertedObjectMembers parses a JSON object into ordered raw members with
// independently cloned value slices. Non-object inputs or syntax errors return
// nil alongside the underlying jsontext parse error.
func ReadConvertedObjectMembers(raw []byte) ([]rawConvertedMember, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '{' {
		return nil, errors.New("expected JSON object")
	}
	var members []rawConvertedMember
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return nil, err
		}
		name := kTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		members = append(members, rawConvertedMember{
			name:  name,
			value: bytes.Clone(val),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	return members, nil
}

// EncodeConvertedObjectMembers serializes ordered raw JSON object members into
// compact object bytes while preserving invalid UTF-8 sequences in member
// values. Write errors return nil alongside the failing jsontext error.
func EncodeConvertedObjectMembers(members []rawConvertedMember) ([]byte, error) {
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

// FindConvertedMember scans members from back to front and returns the raw
// value slice of the last entry matching name. Absent keys return nil and
// false without allocating slices.
func FindConvertedMember(members []rawConvertedMember, name string) (jsontext.Value, bool) {
	for _, m := range slices.Backward(members) {
		if m.name == name {
			return m.value, true
		}
	}
	return nil, false
}

// UpsertConvertedMember replaces the first member matching name in place with a
// cloned val slice and removes later duplicate keys. When name is absent, a new
// member is appended at the end of the returned slice.
func UpsertConvertedMember(members []rawConvertedMember, name string, val jsontext.Value) []rawConvertedMember {
	replaced := false
	out := members[:0]
	for _, m := range members {
		if m.name == name {
			if !replaced {
				out = append(out, rawConvertedMember{name: name, value: bytes.Clone(val)})
				replaced = true
			}
			continue
		}
		out = append(out, m)
	}
	if !replaced {
		out = append(slices.Clip(out), rawConvertedMember{name: name, value: bytes.Clone(val)})
	}
	return out
}

// DeleteConvertedMember removes all members matching name from members while
// preserving the relative order of remaining entries.
func DeleteConvertedMember(members []rawConvertedMember, name string) []rawConvertedMember {
	return slices.DeleteFunc(members, func(m rawConvertedMember) bool {
		return m.name == name
	})
}
