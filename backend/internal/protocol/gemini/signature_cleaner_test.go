package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// TestReplaceThoughtSignaturesRecursive_OnlyReplacesTargetField supplies
// replay and generic signature fields at the root and in nested array objects.
// Replacement must target thoughtSignature at both levels while retaining
// the neighboring signature values.
func TestReplaceThoughtSignaturesRecursive_OnlyReplacesTargetField(t *testing.T) {
	input := map[string]any{
		"thoughtSignature": "sig_root",
		"signature":        "keep_signature",
		"nested": []any{
			map[string]any{
				"thoughtSignature": "sig_nested",
				"signature":        "keep_nested_signature",
			},
		},
	}

	got, ok := replaceThoughtSignaturesRecursive(input, protocol.DummyThoughtSignature).(map[string]any)
	require.True(t, ok)
	require.Equal(t, protocol.DummyThoughtSignature, got["thoughtSignature"])
	require.Equal(t, "keep_signature", got["signature"])

	nested, ok := got["nested"].([]any)
	require.True(t, ok)
	nestedMap, ok := nested[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, protocol.DummyThoughtSignature, nestedMap["thoughtSignature"])
	require.Equal(t, "keep_nested_signature", nestedMap["signature"])
}

// TestNativeEnsureGeminiFunctionCallThoughtSignatures_FillsBlankCallPartsOnly
// supplies missing, whitespace-only, and populated functionCall signatures plus
// plain text parts and non-call payloads. Only blank functionCall parts gain
// DummyThoughtSignature while signed calls and non-call bodies stay untouched.
func TestNativeEnsureGeminiFunctionCallThoughtSignatures_FillsBlankCallPartsOnly(t *testing.T) {
	noCall := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"id":9007199254740993}`)
	require.Equal(t, noCall, NativeEnsureGeminiFunctionCallThoughtSignatures(protocol.DummyThoughtSignature, noCall))

	malformed := []byte(`{"contents":[{"parts":[{"functionCall":`)
	require.Equal(t, malformed, NativeEnsureGeminiFunctionCallThoughtSignatures(protocol.DummyThoughtSignature, malformed))

	alreadySigned := []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"read"},"thoughtSignature":"keep_sig"}]}]}`)
	require.Equal(t, alreadySigned, NativeEnsureGeminiFunctionCallThoughtSignatures(protocol.DummyThoughtSignature, alreadySigned))

	mixed := []byte(`{"contents":[{"role":"model","parts":[` +
		`{"text":"thinking"},` +
		`{"functionCall":{"name":"first","args":{}}},` +
		`{"functionCall":{"name":"second","args":{}},"thoughtSignature":"   "},` +
		`{"functionCall":{"name":"third","args":{}},"thoughtSignature":"valid_sig"}` +
		`]}]}`)
	patched := NativeEnsureGeminiFunctionCallThoughtSignatures(protocol.DummyThoughtSignature, mixed)
	require.False(t, gjson.GetBytes(patched, "contents.0.parts.0.thoughtSignature").Exists())
	require.Equal(t, protocol.DummyThoughtSignature, gjson.GetBytes(patched, "contents.0.parts.1.thoughtSignature").String())
	require.Equal(t, protocol.DummyThoughtSignature, gjson.GetBytes(patched, "contents.0.parts.2.thoughtSignature").String())
	require.Equal(t, "valid_sig", gjson.GetBytes(patched, "contents.0.parts.3.thoughtSignature").String())
}

// TestCleanBareThoughtSignaturesAndLargeIntPrecision exercises bare
// cross-account thoughtSignature and thought_signature cleanup alongside trc1
// carrier preservation, tool-schema protection, and empty-placeholder stripping
// for Antigravity Claude. Both CleanBareThoughtSignatures and
// NativeEnsureGeminiFunctionCallThoughtSignatures must also preserve 64-bit
// integers above 2^53 without float64 rounding.
func TestCleanBareThoughtSignaturesAndLargeIntPrecision(t *testing.T) {
	trcOnly := []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"fn","args":{"id":9007199254740993}},"thoughtSignature":"trc1:gemini:AVx_real_sig"}]}]}`)
	require.False(t, HasBareThoughtSignature(trcOnly, "trc1:"))
	require.Equal(t, trcOnly, CleanBareThoughtSignatures(trcOnly, protocol.DummyThoughtSignature, "trc1:"))

	// Tool schemas, tool args, and null signatures containing a "thoughtSignature"
	// property must never be treated as bare part signatures or corrupted.
	schemaWithSigProp := []byte(`{"tools":[{"functionDeclarations":[{"name":"inspect","parameters":{"type":"OBJECT","properties":{"thoughtSignature":{"type":"STRING"}}}}]}],"contents":[{"role":"user","parts":[{"text":"hi","thoughtSignature":null}]}]}`)
	require.False(t, HasBareThoughtSignature(schemaWithSigProp, "trc1:"))
	require.Equal(t, schemaWithSigProp, CleanBareThoughtSignatures(schemaWithSigProp, protocol.DummyThoughtSignature, "trc1:"))

	mixed := []byte(`{"contents":[{"role":"model","parts":[{"text":"old","thought":true,"thought_signature":"bare_old_sig"},{"functionCall":{"name":"fn","args":{"id":9007199254740993,"thoughtSignature":"user_arg"}},"thoughtSignature":"trc1:gemini:AVx_real_sig"},{"function_call":{"name":"fn2","args":{"seq":9007199254740995}}}]}]}`)
	require.True(t, HasBareThoughtSignature(mixed, "trc1:"))
	cleaned := CleanBareThoughtSignatures(mixed, protocol.DummyThoughtSignature, "trc1:")
	require.Equal(t, protocol.DummyThoughtSignature, gjson.GetBytes(cleaned, "contents.0.parts.0.thoughtSignature").String())
	require.False(t, gjson.GetBytes(cleaned, "contents.0.parts.0.thought_signature").Exists())
	require.Equal(t, "user_arg", gjson.GetBytes(cleaned, "contents.0.parts.1.functionCall.args.thoughtSignature").String())
	require.Equal(t, "trc1:gemini:AVx_real_sig", gjson.GetBytes(cleaned, "contents.0.parts.1.thoughtSignature").String())
	require.Contains(t, string(cleaned), "9007199254740993")

	ensured := NativeEnsureGeminiFunctionCallThoughtSignatures(protocol.DummyThoughtSignature, cleaned)
	require.Equal(t, protocol.DummyThoughtSignature, gjson.GetBytes(ensured, "contents.0.parts.2.thoughtSignature").String())
	require.Contains(t, string(ensured), "9007199254740993")
	require.Contains(t, string(ensured), "9007199254740995")

	// Empty placeholder (Antigravity Claude) strips bare signatures, inlines
	// visible bare thought text, drops redacted bare thoughts and emptied
	// signature-only trailing parts, and removes thinkingConfig.
	agClaudeBody := []byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":2048}},"contents":[{"role":"model","parts":[{"text":"plan","thought":true,"thoughtSignature":"bare_gem_1"},{"text":"","thought":true,"thoughtSignature":"bare_gem_2"},{"text":"Hello"},{"thoughtSignature":"bare_gem_tail_1"},{"text":"","thoughtSignature":"bare_gem_tail_2"},{"functionCall":{"name":"fn","args":{}},"thoughtSignature":"bare_gem_3"}]}]}`)
	agCleaned := CleanBareThoughtSignatures(agClaudeBody, "", "trc1:")
	require.False(t, gjson.GetBytes(agCleaned, "generationConfig").Exists())
	require.Len(t, gjson.GetBytes(agCleaned, "contents.0.parts").Array(), 3)
	require.Equal(t, "plan", gjson.GetBytes(agCleaned, "contents.0.parts.0.text").String())
	require.False(t, gjson.GetBytes(agCleaned, "contents.0.parts.0.thought").Exists())
	require.False(t, gjson.GetBytes(agCleaned, "contents.0.parts.0.thoughtSignature").Exists())
	require.Equal(t, "Hello", gjson.GetBytes(agCleaned, "contents.0.parts.1.text").String())
	require.Equal(t, "fn", gjson.GetBytes(agCleaned, "contents.0.parts.2.functionCall.name").String())
	require.False(t, gjson.GetBytes(agCleaned, "contents.0.parts.2.thoughtSignature").Exists())
}
