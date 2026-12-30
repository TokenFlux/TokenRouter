package convert

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStandaloneSourcesRequireObservedURL combines observed source URLs with
// assistant-enriched and invented links. It asserts evidence spelling and
// enrichment survive, invented URLs are excluded, hostname title recovery
// works, and count/invalid-JSON limits apply.
func TestStandaloneSourcesRequireObservedURL(t *testing.T) {
	body := []byte(`{"output":[{"type":"web_search_call","action":{"sources":[{"url":"https://Example.test/a#source","title":"source A","snippet":"source snippet"},{"url":"https://example.test/b","title":"123"}]}},{"type":"message","content":[{"type":"output_text","text":"{\"results\":[{\"url\":\"https://invented.test\",\"title\":\"invented\"},{\"url\":\"https://example.test/a\",\"title\":\"enriched\",\"snippet\":\"summary\"}]}"}]}]}`)
	results := ExtractGrokWebSearchSources(body, 5)
	require.Len(t, results, 2)
	require.Equal(t, "https://Example.test/a#source", results[0].URL)
	require.Equal(t, "enriched", results[0].Title)
	require.Equal(t, "summary", results[0].Snippet)
	require.Equal(t, "example.test", results[1].Title)
	require.Len(t, ExtractGrokWebSearchSources(body, 1), 1)
	require.Nil(t, ExtractGrokWebSearchSources([]byte("invalid"), 5))
}

// TestAlphaSearchEvidence covers deltas, terminal-only text, duplicate
// citations and an unrelated broken SSE notification.
func TestAlphaSearchEvidence(t *testing.T) {
	const terminal = `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"final","annotations":[{"type":"url_citation","url":"https://example.test","title":"source"}]}]}]}}`
	for _, tc := range []struct{ prefix, expected string }{
		{"", "final"},
		{"data: " + `{"type":"response.output_text.delta","delta":"streamed"}` + "\r\n\r\n", "streamed"},
	} {
		body := tc.prefix + "data: {bad}\r\n\r\ndata: " + `{"annotation":{"type":"url_citation","title":"source","url":"https://example.test"}}` + "\r\n\r\ndata: " + terminal + "\r\n\r\n"
		encoded, err := AlphaSearchResponse([]byte(body))
		require.NoError(t, err)
		require.JSONEq(t, `{"output":"`+tc.expected+`","results":[{"ref_id":"turn0search0","title":"source","url":"https://example.test","type":"text_result"}]}`, string(encoded))
	}
}
