package anthropic

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// message_cache.go inspects, removes, and injects Anthropic prompt-cache
// breakpoints across top-level, tool, system, and message sections.
// Prompt prefixes are cached in Anthropic's fixed tools -> system -> messages
// order subject to MaxCacheControlBlocks total breakpoints, including any
// root-level automatic cache_control marker. Callers can inspect whether a
// payload already carries markers, clear existing message or block markers,
// attach a root-level automatic marker, or inject explicit block breakpoints
// within the remaining breakpoint budget while skipping thinking and blank
// text blocks.
//
// Newly inserted markers omit the ttl field so Anthropic, Vertex, Bedrock, and
// compatible relays apply their universal five-minute default without rejecting
// unsupported explicit duration fields. Under follow-request TTL policies,
// earlier sections avoid inserting five-minute markers ahead of existing
// one-hour markers in later sections so Anthropic's TTL ordering rule holds.
// Final total-limit trimming and optional 1h/5m TTL normalization run in
// EnforceCacheControlLimit, InjectAnthropicCacheControlTTL1h, and
// StripEphemeralCacheControlTTL.

// ephemeralCacheControlJSON encodes a default ephemeral prompt-cache marker
// without an explicit ttl field for broad cross-provider compatibility.
const ephemeralCacheControlJSON = `{"type":"ephemeral"}`

// HasAnyCacheControl reports whether body contains a cache_control member at
// top level or on any system, tool, or message content block. Empty payloads
// and payloads without cache_control tokens return false without full parsing.
func HasAnyCacheControl(body []byte) bool {
	if !mayContainCacheControlToken(body) {
		return false
	}
	root := parseAnthropicBodyView(body)
	if root.Get("cache_control").Exists() {
		return true
	}
	invalidThinking, messagePaths, toolPaths, systemPaths := CollectCacheControlPaths(body)
	return len(invalidThinking) > 0 || len(messagePaths) > 0 || len(toolPaths) > 0 || len(systemPaths) > 0
}

// StripMessageCacheControl deletes cache_control markers inside messages array
// content blocks and returns the updated payload. System, tool, and top-level
// markers remain intact, and non-array messages or content pass through
// unchanged.
func StripMessageCacheControl(body []byte) []byte {
	if !mayContainCacheControlToken(body) {
		return body
	}
	messages := parseAnthropicBodyView(body).Get("messages")
	if !messages.IsArray() {
		return body
	}
	// Delete only markers inside array message content before rebuilding message
	// anchors, keeping system and tool markers available for their separate
	// preparation steps.
	msgIdx := -1
	messages.ForEach(func(_, msg gjson.Result) bool {
		msgIdx++
		content := msg.Get("content")
		if !content.IsArray() {
			return true
		}
		blockIdx := -1
		content.ForEach(func(_, block gjson.Result) bool {
			blockIdx++
			if !block.Get("cache_control").Exists() {
				return true
			}
			path := fmt.Sprintf("messages.%d.content.%d.cache_control", msgIdx, blockIdx)
			// A failed path deletion keeps that marker in the working body; later
			// content blocks still undergo the same message-cache cleanup pass.
			if next, err := sjson.DeleteBytes(body, path); err == nil {
				body = next
			}
			return true
		})
		return true
	})
	return body
}

// StripAllBlockCacheControl deletes block-level cache_control markers from
// system, tools, and messages arrays while leaving any top-level cache_control
// untouched. Empty payloads or bodies lacking cache_control tokens return
// unchanged.
func StripAllBlockCacheControl(body []byte) []byte {
	if !mayContainCacheControlToken(body) {
		return body
	}
	invalidThinking, messagePaths, toolPaths, systemPaths := CollectCacheControlPaths(body)
	for _, item := range invalidThinking {
		if next, ok := DeleteJSONPathBytes(body, item.Path); ok {
			body = next
		}
	}
	for _, path := range messagePaths {
		if next, ok := DeleteJSONPathBytes(body, path); ok {
			body = next
		}
	}
	for _, path := range toolPaths {
		if next, ok := DeleteJSONPathBytes(body, path); ok {
			body = next
		}
	}
	for _, path := range systemPaths {
		if next, ok := DeleteJSONPathBytes(body, path); ok {
			body = next
		}
	}
	return body
}

// StripTopLevelCacheControl deletes a root-level cache_control member from
// body while leaving system, tool, and message block markers intact. Empty
// payloads and bodies without a top-level cache_control field return unchanged.
func StripTopLevelCacheControl(body []byte) []byte {
	if !mayContainCacheControlToken(body) {
		return body
	}
	if !parseAnthropicBodyView(body).Get("cache_control").Exists() {
		return body
	}
	if next, ok := DeleteJSONPathBytes(body, "cache_control"); ok {
		return next
	}
	return body
}

// SetTopLevelCacheControl attaches a root-level ephemeral cache_control marker
// when body is non-empty and does not already declare top-level cache_control.
// Existing root markers and empty payloads return unchanged.
func SetTopLevelCacheControl(body []byte) []byte {
	if len(body) == 0 {
		return body
	}
	if parseAnthropicBodyView(body).Get("cache_control").Exists() {
		return body
	}
	if next, ok := SetJSONRawBytes(body, "cache_control", []byte(ephemeralCacheControlJSON)); ok {
		return next
	}
	return body
}

// ApplyExplicitCacheBreakpoints injects explicit block-level ephemeral
// breakpoints into messages, system, and tools within Anthropic's
// MaxCacheControlBlocks budget without overwriting existing explicit markers.
// When replaceMessages is true, existing top-level and message markers are
// stripped before message anchors are rebuilt so growing conversation histories
// do not retain stale anchors or mixed automatic root markers.
//
// When uniformTTL is false, sections earlier than an existing 1h marker
// (including a retained top-level 1h marker) are skipped because Anthropic
// rejects shorter TTL markers placed ahead of longer TTL markers in
// tools -> system -> messages -> top-level order. Tail message placement scans
// backward to the last cacheable message; newly inserted markers omit ttl so
// callers apply EnforceCacheControlLimit and any TTL override afterward.
func ApplyExplicitCacheBreakpoints(body []byte, replaceMessages, uniformTTL bool) []byte {
	if len(body) == 0 {
		return body
	}

	body = StripDeferredToolCacheControl(body)
	if replaceMessages {
		body = StripTopLevelCacheControl(body)
		body = StripMessageCacheControl(body)
	}

	root := parseAnthropicBodyView(body)
	topLevel := root.Get("cache_control")
	hasTopLevel := topLevel.Exists()
	_, messagePaths, toolPaths, systemPaths := CollectCacheControlPaths(body)

	used := len(messagePaths) + len(toolPaths) + len(systemPaths)
	if hasTopLevel {
		used++
	}
	budget := MaxCacheControlBlocks - used
	if budget <= 0 {
		return body
	}

	topLevelHas1h := hasTopLevel && topLevel.Get("ttl").String() == CacheTTLTarget1h
	systemHas1h := has1hCacheControlInPaths(root, systemPaths)
	messagesHas1h := has1hCacheControlInPaths(root, messagePaths)

	// Select the final cacheable message anchor first when no message marker
	// exists so the active conversation tail stays cached even when system and
	// tool markers consume part of the four-breakpoint quota or the last turn
	// contains only thinking or blank blocks.
	messages := root.Get("messages")
	var messageItems []gjson.Result
	if messages.IsArray() {
		messageItems = messages.Array()
	}
	lastAnchoredIdx := -1
	if len(messagePaths) == 0 && len(messageItems) > 0 && budget > 0 && (uniformTTL || !topLevelHas1h) {
		for idx, msg := range slices.Backward(messageItems) {
			if next, injected := injectCacheControlOnMessage(body, idx, &msg); injected {
				body = next
				budget--
				lastAnchoredIdx = idx
				break
			}
		}
	}

	// Mark the system prompt when unmarked and permitted by TTL ordering.
	if len(systemPaths) == 0 && budget > 0 && (uniformTTL || (!messagesHas1h && !topLevelHas1h)) {
		if next, injected := injectCacheControlOnSystem(body); injected {
			body = next
			budget--
		}
	}

	// Mark the last non-deferred tool when unmarked and permitted by TTL ordering.
	if len(toolPaths) == 0 && budget > 0 && (uniformTTL || (!systemHas1h && !messagesHas1h && !topLevelHas1h)) {
		if next, injected := injectCacheControlOnLastEligibleTool(body); injected {
			body = next
			budget--
		}
	}

	// Enable a second earlier user anchor once history reaches four turns so tool
	// loops and final-turn edits keep the preceding prefix cached.
	if len(messagePaths) == 0 && len(messageItems) >= 4 && budget > 0 && (uniformTTL || !topLevelHas1h) {
		body = injectEarlierUserCacheAnchor(body, messageItems, lastAnchoredIdx)
	}

	return body
}

// has1hCacheControlInPaths reports whether any collected cache_control path on
// root carries an explicit 1h ttl value.
func has1hCacheControlInPaths(root gjson.Result, paths []string) bool {
	for _, path := range paths {
		if root.Get(path+".ttl").String() == CacheTTLTarget1h {
			return true
		}
	}
	return false
}

// injectEarlierUserCacheAnchor scans messages backward starting from the
// second-most-recent user turn and attaches an ephemeral cache_control marker
// to the first cacheable user message strictly preceding lastAnchoredIdx. When
// fewer than two user turns exist or no earlier turn is cacheable, body returns
// unchanged.
func injectEarlierUserCacheAnchor(body []byte, messages []gjson.Result, lastAnchoredIdx int) []byte {
	userCount := 0
	for idx, msg := range slices.Backward(messages) {
		if msg.Get("role").String() != "user" {
			continue
		}
		userCount++
		if userCount < 2 {
			continue
		}
		if lastAnchoredIdx >= 0 && idx >= lastAnchoredIdx {
			continue
		}
		if next, injected := injectCacheControlOnMessage(body, idx, &msg); injected {
			return next
		}
	}
	return body
}

// isCacheableContentBlock reports whether block is a JSON object eligible for
// an Anthropic cache_control marker. Thinking, redacted_thinking, and blank
// text blocks are excluded because Anthropic rejects cache markers on thinking
// blocks and empty text blocks.
func isCacheableContentBlock(block gjson.Result) bool {
	if !block.IsObject() {
		return false
	}
	blockType := block.Get("type").String()
	if blockType == "thinking" || blockType == "redacted_thinking" {
		return false
	}
	if blockType == "text" && strings.TrimSpace(block.Get("text").String()) == "" {
		return false
	}
	return true
}

// marshalCachedTextBlockArray encodes text into a single-element Anthropic text
// block array carrying an ephemeral cache_control marker without an explicit
// ttl field.
func marshalCachedTextBlockArray(text string) ([]byte, error) {
	return json.Marshal([]AnthropicSystemTextBlockPayload{{
		Type: "text",
		Text: text,
		CacheControl: &AnthropicCacheControlPayload{
			Type: "ephemeral",
		},
	}})
}

// injectCacheControlOnMessage attaches an ephemeral cache_control marker to the
// last cacheable content block of messages[idx] and reports whether body
// changed. Blank string content, non-cacheable-only arrays, and already-marked
// target blocks return the input slice and false.
func injectCacheControlOnMessage(body []byte, idx int, msg *gjson.Result) ([]byte, bool) {
	content := msg.Get("content")
	if content.Type == gjson.String {
		text := content.String()
		if strings.TrimSpace(text) == "" {
			return body, false
		}
		blockRaw, err := marshalCachedTextBlockArray(text)
		if err != nil {
			return body, false
		}
		// String content must be promoted to a text-block array to hold a block
		// cache_control object; json.Marshal guarantees valid JSON escaping.
		if next, setErr := sjson.SetRawBytes(body, fmt.Sprintf("messages.%d.content", idx), blockRaw); setErr == nil {
			return next, true
		}
		return body, false
	}

	if !content.IsArray() {
		return body, false
	}
	blocks := content.Array()
	for blockIdx, block := range slices.Backward(blocks) {
		if !isCacheableContentBlock(block) {
			continue
		}
		if block.Get("cache_control").Exists() {
			return body, false
		}
		path := fmt.Sprintf("messages.%d.content.%d.cache_control", idx, blockIdx)
		if next, err := sjson.SetRawBytes(body, path, []byte(ephemeralCacheControlJSON)); err == nil {
			return next, true
		}
		return body, false
	}
	return body, false
}

// injectCacheControlOnSystem attaches an ephemeral cache_control marker to the
// last cacheable system block and reports whether body changed. Non-blank
// string system prompts are promoted to a one-element block array; absent,
// blank, or already-marked system blocks return body and false.
func injectCacheControlOnSystem(body []byte) ([]byte, bool) {
	sys := parseAnthropicBodyView(body).Get("system")
	if !sys.Exists() {
		return body, false
	}
	if sys.Type == gjson.String {
		text := sys.String()
		if strings.TrimSpace(text) == "" {
			return body, false
		}
		blockRaw, err := marshalCachedTextBlockArray(text)
		if err != nil {
			return body, false
		}
		if next, setErr := sjson.SetRawBytes(body, "system", blockRaw); setErr == nil {
			return next, true
		}
		return body, false
	}
	if !sys.IsArray() {
		return body, false
	}
	blocks := sys.Array()
	for idx, block := range slices.Backward(blocks) {
		if !isCacheableContentBlock(block) {
			continue
		}
		if block.Get("cache_control").Exists() {
			return body, false
		}
		path := fmt.Sprintf("system.%d.cache_control", idx)
		if next, err := sjson.SetRawBytes(body, path, []byte(ephemeralCacheControlJSON)); err == nil {
			return next, true
		}
		return body, false
	}
	return body, false
}

// injectCacheControlOnLastEligibleTool attaches an ephemeral cache_control
// marker to the last non-deferred tool definition and reports whether body
// changed. Missing tool arrays, wholly deferred arrays, or an already-marked
// final eligible tool return body and false.
func injectCacheControlOnLastEligibleTool(body []byte) ([]byte, bool) {
	tools := parseAnthropicBodyView(body).Get("tools")
	if !tools.IsArray() {
		return body, false
	}
	arr := tools.Array()
	for idx, tool := range slices.Backward(arr) {
		if !tool.IsObject() || IsDeferredLoadingTool(tool) {
			continue
		}
		if tool.Get("cache_control").Exists() {
			return body, false
		}
		path := fmt.Sprintf("tools.%d.cache_control", idx)
		if next, err := sjson.SetRawBytes(body, path, []byte(ephemeralCacheControlJSON)); err == nil {
			return next, true
		}
		return body, false
	}
	return body, false
}
