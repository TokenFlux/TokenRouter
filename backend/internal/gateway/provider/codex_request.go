package provider

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// codex_request.go prepares Codex request compatibility hints and inserts
// Claude Code task guidance into Responses input.
// Codex OAuth transformation uses gateway image-intent and Messages-bridge
// hints while the upstream transformer owns request encoding. Hosted image generation is distinguished
// from client image functions and namespaces. Guard markers and Anthropic
// cache-key prefixes identify bridge requests for compatibility handling.
//
// Claude Code task guidance is inserted as one developer message after
// existing leading developer input. Typed and decoded input paths share marker
// detection and insertion ordering but have different representation behavior:
// typed serialization follows ResponsesInputItem fields, while decoded maps
// retain their nested values. Callers keep request objects stable during
// mutation and inspect transform results before sending a body that could be
// partially changed on error.

const (
	// These markers identify injected Claude Code task guidance and its legacy
	// spelling so bridge recognition and duplicate checks agree across request representations.
	legacyClaudeCodeTodoGuardMarker = "<sub2api-claude-code-todo-guard>"

	// OpenAICompatClaudeCodeTodoGuardMarker identifies the current injected task guidance.
	OpenAICompatClaudeCodeTodoGuardMarker = "<tokenrouter-claude-code-todo-guard>"
	// OpenAICompatClaudeCodeTodoGuardText supplies task-state guidance as developer input.
	OpenAICompatClaudeCodeTodoGuardText = OpenAICompatClaudeCodeTodoGuardMarker + "\nWhen using Claude Code todo or task tracking tools, keep the visible task list consistent. Do not send final or summary text while any item remains in_progress. Before finishing, asking the user to choose, or reporting a blocker, update the todo list so completed work is completed and deferred work is pending/open; leave an item in_progress only when active work will continue in the same turn.\n</tokenrouter-claude-code-todo-guard>"
)

// ApplyCodexOAuthTransformWithOptions installs the gateway Messages-bridge
// detector and delegates request transformation with the remaining supplied
// options. reqBody is mutable and may retain partial transformation before the
// returned result reports an error.
func ApplyCodexOAuthTransformWithOptions(reqBody map[string]any, opts openai.CodexOAuthTransformOptions) openai.CodexTransformResult {
	opts.IsMessagesBridge = IsOpenAICompatMessagesBridgeRequestBody
	return openai.ApplyCodexOAuthTransformWithOptions(reqBody, opts)
}

// StripOpenAIImageGenerationToolsFromRawPayload detects image declarations
// before delegating raw-body stripping. The upstream helper returns
// replacement bytes, its changed flag, and errors; callers keep the input
// bytes stable while detection and editing run.
func StripOpenAIImageGenerationToolsFromRawPayload(payload []byte) ([]byte, bool, error) {
	return openai.StripOpenAIImageGenerationToolsFromRawPayload(payload, ImageIntent().OpenAIRequestBodyHasImageGenerationDeclaration(payload))
}

// EnsureOpenAIResponsesImageGenerationTool adds a hosted image tool to mutable
// requests when image capability is absent. Existing client image
// functions, namespace declarations, or hosted tools prevent duplication; the
// returned boolean reports modification.
func EnsureOpenAIResponsesImageGenerationTool(reqBody map[string]any) bool {
	return openai.EnsureOpenAIResponsesImageGenerationTool(reqBody) != nil
}

// EnsureOpenAIResponsesImageGenerationToolChoiceAuto adds auto selection for a
// hosted image tool when tool_choice is absent. Client image functions,
// and existing choices retain their configuration; the request map is mutated
// on success.
func EnsureOpenAIResponsesImageGenerationToolChoiceAuto(reqBody map[string]any) bool {
	return openai.EnsureOpenAIResponsesImageGenerationToolChoiceAuto(reqBody)
}

// ApplyCodexImageGenerationBridgeInstructions adds hosted-image guidance to
// eligible requests and reports modification. Existing bridge
// markers, client image functions, or absent image tools retain current
// instructions.
func ApplyCodexImageGenerationBridgeInstructions(reqBody map[string]any) bool {
	return openai.ApplyCodexImageGenerationBridgeInstructions(reqBody)
}

// ApplyCodexClientMetadata fills missing installation metadata from the
// provider device ID. Nil targets return false; the upstream helper retains
// existing nonblank IDs and declines unsupported metadata shapes.
func ApplyCodexClientMetadata(reqBody map[string]any, provider *ExecutionProvider) bool {
	if provider == nil {
		return false
	}
	return openai.ApplyCodexClientMetadata(reqBody, provider.View().GetOpenAIDeviceID())
}

// IsOpenAICompatMessagesBridgeBody recognizes either current/legacy guard
// marker bytes or an Anthropic compatibility cache-key prefix. Empty bodies
// return false, and marker scanning does not establish JSON validity or
// authenticated client identity.
func IsOpenAICompatMessagesBridgeBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	if bytes.Contains(body, []byte(OpenAICompatClaudeCodeTodoGuardMarker)) || bytes.Contains(body, []byte(legacyClaudeCodeTodoGuardMarker)) {
		return true
	}
	return IsOpenAICompatMessagesBridgePromptCacheKey(gjson.GetBytes(body, "prompt_cache_key").String())
}

// IsOpenAICompatMessagesBridgeRequestBody recognizes guard text in decoded
// input or an Anthropic compatibility cache-key prefix. Nil maps return false;
// input recognition reads []any items and is a transformation hint rather than
// authorization.
func IsOpenAICompatMessagesBridgeRequestBody(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}
	if input, ok := reqBody["input"].([]any); ok && (InputContainsText(input, OpenAICompatClaudeCodeTodoGuardMarker) || InputContainsText(input, legacyClaudeCodeTodoGuardMarker)) {
		return true
	}
	return IsOpenAICompatMessagesBridgePromptCacheKey(openai.FirstNonEmptyString(reqBody["prompt_cache_key"]))
}

// IsOpenAICompatMessagesBridgePromptCacheKey checks trimmed cache keys for
// metadata, cache, or digest bridge prefixes. Prefix matching is case
// sensitive and supplies a compatibility hint for Codex transformation.
func IsOpenAICompatMessagesBridgePromptCacheKey(key string) bool {
	key = strings.TrimSpace(key)
	return strings.HasPrefix(key, "anthropic-metadata-") ||
		strings.HasPrefix(key, "anthropic-cache-") ||
		strings.HasPrefix(key, "anthropic-digest-")
}

// AppendOpenAICompatClaudeCodeTodoGuardBytes inserts Claude Code task-tracking
// guidance after leading developer messages in raw Responses JSON bytes while
// preserving unknown fields and exact JSON tokens on existing items. Empty or
// malformed bodies, missing input arrays, or existing current/legacy guard
// markers return body unchanged with false.
func AppendOpenAICompatClaudeCodeTodoGuardBytes(body []byte) ([]byte, bool) {
	return protocolopenai.InsertResponsesLeadingDeveloperGuardBytes(
		body,
		OpenAICompatClaudeCodeTodoGuardText,
		OpenAICompatClaudeCodeTodoGuardMarker,
		legacyClaudeCodeTodoGuardMarker,
	)
}

// AppendOpenAICompatClaudeCodeTodoGuardToRequestBody inserts guard guidance
// after leading developer items in mutable decoded input. Nil maps, non-array
// or empty input, and either existing marker return false.
//
// The existing item values retain their order while the slice gains one
// developer message. Type and role checks trim string values; insertion stops
// at the first other shape. The resulting slice is written to reqBody; append
// can reuse its backing array, and retained nested items remain shared.
// Callers serialize access to input storage and nested values during mutation
// and subsequent transformation reads.
func AppendOpenAICompatClaudeCodeTodoGuardToRequestBody(reqBody map[string]any) bool {
	if reqBody == nil {
		return false
	}

	input, ok := reqBody["input"].([]any)
	if !ok || len(input) == 0 || (InputContainsText(input, OpenAICompatClaudeCodeTodoGuardMarker) || InputContainsText(input, legacyClaudeCodeTodoGuardMarker)) {
		return false
	}

	guard := map[string]any{
		"type": "message",
		"role": "developer",
		"content": []any{
			map[string]any{
				"type": "input_text",
				"text": OpenAICompatClaudeCodeTodoGuardText,
			},
		},
	}

	// Keep leading developer instructions ahead of the guard and retain later history
	// in its existing order so task guidance joins the initial instruction segment.
	insertAt := 0
	for insertAt < len(input) {
		item, ok := input[insertAt].(map[string]any)
		if !ok || strings.TrimSpace(openai.FirstNonEmptyString(item["type"])) != "message" || strings.TrimSpace(openai.FirstNonEmptyString(item["role"])) != "developer" {
			break
		}
		insertAt++
	}

	input = append(input, nil)
	copy(input[insertAt+1:], input[insertAt:])
	input[insertAt] = guard
	reqBody["input"] = input
	return true
}

// ResponsesInputItemsContainText finds trimmed nonblank needle text in each
// typed item's raw content bytes. Empty needles return false; substring
// matching reads serialized content rather than decoding individual text
// parts.
func ResponsesInputItemsContainText(items []protocolopenai.ResponsesInputItem, needle string) bool {
	needle = strings.TrimSpace(needle)
	if needle == "" {
		return false
	}
	for _, item := range items {
		if strings.Contains(string(item.Content), needle) {
			return true
		}
	}
	return false
}

// InputContainsText finds a nonblank trimmed substring in JSON-encoded decoded
// input items. Unencodable items are skipped, so false does not establish
// absence inside values that cannot be serialized.
func InputContainsText(input []any, needle string) bool {
	needle = strings.TrimSpace(needle)
	if needle == "" {
		return false
	}
	for _, item := range input {
		// Unencodable items supply no searchable JSON text. Keep scanning subsequent
		// items so a malformed value cannot hide a guard present elsewhere in input.
		b, err := json.Marshal(item)
		if err == nil && strings.Contains(string(b), needle) {
			return true
		}
	}
	return false
}
