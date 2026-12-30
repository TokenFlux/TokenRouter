package ir

import (
	"encoding/json/jsontext"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// search.go separates a hosted search from a general conversation. Only
// explicit tool sources and citations can authorize a standalone result.

// SearchRequest represents one independent search, including explicit
// negative filter flags. Alpha commands are rendered before transmission.
type SearchRequest struct {
	Client           protocol.ProtocolID
	Model            string
	Query            string
	Limit            int
	AllowedHandles   []string
	ExcludedHandles  []string
	FromDate         string
	ToDate           string
	UnderstandImages *bool
	UnderstandVideo  *bool
	ContextSize      string
	Location         jsontext.Value
}

// SearchSource preserves the spelling of an observed URL. Generated titles
// and snippets can be joined to this evidence without introducing new URLs.
type SearchSource struct {
	URL     string `json:"url"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
	PageAge string `json:"page_age,omitempty"`
}

// SearchOutput keeps natural-language answers separate from evidence,
// including when the answer itself is formatted as a JSON document.
type SearchOutput struct {
	Text    []string
	Sources []SearchSource
}
