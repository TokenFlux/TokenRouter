package search

import (
	"context"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/searchtools"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/search/contract"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	xai "github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// standalone_search.go builds Grok Web and X search bodies and converts
// extracted sources into search results.

// NormalizeMaxResults applies the same boundary to prompts and results.
func NormalizeMaxResults(n int) int { return convert.NormalizeGrokWebSearchMaxResults(n) }

// GrokStandaloneSearchModel resolves the current runtime default through Grok
// text-model rules.
func GrokStandaloneSearchModel() string {
	return xai.ResolveDefaultTextModel(xai.RuntimeDefaultTextModel())
}

// GrokStandaloneSearchBody encodes the selected search operation and
// attaches the actual protocol pair to this attempt before transport.
func GrokStandaloneSearchBody(ctx context.Context, request searchtools.StandaloneRequest, model string, maxResults int, isX bool) ([]byte, error) {
	req := ir.SearchRequest{Client: protocol.ProtocolWebSearch, Model: xai.ResolveDefaultTextModel(model), Query: request.Query, Limit: maxResults}
	if isX {
		req.Client = protocol.ProtocolXSearch
		req.Query = strings.TrimSpace(req.Query)
		if req.Query == "" {
			req.Query = strings.TrimSpace(request.Input)
		}
		if request.MaxResults != nil {
			req.Limit = *request.MaxResults
		}
		req.AllowedHandles = request.AllowedXHandles
		req.ExcludedHandles = request.ExcludedXHandles
		req.FromDate = request.FromDate
		req.ToDate = request.ToDate
		req.UnderstandImages = request.EnableImageUnderstanding
		req.UnderstandVideo = request.EnableVideoUnderstanding
	}
	body, err := convert.EncodeSearch(req)
	if err == nil {
		upstream.ObserveResponsesOperation(ctx, req.Client, "grok", nil)
	}
	return body, err
}

// GrokStandaloneSearchResponse combines query with extracted upstream sources
// converted to public result fields. maxResults is passed to source
// extraction, which controls accepted sources and their truncation before this
// adapter copies them.
func GrokStandaloneSearchResponse(query string, response []byte, maxResults int) *contract.SearchResponse {
	return &contract.SearchResponse{Query: query, Results: projectStandaloneSearchResults(convert.ExtractGrokWebSearchSources(response, maxResults))}
}

// projectStandaloneSearchResults converts source records to public URL, title,
// snippet, and age values. Nil input returns nil; other inputs receive a new
// result slice with scalar strings copied.
func projectStandaloneSearchResults(in []ir.SearchSource) []contract.SearchResult {
	if in == nil {
		return nil
	}
	out := make([]contract.SearchResult, len(in))
	for i, v := range in {
		out[i] = contract.SearchResult{URL: v.URL, Title: v.Title, Snippet: v.Snippet, PageAge: v.PageAge}
	}
	return out
}
