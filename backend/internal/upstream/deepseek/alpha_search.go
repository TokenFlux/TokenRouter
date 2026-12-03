package deepseek

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// alpha_search.go executes Codex Alpha Search requests against DeepSeek
// API-key providers and counts billable Search and Fetch sub-operations.
// DeepSeek implements Codex's standalone /alpha/search protocol on top of its
// Search and Fetch APIs, billing each successful search query as one Search
// call and each successful page open or in-page find as one Fetch call.
//
// AlphaSearchEndpointURL appends /alpha/search directly to DeepSeek's root URL
// (matching Codex's official base_url="https://api.deepseek.com/" setup) while
// preserving recognized versioned prefixes on custom relays.
// CountAlphaSearchOperations prefers upstream-reported usage.server_tool_use
// counters when present and falls back to correlating request commands with
// non-empty response evidence when the response omits usage metadata.

// AlphaSearchExecutor forwards Codex Alpha Search payloads to DeepSeek.
type AlphaSearchExecutor struct{}

// AlphaSearchEndpointURL resolves DeepSeek's Alpha Search endpoint from base.
// Existing /alpha/search suffixes are preserved, non-empty path prefixes
// receive /alpha/search under that path, and bare roots such as
// https://api.deepseek.com receive /alpha/search directly to match Codex.
func AlphaSearchEndpointURL(base string) string {
	normalized := strings.TrimSpace(base)
	parsed, err := url.Parse(normalized)
	if err != nil {
		trimmed := strings.TrimRight(normalized, "/")
		if strings.HasSuffix(trimmed, "/alpha/search") {
			return trimmed
		}
		return trimmed + "/alpha/search"
	}
	path := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(path, "/alpha/search") {
		path += "/alpha/search"
	}
	parsed.Path = path
	parsed.RawPath = ""
	parsed.Fragment = ""
	return parsed.String()
}

// CountAlphaSearchOperations determines billable DeepSeek Search and Fetch call
// counts from a completed HTTP 200 Alpha Search request and response pair.
//
// When the response explicitly provides usage.server_tool_use (or top-level
// server_tool_use), its nonnegative tool_search, tool_image_search, and
// tool_fetch counters are authoritative. Otherwise, request commands are paired
// with response output: search_query entries count when results is a non-empty
// array, open and find entries count when output or results is non-empty, and
// requests without recognized command arrays fall back to one Search call when
// the response carries non-empty results or output.
func CountAlphaSearchOperations(reqBody, respBody []byte) (searchCalls, fetchCalls int) {
	if len(respBody) == 0 || !gjson.ValidBytes(respBody) {
		return 0, 0
	}
	for _, path := range []string{"usage.server_tool_use", "server_tool_use"} {
		node := gjson.GetBytes(respBody, path)
		if node.Exists() && node.IsObject() {
			searchCount, _ := ParsePositiveToolInt(node.Get("tool_search"), MaxToolOCRPages)
			imageSearchCount, _ := ParsePositiveToolInt(node.Get("tool_image_search"), MaxToolOCRPages)
			fetchCount, _ := ParsePositiveToolInt(node.Get("tool_fetch"), MaxToolOCRPages)
			return searchCount + imageSearchCount, fetchCount
		}
	}

	results := gjson.GetBytes(respBody, "results")
	hasResults := results.IsArray() && len(results.Array()) > 0
	hasOutput := strings.TrimSpace(gjson.GetBytes(respBody, "output").String()) != ""

	if len(reqBody) > 0 && gjson.ValidBytes(reqBody) {
		commands := gjson.GetBytes(reqBody, "commands")
		if commands.IsObject() {
			queryCount := 0
			if sq := commands.Get("search_query"); sq.IsArray() {
				queryCount = len(sq.Array())
			}
			fetchCmdCount := 0
			if openCmds := commands.Get("open"); openCmds.IsArray() {
				fetchCmdCount += len(openCmds.Array())
			}
			if findCmds := commands.Get("find"); findCmds.IsArray() {
				fetchCmdCount += len(findCmds.Array())
			}
			if queryCount > 0 || fetchCmdCount > 0 {
				if queryCount > 0 && hasResults {
					searchCalls = queryCount
				}
				if fetchCmdCount > 0 && (hasOutput || hasResults) {
					fetchCalls = fetchCmdCount
				}
				return searchCalls, fetchCalls
			}
		}
	}

	if hasResults || hasOutput {
		return 1, 0
	}
	return 0, 0
}

// Execute forwards one sanitized Codex Alpha Search request to a DeepSeek
// provider, delivering buffered JSON through sink and populating billable
// SearchCount and FetchCount from CountAlphaSearchOperations. Non-2xx statuses
// return HTTPError for gateway failover handling without writing to sink.
func (AlphaSearchExecutor) Execute(
	ctx context.Context,
	target *ToolTarget,
	reqBody []byte,
	requestedModel string,
	upstreamModel string,
	sink upstream.OutputSink,
) (result ToolResult, failure error) {
	defer func() { result.Finish(ctx, failure) }()
	if target == nil || target.Do == nil || strings.TrimSpace(target.URL) == "" {
		return result, errors.New("DeepSeek alpha search target is not configured")
	}
	result, err := executeBufferedToolRequest(
		ctx,
		target,
		reqBody,
		sink,
		requestedModel,
		"application/json",
		"application/json",
		func(_ http.Header, respBody []byte) error {
			trimmed := bytes.TrimSpace(respBody)
			if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) {
				return errors.New("DeepSeek alpha search returned invalid JSON")
			}
			doc := gjson.ParseBytes(trimmed)
			if !doc.IsObject() || hasJSONErrorField(doc) {
				return errors.New("DeepSeek alpha search returned an error payload")
			}
			return nil
		},
		func(respBody []byte, out *ToolResult) {
			out.SearchCount, out.FetchCount = CountAlphaSearchOperations(reqBody, respBody)
		},
	)
	if result.Served {
		result.Model = requestedModel
		if upstreamModel != "" {
			result.UpstreamModel = upstreamModel
		}
	}
	return result, err
}
