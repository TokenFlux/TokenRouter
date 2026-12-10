package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// signature_cleaner.go repairs missing functionCall thought signatures and
// replaces stale thoughtSignature values across decoded Gemini requests while
// preserving arbitrary-precision integer literals via json.Number decoding.
// Gemini replay signatures belong to the upstream session that produced their
// history, while strict Gemini models reject unsigned functionCall parts in
// native or replayed requests. Provider-switch recovery replaces existing bare
// thoughtSignature fields with a caller-selected placeholder without clobbering
// gateway trc1 carrier envelopes, and native forwarding fills absent or
// whitespace-only signatures on camelCase functionCall parts with DummyThoughtSignature.
//
// CleanNativeThoughtSignatures and CleanBareThoughtSignatures traverse
// decoded maps and slices recursively while leaving neighboring "signature"
// fields untouched. NativeEnsureGeminiFunctionCallThoughtSignatures screens raw
// bytes for a literal "functionCall" token first so requests without tool calls
// retain their exact byte slice without generic map decoding.

// DummyThoughtSignature is the Gemini compatibility sentinel used to bypass
// upstream thoughtSignature validation when replaying unsigned or cross-account
// history parts.
const DummyThoughtSignature = "skip_thought_signature_validator"

// CleanNativeThoughtSignatures replaces every exact thoughtSignature field
// with placeholder in a decoded request while preserving json.Number integer
// precision. Empty bodies and decoding or encoding failures return the supplied
// bytes; successful calls reserialize the whole value even when no matching
// signature field existed.
//
// The caller chooses the placeholder and determines whether another provider
// accepts that replay strategy. This transformation replaces field values,
// including nonstring ones, without establishing cryptographic validity.
func CleanNativeThoughtSignatures(body []byte, placeholder string) []byte {
	if len(body) == 0 {
		return body
	}

	var data any
	if err := decodeJSONPreserveNumbers(body, &data); err != nil {
		// A failed JSON decode leaves no traversable request value to repair.
		// Return the supplied bytes so the caller retains the complete body for other recovery handling.
		return body
	}

	replaced := replaceThoughtSignaturesRecursive(data, placeholder)

	result, err := json.Marshal(replaced)
	if err != nil {
		// Failed final encoding leaves the replacement value unpublished.
		// Return the supplied request body so the caller receives a complete representation for further handling.
		return body
	}

	return result
}

// HasBareThoughtSignature reports whether body contains at least one JSON
// object member named "thoughtSignature" whose value is not a string starting
// with skipPrefix. Payloads lacking the literal "thoughtSignature" substring or
// containing malformed JSON return false without modifying body.
func HasBareThoughtSignature(body []byte, skipPrefix string) bool {
	if !bytes.Contains(body, []byte(`"thoughtSignature"`)) {
		return false
	}
	var data any
	if err := decodeJSONPreserveNumbers(body, &data); err != nil {
		return false
	}
	return hasBareThoughtSignatureRecursive(data, skipPrefix)
}

// CleanBareThoughtSignatures replaces exact thoughtSignature fields with
// placeholder except for string values starting with skipPrefix (such as
// gateway "trc1:" continuity envelopes). Payloads with no bare signatures or
// malformed JSON return body unchanged without re-encoding.
func CleanBareThoughtSignatures(body []byte, placeholder, skipPrefix string) []byte {
	if len(body) == 0 || !bytes.Contains(body, []byte(`"thoughtSignature"`)) {
		return body
	}
	var data any
	if err := decodeJSONPreserveNumbers(body, &data); err != nil {
		// Keep malformed payloads untouched so downstream parsers report the
		// original wire syntax failure instead of receiving empty bytes.
		return body
	}
	replaced, changed := replaceBareThoughtSignaturesRecursive(data, placeholder, skipPrefix)
	if !changed {
		return body
	}
	result, err := json.Marshal(replaced)
	if err != nil {
		// Fall back to the original slice if re-marshaling fails so optional
		// replay cleanup never discards an otherwise usable request body.
		return body
	}
	return result
}

// NativeEnsureGeminiFunctionCallThoughtSignatures populates absent or
// whitespace-only thoughtSignature fields with dummySignature on contents parts
// carrying a non-nil camelCase functionCall object. Payloads without a literal
// "functionCall" substring, malformed JSON, or requests where every call part
// already carries a non-blank signature return body unchanged, while non-map
// contents or part elements are skipped without aborting sibling turns.
//
// Modified payloads decode through UseNumber so 64-bit integer literals inside
// tool arguments remain exact on re-marshaling; marshaling errors fall back to
// returning body unchanged.
func NativeEnsureGeminiFunctionCallThoughtSignatures(dummySignature string, body []byte) []byte {
	// Skip generic JSON decoding when no literal "functionCall" key appears so
	// ordinary text requests keep exact wire formatting and integer precision.
	if !bytes.Contains(body, []byte(`"functionCall"`)) {
		return body
	}

	var payload map[string]any
	// Preserve malformed JSON verbatim so downstream request handling reports
	// the caller's original syntax error rather than receiving a partial body.
	if err := decodeJSONPreserveNumbers(body, &payload); err != nil {
		return body
	}

	contentsAny, ok := payload["contents"].([]any)
	if !ok || len(contentsAny) == 0 {
		return body
	}

	modified := false
	for _, c := range contentsAny {
		cm, ok := c.(map[string]any)
		if !ok {
			continue
		}
		partsAny, ok := cm["parts"].([]any)
		if !ok || len(partsAny) == 0 {
			continue
		}
		for _, p := range partsAny {
			pm, ok := p.(map[string]any)
			if !ok || pm == nil {
				continue
			}
			if fc, ok := pm["functionCall"].(map[string]any); !ok || fc == nil {
				continue
			}
			ts, _ := pm["thoughtSignature"].(string)
			// Fill only missing or whitespace-only signatures on functionCall
			// parts while keeping existing non-blank upstream signatures intact.
			if strings.TrimSpace(ts) == "" {
				pm["thoughtSignature"] = dummySignature
				modified = true
			}
		}
	}

	if !modified {
		return body
	}
	// Return the original slice if re-marshaling fails so optional signature
	// repair never replaces a valid payload with empty bytes.
	b, err := json.Marshal(payload)
	if err != nil {
		return body
	}
	return b
}

// replaceThoughtSignaturesRecursive copies map[string]any and []any containers
// while replacing exact thoughtSignature keys with placeholder. Other field
// names retain their recursively processed values, so a field named signature
// remains distinct from the Gemini replay field.
//
// Nested supported containers are copied before their values are replaced,
// allowing the supplied maps and slices to retain their membership and values.
// Scalars and unsupported Go container types return unchanged, which can
// retain sharing for manually constructed inputs. Callers pass decoded JSON
// when they need every object and array traversed by this helper.
func replaceThoughtSignaturesRecursive(data any, placeholder string) any {
	switch v := data.(type) {
	case map[string]any:
		result := make(map[string]any, len(v))
		for key, value := range v {
			if key == "thoughtSignature" {
				// Field-name matching confines the placeholder to Gemini replay
				// data; a neighboring signature field can belong to another format and keeps its value.
				result[key] = placeholder
				continue
			}
			result[key] = replaceThoughtSignaturesRecursive(value, placeholder)
		}
		return result

	case []any:
		result := make([]any, len(v))
		for i, item := range v {
			result[i] = replaceThoughtSignaturesRecursive(item, placeholder)
		}
		return result

	default:
		return v
	}
}

// decodeJSONPreserveNumbers unmarshals a single complete JSON value from body
// into dst with UseNumber enabled so integer literals above 2^53 preserve exact
// decimal digits. Trailing non-whitespace tokens after the root value return an error.
func decodeJSONPreserveNumbers(body []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON token")
	}
	return nil
}

// hasBareThoughtSignatureRecursive traverses decoded JSON containers and
// reports whether any exact "thoughtSignature" entry holds a non-string value
// or a non-empty string without skipPrefix.
func hasBareThoughtSignatureRecursive(data any, skipPrefix string) bool {
	switch v := data.(type) {
	case map[string]any:
		for key, value := range v {
			if key == "thoughtSignature" {
				s, isStr := value.(string)
				if !isStr {
					return true
				}
				if s != "" && (skipPrefix == "" || !strings.HasPrefix(s, skipPrefix)) {
					return true
				}
				continue
			}
			if hasBareThoughtSignatureRecursive(value, skipPrefix) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if hasBareThoughtSignatureRecursive(item, skipPrefix) {
				return true
			}
		}
	}
	return false
}

// replaceBareThoughtSignaturesRecursive copies decoded JSON containers while
// replacing non-empty bare thoughtSignature entries that lack skipPrefix with
// placeholder, reporting whether any entry changed.
func replaceBareThoughtSignaturesRecursive(data any, placeholder, skipPrefix string) (any, bool) {
	switch v := data.(type) {
	case map[string]any:
		result := make(map[string]any, len(v))
		changed := false
		for key, value := range v {
			if key == "thoughtSignature" {
				if s, isStr := value.(string); isStr && (s == "" || (skipPrefix != "" && strings.HasPrefix(s, skipPrefix))) {
					result[key] = value
					continue
				}
				result[key] = placeholder
				changed = true
				continue
			}
			child, childChanged := replaceBareThoughtSignaturesRecursive(value, placeholder, skipPrefix)
			result[key] = child
			changed = changed || childChanged
		}
		return result, changed
	case []any:
		result := make([]any, len(v))
		changed := false
		for i, item := range v {
			child, childChanged := replaceBareThoughtSignaturesRecursive(item, placeholder, skipPrefix)
			result[i] = child
			changed = changed || childChanged
		}
		return result, changed
	default:
		return v, false
	}
}
