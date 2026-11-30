package requeststate

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// codex_bootstrap.go recognizes Codex bootstrap and standalone tool-output
// items lacking a call identifier and rewrites them into standard user
// messages. Codex can inject delegation, automation, ambient context, or
// post-compaction standalone function_call_output items without a call_id,
// which strict Responses HTTP validators and upstreams reject.
//
// Conservative byte and zero-copy input screening skips full uniqueness and map
// decoding when no missing-ID candidate can exist. When a candidate is present,
// the normalizer rejects duplicate JSON members before decoding an object so
// conflicting discriminators or identities cannot silently collapse during a
// rewrite. Recognized automation and delegation shapes convert for any caller,
// while official Codex clients also normalize any remaining missing-call-ID
// function_call_output items by converting non-empty output into user content
// or dropping empty orphans when other input items remain. Declined requests
// return the supplied bytes unchanged.

// These bounds cap diagnostic label collection on standalone output rewrites so
// request logs stay compact and free of payload text.
const (
	maxCodexBootstrapLogLabels   = 8
	maxCodexBootstrapLogLabelLen = 64
)

var (
	// These byte markers screen raw JSON before structural candidate inspection;
	// a Unicode escape marker keeps escaped ASCII spellings eligible for probing.
	codexBootstrapUnicodeEscapeNeedle = []byte(`\u`)
	codexBootstrapOutputTypeNeedle    = []byte("function_call_output")
	codexBootstrapAppNamespaceNeedle  = []byte("codex_app")
	codexBootstrapTUINamespaceNeedle  = []byte("codex_tui")
)

// CodexBootstrapNormalizationResult records which normalization paths modified
// a Responses payload along with bounded, content-free labels for logging.
type CodexBootstrapNormalizationResult struct {
	// AutomationChanged, DelegationChanged, and StandaloneChanged report which
	// normalization passes modified input items. Any true flag indicates callers
	// should adopt the returned payload slice instead of the input bytes.
	AutomationChanged bool // recognized automation prompt or heartbeat rewritten
	DelegationChanged bool // recognized delegation envelope rewritten
	StandaloneChanged bool // official Codex standalone output rewritten or dropped
	RewrittenCount    int  // total outputs converted into user messages
	DroppedCount      int  // empty orphan outputs removed from input
	// ItemLabels holds deduplicated, truncated namespace:name identifiers from
	// normalized standalone outputs without copying payload text.
	ItemLabels []string // bounded sanitized labels for diagnostics
}

// Changed reports whether any bootstrap or standalone normalization pass
// modified the request payload.
func (r CodexBootstrapNormalizationResult) Changed() bool {
	return r.AutomationChanged || r.DelegationChanged || r.StandaloneChanged
}

// NormalizeCodexBootstraps evaluates automation and delegation bootstrap
// repairs in sequence while validating member uniqueness and decoding the
// request object at most once. It returns the resulting bytes alongside
// separate change flags for automation and delegation; declined requests return
// the supplied slice and false flags.
func NormalizeCodexBootstraps(body []byte) ([]byte, bool, bool) {
	normalized, result := NormalizeCodexBootstrapsForClient(body, false)
	return normalized, result.AutomationChanged, result.DelegationChanged
}

// NormalizeCodexBootstrapsForClient evaluates recognized automation and
// delegation bootstraps and, when isCodexClient is true, normalizes remaining
// standalone function_call_output items lacking a usable call_id. Clean
// payloads return the original slice with zero allocations.
//
// Recognized automation and delegation envelopes run before the Codex-only
// fallback so existing classification flags remain accurate. On official Codex
// requests, any leftover missing-call-ID function_call_output with usable
// output is rewritten in place as a user message, while empty orphans are
// dropped only when at least one other input item remains. Duplicate JSON keys
// or malformed non-string call_id values decline rewriting and return body
// unchanged.
func NormalizeCodexBootstrapsForClient(body []byte, isCodexClient bool) ([]byte, CodexBootstrapNormalizationResult) {
	if !mayContainCodexBootstrapCandidate(body, true, true, isCodexClient) {
		return body, CodexBootstrapNormalizationResult{}
	}
	// A map rewrite would collapse duplicate members and choose one identity or
	// discriminator. Decline before decoding so the supplied ambiguity remains visible.
	if !HasUniqueJSONMembers(body) {
		return body, CodexBootstrapNormalizationResult{}
	}
	request, ok := decodeCodexBootstrapRequest(body)
	if !ok {
		return body, CodexBootstrapNormalizationResult{}
	}

	var result CodexBootstrapNormalizationResult
	if rewritten := applyCodexCallOutputBootstrap(request, IsCodexAutomationCandidate, false); rewritten > 0 {
		result.AutomationChanged = true
		result.RewrittenCount += rewritten
	}
	if rewritten := applyCodexCallOutputBootstrap(request, IsCodexDelegationCandidate, true); rewritten > 0 {
		result.DelegationChanged = true
		result.RewrittenCount += rewritten
	}
	if isCodexClient {
		standaloneRewritten, standaloneDropped, labels := applyCodexStandaloneFunctionCallOutputs(request)
		if standaloneRewritten > 0 || standaloneDropped > 0 {
			result.StandaloneChanged = true
			result.RewrittenCount += standaloneRewritten
			result.DroppedCount += standaloneDropped
			result.ItemLabels = labels
		}
	}
	if !result.Changed() {
		return body, CodexBootstrapNormalizationResult{}
	}
	normalized, err := wirejson.Marshal(request)
	if err != nil {
		// Reencoding failed after temporary object changes. Retain the original
		// request so callers cannot adopt a partial bootstrap conversion.
		return body, CodexBootstrapNormalizationResult{}
	}
	return normalized, result
}

// NormalizeCodexDelegationBootstrap reclassifies recognized missing-ID
// delegation output items as user input. It permits other identified historical
// calls or item references and string previous-response evidence; declined
// input retains the supplied slice and false.
func NormalizeCodexDelegationBootstrap(body []byte) ([]byte, bool) {
	if !mayContainCodexBootstrapCandidate(body, false, true, false) {
		return body, false
	}
	// A resumed delegation can accompany identified call history. Permit that
	// context while still rejecting a call ID on the injected candidate itself.
	return NormalizeCodexCallOutputBootstrap(body, IsCodexDelegationCandidate, true)
}

// NormalizeCodexAutomationBootstrap reclassifies recognized automation text or
// heartbeat items as user input. Nonblank previous-response evidence or other
// call/reference context declines bootstrap conversion, returning the supplied
// bytes and false.
func NormalizeCodexAutomationBootstrap(body []byte) ([]byte, bool) {
	if !mayContainCodexBootstrapCandidate(body, true, false, false) {
		return body, false
	}
	return NormalizeCodexCallOutputBootstrap(body, IsCodexAutomationCandidate, false)
}

// NormalizeCodexCallOutputBootstrap returns rewritten bytes when supported
// missing-ID bootstrap items are converted to user messages. Callers supply a
// stable, nonnil candidate predicate; it is evaluated during both validation
// and conversion and must leave decoded items unchanged.
//
// Unique-member validation precedes decoding so a conflicting field cannot
// disappear when the object is rebuilt. Candidate call_id values may be absent,
// null, or blank strings; ordinary identified history is admitted only when
// allowHistoricalContext is true. Rewritten items retain their output text and
// input order while losing their tool-output wrapper. The whole object is
// reencoded with json.Number values, and any rejection or lack of conversion
// returns the original slice with false.
func NormalizeCodexCallOutputBootstrap(body []byte, isCandidate func(map[string]any) bool, allowHistoricalContext bool) ([]byte, bool) {
	// A map rewrite would collapse duplicate members and choose one identity or
	// discriminator. Decline before decoding so the supplied ambiguity remains visible.
	if !HasUniqueJSONMembers(body) {
		return body, false
	}
	request, ok := decodeCodexBootstrapRequest(body)
	if !ok {
		return body, false
	}
	if applyCodexCallOutputBootstrap(request, isCandidate, allowHistoricalContext) == 0 {
		return body, false
	}
	normalized, err := wirejson.Marshal(request)
	if err != nil {
		// Reencoding failed after temporary object changes. Retain the original
		// request so callers cannot adopt a partial bootstrap conversion.
		return body, false
	}
	return normalized, true
}

// mayContainCodexBootstrapCandidate conservatively screens body for any
// automation, delegation, or Codex standalone missing-call-ID item before full
// uniqueness and map decoding. False guarantees that no selected normalizer can
// rewrite body; escaped object keys or escaped discriminator fields
// conservatively return true so full decoding decides, while Unicode escapes
// inside ordinary payload text such as terminal ANSI codes stay zero-alloc.
func mayContainCodexBootstrapCandidate(body []byte, checkAutomation, checkDelegation, allowGenericStandalone bool) bool {
	if len(body) == 0 || (!checkAutomation && !checkDelegation && !allowGenericStandalone) {
		return false
	}
	hasUnicodeEscape := bytes.Contains(body, codexBootstrapUnicodeEscapeNeedle)
	if !hasUnicodeEscape {
		if !bytes.Contains(body, codexBootstrapOutputTypeNeedle) {
			return false
		}
		if !allowGenericStandalone {
			hasApp := bytes.Contains(body, codexBootstrapAppNamespaceNeedle)
			hasTUI := checkDelegation && bytes.Contains(body, codexBootstrapTUINamespaceNeedle)
			if !hasApp && !hasTUI {
				return false
			}
		}
	}

	root := wirejson.ParseView(body)
	if !root.IsObject() {
		return false
	}
	inputRaw, escapedRootKey, foundInput := findObjectMemberRaw(root.Raw, "input")
	if escapedRootKey {
		return true
	}
	if !foundInput {
		return false
	}
	return inputRawContainsCodexBootstrapCandidate(inputRaw, checkAutomation, checkDelegation, allowGenericStandalone)
}

// findObjectMemberRaw walks top-level keys of a JSON object string without
// heap allocations. It reports whether any top-level key contains a Unicode
// escape so callers can fall back to full decoding, and returns the raw value
// slice of the first exact match for targetKey.
func findObjectMemberRaw(raw, targetKey string) (string, bool, bool) {
	if len(raw) < 2 || raw[0] != '{' {
		return "", false, false
	}
	i := 1
	var matchedVal string
	found := false
	for i < len(raw) {
		for i < len(raw) && isJSONWhitespaceOrComma(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] == '}' {
			break
		}
		if raw[i] != '"' {
			return "", true, false
		}
		keyEnd := scanJSONStringEnd(raw, i)
		if keyEnd <= i {
			return "", true, false
		}
		keyRaw := raw[i+1 : keyEnd-1]
		if strings.Contains(keyRaw, `\u`) {
			return "", true, false
		}
		i = keyEnd
		for i < len(raw) && isJSONWhitespace(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] != ':' {
			return "", true, false
		}
		i++
		for i < len(raw) && isJSONWhitespace(raw[i]) {
			i++
		}
		valEnd := scanJSONValueEnd(raw, i)
		if valEnd <= i {
			return "", true, false
		}
		if !found && keyRaw == targetKey {
			matchedVal = raw[i:valEnd]
			found = true
		}
		i = valEnd
	}
	return matchedVal, false, found
}

// objectHasEscapedTopLevelKey reports whether a JSON object string has any
// top-level key containing a Unicode escape or malformed syntax.
func objectHasEscapedTopLevelKey(raw string) bool {
	if len(raw) < 2 || raw[0] != '{' {
		return false
	}
	i := 1
	for i < len(raw) {
		for i < len(raw) && isJSONWhitespaceOrComma(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] == '}' {
			break
		}
		if raw[i] != '"' {
			return true
		}
		keyEnd := scanJSONStringEnd(raw, i)
		if keyEnd <= i {
			return true
		}
		if strings.Contains(raw[i+1:keyEnd-1], `\u`) {
			return true
		}
		i = keyEnd
		for i < len(raw) && isJSONWhitespace(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] != ':' {
			return true
		}
		i++
		for i < len(raw) && isJSONWhitespace(raw[i]) {
			i++
		}
		valEnd := scanJSONValueEnd(raw, i)
		if valEnd <= i {
			return true
		}
		i = valEnd
	}
	return false
}

// isJSONWhitespace reports whether b is one of the four JSON whitespace bytes.
func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

// isJSONWhitespaceOrComma reports whether b separates elements or members in
// JSON arrays and objects.
func isJSONWhitespaceOrComma(b byte) bool {
	return b == ',' || isJSONWhitespace(b)
}

// inputRawContainsCodexBootstrapCandidate scans a raw JSON array slice for a
// matching missing-call-ID function_call_output using borrowed gjson lookups
// without per-item closure allocations. Escaped keys or escaped discriminator
// values conservatively return true while escapes inside ordinary output text
// do not trigger heap allocations.
func inputRawContainsCodexBootstrapCandidate(raw string, checkAutomation, checkDelegation, allowGenericStandalone bool) bool {
	if len(raw) < 2 || raw[0] != '[' {
		return false
	}
	// Walk top-level JSON array elements directly over borrowed bytes so clean
	// Codex histories with populated call_id values incur zero heap allocations.
	i := 1
	for i < len(raw) {
		for i < len(raw) && isJSONWhitespaceOrComma(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] == ']' {
			break
		}
		elemEnd := scanJSONValueEnd(raw, i)
		if elemEnd <= i {
			return true
		}
		elem := raw[i:elemEnd]
		i = elemEnd
		if len(elem) < 2 || elem[0] != '{' {
			continue
		}
		elemHasEscape := strings.Contains(elem, `\u`)
		if !elemHasEscape && !strings.Contains(elem, "function_call_output") {
			continue
		}
		if elemHasEscape && objectHasEscapedTopLevelKey(elem) {
			return true
		}
		item := gjson.Parse(elem)
		if itemMatchesCodexCandidate(item, checkAutomation, checkDelegation, allowGenericStandalone) {
			return true
		}
	}
	return false
}

// itemMatchesCodexCandidate reports whether a single input object is a
// missing-call-ID function_call_output eligible for rewriting, conservatively
// returning true when a discriminator or identity value contains a Unicode
// escape.
func itemMatchesCodexCandidate(item gjson.Result, checkAutomation, checkDelegation, allowGenericStandalone bool) bool {
	typeRes := item.Get("type")
	if strings.Contains(typeRes.Raw, `\u`) {
		return true
	}
	if typeRes.Type != gjson.String || typeRes.Str != "function_call_output" {
		return false
	}
	callID := item.Get("call_id")
	if strings.Contains(callID.Raw, `\u`) {
		return true
	}
	if callID.Exists() && callID.Type != gjson.Null && (callID.Type != gjson.String || strings.TrimSpace(callID.Str) != "") {
		return false
	}
	if allowGenericStandalone {
		return true
	}
	if item.Get("output").Type != gjson.String {
		return false
	}
	namespace := item.Get("namespace")
	name := item.Get("name")
	if strings.Contains(namespace.Raw, `\u`) || strings.Contains(name.Raw, `\u`) {
		return true
	}
	if namespace.Type != gjson.String || name.Type != gjson.String {
		return false
	}
	if checkAutomation && namespace.Str == "codex_app" && name.Str == "automation_update" {
		return true
	}
	return checkDelegation && IsCodexDelegationTool(namespace.Str, name.Str)
}

// scanJSONValueEnd returns the exclusive end offset of one JSON value starting
// at start in raw, or start when the value is truncated or malformed.
func scanJSONValueEnd(raw string, start int) int {
	if start >= len(raw) {
		return start
	}
	switch raw[start] {
	case '"':
		return scanJSONStringEnd(raw, start)
	case '{', '[':
		depth := 0
		for i := start; i < len(raw); i++ {
			switch raw[i] {
			case '"':
				end := scanJSONStringEnd(raw, i)
				if end <= i {
					return start
				}
				i = end - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return start
	default:
		i := start
		for i < len(raw) {
			switch raw[i] {
			case ',', ']', '}', ' ', '\t', '\r', '\n':
				return i
			}
			i++
		}
		return i
	}
}

// scanJSONStringEnd returns the exclusive end offset of a quoted JSON string
// starting at start, or start when the string is unterminated.
func scanJSONStringEnd(raw string, start int) int {
	escaped := false
	for i := start + 1; i < len(raw); i++ {
		if escaped {
			escaped = false
			continue
		}
		if raw[i] == '\\' {
			escaped = true
			continue
		}
		if raw[i] == '"' {
			return i + 1
		}
	}
	return start
}

// decodeCodexBootstrapRequest decodes body into a number-preserving top-level
// object map. Non-object roots or syntax failures return false so callers
// retain their original bytes.
func decodeCodexBootstrapRequest(body []byte) (map[string]any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var request map[string]any
	// This optional repair needs an object before it can classify input items.
	// Keep the complete supplied representation when object decoding cannot prepare one.
	if err := decoder.Decode(&request); err != nil || request == nil {
		return nil, false
	}
	return request, true
}

// applyCodexCallOutputBootstrap validates context and rewrites qualifying
// missing-ID bootstrap items inside a decoded request object, returning the
// count of rewritten items. All validation completes before input mutation, so
// a zero result leaves request unchanged.
func applyCodexCallOutputBootstrap(request map[string]any, isCandidate func(map[string]any) bool, allowHistoricalContext bool) int {
	if previousResponseID, exists := request["previous_response_id"]; exists {
		value, ok := previousResponseID.(string)
		if !ok || (!allowHistoricalContext && strings.TrimSpace(value) != "") {
			return 0
		}
	}
	input, ok := request["input"].([]any)
	if !ok {
		return 0
	}

	// Validate surrounding call identities before adopting any conversion.
	// Delegation can retain identified history, while automation stays in its
	// bootstrap-only context and declines other call or reference shapes.
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typ := StringField(item, "type")
		if isCandidate(item) {
			if !isMissingOrBlankCallID(item) {
				return 0
			}
			continue
		}
		if typ == "item_reference" {
			if allowHistoricalContext && strings.TrimSpace(StringField(item, "id")) != "" {
				continue
			}
			return 0
		}
		if strings.HasSuffix(typ, "_call") || IsResponsesCallOutputType(typ) {
			if allowHistoricalContext && strings.TrimSpace(StringField(item, "call_id")) != "" {
				continue
			}
			return 0
		}
	}

	rewritten := 0
	for i, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || !isCandidate(item) {
			continue
		}
		output, ok := item["output"].(string)
		if !ok {
			continue
		}
		// The candidate lacks a call ID, so its tool-output wrapper cannot name a
		// prior invocation. Give its text a user-message wrapper at the same position.
		input[i] = buildCodexUserMessageItem([]any{map[string]any{
			"type": "input_text",
			"text": output,
		}})
		rewritten++
	}
	return rewritten
}

// applyCodexStandaloneFunctionCallOutputs rewrites or drops missing-call-ID
// function_call_output items for official Codex requests. It preserves valid
// sibling tool calls, compaction records, and message ordering while refusing
// to produce an empty input array.
//
// Items with non-empty string, content-part array, or JSON object output are
// converted in place into user messages so ambient context, goals, or
// post-compaction outputs survive forwarding. Items with absent or empty output
// are dropped only when at least one other item remains in input; otherwise the
// request is left untouched for downstream HTTP 400 validation.
func applyCodexStandaloneFunctionCallOutputs(request map[string]any) (int, int, []string) {
	if previousResponseID, exists := request["previous_response_id"]; exists && previousResponseID != nil {
		if _, ok := previousResponseID.(string); !ok {
			return 0, 0, nil
		}
	}
	input, ok := request["input"].([]any)
	if !ok || len(input) == 0 {
		return 0, 0, nil
	}

	type standaloneAction struct {
		rewrite bool
		drop    bool
		content []any
	}
	actions := make([]standaloneAction, len(input))
	rewritten := 0
	dropped := 0
	var labels []string
	var seenLabels map[string]struct{}

	for i, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || StringField(item, "type") != "function_call_output" {
			continue
		}
		if !isMissingOrBlankCallID(item) {
			continue
		}
		if content, hasContent := extractCodexOutputUserContent(item["output"]); hasContent {
			actions[i] = standaloneAction{rewrite: true, content: content}
			rewritten++
		} else {
			actions[i] = standaloneAction{drop: true}
			dropped++
		}
		label := FormatCodexOutputItemLabel(StringField(item, "namespace"), StringField(item, "name"))
		if label != "" && len(labels) < maxCodexBootstrapLogLabels {
			if seenLabels == nil {
				seenLabels = make(map[string]struct{}, maxCodexBootstrapLogLabels)
			}
			if _, exists := seenLabels[label]; !exists {
				seenLabels[label] = struct{}{}
				labels = append(labels, label)
			}
		}
	}
	if rewritten == 0 && dropped == 0 {
		return 0, 0, nil
	}
	// Never collapse input to an empty array by dropping the sole orphan item;
	// keep the original payload so normal validation rejects it with HTTP 400.
	if dropped == len(input) {
		return 0, 0, nil
	}

	if dropped == 0 {
		for i, act := range actions {
			if act.rewrite {
				input[i] = buildCodexUserMessageItem(act.content)
			}
		}
		return rewritten, 0, labels
	}

	filtered := make([]any, 0, len(input)-dropped)
	for i, raw := range input {
		act := actions[i]
		if act.drop {
			continue
		}
		if act.rewrite {
			filtered = append(filtered, buildCodexUserMessageItem(act.content))
			continue
		}
		filtered = append(filtered, raw)
	}
	request["input"] = filtered
	return rewritten, dropped, labels
}

// isMissingOrBlankCallID reports whether item omits call_id or supplies a null
// or whitespace-only string value. Non-string non-nil values return false so
// malformed numeric or object IDs are left for strict validation.
func isMissingOrBlankCallID(item map[string]any) bool {
	callIDValue, exists := item["call_id"]
	if !exists || callIDValue == nil {
		return true
	}
	callID, isString := callIDValue.(string)
	return isString && strings.TrimSpace(callID) == ""
}

// buildCodexUserMessageItem wraps normalized content parts in a standard
// Responses user message object.
func buildCodexUserMessageItem(content []any) map[string]any {
	return map[string]any{
		"type":    "message",
		"role":    "user",
		"content": content,
	}
}

// extractCodexOutputUserContent converts a standalone function_call_output
// payload into Responses user-message content parts. Strings, supported
// content-part arrays, non-empty JSON data arrays, and non-empty JSON objects
// are accepted; blank strings, nil, empty containers, and structured part
// arrays with only blank text return false.
func extractCodexOutputUserContent(raw any) ([]any, bool) {
	switch value := raw.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return nil, false
		}
		return []any{map[string]any{
			"type": "input_text",
			"text": value,
		}}, true
	case []any:
		if len(value) == 0 {
			return nil, false
		}
		parts := make([]any, 0, len(value))
		sawStructuredPart := false
		for _, elem := range value {
			part, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			switch strings.TrimSpace(StringField(part, "type")) {
			case "input_text":
				sawStructuredPart = true
				if text := StringField(part, "text"); strings.TrimSpace(text) != "" {
					parts = append(parts, part)
				}
			case "output_text", "text":
				sawStructuredPart = true
				if text := StringField(part, "text"); strings.TrimSpace(text) != "" {
					parts = append(parts, map[string]any{
						"type": "input_text",
						"text": text,
					})
				}
			case "input_image", "input_file":
				sawStructuredPart = true
				parts = append(parts, part)
			}
		}
		if len(parts) > 0 {
			return parts, true
		}
		// Preserve non-empty raw JSON data arrays as text instead of dropping
		// them, while still treating structured part arrays with only blank text
		// as empty orphans.
		if sawStructuredPart {
			return nil, false
		}
		encoded, err := wirejson.Marshal(value)
		if err != nil || len(encoded) == 0 {
			return nil, false
		}
		return []any{map[string]any{
			"type": "input_text",
			"text": string(encoded),
		}}, true
	case map[string]any:
		if len(value) == 0 {
			return nil, false
		}
		encoded, err := wirejson.Marshal(value)
		if err != nil || len(encoded) == 0 {
			return nil, false
		}
		return []any{map[string]any{
			"type": "input_text",
			"text": string(encoded),
		}}, true
	default:
		return nil, false
	}
}

// FormatCodexOutputItemLabel builds a compact, UTF-8-safe namespace:name label
// for logging tool-output normalization and validation diagnostics without
// inspecting payload text.
func FormatCodexOutputItemLabel(namespace, name string) string {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	var label string
	switch {
	case namespace != "" && name != "":
		label = namespace + ":" + name
	case name != "":
		label = name
	case namespace != "":
		label = namespace
	default:
		label = "<unnamed>"
	}
	return truncateUTF8Bytes(label, maxCodexBootstrapLogLabelLen)
}

// truncateUTF8Bytes shortens s to at most maxBytes without splitting a
// multi-byte UTF-8 rune.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := 0
	for idx := range s {
		if idx > maxBytes {
			break
		}
		end = idx
	}
	if end == 0 && maxBytes > 0 {
		_, size := utf8.DecodeRuneInString(s)
		if size <= maxBytes {
			return s[:size]
		}
		return ""
	}
	return s[:end]
}

// HasUniqueJSONMembers reports whether body contains one complete JSON value
// with unique members in every object. Scalar and array roots are allowed by
// this format check, while object decoding is performed separately by its
// caller.
//
// Recursive token reading tracks each object's decoded member names, so
// escaped-equivalent names also collide before a map rewrite can choose one.
// After consuming the value, EOF is required to reject another value or a
// malformed suffix. The decoder uses its default numeric token conversion here,
// so a number it cannot read also declines validation. False leaves callers
// responsible for retaining or rejecting their original request.
func HasUniqueJSONMembers(body []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if !ConsumeUniqueJSONValue(decoder) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

// ConsumeUniqueJSONValue reads one JSON value from a nonnil decoder and reports
// complete structure with no duplicate object members. The decoder's numeric
// configuration controls token reading, and failure can leave it partially
// consumed.
//
// Each object owns a set of decoded keys and recursively validates its values
// before accepting the closing delimiter. Arrays recursively validate each
// entry; scalars succeed after their token is read. This helper does not check
// trailing EOF, so callers such as HasUniqueJSONMembers perform that additional
// check before treating the complete body as a safe candidate for object
// rewriting.
func ConsumeUniqueJSONValue(decoder *json.Decoder) bool {
	token, err := decoder.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}

	switch delim {
	case '{':
		members := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return false
			}
			key, ok := keyToken.(string)
			if !ok {
				return false
			}
			if _, duplicate := members[key]; duplicate {
				return false
			}
			members[key] = struct{}{}
			if !ConsumeUniqueJSONValue(decoder) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim('}')
	case '[':
		for decoder.More() {
			if !ConsumeUniqueJSONValue(decoder) {
				return false
			}
		}
		end, err := decoder.Token()
		return err == nil && end == json.Delim(']')
	default:
		return false
	}
}

// IsResponsesCallOutputType recognizes the _call_output suffix and the
// tool_search_output spelling. It classifies item shape for bootstrap
// validation, while the caller separately checks call identifiers and
// historical-context eligibility.
func IsResponsesCallOutputType(typ string) bool {
	return strings.HasSuffix(typ, "_call_output") || typ == "tool_search_output"
}

// IsCodexDelegationCandidate recognizes exact function_call_output tool
// metadata with a valid delegation XML envelope. Call-ID and
// surrounding-history checks belong to the normalizer, so a true result alone
// does not authorize conversion.
func IsCodexDelegationCandidate(item map[string]any) bool {
	if StringField(item, "type") != "function_call_output" ||
		!IsCodexDelegationTool(StringField(item, "namespace"), StringField(item, "name")) {
		return false
	}
	output, ok := item["output"].(string)
	return ok && ValidCodexDelegationEnvelope(output)
}

// IsCodexAutomationCandidate recognizes exact codex_app automation_update
// output carrying supported bootstrap text or heartbeat XML. Call-ID and
// surrounding-context checks remain with the normalizer before this formatted
// output becomes user input.
func IsCodexAutomationCandidate(item map[string]any) bool {
	if StringField(item, "type") != "function_call_output" ||
		StringField(item, "namespace") != "codex_app" ||
		StringField(item, "name") != "automation_update" {
		return false
	}
	output, ok := item["output"].(string)
	return ok && (ValidCodexAutomationBootstrap(output) || ValidCodexAutomationHeartbeat(output))
}

// StringField returns a string member or empty for missing and nonstring
// values. The candidate predicates use this exact spelling, so the helper
// leaves whitespace and case normalization to their individual rules.
func StringField(item map[string]any, key string) string {
	value, _ := item[key].(string)
	return value
}

// IsCodexDelegationTool recognizes create_thread or send_message_to_thread
// under codex_app or codex_tui. Names and namespaces use exact spelling, while
// output envelope validation determines whether a recognized tool item contains
// delegation bootstrap text.
func IsCodexDelegationTool(namespace, name string) bool {
	return (namespace == "codex_app" || namespace == "codex_tui") &&
		(name == "create_thread" || name == "send_message_to_thread")
}

// ValidCodexAutomationBootstrap recognizes the fixed automation header block
// followed by a nonblank prompt. CRLF is normalized for parsing, isolated
// carriage returns are rejected, and the memory path must contain the same
// validated automation ID.
//
// The last-run field accepts never or an RFC3339Nano timestamp paired with its
// matching epoch milliseconds. A blank line separates that metadata from the
// prompt, and header values require unpadded nonempty text. Format recognition
// reads supplied text alone; the memory-path spelling is checked without
// accessing that path or establishing who created the bootstrap.
func ValidCodexAutomationBootstrap(value string) bool {
	normalized := strings.ReplaceAll(value, "\r\n", "\n")
	if strings.ContainsRune(normalized, '\r') {
		return false
	}
	lines := strings.Split(normalized, "\n")
	// Headers need a blank separator and at least one following prompt line.
	if len(lines) < 6 {
		return false
	}
	if _, ok := CodexAutomationHeaderValue(lines[0], "Automation: "); !ok {
		return false
	}
	automationID, ok := CodexAutomationHeaderValue(lines[1], "Automation ID: ")
	if !ok || !ValidCodexAutomationID(automationID) {
		return false
	}
	expectedMemory := "Automation memory: $CODEX_HOME/automations/" + automationID + "/memory.md"
	if lines[2] != expectedMemory {
		return false
	}
	lastRun, ok := CodexAutomationHeaderValue(lines[3], "Last run: ")
	if !ok || !ValidCodexAutomationLastRun(lastRun) || lines[4] != "" {
		return false
	}
	return strings.TrimSpace(strings.Join(lines[5:], "\n")) != ""
}

// CodexAutomationHeaderValue reads an exact prefix followed by nonempty
// unpadded text. A wrong prefix or surrounding whitespace reports false,
// allowing the bootstrap parser to reject ambiguous header framing before
// inspecting prompt content.
func CodexAutomationHeaderValue(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	value := strings.TrimPrefix(line, prefix)
	return value, value != "" && strings.TrimSpace(value) == value
}

// ValidCodexAutomationID recognizes a nonempty ASCII automation identifier of
// at most 128 bytes. Letters, digits, hyphen, underscore and dot are accepted,
// while dot/dot-dot alone and other bytes fail the relative memory-path
// identity check.
func ValidCodexAutomationID(value string) bool {
	// Bound the identifier used inside the relative automation memory path.
	if value == "" || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return true
}

// ValidCodexAutomationLastRun checks whether the header names one last-run
// instant. The literal never is accepted; other input needs an RFC3339Nano
// timestamp followed by a space and parenthesized signed decimal milliseconds.
//
// The timestamp is reduced with UnixMilli before comparison, so submillisecond
// digits can differ while representing the same accepted millisecond. A
// malformed timestamp, integer, or suffix returns false. This agreement checks
// the two representations supplied in the header; it does not establish that
// the run occurred or how recent it was.
func ValidCodexAutomationLastRun(value string) bool {
	if value == "never" {
		return true
	}
	separator := strings.LastIndex(value, " (")
	if separator <= 0 || !strings.HasSuffix(value, ")") {
		return false
	}
	// The timestamp and parenthesized integer describe the same last-run moment.
	// Compare milliseconds so fractional timestamp precision follows the bootstrap header format.
	runAt, err := time.Parse(time.RFC3339Nano, value[:separator])
	if err != nil {
		return false
	}
	epochMillis, err := strconv.ParseInt(value[separator+2:len(value)-1], 10, 64)
	return err == nil && runAt.UnixMilli() == epochMillis
}

// ValidCodexAutomationHeartbeat recognizes one unadorned heartbeat root
// containing one automation_id with a valid unpadded identifier. Whitespace
// outside the identifier is tolerated, while extra/nested elements, attributes,
// namespaces and comments or directives fail.
//
// The parser tracks root presence, child presence and depth until EOF so a
// fragment or additional structure cannot be treated as a complete heartbeat.
// Identifier character data is joined across decoder tokens and checked after
// the tree closes. This exact shape supports bootstrap classification without
// promoting arbitrary XML tool output to user input or proving its origin.
func ValidCodexAutomationHeartbeat(value string) bool {
	decoder := xml.NewDecoder(strings.NewReader(value))
	var rootSeen, automationIDSeen bool
	var automationID bytes.Buffer
	depth := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			id := automationID.String()
			return rootSeen && automationIDSeen && depth == 0 &&
				strings.TrimSpace(id) == id && ValidCodexAutomationID(id)
		}
		if err != nil {
			return false
		}
		switch current := token.(type) {
		case xml.StartElement:
			depth++
			if current.Name.Space != "" || len(current.Attr) != 0 || depth > 2 {
				return false
			}
			if depth == 1 {
				if rootSeen || current.Name.Local != "heartbeat" {
					return false
				}
				rootSeen = true
			} else if automationIDSeen || current.Name.Local != "automation_id" {
				return false
			}
			automationIDSeen = depth == 2
		case xml.EndElement:
			if current.Name.Space != "" {
				return false
			}
			depth--
			if depth < 0 {
				return false
			}
		case xml.CharData:
			if depth == 2 {
				_, _ = automationID.Write(current)
			} else if len(bytes.TrimSpace(current)) != 0 {
				return false
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			return false
		}
	}
}

// ValidCodexDelegationEnvelope recognizes one codex_delegation root containing
// exactly one nonblank source_thread_id and one nonblank input. Either child
// order is accepted, while attributes, namespaces, nested elements, comments,
// directives and extra outside text fail.
//
// The parser accumulates character data until each child closes, then records
// that child once. Duplicate children or an incomplete root fail before EOF can
// establish a complete envelope. This preserves a narrow delegation-text shape
// for candidate classification; it validates supplied structure and does not
// verify thread existence, authorization, or the authenticity of its source.
func ValidCodexDelegationEnvelope(value string) bool {
	decoder := xml.NewDecoder(strings.NewReader(value))
	var rootSeen, sourceSeen, inputSeen bool
	var childName string
	var childText bytes.Buffer
	depth := 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return rootSeen && depth == 0 && sourceSeen && inputSeen
		}
		if err != nil {
			return false
		}
		switch current := token.(type) {
		case xml.StartElement:
			depth++
			if current.Name.Space != "" || len(current.Attr) != 0 || (depth == 1 && current.Name.Local != "codex_delegation") || depth > 2 {
				return false
			}
			if depth == 1 {
				if rootSeen {
					return false
				}
				rootSeen = true
				continue
			}
			if current.Name.Local != "source_thread_id" && current.Name.Local != "input" {
				return false
			}
			childName = current.Name.Local
			childText.Reset()
		case xml.EndElement:
			if current.Name.Space != "" {
				return false
			}
			if depth == 2 {
				if current.Name.Local != childName || strings.TrimSpace(childText.String()) == "" {
					return false
				}
				if childName == "source_thread_id" {
					if sourceSeen {
						return false
					}
					sourceSeen = true
				} else {
					if inputSeen {
						return false
					}
					inputSeen = true
				}
				childName = ""
			}
			depth--
			if depth < 0 {
				return false
			}
		case xml.CharData:
			if depth == 2 {
				_, _ = childText.Write(current)
			} else if len(bytes.TrimSpace(current)) != 0 {
				return false
			}
		case xml.Comment:
			return false
		case xml.ProcInst, xml.Directive:
			return false
		}
	}
}
