package responses

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestSearchEvidenceDoesNotTrustAssistantText rejects plausible URLs that
// occur in text, generated object fields or unrelated tool payloads.
func TestSearchEvidenceDoesNotTrustAssistantText(t *testing.T) {
	out := DecodeSearch([]byte(`{"output":[{"type":"x_search_call","action":{"sources":[{"url":"https://allowed.test"}]}},{"type":"function_call","action":{"sources":[{"url":"https://other.test"}]}},{"type":"message","content":[{"type":"output_text","text":"https://untrusted.test","annotations":[{"type":"web","url":"https://citation.test"}]}]}]}`))
	require.Len(t, out.Sources, 2)
	require.Equal(t, "https://allowed.test", out.Sources[0].URL)
	require.Equal(t, "https://citation.test", out.Sources[1].URL)
	require.Equal(t, []string{"https://untrusted.test"}, out.Text)
}

func FuzzDecodeSearch(f *testing.F) {
	f.Add([]byte(`{"output":[{"type":"x_search_call","action":{"sources":[{"url":"https://example.test"}]}}]}`))
	f.Add([]byte("data: " + `{"type":"response.output_text.delta","delta":"hi"}` + "\r\n\r\n"))
	f.Fuzz(func(t *testing.T, body []byte) {
		_ = DecodeSearch(body)
		out, err := DecodeSearchStream(body)
		if err != nil {
			return
		}
		seen := make(map[string]bool)
		for _, s := range out.Sources {
			if s.URL == "" || seen[s.URL] {
				t.Fatal("empty or duplicate citation")
			}
			seen[s.URL] = true
		}
	})
}

// TestSearchIsolatesMalformedItems retains valid sibling evidence without
// granting unrelated tools or model-generated text authority over URLs.
func TestSearchIsolatesMalformedItems(t *testing.T) {
	raw := []byte(`{"output":[
  {"type":"reasoning","content":"visible"},
  {"type":"other","action":"fetch"},
  {"type":"web_search_call","action":{"sources":[{"url":12},{"url":"https://source.test"}]}},
  {"type":"message","content":[{"type":"output_text","text":"answer","annotations":[false,{"type":"url_citation","url":"https://cite.test"}]},{"type":"reasoning_text","annotations":[{"type":"web","url":"https://untrusted.test"}]}]},
  {"type":"message","content":"unexpected"},
  {"type":"x_search_call","action":{"sources":[{"url":"https://x.test"}]}},
  {"type":"function_call","action":{"sources":[{"url":"https://other.test"}]}}
 ]}`)
	out := DecodeSearch(raw)
	require.Equal(t, []string{"answer"}, out.Text)
	var urls []string
	for _, src := range out.Sources {
		urls = append(urls, src.URL)
	}
	require.Equal(t, []string{"https://source.test", "https://cite.test", "https://x.test"}, urls)
	for _, bad := range []string{`{"output":[`, `{"output":"broken"}`, string(raw) + `{}`} {
		require.Empty(t, DecodeSearch([]byte(bad)))
	}
}
