package testkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSanitizeAndVerifyCorpusBoundaries imports a structured capture directory
// and injects oversized payloads, .go files, and disallowed headers. Valid
// captures must pass verification with scrubbed paths and images, while policy
// violations must fail VerifyCorpusDir with explicit diagnostics.
func TestSanitizeAndVerifyCorpusBoundaries(t *testing.T) {
	oversized := `{"text":"` + strings.Repeat("a", MaxCorpusFileBytes) + `"}`
	_, err := SanitizeJSONPayload([]byte(oversized))
	require.ErrorIs(t, err, ErrCorpusFileTooLarge)

	incoming := t.TempDir()
	dest := t.TempDir()
	srcDir := filepath.Join(incoming, "clients", "pi", "1.5.2", "lab_text")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "meta.json"), []byte(`{
		"protocol": "responses",
		"headers": {
			"OpenAI-Beta": "responses=v1",
			"User-Agent": "pi/1.5.2",
			"Authorization": "Bearer sk-1234567890abcdefghijklmnop"
		}
	}`), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "1.request.json"), []byte(`{
		"model": "gpt-5",
		"input": "check C:\\Users\\bob\\notes.txt with data:image/jpeg;base64,QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo="
	}`), 0o644))

	rep, err := ImportCorpusDir(incoming, dest)
	require.NoError(t, err)
	require.Len(t, rep.ImportedFiles, 1)

	importedBytes, err := os.ReadFile(filepath.Join(dest, "clients", "pi", "1.5.2", "lab_text", "1.request.json"))
	require.NoError(t, err)
	require.Contains(t, string(importedBytes), RedactedHomePlaceholder)
	require.Contains(t, string(importedBytes), SyntheticPNGDataBase64)

	// Placing a .go file inside corpus must fail VerifyCorpusDir.
	badGo := filepath.Join(dest, "helper.go")
	require.NoError(t, os.WriteFile(badGo, []byte("package bad\n"), 0o644))
	_, err = VerifyCorpusDir(dest)
	require.Error(t, err)
	require.Contains(t, err.Error(), ".go files are forbidden")
	require.NoError(t, os.Remove(badGo))

	// Writing a disallowed header key into meta.json must fail VerifyCorpusDir.
	metaFile := filepath.Join(dest, "clients", "pi", "1.5.2", "lab_text", "meta.json")
	require.NoError(t, os.WriteFile(metaFile, []byte(`{"protocol":"openai_responses","client":"pi","headers":{"cookie":"abc"}}`), 0o644))
	_, err = VerifyCorpusDir(dest)
	require.Error(t, err)
	require.Contains(t, err.Error(), `disallowed or non-lowercase header "cookie"`)
}
