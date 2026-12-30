package convert

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/responses"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/search"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// search.go converts standalone searches via a typed request and separate
// text and evidence channels. Search metering is owned by the gateway.

// Search prompts and extraction share a default and hard cap so returned
// source counts follow the same request-size rule across web and X searches.
const (
	defaultGrokWebSearchResults = 5  // default search result count
	maxGrokWebSearchResults     = 20 // maximum search result count
)

// NormalizeGrokWebSearchMaxResults selects five results for nonpositive input
// and caps positive input at twenty. Values within that range are retained
// for search prompts and source extraction to use the same limit.
func NormalizeGrokWebSearchMaxResults(maxResults int) int {
	if maxResults <= 0 {
		return defaultGrokWebSearchResults
	}
	// Keep extraction and the requested prompt within the same result cap.
	if maxResults > maxGrokWebSearchResults {
		return maxGrokWebSearchResults
	}
	return maxResults
}

// buildGrokWebSearchPrompt formats a web-search instruction with the
// normalized result limit and supplied query. The query is interpolated as
// given; callers validate input and treat the requested JSON shape as an
// instruction rather than guaranteed output.
func buildGrokWebSearchPrompt(query string, maxResults int) string {
	return fmt.Sprintf(`Search the web for the user query below. Return ONLY valid JSON with this exact shape: {"results":[{"url":"https://...","title":"page title","snippet":"concise factual summary"}]}. Return at most %d unique results. Every URL must be an actual web_search source. Populate a non-empty title and snippet for every result. Do not wrap the JSON in markdown.

User query:
%s`, NormalizeGrokWebSearchMaxResults(maxResults), query)
}

// buildGrokXSearchPrompt formats an X-search instruction with the normalized
// result limit and supplied query. The query is retained as given, and
// callers use observed source evidence to validate the assistant's requested
// JSON results.
func buildGrokXSearchPrompt(query string, maxResults int) string {
	return fmt.Sprintf(`Search X for the user query below. Return ONLY valid JSON with this exact shape: {"results":[{"url":"https://...","title":"post or page title","snippet":"concise factual summary"}]}. Return at most %d unique results. Every URL must be an actual x_search source. Populate a non-empty title and snippet for every result. Do not wrap the JSON in markdown.

User query:
%s`, NormalizeGrokWebSearchMaxResults(maxResults), query)
}

// EncodeSearch selects the tool required by the client operation.
// @project-doc docs/architecture/protocol_conversion.md#special_operations
func EncodeSearch(req ir.SearchRequest) ([]byte, error) {
	if strings.TrimSpace(req.Model) == "" {
		return nil, fmt.Errorf("model is required")
	}
	var mode responses.SearchMode
	switch req.Client {
	case protocol.ProtocolAlphaSearch:
		mode.Stream = true
	case protocol.ProtocolWebSearch:
		req.Query = buildGrokWebSearchPrompt(req.Query, req.Limit)
	case protocol.ProtocolXSearch:
		mode.X = true
		req.Query = buildGrokXSearchPrompt(req.Query, req.Limit)
	default:
		return nil, fmt.Errorf("unsupported search protocol %q", req.Client)
	}
	return responses.EncodeSearch(req, mode)
}

// AlphaSearchRequest prepares a hosted search without modifying native routes.
func AlphaSearchRequest(body []byte, model string) ([]byte, []ir.Loss, error) {
	req, losses, err := search.DecodeAlpha(body, model)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := EncodeSearch(req)
	return encoded, losses, err
}

// AlphaSearchResponse joins streamed answers and deduplicated citations.
func AlphaSearchResponse(data []byte) ([]byte, error) {
	out, err := responses.DecodeSearchStream(data)
	if err != nil {
		return nil, err
	}
	return search.EncodeAlpha(out)
}

// ExtractGrokWebSearchSources joins assistant result details to observed tool
// and citation URLs. Empty or invalid JSON returns nil, and maxResults
// follows the shared five-default, twenty-cap rule. Source keys normalize URL
// matching, but returned URLs retain the first observed spelling.
//
// Structured assistant results are accepted in their order only when a source
// key matches; duplicate URLs are skipped and missing display text can use
// source details. Remaining source entries append in discovery order until
// the limit. Source titles can fall back to hostnames, while snippets may
// remain empty. This extraction verifies evidence membership, not destination
// safety for subsequently fetching a URL.
func ExtractGrokWebSearchSources(body []byte, maxResults int) []ir.SearchSource {
	evidence := responses.DecodeSearch(body)
	maxResults = NormalizeGrokWebSearchMaxResults(maxResults)

	sources := make(map[string]ir.SearchSource)
	var sourceOrder []string
	addSource := func(rawURL, title, snippet string) {
		key, ok := normalizeGrokWebSearchURL(rawURL)
		if !ok {
			return
		}
		result, exists := sources[key]
		if !exists {
			result.URL = strings.TrimSpace(rawURL)
			sourceOrder = append(sourceOrder, key)
		}
		if result.Title == "" {
			result.Title = usableGrokWebSearchTitle(title, result.URL)
		}
		if result.Snippet == "" {
			result.Snippet = strings.TrimSpace(snippet)
		}
		sources[key] = result
	}

	for _, s := range evidence.Sources {
		addSource(s.URL, s.Title, s.Snippet)
	}
	var out []ir.SearchSource
	seen := make(map[string]bool)
	for _, text := range evidence.Text {
		if len(out) >= maxResults {
			break
		}
		for _, result := range parseGrokWebSearchStructuredResults(text) {
			key, ok := normalizeGrokWebSearchURL(result.URL)
			if !ok || seen[key] {
				continue
			}
			// Assistant JSON can enrich observed URLs only. Membership in collected
			// tool or citation evidence prevents unrelated generated links from entering the results.
			source, allowed := sources[key]
			if !allowed {
				continue
			}
			seen[key] = true
			result.URL = source.URL
			result.Title = usableGrokWebSearchTitle(result.Title, result.URL)
			if result.Title == "" {
				result.Title = source.Title
			}
			result.Snippet = strings.TrimSpace(result.Snippet)
			if result.Snippet == "" {
				result.Snippet = source.Snippet
			}
			out = append(out, result)
			if len(out) >= maxResults {
				break
			}
		}
	}
	// Observed sources absent from structured output remain usable. Append them
	// in discovery order after enriched results so partial assistant JSON does not lose evidence.
	for _, key := range sourceOrder {
		if len(out) >= maxResults {
			break
		}
		if seen[key] {
			continue
		}
		result := sources[key]
		// A source can lack a useful title after numeric-title filtering. Derive its
		// hostname so this retained evidence still has a display label for search callers.
		if result.Title == "" {
			result.Title = grokWebSearchTitleFromURL(result.URL)
		}
		seen[key] = true
		out = append(out, result)
	}
	return out
}

// parseGrokWebSearchStructuredResults decodes the text between its first
// opening and last closing brace as a results object. Missing braces or
// invalid JSON returns nil; URLs and display fields are validated by the
// later source extraction step.
func parseGrokWebSearchStructuredResults(text string) []ir.SearchSource {
	text = strings.TrimSpace(text)
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start < 0 || end < start {
		return nil
	}
	var payload struct {
		Results []ir.SearchSource `json:"results"` // decoded structured search results
	}
	// Unusable assistant JSON supplies no enriched results. Source extraction
	// can still append observed URLs in discovery order after this empty result.
	if err := json.Unmarshal([]byte(text[start:end+1]), &payload); err != nil {
		return nil
	}
	return payload.Results
}

// normalizeGrokWebSearchURL returns a matching key for an HTTP or HTTPS URL
// with a nonempty host. It lowercases scheme and host, drops fragments, and
// adds a slash to empty paths while retaining query and userinfo.
//
// The key groups source evidence and assistant result spelling; it does not
// authorize outbound fetching or normalize every equivalent URL
// representation. Paths, ports, and query values remain part of identity, so
// callers use the same function on both evidence and candidate results before
// comparison.
func normalizeGrokWebSearchURL(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	// Fragments distinguish positions within a page rather than the source page
	// itself, so evidence matching omits them while retaining the original returned URL.
	u.Fragment = ""
	if u.Path == "" {
		u.Path = "/"
	}
	return u.String(), true
}

// usableGrokWebSearchTitle returns a trimmed title unless blank, equal to
// rawURL, or parseable as an integer. Rejected values return empty so source
// extraction can try observed title text or a hostname fallback.
func usableGrokWebSearchTitle(title, rawURL string) string {
	title = strings.TrimSpace(title)
	if title == "" || title == rawURL {
		return ""
	}
	if _, err := strconv.Atoi(title); err == nil {
		return ""
	}
	return title
}

// grokWebSearchTitleFromURL derives a lowercased host display title with a
// leading www. removed. Invalid or hostless URLs return rawURL as supplied;
// callers validate source URLs before using this display fallback.
func grokWebSearchTitleFromURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return rawURL
	}
	return strings.TrimPrefix(strings.ToLower(u.Host), "www.")
}
