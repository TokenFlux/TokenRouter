package wirejson

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
)

// spans.go indexes members and elements without copying unescaped strings.
// Callers keep the source bytes stable while any borrowed field is in use.

// Fields selects the first occurrence of each requested member.
// The decoder aliases the bytes.Buffer and validates skipped nested values.
func Fields(body []byte, keys ...string) (map[string][]byte, error) {
	fields := make(map[string][]byte, len(keys))
	err := Walk(body, '{', func(key string, raw []byte) error {
		for _, wanted := range keys {
			if key == wanted && fields[key] == nil {
				fields[key] = raw
				break
			}
		}
		return nil
	})
	return fields, err
}

// Array returns immutable element spans for a validated array.
func Array(body []byte) ([][]byte, error) {
	var out [][]byte
	err := Walk(body, '[', func(_ string, raw []byte) error {
		out = append(out, raw)
		return nil
	})
	return out, err
}

// Walk rejects truncated values and trailing documents before delivery.
func Walk(body []byte, kind jsontext.Kind, visit func(string, []byte) error) error {
	dec := jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	invalid := errors.New("invalid JSON document")
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != kind {
		return invalid
	}
	for dec.PeekKind() != '}' && dec.PeekKind() != ']' {
		var key string
		if kind == '{' {
			k, err := dec.ReadToken()
			if err != nil || k.Kind() != '"' {
				return invalid
			}
			key = k.String()
		}
		start := dec.InputOffset()
		if err := dec.SkipValue(); err != nil {
			return invalid
		}
		span := bytes.TrimLeft(body[start:dec.InputOffset()], " \r\t\n,:")
		if err := visit(key, span); err != nil {
			return err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return invalid
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return invalid
	}
	return nil
}

// StringBytes returns unescaped JSON text, borrowing unescaped spans.
func StringBytes(raw []byte) []byte {
	if len(raw) < 2 || raw[0] != '"' {
		return nil
	}
	v := raw[1 : len(raw)-1]
	if !bytes.Contains(v, []byte{'\\'}) {
		return bytes.TrimSpace(v)
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return bytes.TrimSpace([]byte(s))
}
