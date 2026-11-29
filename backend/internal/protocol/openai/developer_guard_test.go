package openai

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestInsertResponsesLeadingDeveloperGuardBytes_InsertsAfterLeadingDevelopers
// injects a guard message into an input array starting with a developer message
// followed by a user message carrying an unmodeled field. A second call detects
// the marker and returns the first output byte-for-byte unchanged.
func TestInsertResponsesLeadingDeveloperGuardBytes_InsertsAfterLeadingDevelopers(t *testing.T) {
	raw := []byte(`{` +
		`"model":"gpt-5.4",` +
		`"extra_top":9007199254740993,` +
		`"input":[` +
		`{"type":"message","role":"developer","content":"lead-dev","custom_dev":1},` +
		`{"type":"message","role":"user","content":"hello","custom_id":9007199254740993}` +
		`]` +
		`}`)

	inserted, ok := InsertResponsesLeadingDeveloperGuardBytes(raw, "<guard>\nrules\n</guard>", "<guard>", "<legacy-guard>")
	require.True(t, ok)
	insertedStr := string(inserted)
	require.Regexp(t, `"lead-dev".*"<guard>\\nrules\\n</guard>".*"hello"`, insertedStr)
	require.Contains(t, insertedStr, `"custom_id":9007199254740993`)
	require.Contains(t, insertedStr, `"extra_top":9007199254740993`)

	again, okAgain := InsertResponsesLeadingDeveloperGuardBytes(inserted, "<guard>\nrules\n</guard>", "<guard>", "<legacy-guard>")
	require.False(t, okAgain)
	require.Equal(t, inserted, again)
}
