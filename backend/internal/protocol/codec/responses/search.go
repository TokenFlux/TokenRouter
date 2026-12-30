package responses

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// search.go encodes a hosted search turn and extracts tool evidence from
// buffered Responses or a streaming response with citation events.

type searchTool struct {
	Type        string         `json:"type"`
	Allowed     []string       `json:"allowed_x_handles,omitempty"`
	Excluded    []string       `json:"excluded_x_handles,omitempty"`
	From        string         `json:"from_date,omitzero"`
	To          string         `json:"to_date,omitzero"`
	Images      *bool          `json:"enable_image_understanding,omitzero"`
	Video       *bool          `json:"enable_video_understanding,omitzero"`
	ContextSize string         `json:"search_context_size,omitzero"`
	Location    jsontext.Value `json:"user_location,omitzero"`
}

type searchRequest struct {
	Model   string       `json:"model"`
	Input   any          `json:"input"`
	Tools   []searchTool `json:"tools"`
	Choice  string       `json:"tool_choice,omitzero"`
	Include []string     `json:"include,omitempty"`
	Stream  bool         `json:"stream"`
	Store   bool         `json:"store"`
}

// SearchMode describes the wire features chosen by the operation converter.
type SearchMode struct {
	X      bool
	Stream bool
}

// EncodeSearch uses the same storage policy for both web and X requests.
func EncodeSearch(req ir.SearchRequest, mode SearchMode) ([]byte, error) {
	tool := searchTool{Type: "web_search", ContextSize: req.ContextSize, Location: req.Location}
	body := searchRequest{Model: req.Model, Input: req.Query, Stream: mode.Stream}
	if mode.X {
		tool = searchTool{
			Type: "x_search", Allowed: req.AllowedHandles, Excluded: req.ExcludedHandles,
			From: strings.TrimSpace(req.FromDate), To: strings.TrimSpace(req.ToDate), Images: req.UnderstandImages, Video: req.UnderstandVideo,
		}
		body.Choice = "required"
	}
	if mode.Stream {
		body.Input = []any{map[string]any{"role": "user", "content": []any{map[string]string{"type": "input_text", "text": req.Query}}}}
	} else {
		body.Include = []string{tool.Type + "_call.action.sources"}
	}
	body.Tools = []searchTool{tool}
	return json.Marshal(body, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
}

// DecodeSearch validates the envelope once, then decodes each independent
// item by kind. A malformed sibling cannot suppress valid tool evidence.
func DecodeSearch(body []byte) ir.SearchOutput {
	var raw struct {
		Output []jsontext.Value `json:"output"`
	}
	var out ir.SearchOutput
	if json.Unmarshal(body, &raw) != nil {
		return out
	}
	for _, value := range raw.Output {
		var item struct {
			Type    string         `json:"type"`
			Action  jsontext.Value `json:"action"`
			Content jsontext.Value `json:"content"`
		}
		if json.Unmarshal(value, &item) != nil {
			continue
		}
		switch item.Type {
		case "web_search_call", "x_search_call":
			var action struct {
				Sources []jsontext.Value `json:"sources"`
			}
			if item.Action.Kind() != '{' || json.Unmarshal(item.Action, &action) != nil {
				continue
			}
			for _, rawSource := range action.Sources {
				var source ir.SearchSource
				if json.Unmarshal(rawSource, &source) == nil && source.URL != "" {
					out.Sources = append(out.Sources, source)
				}
			}
		case "message":
			decodeSearchMessage(item.Content, &out)
		}
	}
	return out
}

// Only output_text annotations can contribute citations. URLs embedded in
// the text itself are untrusted, even if they resemble search results.
func decodeSearchMessage(content jsontext.Value, out *ir.SearchOutput) {
	var parts []jsontext.Value
	if content.Kind() != '[' || json.Unmarshal(content, &parts) != nil {
		return
	}
	for _, rawPart := range parts {
		var part struct {
			Type        string           `json:"type"`
			Text        string           `json:"text"`
			Annotations []jsontext.Value `json:"annotations"`
		}
		if json.Unmarshal(rawPart, &part) != nil || part.Type != "output_text" {
			continue
		}
		out.Text = append(out.Text, part.Text)
		for _, rawCitation := range part.Annotations {
			var a struct {
				Type  string `json:"type"`
				URL   string `json:"url"`
				Title string `json:"title"`
			}
			if json.Unmarshal(rawCitation, &a) == nil && (a.Type == "url_citation" || a.Type == "web") && a.URL != "" {
				out.Sources = append(out.Sources, ir.SearchSource{URL: a.URL, Title: a.Title})
			}
		}
	}
}

// DecodeSearchStream tolerates unrelated or malformed notifications while
// preserving citations across deltas and the final snapshot.
func DecodeSearchStream(body []byte) (ir.SearchOutput, error) {
	var out ir.SearchOutput
	var delta strings.Builder
	var completed []string
	seen := map[string]bool{}
	reader := sse.NewReader(bytes.NewReader(body))
	for reader.Scan() {
		var event map[string]any
		if json.Unmarshal(reader.Frame().Data, &event) != nil {
			continue
		}
		switch event["type"] {
		case "response.output_text.delta":
			text, _ := event["delta"].(string)
			_, _ = delta.WriteString(text)
		case "response.completed":
			response, _ := event["response"].(map[string]any)
			items, _ := response["output"].([]any)
			completed = nil
			for _, v := range items {
				item, _ := v.(map[string]any)
				if item["type"] != "message" {
					continue
				}
				parts, _ := item["content"].([]any)
				for _, value := range parts {
					part, _ := value.(map[string]any)
					if part["type"] == "output_text" {
						if s, ok := part["text"].(string); ok {
							completed = append(completed, s)
						}
					}
				}
			}
		}
		collectSearchCitations(event, &out, seen)
	}
	out.Text = completed
	if text := delta.String(); strings.TrimSpace(text) != "" {
		out.Text = []string{text}
	}
	return out, reader.Err()
}

// Citation events may nest a source under an annotation, an item or a
// response. Stable key traversal keeps generated reference IDs repeatable.
func collectSearchCitations(value any, out *ir.SearchOutput, seen map[string]bool) {
	switch v := value.(type) {
	case map[string]any:
		if v["type"] == "url_citation" {
			url, _ := v["url"].(string)
			title, _ := v["title"].(string)
			if url = strings.TrimSpace(url); url != "" && !seen[url] {
				seen[url] = true
				out.Sources = append(out.Sources, ir.SearchSource{URL: url, Title: strings.TrimSpace(title)})
			}
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			collectSearchCitations(v[k], out, seen)
		}
	case []any:
		for _, child := range v {
			collectSearchCitations(child, out, seen)
		}
	}
}
