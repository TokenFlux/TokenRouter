package convert

import (
	"bytes"
	"encoding/json/jsontext"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// responses_bridge.go prepares Responses-compatible wire input without
// re-encoding tool declarations, unknown members or numeric literals.

// CursorUnsupportedFields returns a caller-owned list for the Chat and
// Grok adapters. The consumed include_usage switch stays on the client view.
func CursorUnsupportedFields() []string {
	return []string{"prompt_cache_retention", "safety_identifier", "metadata", "stream_options"}
}

func prepareCursorInput(members wirejson.OrderedObject) ([]byte, []ir.Loss, error) {
	var losses []ir.Loss
	for _, key := range CursorUnsupportedFields() {
		if value, ok := members.Find(key); ok {
			if loss, dropped := cursorDeletedFieldLoss(key, value); dropped {
				losses = append(losses, loss)
			}
			members = members.Delete(key)
		}
	}
	data, err := members.Encode()
	return data, losses, err
}

// cursorDeletedFieldLoss classifies one stripped Cursor extension member into
// an extra_dropped ir.Loss record. Consumed stream_options.include_usage
// toggles and null stream_options values return false because Exchange applies
// include_usage during response encoding without losing request semantics.
func cursorDeletedFieldLoss(key string, rawVal jsontext.Value) (ir.Loss, bool) {
	if key == "stream_options" && !cursorStreamOptionsHasDroppedKeys(rawVal) {
		return ir.Loss{}, false
	}
	return ir.Loss{
		Kind:   ir.LossExtraDropped,
		Path:   key,
		Detail: key,
	}, true
}

// cursorStreamOptionsHasDroppedKeys reports whether rawVal carries any
// stream_options content other than null or the consumed include_usage toggle
// without copying nested values.
func cursorStreamOptionsHasDroppedKeys(rawVal jsontext.Value) bool {
	trimmed := bytes.TrimSpace(rawVal)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	if trimmed[0] != '{' {
		return true
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return true
	}
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil || kTok.Kind() != '"' {
			return true
		}
		if kTok.String() != "include_usage" {
			return true
		}
		if err := dec.SkipValue(); err != nil {
			return true
		}
	}
	return false
}

// ResponsesHTTPBody removes transport controls after the session has
// reconstructed the continuation and retained the original warmup flag.
// @project-doc docs/architecture/protocol_conversion.md#responses_bridge
func ResponsesHTTPBody(payload []byte) ([]byte, error) {
	doc, err := wirejson.ParseOrderedObject(payload)
	if err != nil {
		return nil, err
	}
	doc = doc.Delete("type").Delete("generate").Delete("previous_response_id")
	return doc.Set("stream", jsontext.Value("true")).Encode()
}

// ResponsesSessionTools derives the session ToolMap stored for
// subsequent WebSocket bridge turns. Non-nil clientToolMap values carry their
// own LoweredTools; when all active tools are plain functions, raw tools[]
// elements are captured losslessly via jsontext, and empty or null tools reset to nil.
func ResponsesSessionTools(body []byte, clientToolMap *ToolMap) *ToolMap {
	if clientToolMap != nil {
		return clientToolMap
	}
	elems := sessionToolElements(body)
	if len(elems) == 0 {
		return nil
	}
	return &ToolMap{LoweredTools: elems}
}

// sessionToolElements extracts top-level tools array elements from
// body via jsontext without decoding unrelated fields through float64. Missing,
// null, empty, or syntactically invalid tools fields return nil so callers omit
// session LoweredTools cleanly.
func sessionToolElements(body []byte) []jsontext.Value {
	// Convert malformed JSON or non-array tools values to nil because upstream
	// request decoding already validated syntax and non-array tools carry no
	// inheritable session declarations.
	dec := newZeroCopyDecoder(body)
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return nil
	}
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return nil
		}
		if kTok.String() != "tools" {
			if dec.SkipValue() != nil {
				return nil
			}
			continue
		}
		if dec.PeekKind() != '[' {
			return nil
		}
		if _, aErr := dec.ReadToken(); aErr != nil {
			return nil
		}
		var elems []jsontext.Value
		for dec.PeekKind() != ']' {
			val, vErr := dec.ReadValue()
			if vErr != nil {
				return nil
			}
			elems = append(elems, bytes.Clone(val))
		}
		return elems
	}
	return nil
}
