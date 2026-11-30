package anthropic

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// repair.go repairs empty text and incompatible thinking or tool history in
// Claude requests.
// Historical Claude content can contain empty text or reasoning blocks that
// conflict with the next request's thinking configuration. Request preparation
// and signature recovery use different repairs: empty-text cleanup leaves
// reasoning intact, thinking-signature retries strip unaccepted reasoning via
// ordered jsontext members while tool-signature retries downgrade structured
// tool blocks into text, and replay filtering retains eligible signed or
// redacted assistant reasoning.
//
// Repairs inspect common byte patterns before decoding, then either stream raw
// JSON members or replace a decoded message subtree. Empty-text cleanup and
// thinking-signature stripping preserve key ordering and 64-bit integer
// precision via jsontext outside tool-downgrade and unsigned-replay map paths.
// Thinking removal also clears its dependent context edit, while replay
// filtering leaves empty arrays for its caller's later preparation rules.

// These byte patterns gate common empty-text block cleanup before JSON decoding;
// accepted spacing is limited to the literal forms listed here.
var (
	patternEmptyText       = []byte(`"text":""`)
	patternEmptyTextSpaced = []byte(`"text": ""`)
	patternEmptyTextSp1    = []byte(`"text" : ""`)
	patternEmptyTextSp2    = []byte(`"text" :""`)
)

// SliceRawFromBody returns the bytes corresponding to Result.Raw.
// It borrows a slice of body when Result.Index is usable; otherwise it copies Raw.
// Callers must keep body unchanged while using a borrowed result.
// The result comes from parsing this same body: the borrowing check validates
// bounds, so an offset from another document can select unrelated bytes.
func SliceRawFromBody(body []byte, r gjson.Result) []byte {
	if r.Index > 0 {
		end := r.Index + len(r.Raw)
		if end <= len(body) {
			return body[r.Index:end]
		}
	}
	// A missing or unusable offset cannot borrow the requested bytes from body.
	// Copy Result.Raw so callers still receive the parsed subtree in that case.
	return []byte(r.Raw)
}

// StripEmptyTextBlocksFromSlice removes text blocks with empty or nonstring
// text, including blocks nested inside tool_result content arrays. The boolean
// reports whether a removal or nested repair occurred; unchanged input returns
// the supplied slice.
//
// A changed result uses a new slice and shallow copies each tool_result map
// whose nested content changed. Other blocks and their mutable values remain
// shared with the input. Callers needing independent mutable history copy those
// retained objects separately; this helper changes content membership, not every
// block's ownership.
func StripEmptyTextBlocksFromSlice(blocks []any) ([]any, bool) {
	var result []any
	changed := false
	for i, block := range blocks {
		blockMap, ok := block.(map[string]any)
		if !ok {
			if result != nil {
				result = append(result, block)
			}
			continue
		}
		blockType, _ := blockMap["type"].(string)

		// This cleanup treats text as readable only when its field is a nonempty
		// string. Missing and nonstring values therefore disappear with empty text,
		// allowing callers to detect content arrays emptied by repair.
		if blockType == "text" {
			if txt, _ := blockMap["text"].(string); txt == "" {
				if result == nil {
					result = make([]any, 0, len(blocks))
					result = append(result, blocks[:i]...)
				}
				changed = true
				continue
			}
		}

		// Tool results can contain further block arrays. Repair nested empty
		// text with a shallow map copy so the supplied parent map retains its content value.
		if blockType == "tool_result" {
			if nestedContent, ok := blockMap["content"].([]any); ok {
				if cleaned, nestedChanged := StripEmptyTextBlocksFromSlice(nestedContent); nestedChanged {
					if result == nil {
						result = make([]any, 0, len(blocks))
						result = append(result, blocks[:i]...)
					}
					changed = true
					blockCopy := make(map[string]any, len(blockMap))
					maps.Copy(blockCopy, blockMap)
					blockCopy["content"] = cleaned
					result = append(result, blockCopy)
					continue
				}
			}
		}

		if result != nil {
			result = append(result, block)
		}
	}
	if !changed {
		return blocks, false
	}
	return result, true
}

// StripEmptyTextBlocks removes empty text blocks from message content and
// nested tool_result arrays when a recognized empty-text byte pattern triggers
// inspection. Requests outside that heuristic, missing message arrays, failed
// decoding, and failed encoding return the supplied body.
//
// Changed messages stream through ordered jsontext members so untouched
// messages, surviving blocks, key order, and 64-bit integer literals stay
// byte-for-byte intact. The helper adds no placeholder when cleanup empties an
// array; callers apply further request-validity rules when needed.
func StripEmptyTextBlocks(body []byte) []byte {
	// These common spellings avoid decoding most ordinary requests. Other
	// spacing can bypass the heuristic, so this prefilter is not complete request validation.
	if !containsEmptyTextPattern(body) {
		return body
	}
	out, changed := stripEmptyTextBlocksInMessagesBytes(body)
	if !changed {
		return body
	}
	return out
}

// FilterThinkingBlocksForRetry strips historical reasoning blocks and fills
// emptied turns for a signature-recovery attempt without converting internal
// reasoning into visible assistant text. It delegates to
// FilterThinkingBlocksForRetryFromError across the full message array under
// standard Claude rules.
func FilterThinkingBlocksForRetry(body []byte) []byte {
	out, _ := FilterThinkingBlocksForRetryFromError(body, nil, false)
	return out
}

// FilterThinkingBlocksForRetryFromError repairs empty text blocks and strips
// assistant thinking signatures or blocks starting from the message offset
// named in errBody. Non-empty validated messages before that offset retain
// their signed reasoning and prompt-cache prefix, and removed nonempty token
// digests are returned when errBody indicates a thinking or signature rejection.
//
// Top-level thinking remains intact when the conversation ends with an ordinary
// user turn, and is removed together with clear_thinking_20251015 only when a
// trailing assistant prefill or active tool loop lacks a leading reasoning
// block, or when no historical reasoning block changed during fallback recovery.
func FilterThinkingBlocksForRetryFromError(body, errBody []byte, passback bool) ([]byte, [][32]byte) {
	cleaned := StripEmptyTextBlocks(body)
	emptyCleaned := !bytes.Equal(cleaned, body)

	startIdx := 0
	if parsedIdx, ok := ParseSignatureErrorMessageIndex(errBody); ok {
		startIdx = parsedIdx
	}
	recordable := isRecordableSignatureRejection(errBody)

	rewritten, changed, removed, _ := StripMessagesSignatureBlocksFromIndex(cleaned, startIdx, passback)
	if changed {
		if !recordable {
			return rewritten, nil
		}
		return rewritten, removed
	}
	if startIdx > 0 {
		// Fall back to full-history stripping when errBody pointed to a non-thinking
		// or shifted offset and no removable reasoning blocks existed from startIdx onward.
		rewritten, changed, removed, _ = StripMessagesSignatureBlocksFromIndex(cleaned, 0, passback)
		if changed {
			if !recordable {
				return rewritten, nil
			}
			return rewritten, removed
		}
	}
	if emptyCleaned {
		return cleaned, nil
	}
	// Fallback recovery disables top-level thinking when upstream rejected a
	// thinking configuration on a payload carrying no removable thinking blocks.
	if !passback {
		if disabled, ok := DisableMessagesTopThinkingBytes(cleaned); ok {
			return disabled, nil
		}
	}
	return body, nil
}

// isRecordableSignatureRejection reports whether errBody describes a signature
// or thinking-block rejection rather than an empty-content-only HTTP 400 error.
// Unattributed nil error bodies and pure empty-content repairs return false so
// valid signatures removed during fallback are never cached as rejected.
func isRecordableSignatureRejection(errBody []byte) bool {
	if len(errBody) == 0 {
		return false
	}
	msg := strings.ToLower(gjson.GetBytes(errBody, "error.message").String())
	if msg == "" {
		msg = strings.ToLower(string(errBody))
	}
	if (strings.Contains(msg, "non-empty content") || strings.Contains(msg, "empty content")) &&
		!strings.Contains(msg, "signature") &&
		!strings.Contains(msg, "thinking") {
		return false
	}
	return true
}

// RemoveThinkingDependentContextStrategies removes clear_thinking_20251015
// from context_management.edits after the caller disables thinking. Missing,
// nonarray, and unchanged edits return the supplied body, as do failed encoding
// or patch operations.
//
// Other edits retain their order and raw JSON values, keeping unknown strategy
// fields outside map decoding. When every edit is removed, the edits key is
// deleted while its surrounding context_management object remains. Retry callers
// invoke this cleanup after mode deletion so the corresponding thinking-specific
// edit is removed alongside that option; unrelated strategies remain available
// for subsequent request validation.
func RemoveThinkingDependentContextStrategies(body []byte) []byte {
	jsonStr := *(*string)(unsafe.Pointer(&body))
	editsRes := gjson.Get(jsonStr, "context_management.edits")
	if !editsRes.Exists() || !editsRes.IsArray() {
		return body
	}

	var filtered []json.RawMessage
	hasRemoved := false
	editsRes.ForEach(func(_, v gjson.Result) bool {
		// Mode-removal callers drop this thinking-specific strategy alongside the
		// top-level option. Keep every other raw edit for its own preparation and
		// upstream validation rules.
		if v.Get("type").String() == "clear_thinking_20251015" {
			hasRemoved = true
			return true
		}
		filtered = append(filtered, json.RawMessage(v.Raw))
		return true
	})

	if !hasRemoved {
		return body
	}

	if len(filtered) == 0 {
		// No strategy remains after removal. Delete the edits key rather than
		// emitting an empty strategy list, leaving other context-management fields in the request.
		if b, err := sjson.DeleteBytes(body, "context_management.edits"); err == nil {
			return b
		}
		// A failed key deletion leaves the supplied context object available.
		// Return the input so callers retain the complete request for their recovery decision.
		return body
	}

	filteredBytes, err := json.Marshal(filtered)
	if err != nil {
		// Failed encoding cannot supply the retained strategy list. Keep the
		// original context edits together instead of exposing only part of their ordered configuration.
		return body
	}
	if b, err := sjson.SetRawBytes(body, "context_management.edits", filteredBytes); err == nil {
		return b
	}
	// A failed strategy-list patch leaves the retained raw edits unpublished.
	// Return the supplied body so later recovery still sees its complete context configuration.
	return body
}

// FilterSignatureSensitiveBlocksForRetry downgrades reasoning, tool calls,
// and results when recovery requires abandoning their signed representations.
// Readable reasoning and decoded tool details become ordinary text, while
// redacted reasoning is removed and emptied messages receive role-specific
// placeholders.
//
// The repair disables thinking and removes its dependent context edit before
// encoding the complete request. Byte heuristics, absent message arrays, or
// failed decoding and encoding can return the supplied body. Callers check
// model replay rules and accept loss of structured tool behavior before using
// this stage: tool-result text becomes ordinary prompt history, including any
// instructions present in that result.
// Changed requests are reencoded from generic JSON maps, so unrelated numeric
// values throughout the request follow float64 decoding and can lose precision.
func FilterSignatureSensitiveBlocksForRetry(body []byte) []byte {
	// Literal block patterns screen common JSON encodings before object decoding.
	// Unusual whitespace or escaped field spellings can bypass this screen and
	// leave history for the caller's later request policy.
	if !bytes.Contains(body, []byte(`"type":"thinking"`)) &&
		!bytes.Contains(body, []byte(`"type": "thinking"`)) &&
		!bytes.Contains(body, []byte(`"type":"redacted_thinking"`)) &&
		!bytes.Contains(body, []byte(`"type": "redacted_thinking"`)) &&
		!bytes.Contains(body, []byte(`"type":"tool_use"`)) &&
		!bytes.Contains(body, []byte(`"type": "tool_use"`)) &&
		!bytes.Contains(body, []byte(`"type":"tool_result"`)) &&
		!bytes.Contains(body, []byte(`"type": "tool_result"`)) &&
		!bytes.Contains(body, []byte(`"thinking":`)) &&
		!bytes.Contains(body, []byte(`"thinking" :`)) {
		return body
	}

	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		// An undecodable object cannot be selectively downgraded. Retain its
		// supplied bytes so the caller can report or recover from the original request.
		return body
	}

	modified := false

	// Ordinary text replaces the signed reasoning representation. Disable its
	// thinking mode and dependent context edits together before constructing the broader retry history.
	if _, exists := req["thinking"]; exists {
		delete(req, "thinking")
		modified = true
		// Drop the clear-thinking edit with its mode before publishing the retry
		// object. Every other edit remains in order, keeping unrelated context
		// strategies available after this reasoning downgrade.
		if cm, ok := req["context_management"].(map[string]any); ok {
			if edits, ok := cm["edits"].([]any); ok {
				filtered := make([]any, 0, len(edits))
				for _, edit := range edits {
					if editMap, ok := edit.(map[string]any); ok {
						if editMap["type"] == "clear_thinking_20251015" {
							continue
						}
					}
					filtered = append(filtered, edit)
				}
				if len(filtered) != len(edits) {
					if len(filtered) == 0 {
						delete(cm, "edits")
					} else {
						cm["edits"] = filtered
					}
				}
			}
		}
	}

	messages, ok := req["messages"].([]any)
	if !ok {
		return body
	}

	newMessages := make([]any, 0, len(messages))

	for _, msg := range messages {
		msgMap, ok := msg.(map[string]any)
		if !ok {
			newMessages = append(newMessages, msg)
			continue
		}

		role, _ := msgMap["role"].(string)
		content, ok := msgMap["content"].([]any)
		if !ok {
			newMessages = append(newMessages, msg)
			continue
		}

		newContent := make([]any, 0, len(content))
		modifiedThisMsg := false

		for _, block := range content {
			blockMap, ok := block.(map[string]any)
			if !ok {
				newContent = append(newContent, block)
				continue
			}

			blockType, _ := blockMap["type"].(string)
			switch blockType {
			case "thinking":
				// Retain readable reasoning as ordinary prompt text for the retry.
				// Empty reasoning disappears because it cannot contribute a content-bearing replacement block.
				modifiedThisMsg = true
				thinkingText, _ := blockMap["thinking"].(string)
				if thinkingText == "" {
					continue
				}
				newContent = append(newContent, map[string]any{"type": "text", "text": thinkingText})
				continue
			case "redacted_thinking":
				// Redacted reasoning contains encrypted replay data. Dropping that
				// representation removes unusable signature-dependent history from the downgraded text conversation.
				modifiedThisMsg = true
				continue
			case "tool_use":
				// Structured calls can also fail thought-signature validation. Render
				// their identifying details as text after the caller accepts loss of tool execution.
				modifiedThisMsg = true
				name, _ := blockMap["name"].(string)
				id, _ := blockMap["id"].(string)
				input := blockMap["input"]
				// Failed argument encoding omits that detail while the textual call
				// still retains its available name and ID for the downgraded conversation history.
				inputJSON, _ := json.Marshal(input)
				text := "(tool_use)"
				if name != "" {
					text += " name=" + name
				}
				if id != "" {
					text += " id=" + id
				}
				if len(inputJSON) > 0 && string(inputJSON) != "null" {
					text += " input=" + string(inputJSON)
				}
				newContent = append(newContent, map[string]any{"type": "text", "text": text})
				continue
			case "tool_result":
				// Results follow their calls into text so a structured tool_result
				// does not remain paired with a tool_use block that this retry already removed.
				modifiedThisMsg = true
				toolUseID, _ := blockMap["tool_use_id"].(string)
				isError, _ := blockMap["is_error"].(bool)
				content := blockMap["content"]
				// Failed result encoding omits its body detail while the textual
				// history still identifies the originating call and any reported error marker.
				contentJSON, _ := json.Marshal(content)
				text := "(tool_result)"
				if toolUseID != "" {
					text += " tool_use_id=" + toolUseID
				}
				if isError {
					text += " is_error=true"
				}
				if len(contentJSON) > 0 && string(contentJSON) != "null" {
					text += "\n" + string(contentJSON)
				}
				newContent = append(newContent, map[string]any{"type": "text", "text": text})
				continue
			}

			if blockType == "" {
				// Untyped compatibility blocks can still carry reasoning history.
				// Apply the downgrade there too so a missing discriminator cannot retain unsigned thinking.
				if rawThinking, hasThinking := blockMap["thinking"]; hasThinking {
					modifiedThisMsg = true
					switch v := rawThinking.(type) {
					case string:
						if v != "" {
							newContent = append(newContent, map[string]any{"type": "text", "text": v})
						}
					default:
						// Nonstring reasoning can be represented as JSON text. Failed
						// encoding removes that detail while allowing the other content blocks to complete their downgrade.
						if b, err := json.Marshal(v); err == nil && len(b) > 0 {
							newContent = append(newContent, map[string]any{"type": "text", "text": string(b)})
						}
					}
					continue
				}
			}

			newContent = append(newContent, block)
		}

		if modifiedThisMsg {
			modified = true
			if len(newContent) == 0 {
				// Removing every signature-sensitive block would leave an empty
				// conversation turn. Keep a role-specific placeholder so the retry still supplies message content.
				placeholder := "(content removed)"
				if role == "assistant" {
					placeholder = "(assistant content removed)"
				}
				newContent = append(newContent, map[string]any{"type": "text", "text": placeholder})
			}
			msgMap["content"] = newContent
		}

		newMessages = append(newMessages, msgMap)
	}

	if !modified {
		return body
	}

	req["messages"] = newMessages
	newBody, err := json.Marshal(req)
	if err != nil {
		// Failed final encoding leaves the complete downgrade unpublished.
		// Return the supplied body so reasoning-mode changes and textual history are not exposed separately.
		return body
	}
	return newBody
}

// FilterThinkingBlocksInternal removes historical reasoning that fails the
// request's replay eligibility checks. A typed thinking block survives when
// thinking is enabled or adaptive, the message belongs to the assistant, and
// its nonempty signature differs from rejectedSignature; a redacted_thinking
// block survives under the same mode and role when its data field is nonempty.
//
// These checks establish mode, role, and signature presence rather than
// cryptographic validity. Untyped reasoning is removed, while other content
// retains its order. Empty arrays remain empty for later preparation rules;
// this filter does not supply retry placeholders or disable thinking. Byte
// heuristics, absent message arrays, unchanged requests, and decoding or encoding
// failures return the supplied body.
// Changed requests are reencoded from generic JSON maps, so unrelated numeric
// values throughout the request follow float64 decoding and can lose precision.
func FilterThinkingBlocksInternal(body []byte, rejectedSignature string) []byte {
	// Literal block patterns screen common JSON encodings before object decoding.
	// Unusual whitespace or escaped field spellings can bypass this screen and
	// leave historical reasoning for the caller's later request policy.
	if !bytes.Contains(body, []byte(`"type":"thinking"`)) &&
		!bytes.Contains(body, []byte(`"type": "thinking"`)) &&
		!bytes.Contains(body, []byte(`"type":"redacted_thinking"`)) &&
		!bytes.Contains(body, []byte(`"type": "redacted_thinking"`)) &&
		!bytes.Contains(body, []byte(`"thinking":`)) &&
		!bytes.Contains(body, []byte(`"thinking" :`)) {
		return body
	}
	if !needsThinkingBlockFiltering(body, rejectedSignature) {
		return body
	}

	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		// Failed object decoding leaves no reliable block history to filter.
		// Return the supplied bytes so callers retain their complete request for error handling.
		return body
	}

	thinkingEnabled := false
	if thinking, ok := req["thinking"].(map[string]any); ok {
		if thinkType, ok := thinking["type"].(string); ok && (thinkType == "enabled" || thinkType == "adaptive") {
			thinkingEnabled = true
		}
	}

	messages, ok := req["messages"].([]any)
	if !ok {
		return body
	}

	filtered := false
	for _, msg := range messages {
		msgMap, ok := msg.(map[string]any)
		if !ok {
			continue
		}

		role, _ := msgMap["role"].(string)
		content, ok := msgMap["content"].([]any)
		if !ok {
			continue
		}

		newContent := make([]any, 0, len(content))
		filteredThisMessage := false

		for _, block := range content {
			blockMap, ok := block.(map[string]any)
			if !ok {
				newContent = append(newContent, block)
				continue
			}

			blockType, _ := blockMap["type"].(string)

			switch blockType {
			case "thinking":
				// Retain signed assistant thinking when enabled or adaptive.
				// This checks presence and the rejected value, not cryptographic validity.
				if thinkingEnabled && role == "assistant" {
					signature, _ := blockMap["signature"].(string)
					if signature != "" && signature != rejectedSignature {
						newContent = append(newContent, block)
						continue
					}
				}
				filtered = true
				filteredThisMessage = true
				continue
			case "redacted_thinking":
				// Anthropic redacted_thinking blocks carry encrypted payloads in data
				// without a separate signature field; retain nonempty assistant payloads.
				if thinkingEnabled && role == "assistant" {
					data, _ := blockMap["data"].(string)
					if data != "" {
						newContent = append(newContent, block)
						continue
					}
				}
				filtered = true
				filteredThisMessage = true
				continue
			}

			// Reasoning without a block discriminator cannot qualify for the
			// signed assistant replay path, so remove that compatibility form even when thinking is enabled.
			if blockType == "" {
				if _, hasThinking := blockMap["thinking"]; hasThinking {
					filtered = true
					filteredThisMessage = true
					continue
				}
			}

			newContent = append(newContent, block)
		}

		if filteredThisMessage {
			msgMap["content"] = newContent
		}
	}

	if !filtered {
		return body
	}

	newBody, err := json.Marshal(req)
	if err != nil {
		// Failed encoding leaves the filtered history unpublished. Return the
		// supplied body so callers retain all original block evidence for another recovery decision.
		return body
	}
	return newBody
}

// needsThinkingBlockFiltering checks a borrowed gjson view to see whether any
// message content block would be removed by FilterThinkingBlocksInternal.
// Valid signed assistant thinking under enabled or adaptive mode returns false
// with zero heap allocations; escaped keys conservatively return true so full
// map decoding handles them.
func needsThinkingBlockFiltering(body []byte, rejectedSignature string) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
	if !root.IsObject() {
		return false
	}

	var thinkingVal, messagesVal gjson.Result
	var hasThinkingObj, hasMessages, escapedKey bool
	root.ForEach(func(key, val gjson.Result) bool {
		if strings.Contains(key.Raw, `\u`) {
			escapedKey = true
			return false
		}
		switch key.Str {
		case "thinking":
			thinkingVal = val
			hasThinkingObj = true
		case "messages":
			messagesVal = val
			hasMessages = true
		}
		return true
	})
	if escapedKey {
		return true
	}
	if !hasMessages || !messagesVal.IsArray() {
		return false
	}

	thinkingEnabled := false
	if hasThinkingObj && thinkingVal.IsObject() {
		thinkType := ""
		thinkingVal.ForEach(func(key, val gjson.Result) bool {
			if strings.Contains(key.Raw, `\u`) {
				escapedKey = true
				return false
			}
			if key.Str == "type" {
				if val.Type == gjson.String {
					thinkType = val.String()
				} else {
					thinkType = ""
				}
			}
			return true
		})
		if escapedKey {
			return true
		}
		thinkingEnabled = thinkType == "enabled" || thinkType == "adaptive"
	}

	needsFilter := false
	messagesVal.ForEach(func(_, msg gjson.Result) bool {
		if !msg.IsObject() {
			return true
		}
		role := ""
		var content gjson.Result
		hasContent := false
		msg.ForEach(func(key, val gjson.Result) bool {
			if strings.Contains(key.Raw, `\u`) {
				escapedKey = true
				return false
			}
			switch key.Str {
			case "role":
				if val.Type == gjson.String {
					role = val.String()
				} else {
					role = ""
				}
			case "content":
				content = val
				hasContent = true
			}
			return true
		})
		if escapedKey {
			needsFilter = true
			return false
		}
		if !hasContent || !content.IsArray() {
			return true
		}
		content.ForEach(func(_, block gjson.Result) bool {
			if !block.IsObject() {
				return true
			}
			blockType := ""
			signature := ""
			redactedData := ""
			hasThinkingField := false
			block.ForEach(func(key, val gjson.Result) bool {
				if strings.Contains(key.Raw, `\u`) {
					escapedKey = true
					return false
				}
				switch key.Str {
				case "type":
					if val.Type == gjson.String {
						blockType = val.String()
					} else {
						blockType = ""
					}
				case "signature":
					if val.Type == gjson.String {
						signature = val.String()
					} else {
						signature = ""
					}
				case "data":
					if val.Type == gjson.String {
						redactedData = val.String()
					} else {
						redactedData = ""
					}
				case "thinking":
					hasThinkingField = true
				}
				return true
			})
			if escapedKey {
				needsFilter = true
				return false
			}
			switch blockType {
			case "thinking":
				if thinkingEnabled && role == "assistant" && signature != "" && signature != rejectedSignature {
					return true
				}
				needsFilter = true
				return false
			case "redacted_thinking":
				if thinkingEnabled && role == "assistant" && redactedData != "" {
					return true
				}
				needsFilter = true
				return false
			}
			if blockType == "" && hasThinkingField {
				needsFilter = true
				return false
			}
			return true
		})
		return !needsFilter
	})
	return needsFilter
}
