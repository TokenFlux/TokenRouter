package search

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// alpha.go preserves Alpha Search commands and settings as bounded prompt
// sections and returns source references in first-observed order.

type alphaRequest struct {
	Commands jsontext.Value `json:"commands"`
	Settings jsontext.Value `json:"settings"`
	Input    jsontext.Value `json:"input"`
}

type alphaResult struct {
	Type  string `json:"type"`
	Ref   string `json:"ref_id"`
	URL   string `json:"url"`
	Title string `json:"title,omitzero"`
}

// DecodeAlpha preserves native settings in the prompt even when they do not
// have corresponding tool arguments.
func DecodeAlpha(data []byte, model string) (ir.SearchRequest, []ir.Loss, error) {
	var raw alphaRequest
	req := ir.SearchRequest{Client: protocol.ProtocolAlphaSearch, Model: model}
	if err := json.Unmarshal(data, &raw); err != nil {
		return req, nil, err
	}
	var settings struct {
		ContextSize jsontext.Value `json:"search_context_size"`
		Location    jsontext.Value `json:"user_location"`
	}
	if raw.Settings.Kind() == '{' && json.Unmarshal(raw.Settings, &settings) == nil {
		if settings.ContextSize.Kind() == '"' {
			if err := json.Unmarshal(settings.ContextSize, &req.ContextSize); err != nil {
				return req, nil, err
			}
			req.ContextSize = strings.TrimSpace(req.ContextSize)
		}
		if settings.Location.Kind() == '{' {
			var loc map[string]jsontext.Value
			if json.Unmarshal(settings.Location, &loc) == nil && len(loc) > 0 {
				req.Location = settings.Location
			}
		}
	}
	var b strings.Builder
	_, _ = b.WriteString("Execute this Codex standalone web.run request for another model.\n")
	_, _ = b.WriteString("Use the hosted web_search tool when web/current information is needed.\n")
	_, _ = b.WriteString("Return concise source-backed results. Include titles, URLs, dates, and direct answers when available.\n")
	var losses []ir.Loss
	for _, s := range []struct {
		path, label string
		value       jsontext.Value
		limit       int
	}{
		{"commands", "\nCommands JSON:\n", raw.Commands, 12000},
		{"settings", "\n\nSearch settings JSON:\n", raw.Settings, 4000},
		{"input", "\n\nRecent conversation/input JSON:\n", raw.Input, 8000},
	} {
		if len(s.value) == 0 {
			continue
		}
		_, _ = b.WriteString(s.label)
		if len(s.value) > s.limit {
			_, _ = b.Write(s.value[:s.limit])
			_, _ = b.WriteString("\n...<truncated>")
			losses = append(losses, ir.Loss{Kind: ir.LossSearchInputTruncated, Path: s.path})
		} else {
			_, _ = b.Write(s.value)
		}
	}
	req.Query = b.String()
	return req, losses, nil
}

// EncodeAlpha uses stable reference IDs and keeps an empty answer visible.
func EncodeAlpha(out ir.SearchOutput) ([]byte, error) {
	var result struct {
		Output  string        `json:"output"`
		Results []alphaResult `json:"results,omitempty"`
	}
	result.Output = strings.Join(out.Text, "")
	for i, s := range out.Sources {
		result.Results = append(result.Results, alphaResult{Type: "text_result", Ref: fmt.Sprintf("turn0search%d", i), URL: s.URL, Title: s.Title})
	}
	return json.Marshal(result, json.Deterministic(true))
}
