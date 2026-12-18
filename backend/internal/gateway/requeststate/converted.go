package requeststate

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"strings"
)

// converted.go extracts the source protocol hints shared by Messages, Chat
// and Responses before any request mutation.

// ConvertedClientBodyInfo summarizes top-level scalar and shape observations
// scanned from an incoming client JSON body via jsontext.
type ConvertedClientBodyInfo struct {
	Model        string // decoded top-level model string
	Stream       bool   // decoded top-level stream boolean
	HasStream    bool   // whether top-level "stream" member is present
	HasMessages  bool   // whether top-level "messages" member is present
	HasInput     bool   // whether top-level "input" member is present
	ClientEffort string // decoded Anthropic output_config.effort when present
	// ThinkingDisabled reports whether Anthropic thinking explicitly disables
	// reasoning; when true, post-conversion effort reconciliation is skipped so
	// ClientEffort cannot overwrite capability-guarded disabled-thinking fallbacks.
	ThinkingDisabled bool
}

// InspectConvertedClientBody scans top-level model, stream, messages, input,
// output_config.effort, and disabled thinking flags from raw client JSON bytes
// via jsontext. Non-object payloads, syntax errors, or trailing tokens after
// the root object return a zero-valued summary and false.
func InspectConvertedClientBody(body []byte) (ConvertedClientBodyInfo, bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return ConvertedClientBodyInfo{}, false
	}

	var info ConvertedClientBodyInfo
	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil || keyTok.Kind() != '"' {
			return ConvertedClientBodyInfo{}, false
		}
		key := keyTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return ConvertedClientBodyInfo{}, false
		}
		switch key {
		case "model":
			_ = jsonv2.Unmarshal(val, &info.Model, jsontext.AllowInvalidUTF8(true))
		case "stream":
			info.HasStream = true
			_ = jsonv2.Unmarshal(val, &info.Stream, jsontext.AllowInvalidUTF8(true))
		case "messages":
			info.HasMessages = true
		case "input":
			info.HasInput = true
		case "output_config":
			info.ClientEffort = ExtractSubObjectStringMember(val, "effort")
		case "thinking":
			info.ThinkingDisabled = isConvertedThinkingDisabledBytes(val)
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return ConvertedClientBodyInfo{}, false
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return ConvertedClientBodyInfo{}, false
	}
	return info, true
}

// isConvertedThinkingDisabledBytes reports whether rawObj is a JSON thinking
// object that explicitly disables reasoning via type="disabled"/"off"/"none" or
// an integer zero budget_tokens field. Non-object values or malformed JSON
// tokens return false so callers fall back to active-effort inspection.
func isConvertedThinkingDisabledBytes(rawObj jsontext.Value) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(rawObj), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return false
	}
	disabled := false
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false
		}
		k := kTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return false
		}
		switch k {
		case "type":
			var typ string
			if jsonv2.Unmarshal(val, &typ, jsontext.AllowInvalidUTF8(true)) == nil {
				switch strings.ToLower(strings.TrimSpace(typ)) {
				case "disabled", "off", "none":
					disabled = true
				}
			}
		case "budget_tokens":
			var budget int64
			if jsonv2.Unmarshal(val, &budget) == nil && budget == 0 {
				disabled = true
			}
		}
	}
	return disabled
}

// ExtractSubObjectStringMember reads one string member named targetKey from
// rawObj using permissive UTF-8 decoding. Non-object inputs, malformed tokens,
// or non-string member values return an empty string.
func ExtractSubObjectStringMember(rawObj jsontext.Value, targetKey string) string {
	dec := jsontext.NewDecoder(bytes.NewReader(rawObj), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return ""
	}
	var out string
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return ""
		}
		k := kTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return ""
		}
		if k == targetKey {
			_ = jsonv2.Unmarshal(val, &out, jsontext.AllowInvalidUTF8(true))
		}
	}
	return out
}
