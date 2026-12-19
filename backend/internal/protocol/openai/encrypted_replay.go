package openai

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// encrypted_replay.go removes rejected encrypted reasoning and compaction state
// from OpenAI Responses request payloads for same-provider recovery retries.
// Recovery retries drop encrypted_content from reasoning items and discard
// encrypted compaction entries as complete objects while preserving plaintext
// summaries or reasoning content that can still inform the model.
//
// TrimEncryptedReasoningItems mutates decoded Go maps for legacy callers,
// whereas StripResponsesEncryptedReasoningWithCount rewrites raw JSON bytes through
// ordered jsontext members with invalid UTF-8 tolerated so untouched Extra
// fields, member order, and 64-bit integer literals survive verbatim. Summary-
// free reasoning skeletons emptied by ciphertext removal are omitted from the
// rebuilt input array instead of forwarding orphan identifiers upstream.

// TrimEncryptedReasoningItems sanitizes the request's input for an encrypted-state
// recovery attempt and reports whether any supported item changed. Input may be
// []any, []map[string]any, or one map[string]any; other representations pass through
// with a false result. Retained items keep their order, and an emptied input is
// removed from reqBody after a change.
//
// Callers provide exclusively owned mutable request data or copy shared history
// first. Filtering reuses array storage, and the sanitizer edits reasoning maps
// before the top-level input is replaced. A false result means no supported
// cleanup was reported, rather than validating the request for an upstream.
func TrimEncryptedReasoningItems(reqBody map[string]any) bool {
	if len(reqBody) == 0 {
		return false
	}

	inputValue, has := reqBody["input"]
	if !has {
		return false
	}

	switch input := inputValue.(type) {
	case []any:
		// Compact retained entries into the same storage. Other slice aliases can
		// still expose dropped tail entries and overwritten positions after cleanup.
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := SanitizeEncryptedReasoningInputItem(item)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			filtered = append(filtered, nextItem)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case []map[string]any:
		// Keep the typed map-array form while compacting its existing storage;
		// retained maps share the sanitizer's in-place field deletions with aliases.
		filtered := input[:0]
		changed := false
		for _, item := range input {
			nextItem, itemChanged, keep := SanitizeEncryptedReasoningInputItem(item)
			if itemChanged {
				changed = true
			}
			if !keep {
				continue
			}
			nextMap, ok := nextItem.(map[string]any)
			// A replacement of another kind cannot enter a typed map array. Keep
			// this entry while earlier item mutations remain in the shared storage.
			if !ok {
				filtered = append(filtered, item)
				continue
			}
			filtered = append(filtered, nextMap)
		}
		if !changed {
			return false
		}
		if len(filtered) == 0 {
			delete(reqBody, "input")
			return true
		}
		reqBody["input"] = filtered
		return true
	case map[string]any:
		nextItem, changed, keep := SanitizeEncryptedReasoningInputItem(input)
		if !changed {
			return false
		}
		if !keep {
			delete(reqBody, "input")
			return true
		}
		nextMap, ok := nextItem.(map[string]any)
		// This branch installs map replacements. An unexpected replacement kind
		// leaves input assigned as before, after any mutation performed by sanitation.
		if !ok {
			return false
		}
		reqBody["input"] = nextMap
		return true
	default:
		return false
	}
}

// SanitizeEncryptedReasoningInputItem removes replay state from one decoded item
// and returns its replacement, change flag, and retention decision. Only
// map[string]any values with string type labels participate; surrounding type
// whitespace is ignored. Any encrypted_content key drops compaction or
// compaction_summary, including a key whose value is nil.
//
// Reasoning maps lose encrypted_content and literal nil content while other fields
// remain shared with the supplied map. A changed map containing only its type is
// dropped. Callers honor keep before installing next and isolate shared maps
// before calling; a dropped reasoning item may already have been mutated.
func SanitizeEncryptedReasoningInputItem(item any) (next any, changed bool, keep bool) {
	inputItem, ok := item.(map[string]any)
	if !ok {
		return item, false, true
	}

	itemType, _ := inputItem["type"].(string)
	switch strings.TrimSpace(itemType) {
	case "compaction", "compaction_summary":
		// Compaction recovery discards the whole encrypted item, including its
		// identifier; key presence governs this path even for an empty or nil value.
		if _, encrypted := inputItem["encrypted_content"]; encrypted {
			return nil, true, false
		}
		return item, false, true
	case "reasoning":
	default:
		return item, false, true
	}

	// Reasoning can retain its plaintext summary after ciphertext removal, so
	// delete this field in place before deciding whether useful attributes remain.
	if _, has := inputItem["encrypted_content"]; has {
		delete(inputItem, "encrypted_content")
		changed = true
	}

	// Literal nil content is removed independently of ciphertext. Recovery can
	// therefore retain a summary-only reasoning object even when no encrypted field
	// was supplied; an interface holding a typed nil value does not match this check.
	if v, has := inputItem["content"]; has && v == nil {
		delete(inputItem, "content")
		changed = true
	}

	if !changed {
		return item, false, true
	}
	// Field removal can leave only the type discriminator. Drop that skeleton
	// from replay; surviving summary, ID, or extension fields keep the object present.
	if len(inputItem) == 1 {
		return nil, true, false
	}
	return inputItem, true, true
}

// StripResponsesEncryptedReasoningWithCount removes rejected encrypted_content
// fields and encrypted compaction entries from a Responses JSON request body
// using ordered jsontext members and returns the number of nonempty
// ciphertexts removed from the encoded retry. Empty, malformed, or already
// unencrypted payloads return body unchanged, false, and zero. A change that
// only cleans a null field can yield zero; parse or encoding failure discards
// all partial counts.
func StripResponsesEncryptedReasoningWithCount(body []byte) ([]byte, bool, int) {
	if len(body) == 0 || (!bytes.Contains(body, []byte("encrypted_content")) && !bytes.Contains(body, []byte(`\u`))) {
		return body, false, 0
	}
	rootMembers, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		// Malformed or non-object request payloads cannot be rewritten safely;
		// keep the caller's original slice intact for standard error handling.
		return body, false, 0
	}
	rawInput, hasInput := rootMembers.FindLast("input")
	if !hasInput || len(rawInput) == 0 {
		return body, false, 0
	}

	storeFalse := false
	if rawStore, hasStore := rootMembers.FindLast("store"); hasStore {
		var storeVal bool
		if jsonv2.Unmarshal(rawStore, &storeVal, jsontext.AllowInvalidUTF8(true)) == nil && !storeVal {
			storeFalse = true
		}
	}

	var items []jsontext.Value
	switch rawInput.Kind() {
	case '[':
		items, err = wirejson.ParseRawArray(rawInput)
		if err != nil {
			return body, false, 0
		}
	case '{':
		items = []jsontext.Value{rawInput.Clone()}
	default:
		return body, false, 0
	}

	kept := make([]jsontext.Value, 0, len(items))
	changed := false
	dropped := 0
	for idx, elem := range items {
		rebuilt, elemChanged, keepElem, elemErr := stripEncryptedReplayInputItemBytes(items, idx, elem, storeFalse, &dropped)
		if elemErr != nil {
			// Abort the rewrite when an input item contains truncated JSON so callers
			// never dispatch a partially reconstructed transcript upstream.
			return body, false, 0
		}
		if elemChanged {
			changed = true
		}
		if keepElem {
			kept = append(kept, rebuilt)
		}
	}
	if !changed {
		return body, false, 0
	}

	encodedInput, err := wirejson.EncodeRawArray(kept)
	if err != nil {
		return body, false, 0
	}
	rootMembers = rootMembers.Set("input", encodedInput)
	rebuiltRoot, err := rootMembers.Encode()
	if err != nil {
		return body, false, 0
	}
	return rebuiltRoot, true, dropped
}

// stripEncryptedReplayInputItemBytes strips encrypted state from one raw input
// item value and reports the updated JSON value, whether it changed, and
// whether the item remains in input[]. Non-object values return unchanged.
func stripEncryptedReplayInputItemBytes(items []jsontext.Value, idx int, elem jsontext.Value, storeFalse bool, dropped *int) (jsontext.Value, bool, bool, error) {
	if len(elem) == 0 || elem.Kind() != '{' {
		return elem, false, true, nil
	}
	members, err := wirejson.ParseOrderedObject(elem)
	if err != nil {
		return elem, false, false, err
	}
	rawType, _ := members.LastString("type")
	itemType := strings.TrimSpace(rawType)
	rawEnc, _ := members.LastString("encrypted_content")
	if (itemType == "reasoning" || IsCompactionItemType(itemType)) && rawEnc != "" {
		*dropped++
	}
	switch {
	case IsCompactionItemType(itemType):
		if _, hasEnc := members.FindLast("encrypted_content"); hasEnc {
			// Encrypted compaction items hold opaque server state that cannot be
			// replayed without ciphertext, so discard the entire compaction object.
			return nil, true, false, nil
		}
		return elem, false, true, nil

	case itemType == "reasoning":
		return protocol.StripResponsesReasoningReplayState(
			elem,
			storeFalse,
			protocol.ResponsesReasoningHasFollower(items, idx),
		)

	default:
		return elem, false, true, nil
	}
}
