package gemini

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// signature_cleaner.go repairs missing functionCall thought signatures and
// replaces or strips stale thoughtSignature values across decoded Gemini
// requests while preserving arbitrary-precision integer literals via json.Number.
// Gemini replay signatures belong to the upstream session that produced their
// history, while strict Gemini models reject unsigned functionCall parts in
// native or replayed requests. Provider-switch recovery replaces bare part-level
// thoughtSignature and thought_signature fields with a caller-selected
// placeholder (or strips them and downgrades bare thought blocks when
// placeholder is empty for Antigravity Claude) without clobbering gateway trc1
// carrier envelopes or user tool schemas, and native forwarding fills absent
// signatures on functionCall parts with DummyThoughtSignature.
//
// CleanNativeThoughtSignatures traverses decoded maps and slices recursively
// while leaving neighboring "signature" fields untouched. HasBareThoughtSignature
// and CleanBareThoughtSignatures restrict inspection to contents[*].parts[*]
// (including nested generateContentRequest / generate_content_request wrappers)
// so tool parameter schemas and tool payloads containing a "thoughtSignature"
// property stay untouched, and NativeEnsureGeminiFunctionCallThoughtSignatures
// screens raw bytes for functionCall tokens before decoding.

// These fallback literals supply compatibility placeholders when repairing
// unsigned tool calls or stripping bare foreign thought blocks on replay.
const (
	// DummyThoughtSignature is the Gemini compatibility sentinel used to bypass
	// upstream thoughtSignature validation when replaying unsigned or cross-account
	// history parts.
	DummyThoughtSignature = "skip_thought_signature_validator"

	// bareRemovedThoughtPlaceholder fills a model turn whose parts array becomes
	// empty after stripping bare foreign thought blocks for Antigravity Claude.
	bareRemovedThoughtPlaceholder = "(assistant content removed)" // fallback model text preventing empty parts arrays
)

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

// HasBareThoughtSignature reports whether body contains at least one Gemini
// contents[*].parts[*] entry (at top level or inside generateContentRequest /
// generate_content_request) carrying a non-blank thoughtSignature or
// thought_signature string that does not start with skipPrefix. Empty or null
// signatures, tool schemas, malformed JSON, and payloads without signature keys
// return false, while an empty skipPrefix matches every non-blank signature string.
func HasBareThoughtSignature(body []byte, skipPrefix string) bool {
	if !bytes.Contains(body, []byte(`"thoughtSignature"`)) && !bytes.Contains(body, []byte(`"thought_signature"`)) {
		return false
	}
	var payload map[string]any
	if err := decodeJSONPreserveNumbers(body, &payload); err != nil {
		return false
	}
	return hasBareThoughtSignatureInRequestMap(payload, skipPrefix)
}

// CleanBareThoughtSignatures replaces or strips non-blank bare thoughtSignature
// and thought_signature strings on Gemini contents[*].parts[*] entries except
// for values starting with non-empty skipPrefix (such as "trc1:" carriers).
// Non-empty placeholder strings write canonical thoughtSignature replacements,
// whereas an empty placeholder strips bare signatures, downgrades bare thought
// blocks to plain text (or drops empty ones), and suppresses thinkingConfig;
// payloads with no bare part signatures or malformed JSON return body unchanged.
func CleanBareThoughtSignatures(body []byte, placeholder, skipPrefix string) []byte {
	if len(body) == 0 ||
		(!bytes.Contains(body, []byte(`"thoughtSignature"`)) && !bytes.Contains(body, []byte(`"thought_signature"`))) {
		return body
	}
	var payload map[string]any
	if err := decodeJSONPreserveNumbers(body, &payload); err != nil {
		// Keep malformed payloads untouched so downstream parsers report the
		// original wire syntax failure instead of receiving empty bytes.
		return body
	}
	if !cleanBareThoughtSignaturesInRequestMap(payload, placeholder, skipPrefix) {
		return body
	}
	result, err := json.Marshal(payload)
	if err != nil {
		// Fall back to the original slice if re-marshaling fails so optional
		// replay cleanup never discards an otherwise usable request body.
		return body
	}
	return result
}

// NativeEnsureGeminiFunctionCallThoughtSignatures populates absent or
// whitespace-only thoughtSignature fields with dummySignature on contents parts
// carrying a non-nil functionCall or function_call object. Payloads without a
// functionCall token, malformed JSON, or requests where every call part already
// carries a non-blank thoughtSignature or thought_signature return body unchanged.
//
// Modified payloads decode through UseNumber so 64-bit integer literals inside
// tool arguments remain exact on re-marshaling; marshaling errors fall back to
// returning body unchanged.
func NativeEnsureGeminiFunctionCallThoughtSignatures(dummySignature string, body []byte) []byte {
	// Skip generic JSON decoding when no functionCall or function_call key appears
	// so ordinary text requests keep exact wire formatting and integer precision.
	if !bytes.Contains(body, []byte(`"functionCall"`)) && !bytes.Contains(body, []byte(`"function_call"`)) {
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
			fc, hasFC := pm["functionCall"].(map[string]any)
			if !hasFC || fc == nil {
				fc, hasFC = pm["function_call"].(map[string]any)
			}
			if !hasFC || fc == nil {
				continue
			}
			ts, _ := pm["thoughtSignature"].(string)
			if strings.TrimSpace(ts) == "" {
				ts, _ = pm["thought_signature"].(string)
			}
			// Fill only missing or whitespace-only signatures on functionCall
			// parts while keeping existing non-blank upstream signatures intact.
			if strings.TrimSpace(ts) == "" {
				delete(pm, "thought_signature")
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

// isBarePartSignatureString reports whether v is a non-blank string that does
// not start with skipPrefix. Empty, whitespace-only, null, or non-string values
// return false, while an empty skipPrefix accepts every non-blank signature string.
func isBarePartSignatureString(v any, skipPrefix string) bool {
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return false
	}
	return skipPrefix == "" || !strings.HasPrefix(s, skipPrefix)
}

// hasBareThoughtSignatureInRequestMap checks top-level contents and nested
// generateContentRequest or generate_content_request envelopes for any part
// carrying a bare thoughtSignature or thought_signature string. Empty or
// non-object request maps return false without mutating reqMap.
func hasBareThoughtSignatureInRequestMap(reqMap map[string]any, skipPrefix string) bool {
	if len(reqMap) == 0 {
		return false
	}
	if contents, ok := reqMap["contents"].([]any); ok && hasBareThoughtSignatureInContents(contents, skipPrefix) {
		return true
	}
	for _, wrapKey := range []string{"generateContentRequest", "generate_content_request"} {
		if inner, ok := reqMap[wrapKey].(map[string]any); ok && hasBareThoughtSignatureInRequestMap(inner, skipPrefix) {
			return true
		}
	}
	return false
}

// hasBareThoughtSignatureInContents inspects contents[*].parts[*] maps for a
// bare thoughtSignature or thought_signature string without descending into
// nested tool arguments or functionResponse payloads. Non-object turns or parts
// are skipped without aborting the scan.
func hasBareThoughtSignatureInContents(contents []any, skipPrefix string) bool {
	for _, turnAny := range contents {
		turnMap, ok := turnAny.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := turnMap["parts"].([]any)
		if !ok {
			continue
		}
		for _, partAny := range parts {
			partMap, ok := partAny.(map[string]any)
			if !ok {
				continue
			}
			if isBarePartSignatureString(partMap["thoughtSignature"], skipPrefix) ||
				isBarePartSignatureString(partMap["thought_signature"], skipPrefix) {
				return true
			}
		}
	}
	return false
}

// cleanBareThoughtSignaturesInRequestMap mutates contents[*].parts[*] inside
// reqMap and any nested countTokens request wrapper in place, reporting whether
// any bare signature was replaced or stripped. When an empty placeholder
// downgrades bare thought blocks, it also strips outer thinkingConfig settings from reqMap.
func cleanBareThoughtSignaturesInRequestMap(reqMap map[string]any, placeholder, skipPrefix string) bool {
	if len(reqMap) == 0 {
		return false
	}
	changed := false
	downgradedThinking := false
	if contents, ok := reqMap["contents"].([]any); ok {
		cChanged, cDowngraded := cleanBareThoughtSignaturesInContents(contents, placeholder, skipPrefix)
		changed = changed || cChanged
		downgradedThinking = downgradedThinking || cDowngraded
	}
	if downgradedThinking {
		stripThinkingConfigInMap(reqMap)
	}
	for _, wrapKey := range []string{"generateContentRequest", "generate_content_request"} {
		if inner, ok := reqMap[wrapKey].(map[string]any); ok {
			if cleanBareThoughtSignaturesInRequestMap(inner, placeholder, skipPrefix) {
				changed = true
			}
		}
	}
	return changed
}

// cleanBareThoughtSignaturesInContents rewrites bare part signatures across
// contents in place and reports whether any part changed or any bare thought
// block was downgraded under an empty placeholder. Emptied signature-only parts
// drop from their turn, and emptied model turns receive bareRemovedThoughtPlaceholder.
func cleanBareThoughtSignaturesInContents(contents []any, placeholder, skipPrefix string) (bool, bool) {
	changed := false
	downgradedThinking := false
	for _, turnAny := range contents {
		turnMap, ok := turnAny.(map[string]any)
		if !ok {
			continue
		}
		parts, ok := turnMap["parts"].([]any)
		if !ok || len(parts) == 0 {
			continue
		}
		role, _ := turnMap["role"].(string)
		kept := make([]any, 0, len(parts))
		turnChanged := false
		for _, partAny := range parts {
			partMap, ok := partAny.(map[string]any)
			if !ok || partMap == nil {
				kept = append(kept, partAny)
				continue
			}
			bareCamel := isBarePartSignatureString(partMap["thoughtSignature"], skipPrefix)
			bareSnake := isBarePartSignatureString(partMap["thought_signature"], skipPrefix)
			if !bareCamel && !bareSnake {
				kept = append(kept, partMap)
				continue
			}
			turnChanged = true
			if placeholder != "" {
				delete(partMap, "thought_signature")
				partMap["thoughtSignature"] = placeholder
				kept = append(kept, partMap)
				continue
			}
			delete(partMap, "thoughtSignature")
			delete(partMap, "thought_signature")
			if isThought, _ := partMap["thought"].(bool); isThought {
				downgradedThinking = true
				txt, _ := partMap["text"].(string)
				if strings.TrimSpace(txt) == "" {
					continue
				}
				delete(partMap, "thought")
			} else {
				if len(partMap) == 0 {
					continue
				}
				if txt, hasTxt := partMap["text"].(string); hasTxt && txt == "" && len(partMap) == 1 {
					continue
				}
			}
			kept = append(kept, partMap)
		}
		if !turnChanged {
			continue
		}
		changed = true
		if len(kept) == 0 && role == "model" {
			kept = []any{map[string]any{"text": bareRemovedThoughtPlaceholder}}
		}
		turnMap["parts"] = kept
	}
	return changed, downgradedThinking
}

// stripThinkingConfigInMap removes thinkingConfig and thinking_config from
// generationConfig or generation_config maps on reqMap in place. Empty outer
// generation config maps are deleted when no sibling generation settings remain.
func stripThinkingConfigInMap(reqMap map[string]any) {
	for _, gcKey := range []string{"generationConfig", "generation_config"} {
		gcMap, ok := reqMap[gcKey].(map[string]any)
		if !ok {
			continue
		}
		delete(gcMap, "thinkingConfig")
		delete(gcMap, "thinking_config")
		if len(gcMap) == 0 {
			delete(reqMap, gcKey)
		}
	}
}
