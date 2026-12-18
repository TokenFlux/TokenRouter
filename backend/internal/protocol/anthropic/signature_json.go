package anthropic

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"io"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
)

// signature_json.go strips rejected historical thinking signatures and blocks
// from Anthropic Messages request payloads without rounding large integers.
// Cross-model Claude switches and heterogeneous upstream pools can reject
// replayed reasoning signatures at a specific messages.<M>.content.<B> offset
// with HTTP 400 before output starts. Standard Claude endpoints reject unsigned
// historical thinking blocks outright and require trailing assistant prefills
// or active tool loops to omit top-level thinking when their assistant turn no
// longer begins with reasoning, whereas passback-compatible endpoints accept
// unsigned thinking text.
//
// Index-scoped and digest-scoped entry points stream ordered jsontext members
// with invalid UTF-8 tolerated so validated prefixes before the failing message,
// untouched Extra fields, key ordering, and 64-bit integer literals survive
// verbatim across retry and next-turn pre-filtering.

const (
	// signatureRetryAssistantPlaceholder and signatureRetryUserPlaceholder fill
	// content arrays emptied during retry cleanup so Anthropic does not reject
	// empty message content arrays with HTTP 400.
	signatureRetryAssistantPlaceholder = `{"type":"text","text":"(assistant content removed)"}` // placeholder for emptied assistant turns
	signatureRetryUserPlaceholder      = `{"type":"text","text":"(content removed)"}`           // placeholder for emptied non-assistant turns

	// clearThinkingStrategyType names the context_management edit strategy that
	// Anthropic rejects when top-level thinking is disabled or removed on retry.
	clearThinkingStrategyType = "clear_thinking_20251015"
)

// rawSignatureMember holds one JSON object key and its cloned raw value bytes in
// wire encounter order during lossless signature-retry rewriting.
type rawSignatureMember struct {
	name  string         // decoded JSON member key
	value jsontext.Value // verbatim raw JSON value slice
}

// SignatureRetryLosses counts nonempty replay tokens and visible reasoning
// text actually removed from a successfully encoded Messages recovery payload.
type SignatureRetryLosses struct {
	Tokens    int // removed nonempty signatures or redacted payloads
	Reasoning int // removed blocks with nonempty reasoning text
}

// SignatureTokenDigest hashes a block kind and opaque signature or redacted
// payload into a fixed 32-byte domain-separated digest with zero heap
// allocations for session-scoped rejection tracking.
func SignatureTokenDigest(kind, token string) [32]byte {
	kSum := sha256.Sum256(unsafe.Slice(unsafe.StringData(kind), len(kind)))
	tSum := sha256.Sum256(unsafe.Slice(unsafe.StringData(token), len(token)))
	var combined [64]byte
	copy(combined[:32], kSum[:])
	copy(combined[32:], tSum[:])
	return sha256.Sum256(combined[:])
}

// ParseSignatureErrorMessageIndex extracts the zero-based message index from an
// Anthropic HTTP 400 body naming messages.<index>.content.<block> or
// messages.<index>: error paths. Payloads without a parseable non-negative
// message path return zero and false.
func ParseSignatureErrorMessageIndex(errBody []byte) (int, bool) {
	if len(errBody) == 0 {
		return 0, false
	}
	msg := gjson.GetBytes(errBody, "error.message").String()
	if msg == "" {
		msg = string(errBody)
	}
	const prefix = "messages."
	const middle = ".content."
	search := msg
	for {
		pos := strings.Index(search, prefix)
		if pos < 0 {
			return 0, false
		}
		rest := search[pos+len(prefix):]
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		if digits > 0 && (strings.HasPrefix(rest[digits:], middle) || strings.HasPrefix(rest[digits:], ":")) {
			idx, err := strconv.Atoi(rest[:digits])
			if err == nil && idx >= 0 {
				return idx, true
			}
		}
		search = rest
	}
}

// StripMessagesSignatureBlocksForRetryBytes removes rejected historical
// thinking signatures or reasoning blocks from an Anthropic Messages request
// body via ordered jsontext members and reports whether body changed. Empty,
// malformed, or already signature-free payloads return body unchanged and false.
//
// Standard Claude routes (passback false) drop assistant thinking and
// redacted_thinking blocks, insert a text placeholder when removal empties a
// turn, and delete top-level thinking plus dependent clear-thinking context
// edits when a trailing prefill or active tool loop loses its leading reasoning
// block. Passback routes (passback true) strip signature fields from non-empty
// thinking blocks while dropping empty thinking and redacted_thinking blocks.
func StripMessagesSignatureBlocksForRetryBytes(body []byte, passback bool) ([]byte, bool) {
	rewritten, changed, _ := StripMessagesSignatureBlocksWithLosses(body, passback)
	return rewritten, changed
}

// CompleteErrorObject checks the bytes captured before a response read failed.
// A trailing transport error can follow a complete object. Never classify a
// truncated prefix, malformed UTF-8, duplicate keys or a second JSON document
// as evidence for replaying a converted Messages request.
func CompleteErrorObject(body []byte) bool {
	value := jsontext.Value(body)
	return value.Kind() == '{' && value.IsValid()
}

// StripMessagesSignatureBlocksWithLosses applies full-history Messages
// signature retry stripping and counts what it removed from the outgoing
// payload. Partial rewrites return the original body and zero losses.
func StripMessagesSignatureBlocksWithLosses(body []byte, passback bool) ([]byte, bool, SignatureRetryLosses) {
	rewritten, changed, _, losses := StripMessagesSignatureBlocksFromIndex(body, 0, passback)
	return rewritten, changed, losses
}

// StripMessagesSignatureBlocksFromIndex strips assistant thinking signatures or
// reasoning blocks starting at startMsgIndex while preserving non-empty
// messages before startMsgIndex with their signed reasoning intact. It returns
// the rewritten payload, whether any bytes changed, the digests of removed
// nonempty tokens, and loss counters.
//
// Preserving non-empty messages[0..startMsgIndex-1] retains validated
// prompt-cache prefixes when an upstream HTTP 400 identifies the first failing
// message offset, while emptied prefix turns still receive retry placeholders.
// Negative start indices clamp to zero, and indices beyond the message slice
// still evaluate trailing tool-loop or prefill thinking invariants.
func StripMessagesSignatureBlocksFromIndex(
	body []byte,
	startMsgIndex int,
	passback bool,
) ([]byte, bool, [][32]byte, SignatureRetryLosses) {
	if len(body) == 0 {
		return body, false, nil, SignatureRetryLosses{}
	}
	if startMsgIndex < 0 {
		startMsgIndex = 0
	}
	return rewriteMessagesSignaturePayload(body, startMsgIndex, passback, nil)
}

// StripMessagesRejectedSignatures removes only assistant thinking and
// redacted_thinking blocks whose SignatureTokenDigest matches isRejected.
// Requests with nil matchers or zero matching blocks return body and false
// without heap allocations or JSON re-encoding.
//
// Selective pre-filtering lets subsequent turns in a session drop previously
// rejected historical blocks on Attempt 1 while keeping both earlier valid
// blocks and newly generated assistant reasoning blocks intact. Trailing
// active tool loops and assistant prefills still drop top-level thinking when
// a rejected leading block leaves them without reasoning.
func StripMessagesRejectedSignatures(
	body []byte,
	passback bool,
	isRejected func([32]byte) bool,
) ([]byte, bool) {
	if len(body) == 0 || isRejected == nil {
		return body, false
	}
	if !bytes.Contains(body, []byte("thinking")) && !bytes.Contains(body, []byte(`\u`)) {
		return body, false
	}
	if !hasRejectedSignatureBlock(body, isRejected) {
		return body, false
	}
	rewritten, changed, _, _ := rewriteMessagesSignaturePayload(body, 0, passback, isRejected)
	return rewritten, changed
}

// DisableMessagesTopThinkingBytes removes top-level thinking and dependent
// clear_thinking_20251015 context edits via ordered jsontext members while
// preserving all other request fields verbatim. Payloads without a top-level
// thinking member or malformed JSON return body and false.
func DisableMessagesTopThinkingBytes(body []byte) ([]byte, bool) {
	if len(body) == 0 || (!bytes.Contains(body, []byte("thinking")) && !bytes.Contains(body, []byte(`\u`))) {
		return body, false
	}
	rootMembers, err := parseOrderedSignatureObject(body)
	if err != nil {
		return body, false
	}
	if _, hasThinking := findSignatureMember(rootMembers, "thinking"); !hasThinking {
		return body, false
	}
	rootMembers = deleteSignatureMember(rootMembers, "thinking")
	rootMembers = stripClearThinkingContextStrategyMembers(rootMembers)
	out, err := encodeOrderedSignatureObject(rootMembers)
	if err != nil {
		return body, false
	}
	return out, true
}

// rewriteMessagesSignaturePayload executes ordered jsontext message rewriting
// for either index-scoped retry stripping (matchRejected nil) or selective
// rejected-digest pre-filtering (matchRejected non-nil).
//
// Non-empty messages strictly before startMsgIndex keep their raw JSON slices
// and reasoning blocks intact, while truncated or non-object payloads return
// body with false so partial rewrites never reach an upstream request. Trailing
// prefill and active tool-loop invariants run against the rebuilt message array
// before encoding.
func rewriteMessagesSignaturePayload(
	body []byte,
	startMsgIndex int,
	passback bool,
	matchRejected func([32]byte) bool,
) ([]byte, bool, [][32]byte, SignatureRetryLosses) {
	if !bytes.Contains(body, []byte("thinking")) &&
		!containsEmptyContentCandidate(body) &&
		!bytes.Contains(body, []byte(`\u`)) {
		return body, false, nil, SignatureRetryLosses{}
	}
	rootMembers, err := parseOrderedSignatureObject(body)
	if err != nil {
		// Malformed or non-object request payloads cannot be repaired safely; keep
		// the caller's original byte slice intact for standard HTTP 400 presentation.
		return body, false, nil, SignatureRetryLosses{}
	}
	rawMsgs, ok := findSignatureMember(rootMembers, "messages")
	if !ok || len(rawMsgs) == 0 || rawMsgs.Kind() != '[' {
		return body, false, nil, SignatureRetryLosses{}
	}
	msgElems, err := parseSignatureArray(rawMsgs)
	if err != nil || len(msgElems) == 0 {
		return body, false, nil, SignatureRetryLosses{}
	}

	var losses SignatureRetryLosses
	var removed [][32]byte
	rebuiltMsgs := make([]jsontext.Value, len(msgElems))
	anyMsgChanged := false
	for i, elem := range msgElems {
		if i < startMsgIndex {
			if matchRejected == nil && containsEmptyContentCandidate(elem) {
				// Repair emptied prefix turns left by empty-text cleanup without
				// stripping validated thinking blocks before startMsgIndex.
				filled, filledOK, fillErr := fillEmptySignatureMessagePlaceholder(elem)
				if fillErr != nil {
					return body, false, nil, SignatureRetryLosses{}
				}
				if filledOK {
					rebuiltMsgs[i] = filled
					anyMsgChanged = true
					continue
				}
			}
			rebuiltMsgs[i] = elem
			continue
		}
		rebuilt, changed, msgErr := stripSignatureBlocksInMessage(elem, passback, matchRejected, &removed, &losses)
		if msgErr != nil {
			// Abort the rewrite if any message element contains truncated JSON so
			// callers never send a partially rewritten conversation upstream.
			return body, false, nil, SignatureRetryLosses{}
		}
		rebuiltMsgs[i] = rebuilt
		if changed {
			anyMsgChanged = true
		}
	}

	topChanged := false
	if !passback && isSignatureTopThinkingEnabled(rootMembers) {
		lacksLeading, loopErr := signatureTrailingTurnLacksLeadingThinking(rebuiltMsgs)
		if loopErr != nil {
			return body, false, nil, SignatureRetryLosses{}
		}
		if lacksLeading {
			// Trailing assistant prefills and active [assistant(tool_use), user(tool_result)]
			// loops fail Anthropic validation when thinking remains enabled without a
			// leading thinking block.
			rootMembers = deleteSignatureMember(rootMembers, "thinking")
			rootMembers = stripClearThinkingContextStrategyMembers(rootMembers)
			topChanged = true
		}
	}

	if !anyMsgChanged && !topChanged {
		return body, false, nil, SignatureRetryLosses{}
	}
	if anyMsgChanged {
		encodedMsgs, encErr := encodeSignatureArray(rebuiltMsgs)
		if encErr != nil {
			return body, false, nil, SignatureRetryLosses{}
		}
		rootMembers = setSignatureMember(rootMembers, "messages", encodedMsgs)
	}
	out, err := encodeOrderedSignatureObject(rootMembers)
	if err != nil {
		return body, false, nil, SignatureRetryLosses{}
	}
	return out, true, removed, losses
}

// fillEmptySignatureMessagePlaceholder supplies a role-specific non-empty text
// placeholder when an earlier message before startMsgIndex has an empty content
// array after empty-text cleanup. Non-object messages, non-array content, and
// non-empty content slices return elem with false and a nil error.
func fillEmptySignatureMessagePlaceholder(elem jsontext.Value) (jsontext.Value, bool, error) {
	if len(elem) == 0 || elem.Kind() != '{' {
		return elem, false, nil
	}
	mMembers, err := parseOrderedSignatureObject(elem)
	if err != nil {
		return elem, false, err
	}
	rawContent, hasContent := findSignatureMember(mMembers, "content")
	if !hasContent || len(rawContent) == 0 || rawContent.Kind() != '[' {
		return elem, false, nil
	}
	blocks, err := parseSignatureArray(rawContent)
	if err != nil || len(blocks) > 0 {
		return elem, false, err
	}
	role, _ := readSignatureMemberString(mMembers, "role")
	placeholder := signatureRetryUserPlaceholder
	if role == "assistant" {
		placeholder = signatureRetryAssistantPlaceholder
	}
	encodedPlaceholder, err := encodeSignatureArray([]jsontext.Value{jsontext.Value(placeholder)})
	if err != nil {
		return elem, false, err
	}
	mMembers = setSignatureMember(mMembers, "content", encodedPlaceholder)
	rebuilt, err := encodeOrderedSignatureObject(mMembers)
	if err != nil {
		return elem, false, err
	}
	return rebuilt, true, nil
}

// stripEmptyTextBlocksInMessagesBytes removes empty text blocks from message
// content and nested tool_result arrays via ordered jsontext members. Untouched
// messages, key order, and 64-bit integer literals stay intact, while malformed
// payloads or unchanged histories return body and false.
func stripEmptyTextBlocksInMessagesBytes(body []byte) ([]byte, bool) {
	rootMembers, err := parseOrderedSignatureObject(body)
	if err != nil {
		// Retain the original slice when top-level JSON fails decoding so later
		// validation reports the caller's unmodified request payload.
		return body, false
	}
	rawMsgs, ok := findSignatureMember(rootMembers, "messages")
	if !ok || len(rawMsgs) == 0 || rawMsgs.Kind() != '[' {
		return body, false
	}
	msgElems, err := parseSignatureArray(rawMsgs)
	if err != nil || len(msgElems) == 0 {
		return body, false
	}

	rebuiltMsgs := make([]jsontext.Value, len(msgElems))
	anyChanged := false
	for i, elem := range msgElems {
		if len(elem) == 0 || elem.Kind() != '{' || !containsEmptyTextPattern(elem) {
			rebuiltMsgs[i] = elem
			continue
		}
		mMembers, mErr := parseOrderedSignatureObject(elem)
		if mErr != nil {
			// Abort the subtree edit if any matched message object is malformed so
			// partial empty-text edits cannot escape to the caller.
			return body, false
		}
		rawContent, hasContent := findSignatureMember(mMembers, "content")
		if !hasContent || len(rawContent) == 0 || rawContent.Kind() != '[' {
			rebuiltMsgs[i] = elem
			continue
		}
		cleanedContent, contentChanged, cErr := stripEmptyTextInSignatureBlockArray(rawContent)
		if cErr != nil {
			// Preserve the complete original request when a content block fails
			// parsing rather than publishing a partially cleaned message list.
			return body, false
		}
		if !contentChanged {
			rebuiltMsgs[i] = elem
			continue
		}
		mMembers = setSignatureMember(mMembers, "content", cleanedContent)
		rebuiltMsg, encErr := encodeOrderedSignatureObject(mMembers)
		if encErr != nil {
			return body, false
		}
		rebuiltMsgs[i] = rebuiltMsg
		anyChanged = true
	}
	if !anyChanged {
		return body, false
	}
	encodedMsgs, err := encodeSignatureArray(rebuiltMsgs)
	if err != nil {
		return body, false
	}
	rootMembers = setSignatureMember(rootMembers, "messages", encodedMsgs)
	out, err := encodeOrderedSignatureObject(rootMembers)
	if err != nil {
		return body, false
	}
	return out, true
}

// stripEmptyTextInSignatureBlockArray recursively removes text blocks with
// empty or missing string text from rawArr and nested tool_result block arrays.
// Surviving sibling blocks remain byte-for-byte intact, and malformed elements
// return an error before mutating caller slices.
func stripEmptyTextInSignatureBlockArray(rawArr jsontext.Value) (jsontext.Value, bool, error) {
	blocks, err := parseSignatureArray(rawArr)
	if err != nil {
		return rawArr, false, err
	}
	var kept []jsontext.Value
	changed := false
	for idx, blk := range blocks {
		if len(blk) == 0 || blk.Kind() != '{' {
			if kept != nil {
				kept = append(kept, blk)
			}
			continue
		}
		bMembers, bErr := parseOrderedSignatureObject(blk)
		if bErr != nil {
			return rawArr, false, bErr
		}
		bType, _ := readSignatureMemberString(bMembers, "type")
		if bType == "text" {
			if txt, hasTxt := readSignatureMemberString(bMembers, "text"); !hasTxt || txt == "" {
				if kept == nil {
					kept = make([]jsontext.Value, 0, len(blocks))
					kept = append(kept, blocks[:idx]...)
				}
				changed = true
				continue
			}
		}
		if bType == "tool_result" {
			if nestedRaw, hasNested := findSignatureMember(bMembers, "content"); hasNested && len(nestedRaw) > 0 && nestedRaw.Kind() == '[' {
				cleanedNested, nestedChanged, nErr := stripEmptyTextInSignatureBlockArray(nestedRaw)
				if nErr != nil {
					return rawArr, false, nErr
				}
				if nestedChanged {
					if kept == nil {
						kept = make([]jsontext.Value, 0, len(blocks))
						kept = append(kept, blocks[:idx]...)
					}
					bMembers = setSignatureMember(bMembers, "content", cleanedNested)
					rebuiltBlk, encErr := encodeOrderedSignatureObject(bMembers)
					if encErr != nil {
						return rawArr, false, encErr
					}
					kept = append(kept, rebuiltBlk)
					changed = true
					continue
				}
			}
		}
		if kept != nil {
			kept = append(kept, blk)
		}
	}
	if !changed {
		return rawArr, false, nil
	}
	encoded, err := encodeSignatureArray(kept)
	if err != nil {
		return rawArr, false, err
	}
	return encoded, true, nil
}

// containsEmptyTextPattern reports whether raw matches any common empty-text
// JSON field spelling screened by StripEmptyTextBlocks.
func containsEmptyTextPattern(raw []byte) bool {
	return bytes.Contains(raw, patternEmptyText) ||
		bytes.Contains(raw, patternEmptyTextSpaced) ||
		bytes.Contains(raw, patternEmptyTextSp1) ||
		bytes.Contains(raw, patternEmptyTextSp2)
}

// containsEmptyContentCandidate screens raw JSON bytes for a content field
// paired with an empty array under arbitrary JSON whitespace.
func containsEmptyContentCandidate(raw []byte) bool {
	if !bytes.Contains(raw, []byte(`"content"`)) {
		return false
	}
	rest := raw
	for {
		open := bytes.IndexByte(rest, '[')
		if open < 0 {
			return false
		}
		j := open + 1
		for j < len(rest) && (rest[j] == ' ' || rest[j] == '\t' || rest[j] == '\r' || rest[j] == '\n') {
			j++
		}
		if j < len(rest) && rest[j] == ']' {
			return true
		}
		rest = rest[open+1:]
	}
}

// stripSignatureBlocksInMessage rewrites one message element to remove targeted
// assistant thinking signatures or reasoning blocks while leaving surviving
// blocks and unrelated message fields byte-for-byte untouched.
//
// Passback mode strips signature members from non-empty thinking blocks and
// drops empty or redacted reasoning, whereas standard Claude mode removes
// matched reasoning blocks outright. Retry callers pass a nil matchRejected
// predicate so emptied assistant and non-assistant content arrays receive
// role-specific text placeholders instead of failing upstream content checks.
func stripSignatureBlocksInMessage(
	elem jsontext.Value,
	passback bool,
	matchRejected func([32]byte) bool,
	removed *[][32]byte,
	losses *SignatureRetryLosses,
) (jsontext.Value, bool, error) {
	if len(elem) == 0 || elem.Kind() != '{' {
		return elem, false, nil
	}
	mMembers, err := parseOrderedSignatureObject(elem)
	if err != nil {
		return elem, false, err
	}
	role, _ := readSignatureMemberString(mMembers, "role")
	rawContent, hasContent := findSignatureMember(mMembers, "content")
	if !hasContent || len(rawContent) == 0 || rawContent.Kind() != '[' {
		return elem, false, nil
	}

	blocks, err := parseSignatureArray(rawContent)
	if err != nil {
		return elem, false, err
	}
	if role != "assistant" {
		if matchRejected == nil && len(blocks) == 0 {
			// Supply non-empty placeholder text when empty-text cleanup emptied a
			// user message so Anthropic does not reject content:[] on retry.
			encodedPlaceholder, encErr := encodeSignatureArray([]jsontext.Value{jsontext.Value(signatureRetryUserPlaceholder)})
			if encErr != nil {
				return elem, false, encErr
			}
			mMembers = setSignatureMember(mMembers, "content", encodedPlaceholder)
			rebuiltUser, encErr := encodeOrderedSignatureObject(mMembers)
			if encErr != nil {
				return elem, false, encErr
			}
			return rebuiltUser, true, nil
		}
		return elem, false, nil
	}

	kept := make([]jsontext.Value, 0, len(blocks))
	changed := false
	for _, blk := range blocks {
		if len(blk) == 0 || blk.Kind() != '{' {
			kept = append(kept, blk)
			continue
		}
		bMembers, bErr := parseOrderedSignatureObject(blk)
		if bErr != nil {
			return elem, false, bErr
		}
		bType, _ := readSignatureMemberString(bMembers, "type")
		switch bType {
		case "thinking":
			signature, _ := readSignatureMemberString(bMembers, "signature")
			if matchRejected != nil {
				if signature == "" || !matchRejected(SignatureTokenDigest("thinking", signature)) {
					kept = append(kept, blk)
					continue
				}
			}
			if signature != "" {
				losses.Tokens++
				if removed != nil {
					*removed = append(*removed, SignatureTokenDigest("thinking", signature))
				}
			}
			thinkText, _ := readSignatureMemberString(bMembers, "thinking")
			if passback {
				if thinkText == "" {
					// Empty passback thinking blocks carry no reasoning context and fail
					// non-empty content rules once signature fields are stripped.
					changed = true
					continue
				}
				if _, hasSig := findSignatureMember(bMembers, "signature"); hasSig {
					bMembers = deleteSignatureMember(bMembers, "signature")
					rebuiltBlk, encErr := encodeOrderedSignatureObject(bMembers)
					if encErr != nil {
						return elem, false, encErr
					}
					kept = append(kept, rebuiltBlk)
					changed = true
					continue
				}
				kept = append(kept, blk)
				continue
			}
			changed = true
			if thinkText != "" {
				losses.Reasoning++
			}
		case "redacted_thinking":
			data, _ := readSignatureMemberString(bMembers, "data")
			if matchRejected != nil {
				if data == "" || !matchRejected(SignatureTokenDigest("redacted_thinking", data)) {
					kept = append(kept, blk)
					continue
				}
			}
			if data != "" {
				losses.Tokens++
				if removed != nil {
					*removed = append(*removed, SignatureTokenDigest("redacted_thinking", data))
				}
			}
			changed = true
		case "":
			if matchRejected == nil {
				if _, hasThinking := findSignatureMember(bMembers, "thinking"); hasThinking {
					// Untyped compatibility blocks carrying a thinking field fail strict
					// Anthropic block validation on retry; drop them alongside typed blocks.
					changed = true
					continue
				}
			}
			kept = append(kept, blk)
		default:
			kept = append(kept, blk)
		}
	}

	if !changed && (matchRejected != nil || len(kept) > 0) {
		return elem, false, nil
	}
	if len(kept) == 0 {
		// Supply a non-empty text placeholder when stripping reasoning empties an
		// assistant turn so Anthropic does not reject content:[] with HTTP 400.
		kept = []jsontext.Value{jsontext.Value(signatureRetryAssistantPlaceholder)}
	}
	encodedContent, err := encodeSignatureArray(kept)
	if err != nil {
		return elem, false, err
	}
	mMembers = setSignatureMember(mMembers, "content", encodedContent)
	rebuiltMsg, err := encodeOrderedSignatureObject(mMembers)
	if err != nil {
		return elem, false, err
	}
	return rebuiltMsg, true, nil
}

// hasRejectedSignatureBlock scans a borrowed gjson view to check whether any
// assistant thinking signature or redacted_thinking payload matches isRejected.
// Escaped member names conservatively return true so full jsontext parsing runs.
func hasRejectedSignatureBlock(body []byte, isRejected func([32]byte) bool) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
	if !root.IsObject() {
		return false
	}
	var messagesVal gjson.Result
	var hasMessages, escapedKey bool
	root.ForEach(func(key, val gjson.Result) bool {
		if strings.Contains(key.Raw, `\u`) {
			escapedKey = true
			return false
		}
		if key.Str == "messages" {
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

	matched := false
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
				}
			case "content":
				content = val
				hasContent = true
			}
			return true
		})
		if escapedKey {
			matched = true
			return false
		}
		if role != "assistant" || !hasContent || !content.IsArray() {
			return true
		}
		content.ForEach(func(_, block gjson.Result) bool {
			if !block.IsObject() {
				return true
			}
			bType := ""
			sig := ""
			data := ""
			block.ForEach(func(key, val gjson.Result) bool {
				if strings.Contains(key.Raw, `\u`) {
					escapedKey = true
					return false
				}
				if val.Type != gjson.String {
					return true
				}
				switch key.Str {
				case "type":
					bType = val.String()
				case "signature":
					sig = val.String()
				case "data":
					data = val.String()
				}
				return true
			})
			if escapedKey {
				matched = true
				return false
			}
			switch bType {
			case "thinking":
				if sig != "" && isRejected(SignatureTokenDigest("thinking", sig)) {
					matched = true
					return false
				}
			case "redacted_thinking":
				if data != "" && isRejected(SignatureTokenDigest("redacted_thinking", data)) {
					matched = true
					return false
				}
			}
			return true
		})
		return !matched
	})
	return matched
}

// isSignatureTopThinkingEnabled reports whether rootMembers configures top-level
// thinking.type as "enabled" or "adaptive".
func isSignatureTopThinkingEnabled(rootMembers []rawSignatureMember) bool {
	rawTh, ok := findSignatureMember(rootMembers, "thinking")
	if !ok || len(rawTh) == 0 || rawTh.Kind() != '{' {
		return false
	}
	thMembers, err := parseOrderedSignatureObject(rawTh)
	if err != nil {
		return false
	}
	thType, _ := readSignatureMemberString(thMembers, "type")
	return thType == "enabled" || thType == "adaptive"
}

// signatureTrailingTurnLacksLeadingThinking reports whether msgs ends with an
// assistant prefill or an active [assistant(tool_use), user(tool_result)] loop
// whose assistant turn does not start with a thinking or redacted_thinking block.
// Empty histories and ordinary trailing user turns return false with a nil error.
func signatureTrailingTurnLacksLeadingThinking(msgs []jsontext.Value) (bool, error) {
	if len(msgs) == 0 {
		return false, nil
	}
	lastElem := msgs[len(msgs)-1]
	if len(lastElem) == 0 || lastElem.Kind() != '{' {
		return false, nil
	}
	lastMembers, err := parseOrderedSignatureObject(lastElem)
	if err != nil {
		return false, err
	}
	lastRole, _ := readSignatureMemberString(lastMembers, "role")
	if lastRole == "assistant" {
		_, _, startsWithThinking, inspectErr := inspectSignatureMessageBlocks(lastMembers)
		if inspectErr != nil {
			return false, inspectErr
		}
		return !startsWithThinking, nil
	}
	if lastRole != "user" || len(msgs) < 2 {
		return false, nil
	}
	hasToolResult, _, _, err := inspectSignatureMessageBlocks(lastMembers)
	if err != nil || !hasToolResult {
		return false, err
	}

	prevAsst := msgs[len(msgs)-2]
	if len(prevAsst) == 0 || prevAsst.Kind() != '{' {
		return false, nil
	}
	aMembers, err := parseOrderedSignatureObject(prevAsst)
	if err != nil {
		return false, err
	}
	if role, _ := readSignatureMemberString(aMembers, "role"); role != "assistant" {
		return false, nil
	}
	_, hasToolUse, startsWithThinking, err := inspectSignatureMessageBlocks(aMembers)
	if err != nil {
		return false, err
	}
	return hasToolUse && !startsWithThinking, nil
}

// inspectSignatureMessageBlocks scans content[] in msgMembers and reports
// whether it contains tool_result blocks, tool_use blocks, and a leading
// thinking or redacted_thinking block at index zero. String or absent content
// fields return all-false flags with a nil error.
func inspectSignatureMessageBlocks(msgMembers []rawSignatureMember) (bool, bool, bool, error) {
	rawContent, ok := findSignatureMember(msgMembers, "content")
	if !ok || len(rawContent) == 0 || rawContent.Kind() != '[' {
		return false, false, false, nil
	}
	blocks, err := parseSignatureArray(rawContent)
	if err != nil {
		return false, false, false, err
	}
	hasToolResult := false
	hasToolUse := false
	startsWithThinking := false
	for idx, blk := range blocks {
		if len(blk) == 0 || blk.Kind() != '{' {
			continue
		}
		bMembers, bErr := parseOrderedSignatureObject(blk)
		if bErr != nil {
			return false, false, false, bErr
		}
		bType, _ := readSignatureMemberString(bMembers, "type")
		if idx == 0 && (bType == "thinking" || bType == "redacted_thinking") {
			startsWithThinking = true
		}
		switch bType {
		case "tool_result":
			hasToolResult = true
		case "tool_use":
			hasToolUse = true
		}
	}
	return hasToolResult, hasToolUse, startsWithThinking, nil
}

// stripClearThinkingContextStrategyMembers removes clear_thinking_20251015 edit
// entries from context_management.edits when top-level thinking is deleted on
// retry. When every edit is removed, edits is deleted (or context_management is
// deleted when no sibling keys remain) so Anthropic never sees an empty edits list.
func stripClearThinkingContextStrategyMembers(rootMembers []rawSignatureMember) []rawSignatureMember {
	rawCM, ok := findSignatureMember(rootMembers, "context_management")
	if !ok || len(rawCM) == 0 || rawCM.Kind() != '{' {
		return rootMembers
	}
	cmMembers, err := parseOrderedSignatureObject(rawCM)
	if err != nil {
		return rootMembers
	}
	rawEdits, hasEdits := findSignatureMember(cmMembers, "edits")
	if !hasEdits || len(rawEdits) == 0 || rawEdits.Kind() != '[' {
		return rootMembers
	}
	edits, err := parseSignatureArray(rawEdits)
	if err != nil {
		return rootMembers
	}
	kept := make([]jsontext.Value, 0, len(edits))
	removed := false
	for _, edit := range edits {
		if len(edit) == 0 || edit.Kind() != '{' {
			kept = append(kept, edit)
			continue
		}
		eMembers, eErr := parseOrderedSignatureObject(edit)
		if eErr != nil {
			return rootMembers
		}
		if eType, _ := readSignatureMemberString(eMembers, "type"); eType == clearThinkingStrategyType {
			// Anthropic rejects clear_thinking_20251015 edits when top-level thinking
			// is absent, so drop only that dependent strategy while keeping others.
			removed = true
			continue
		}
		kept = append(kept, edit)
	}
	if !removed {
		return rootMembers
	}
	if len(kept) == 0 {
		if len(cmMembers) == 1 {
			return deleteSignatureMember(rootMembers, "context_management")
		}
		cmMembers = deleteSignatureMember(cmMembers, "edits")
		rebuiltCM, encErr := encodeOrderedSignatureObject(cmMembers)
		if encErr != nil {
			return rootMembers
		}
		return setSignatureMember(rootMembers, "context_management", rebuiltCM)
	}
	encEdits, err := encodeSignatureArray(kept)
	if err != nil {
		return rootMembers
	}
	cmMembers = setSignatureMember(cmMembers, "edits", encEdits)
	rebuiltCM, err := encodeOrderedSignatureObject(cmMembers)
	if err != nil {
		return rootMembers
	}
	return setSignatureMember(rootMembers, "context_management", rebuiltCM)
}

// parseOrderedSignatureObject decodes one top-level JSON object into ordered raw
// members with invalid UTF-8 permitted. Non-object roots, truncated members, or
// trailing tokens after the closing brace return an error.
func parseOrderedSignatureObject(raw []byte) ([]rawSignatureMember, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '{' {
		return nil, io.ErrUnexpectedEOF
	}
	var members []rawSignatureMember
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
		members = append(members, rawSignatureMember{
			name:  key,
			value: val.Clone(),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	return members, nil
}

// encodeOrderedSignatureObject serializes ordered raw JSON object members into a
// single compact JSON object with invalid UTF-8 bytes preserved.
func encodeOrderedSignatureObject(members []rawSignatureMember) (jsontext.Value, error) {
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
	return jsontext.Value(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// parseSignatureArray decodes a JSON array slice into cloned element values with
// invalid UTF-8 permitted. Non-array roots or malformed elements return an
// error before modifying caller slices.
func parseSignatureArray(raw jsontext.Value) ([]jsontext.Value, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '[' {
		return nil, io.ErrUnexpectedEOF
	}
	var elems []jsontext.Value
	for dec.PeekKind() != ']' {
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return nil, vErr
		}
		elems = append(elems, val.Clone())
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	return elems, nil
}

// encodeSignatureArray serializes raw JSON values into a compact JSON array slice.
func encodeSignatureArray(elems []jsontext.Value) (jsontext.Value, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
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

// findSignatureMember scans members from back to front and returns the last raw
// JSON value matching name. Missing keys return nil and false without copying bytes.
func findSignatureMember(members []rawSignatureMember, name string) (jsontext.Value, bool) {
	for _, m := range slices.Backward(members) {
		if m.name == name {
			return m.value, true
		}
	}
	return nil, false
}

// readSignatureMemberString decodes the last string member named name from
// members with invalid UTF-8 tolerated. Absent keys or non-string values return
// an empty string and false.
func readSignatureMemberString(members []rawSignatureMember, name string) (string, bool) {
	raw, ok := findSignatureMember(members, name)
	if !ok || len(raw) == 0 || raw.Kind() != '"' {
		return "", false
	}
	var s string
	if err := jsonv2.Unmarshal(raw, &s, jsontext.AllowInvalidUTF8(true)); err != nil {
		return "", false
	}
	return s, true
}

// setSignatureMember replaces the first member named name in place while
// dropping later duplicates, or appends it at the end of members when absent.
// Unchanged sibling values keep their existing raw slices.
func setSignatureMember(members []rawSignatureMember, name string, val jsontext.Value) []rawSignatureMember {
	out := make([]rawSignatureMember, 0, len(members)+1)
	replaced := false
	for _, m := range members {
		if m.name == name {
			if !replaced {
				out = append(out, rawSignatureMember{name: name, value: val})
				replaced = true
			}
			continue
		}
		out = append(out, m)
	}
	if !replaced {
		out = append(out, rawSignatureMember{name: name, value: val})
	}
	return out
}

// deleteSignatureMember removes all members matching name while preserving the
// relative order of remaining members.
func deleteSignatureMember(members []rawSignatureMember, name string) []rawSignatureMember {
	out := make([]rawSignatureMember, 0, len(members))
	for _, m := range members {
		if m.name != name {
			out = append(out, m)
		}
	}
	return out
}
