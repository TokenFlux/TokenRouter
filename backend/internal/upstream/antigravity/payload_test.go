package antigravity

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestDefaultMappingIsEmpty checks the built-in mapping supplied to routing and
// the admin endpoint. An allocated empty map lets the endpoint return an empty
// JSON object.
func TestDefaultMappingIsEmpty(t *testing.T) {
	if DefaultAntigravityModelMapping == nil || len(DefaultAntigravityModelMapping) != 0 {
		t.Fatalf("expected an allocated empty mapping, got %#v", DefaultAntigravityModelMapping)
	}
}

// TestApplyThinkingModelSuffix compares enabled and disabled thinking across
// base, suffixed, and unrelated models. Only the enabled Sonnet base name
// gains a suffix in these fixtures.
func TestApplyThinkingModelSuffix(t *testing.T) {
	tests := []struct {
		name            string // human-readable table case name
		mappedModel     string // input mapped model name
		thinkingEnabled bool   // input thinking selection flag
		expected        string // expected selected model name
	}{
		{
			name:            "thinking disabled - claude-sonnet-4-5 unchanged",
			mappedModel:     "claude-sonnet-4-5",
			thinkingEnabled: false,
			expected:        "claude-sonnet-4-5",
		},
		{
			name:            "thinking disabled - other model unchanged",
			mappedModel:     "claude-opus-4-6-thinking",
			thinkingEnabled: false,
			expected:        "claude-opus-4-6-thinking",
		},

		{
			name:            "thinking enabled - claude-sonnet-4-5 becomes thinking version",
			mappedModel:     "claude-sonnet-4-5",
			thinkingEnabled: true,
			expected:        "claude-sonnet-4-5-thinking",
		},

		{
			name:            "thinking enabled - claude-sonnet-4-5-thinking unchanged",
			mappedModel:     "claude-sonnet-4-5-thinking",
			thinkingEnabled: true,
			expected:        "claude-sonnet-4-5-thinking",
		},
		{
			name:            "thinking enabled - claude-opus-4-6-thinking unchanged",
			mappedModel:     "claude-opus-4-6-thinking",
			thinkingEnabled: true,
			expected:        "claude-opus-4-6-thinking",
		},
		{
			name:            "thinking enabled - gemini model unchanged",
			mappedModel:     "gemini-3-flash",
			thinkingEnabled: true,
			expected:        "gemini-3-flash",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := ApplyThinkingModelSuffix(tt.mappedModel, tt.thinkingEnabled)
			if result != tt.expected {
				t.Errorf("applyThinkingModelSuffix(%q, %v) = %q, want %q",
					tt.mappedModel, tt.thinkingEnabled, result, tt.expected)
			}
		})
	}
}

// TestInjectIdentityPatchToGeminiRequestWithPrompt exercises custom prompt
// replacement, blank fallback to default identity, pre-marked request bypass,
// and lossless 64-bit integer retention. Every non-marked input must prepend
// exactly one identity part while preserving trailing user instructions and raw numbers.
func TestInjectIdentityPatchToGeminiRequestWithPrompt(t *testing.T) {
	raw := []byte(`{"systemInstruction":{"parts":[{"text":"Follow repo rules."}]},"contents":[{"role":"user","parts":[{"functionCall":{"name":"check","args":{"id":9007199254740993}}}]}]}`)

	patchedCustom, err := InjectIdentityPatchToGeminiRequestWithPrompt(raw, "  Custom admin Antigravity prompt.  ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	sCustom := string(patchedCustom)
	if !strings.Contains(sCustom, `"Custom admin Antigravity prompt."`) {
		t.Fatalf("expected custom prompt in %s", sCustom)
	}
	if !strings.Contains(sCustom, `"Follow repo rules."`) {
		t.Fatalf("expected existing instruction retained in %s", sCustom)
	}
	if !strings.Contains(sCustom, "9007199254740993") {
		t.Fatalf("expected 64-bit integer preserved in %s", sCustom)
	}

	patchedDefault, err := InjectIdentityPatchToGeminiRequestWithPrompt(raw, "   ")
	if err != nil {
		t.Fatalf("unexpected error on blank custom prompt: %v", err)
	}
	if !strings.Contains(string(patchedDefault), "You are Antigravity") {
		t.Fatalf("expected default identity patch on blank prompt, got %s", string(patchedDefault))
	}

	premarked := []byte(`{"systemInstruction":{"parts":[{"text":"You are Antigravity already."}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	unchanged, err := InjectIdentityPatchToGeminiRequestWithPrompt(premarked, "Custom replacement")
	if err != nil {
		t.Fatalf("unexpected error on premarked payload: %v", err)
	}
	if string(unchanged) != string(premarked) {
		t.Fatalf("expected premarked payload unchanged, got %s", string(unchanged))
	}
}

// TestCleanGeminiRequest_MigratesJSONSchemaAliasesAndPreservesUnmodifiedBytes
// exercises CleanGeminiRequest across parametersJsonSchema, snake_case
// parameters_json_schema, mutually exclusive parameters precedence,
// generationConfig.responseJsonSchema migration, and no-op requests. Migrated
// schemas must land under parameters or responseSchema with alias keys deleted,
// boolean enums preserved as boolean properties, and schema-less payloads
// returned as identical bytes.
func TestCleanGeminiRequest_MigratesJSONSchemaAliasesAndPreservesUnmodifiedBytes(t *testing.T) {
	raw := []byte(`{
		"contents": [{"role": "user", "parts": [{"text": "create a worktree"}]}],
		"tools": [
			{
				"functionDeclarations": [
					{
						"name": "mcp__codex_tui_create_worktree",
						"parametersJsonSchema": {
							"$schema": "https://json-schema.org/draft/2020-12/schema",
							"type": "object",
							"additionalProperties": false,
							"properties": {
								"allowAsync": {
									"type": "boolean",
									"enum": [true]
								},
								"label": {
									"type": "string",
									"enum": ["", "main"]
								},
								"emptyEnum": {
									"type": "string",
									"enum": [""]
								}
							},
							"required": ["allowAsync"]
						}
					},
					{
						"name": "prefer_parameters",
						"parameters": {
							"type": "object",
							"properties": {
								"kept": {"type": "string", "additionalProperties": false}
							}
						},
						"parametersJsonSchema": {
							"type": "object",
							"properties": {
								"ignored": {"type": "string"}
							}
						}
					}
				]
			},
			{
				"function_declarations": [
					{
						"name": "snake_case_tool",
						"parameters_json_schema": {
							"type": "object",
							"properties": {},
							"additionalProperties": false
						}
					}
				]
			}
		],
		"generationConfig": {
			"responseMimeType": "application/json",
			"responseJsonSchema": {
				"type": "object",
				"additionalProperties": false,
				"properties": {
					"ok": {"type": "boolean", "enum": [true]}
				},
				"required": ["ok"]
			}
		}
	}`)

	cleanedBytes, err := CleanGeminiRequest(raw)
	if err != nil {
		t.Fatalf("CleanGeminiRequest returned error: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(cleanedBytes, &decoded); err != nil {
		t.Fatalf("unmarshal cleaned request: %v", err)
	}

	tools := mustSlice(t, decoded["tools"])
	if len(tools) != 2 {
		t.Fatalf("expected 2 tool entries, got %#v", decoded["tools"])
	}

	firstDecls := mustSlice(t, mustMap(t, tools[0])["functionDeclarations"])
	mcpDecl := mustMap(t, firstDecls[0])
	if _, hasAlias := mcpDecl["parametersJsonSchema"]; hasAlias {
		t.Fatalf("expected parametersJsonSchema removed, got %#v", mcpDecl)
	}
	mcpParams := mustMap(t, mcpDecl["parameters"])
	if _, hasAdditional := mcpParams["additionalProperties"]; hasAdditional {
		t.Fatalf("expected additionalProperties stripped, got %#v", mcpParams)
	}
	mcpProps := mustMap(t, mcpParams["properties"])
	allowAsync := mustMap(t, mcpProps["allowAsync"])
	if allowAsync["type"] != "boolean" {
		t.Fatalf("expected allowAsync type boolean, got %#v", allowAsync)
	}
	if _, hasEnum := allowAsync["enum"]; hasEnum {
		t.Fatalf("expected allowAsync enum removed, got %#v", allowAsync)
	}
	if allowAsync["description"] != "[Constraint: enum: true]" {
		t.Fatalf("expected allowAsync description hint, got %#v", allowAsync["description"])
	}
	labelProp := mustMap(t, mcpProps["label"])
	labelEnum := mustSlice(t, labelProp["enum"])
	if len(labelEnum) != 1 || labelEnum[0] != "main" {
		t.Fatalf("expected empty enum entry stripped from label, got %#v", labelEnum)
	}
	emptyEnumProp := mustMap(t, mcpProps["emptyEnum"])
	if _, hasEnum := emptyEnumProp["enum"]; hasEnum {
		t.Fatalf("expected empty-only enum deleted, got %#v", emptyEnumProp)
	}

	preferDecl := mustMap(t, firstDecls[1])
	if _, hasAlias := preferDecl["parametersJsonSchema"]; hasAlias {
		t.Fatalf("expected duplicate parametersJsonSchema removed, got %#v", preferDecl)
	}
	preferProps := mustMap(t, mustMap(t, preferDecl["parameters"])["properties"])
	if _, hasKept := preferProps["kept"]; !hasKept {
		t.Fatalf("expected parameters to take precedence over parametersJsonSchema, got %#v", preferProps)
	}
	if _, hasIgnored := preferProps["ignored"]; hasIgnored {
		t.Fatalf("expected parametersJsonSchema ignored when parameters exists, got %#v", preferProps)
	}

	snakeDecls := mustSlice(t, mustMap(t, tools[1])["function_declarations"])
	snakeDecl := mustMap(t, snakeDecls[0])
	if _, hasAlias := snakeDecl["parameters_json_schema"]; hasAlias {
		t.Fatalf("expected parameters_json_schema removed, got %#v", snakeDecl)
	}
	snakeProps := mustMap(t, mustMap(t, snakeDecl["parameters"])["properties"])
	if _, hasReason := snakeProps["reason"]; !hasReason {
		t.Fatalf("expected empty object migrated from parameters_json_schema to inject reason, got %#v", snakeProps)
	}

	genCfg := mustMap(t, decoded["generationConfig"])
	if _, hasAlias := genCfg["responseJsonSchema"]; hasAlias {
		t.Fatalf("expected responseJsonSchema removed, got %#v", genCfg)
	}
	respSchema := mustMap(t, genCfg["responseSchema"])
	okProp := mustMap(t, mustMap(t, respSchema["properties"])["ok"])
	if okProp["type"] != "boolean" || okProp["description"] != "[Constraint: enum: true]" {
		t.Fatalf("unexpected cleaned responseSchema ok property: %#v", okProp)
	}

	noSchema := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"googleSearch":{}}]}`)
	untouched, err := CleanGeminiRequest(noSchema)
	if err != nil {
		t.Fatalf("unexpected error on schema-less request: %v", err)
	}
	if !bytes.Equal(untouched, noSchema) {
		t.Fatalf("expected schema-less request bytes unchanged, got %s", string(untouched))
	}

	snakeAndNullRaw := []byte(`{
		"contents": [{"role": "user", "parts": [{"text": "check null aliases"}]}],
		"tools": [{"functionDeclarations": [{"name": "null_alias_tool", "parametersJsonSchema": null}]}],
		"generation_config": {
			"response_json_schema": {
				"type": "object",
				"properties": {"done": {"type": "boolean", "enum": [false]}}
			}
		}
	}`)
	snakeAndNullBytes, err := CleanGeminiRequest(snakeAndNullRaw)
	if err != nil {
		t.Fatalf("CleanGeminiRequest failed on snake_case/null aliases: %v", err)
	}
	var snakeAndNullDecoded map[string]any
	if err := json.Unmarshal(snakeAndNullBytes, &snakeAndNullDecoded); err != nil {
		t.Fatalf("unmarshal snake/null cleaned request: %v", err)
	}
	nullDecl := mustMap(t, mustSlice(t, mustMap(t, mustSlice(t, snakeAndNullDecoded["tools"])[0])["functionDeclarations"])[0])
	if _, hasAlias := nullDecl["parametersJsonSchema"]; hasAlias {
		t.Fatalf("expected null parametersJsonSchema removed, got %#v", nullDecl)
	}
	if _, hasParams := nullDecl["parameters"]; hasParams {
		t.Fatalf("expected no synthetic parameters from null alias, got %#v", nullDecl)
	}
	snakeGenCfg := mustMap(t, snakeAndNullDecoded["generation_config"])
	if _, hasAlias := snakeGenCfg["response_json_schema"]; hasAlias {
		t.Fatalf("expected response_json_schema removed, got %#v", snakeGenCfg)
	}
	doneProp := mustMap(t, mustMap(t, mustMap(t, snakeGenCfg["responseSchema"])["properties"])["done"])
	if doneProp["type"] != "boolean" || doneProp["description"] != "[Constraint: enum: false]" {
		t.Fatalf("unexpected cleaned snake_case responseSchema done property: %#v", doneProp)
	}
}

// mustMap asserts that v is a decoded JSON object map and fails the test
// immediately when the assertion does not hold.
func mustMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected JSON object map, got %T (%#v)", v, v)
	}
	return m
}

// mustSlice asserts that v is a decoded JSON array slice and fails the test
// immediately when the assertion does not hold.
func mustSlice(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("expected JSON array slice, got %T (%#v)", v, v)
	}
	return s
}
