package testkit

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestValidateGeminiRequest feeds parallel Gemini functionCall turns with user
// properties named "deprecated" alongside missing step signatures and forbidden
// schema keywords. Valid parallel steps must pass, while missing signatures and
// additionalProperties keywords must report GEM-SIGNATURE and GEM-SCHEMA.
func TestValidateGeminiRequest(t *testing.T) {
	// Two parallel functionCalls in one step: first has thoughtSignature, second is unsigned.
	// Also includes a user property named "deprecated" inside properties to confirm
	// property names are not mistaken for schema keywords.
	validParallel := []byte(`{
		"tools": [{
			"functionDeclarations": [{
				"name": "query_item",
				"parameters": {
					"type": "OBJECT",
					"properties": {
						"deprecated": {"type": "BOOLEAN", "description": "filter flag"}
					},
					"required": ["deprecated"]
				}
			}]
		}],
		"generationConfig": {
			"maxOutputTokens": 4096,
			"thinkingConfig": {"thinkingBudget": 1024}
		},
		"contents": [
			{"role": "user", "parts": [{"text": "Check both"}]},
			{"role": "model", "parts": [
				{"text": "Checking", "thought": true, "thoughtSignature": "sig_t"},
				{"functionCall": {"name": "query_item", "args": {"deprecated": false}}, "thoughtSignature": "sig_fc1"},
				{"functionCall": {"name": "query_item", "args": {"deprecated": true}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {"name": "query_item", "response": {"count": 3}}},
				{"functionResponse": {"name": "query_item", "response": {"count": 1}}}
			]}
		]
	}`)
	require.Empty(t, ValidateGeminiRequest(validParallel, RequestValidationOptions{
		DialectRules: []string{"gemini-signature", "antigravity-schema"},
	}))

	// Missing thoughtSignature on the first functionCall fails gemini-signature.
	missingSig := []byte(`{
		"contents": [
			{"role": "user", "parts": [{"text": "Check"}]},
			{"role": "model", "parts": [
				{"functionCall": {"name": "query_item", "args": {}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {"name": "query_item", "response": {}}}
			]}
		]
	}`)
	v := ValidateGeminiRequest(missingSig, RequestValidationOptions{DialectRules: []string{"gemini-signature"}})
	require.Len(t, v, 1)
	require.Equal(t, "GEM-SIGNATURE", v[0].RuleID)

	// Unsupported $ref / additionalProperties inside parameters fails GEM-SCHEMA.
	badSchema := []byte(`{
		"tools": [{
			"functionDeclarations": [{
				"name": "query_item",
				"parameters": {"type": "OBJECT", "additionalProperties": false}
			}]
		}],
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}]
	}`)
	v = ValidateGeminiRequest(badSchema, RequestValidationOptions{})
	require.Len(t, v, 1)
	require.Equal(t, "GEM-SCHEMA", v[0].RuleID)
}

// TestValidateGeminiRequest_AntigravitySchemaRejectsJSONSchemaAliasAndInvalidEnum
// validates Antigravity dialect requests containing parametersJsonSchema,
// non-string boolean enum elements, empty-string enum elements, and empty enum
// arrays. Each unsupported shape must report a GEM-SCHEMA violation.
func TestValidateGeminiRequest_AntigravitySchemaRejectsJSONSchemaAliasAndInvalidEnum(t *testing.T) {
	opts := RequestValidationOptions{DialectRules: []string{"antigravity-schema"}}

	withAlias := []byte(`{
		"tools": [{
			"functionDeclarations": [{
				"name": "mcp__codex_tui_create_worktree",
				"parametersJsonSchema": {"type": "object", "properties": {"allowAsync": {"type": "boolean", "enum": [true]}}}
			}]
		}],
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}]
	}`)
	v := ValidateGeminiRequest(withAlias, opts)
	require.Len(t, v, 1)
	require.Equal(t, "GEM-SCHEMA", v[0].RuleID)
	require.Contains(t, v[0].Path, "parametersJsonSchema")

	badEnums := []byte(`{
		"tools": [{
			"functionDeclarations": [{
				"name": "check_enums",
				"parameters": {
					"type": "object",
					"properties": {
						"boolEnum": {"type": "boolean", "enum": [true]},
						"emptyElem": {"type": "string", "enum": [""]},
						"emptyArr": {"type": "string", "enum": []}
					}
				}
			}]
		}],
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}]
	}`)
	v = ValidateGeminiRequest(badEnums, opts)
	require.Len(t, v, 3)
	for _, violation := range v {
		require.Equal(t, "GEM-SCHEMA", violation.RuleID)
	}
}

// TestGeminiSearchRules covers both wire spellings and ensures a mixed relay
// request cannot pass solely because the official invocation flag was set.
func TestGeminiSearchRules(t *testing.T) {
	for _, search := range []string{"google_search", "googleSearch"} {
		wire := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"` + search + `":{}},{"functionDeclarations":[{"name":"read"}]}],"toolConfig":{"includeServerSideToolInvocations":true,"functionCallingConfig":{"mode":"AUTO"}}}`)
		for dialect, rule := range map[string]string{"gemini-search-only": "GEM-SEARCH-ONLY", "gemini-mixed-tools": "GEM-MIXED-TOOLS"} {
			violations := ValidateGeminiRequest(wire, RequestValidationOptions{DialectRules: []string{dialect}})
			require.Len(t, violations, 1)
			require.Equal(t, rule, violations[0].RuleID)
		}
	}
}
