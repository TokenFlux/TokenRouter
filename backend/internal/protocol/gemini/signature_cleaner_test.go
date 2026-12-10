package gemini

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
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

	got, ok := replaceThoughtSignaturesRecursive(input, DummyThoughtSignature).(map[string]any)
	require.True(t, ok)
	require.Equal(t, DummyThoughtSignature, got["thoughtSignature"])
	require.Equal(t, "keep_signature", got["signature"])

	nested, ok := got["nested"].([]any)
	require.True(t, ok)
	nestedMap, ok := nested[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, DummyThoughtSignature, nestedMap["thoughtSignature"])
	require.Equal(t, "keep_nested_signature", nestedMap["signature"])
}

// TestNativeEnsureGeminiFunctionCallThoughtSignatures_FillsBlankCallPartsOnly
// supplies missing, whitespace-only, and populated functionCall signatures plus
// plain text parts and non-call payloads. Only blank functionCall parts gain
// DummyThoughtSignature while signed calls and non-call bodies stay untouched.
func TestNativeEnsureGeminiFunctionCallThoughtSignatures_FillsBlankCallPartsOnly(t *testing.T) {
	noCall := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"id":9007199254740993}`)
	require.Equal(t, noCall, NativeEnsureGeminiFunctionCallThoughtSignatures(DummyThoughtSignature, noCall))

	malformed := []byte(`{"contents":[{"parts":[{"functionCall":`)
	require.Equal(t, malformed, NativeEnsureGeminiFunctionCallThoughtSignatures(DummyThoughtSignature, malformed))

	alreadySigned := []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"read"},"thoughtSignature":"keep_sig"}]}]}`)
	require.Equal(t, alreadySigned, NativeEnsureGeminiFunctionCallThoughtSignatures(DummyThoughtSignature, alreadySigned))

	mixed := []byte(`{"contents":[{"role":"model","parts":[` +
		`{"text":"thinking"},` +
		`{"functionCall":{"name":"first","args":{}}},` +
		`{"functionCall":{"name":"second","args":{}},"thoughtSignature":"   "},` +
		`{"functionCall":{"name":"third","args":{}},"thoughtSignature":"valid_sig"}` +
		`]}]}`)
	patched := NativeEnsureGeminiFunctionCallThoughtSignatures(DummyThoughtSignature, mixed)
	require.False(t, gjson.GetBytes(patched, "contents.0.parts.0.thoughtSignature").Exists())
	require.Equal(t, DummyThoughtSignature, gjson.GetBytes(patched, "contents.0.parts.1.thoughtSignature").String())
	require.Equal(t, DummyThoughtSignature, gjson.GetBytes(patched, "contents.0.parts.2.thoughtSignature").String())
	require.Equal(t, "valid_sig", gjson.GetBytes(patched, "contents.0.parts.3.thoughtSignature").String())
}

// TestCleanBareThoughtSignaturesAndLargeIntPrecision verifies that bare
// cross-account thoughtSignature cleanup skips gateway trc1 continuity carriers
// and that both CleanBareThoughtSignatures and
// NativeEnsureGeminiFunctionCallThoughtSignatures preserve 64-bit integers > 2^53.
func TestCleanBareThoughtSignaturesAndLargeIntPrecision(t *testing.T) {
	trcOnly := []byte(`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"fn","args":{"id":9007199254740993}},"thoughtSignature":"trc1:gemini:AVx_real_sig"}]}]}`)
	require.False(t, HasBareThoughtSignature(trcOnly, "trc1:"))
	require.Equal(t, trcOnly, CleanBareThoughtSignatures(trcOnly, DummyThoughtSignature, "trc1:"))

	mixed := []byte(`{"contents":[{"role":"model","parts":[{"text":"old","thought":true,"thoughtSignature":"bare_old_sig"},{"functionCall":{"name":"fn","args":{"id":9007199254740993}},"thoughtSignature":"trc1:gemini:AVx_real_sig"},{"functionCall":{"name":"fn2","args":{"seq":9007199254740995}}}]}]}`)
	require.True(t, HasBareThoughtSignature(mixed, "trc1:"))
	cleaned := CleanBareThoughtSignatures(mixed, DummyThoughtSignature, "trc1:")
	require.Equal(t, DummyThoughtSignature, gjson.GetBytes(cleaned, "contents.0.parts.0.thoughtSignature").String())
	require.Equal(t, "trc1:gemini:AVx_real_sig", gjson.GetBytes(cleaned, "contents.0.parts.1.thoughtSignature").String())
	require.Contains(t, string(cleaned), "9007199254740993")

	ensured := NativeEnsureGeminiFunctionCallThoughtSignatures(DummyThoughtSignature, cleaned)
	require.Equal(t, DummyThoughtSignature, gjson.GetBytes(ensured, "contents.0.parts.2.thoughtSignature").String())
	require.Contains(t, string(ensured), "9007199254740993")
	require.Contains(t, string(ensured), "9007199254740995")
}
