// Package deepseektools defines the DeepSeek tool endpoints TokenRouter serves
// on the vendor's own request and response formats.
//
// DeepSeek publishes these tools outside the chat completions API: OCR accepts
// multipart form data and reports a page count, while Search and Fetch accept a
// JSON object and bill per successful call. None of them selects a model, so a
// tool request names its tool through the endpoint rather than through a model
// field, and the gateway forwards the vendor format unchanged.
package deepseektools

import (
	"strings"
)

// Tool identifies one DeepSeek tool endpoint.
type Tool string

const (
	// ToolOCR extracts text from an uploaded document or image.
	ToolOCR Tool = "ocr"
	// ToolSearch queries DeepSeek's web search index.
	ToolSearch Tool = "search"
	// ToolFetch retrieves one web page as Markdown.
	ToolFetch Tool = "fetch"
	// ToolTTS synthesizes speech from text and returns audio bytes.
	ToolTTS Tool = "tts"
	// ToolASR transcribes one uploaded audio file into text.
	ToolASR Tool = "asr"
)

// Unit names the billable quantity a tool reports.
type Unit string

const (
	// UnitCall bills one successful call, which Search and Fetch use.
	UnitCall Unit = "call"
	// UnitPage bills one processed page, which OCR reports as page_count.
	UnitPage Unit = "page"
	// UnitHour bills audio duration in hours, which ASR reports as duration_ms.
	UnitHour Unit = "hour"
	// UnitCharacter bills synthesized text length, which TTS derives from the
	// submitted text because the vendor returns audio rather than a count.
	UnitCharacter Unit = "character"
)

// Spec describes how one tool is forwarded and billed.
type Spec struct {
	// Tool is the endpoint identity used for routing, logs, and error text.
	Tool Tool
	// UpstreamPath is the vendor path appended to the provider base URL. It keeps
	// the vendor's own spelling so a provider that serves the documented API needs
	// no path translation.
	UpstreamPath string
	// Unit is the quantity this tool bills.
	Unit Unit
	// Multipart reports that the request body is multipart form data, which the
	// handler must not decode as JSON and must forward with its original content type.
	Multipart bool
	// CountField names the JSON response field that reports billable units for a
	// page-billed or duration-billed tool. An empty value bills one call.
	CountField string
	// TextField names the JSON request field holding the text a character-billed
	// tool synthesizes. The vendor returns audio, so the submitted length is the
	// only available quantity.
	TextField string
}

// Specs lists every served tool keyed by its route suffix.
var Specs = map[Tool]Spec{
	ToolOCR: {
		Tool:         ToolOCR,
		UpstreamPath: "/v1/tools/ocr",
		Unit:         UnitPage,
		Multipart:    true,
		CountField:   "page_count",
	},
	ToolSearch: {
		Tool:         ToolSearch,
		UpstreamPath: "/v1/tools/search",
		Unit:         UnitCall,
	},
	ToolFetch: {
		Tool:         ToolFetch,
		UpstreamPath: "/v1/tools/fetch",
		Unit:         UnitCall,
	},
	ToolTTS: {
		Tool:         ToolTTS,
		UpstreamPath: "/v1/tools/tts",
		Unit:         UnitCharacter,
		TextField:    "text",
	},
	ToolASR: {
		Tool:         ToolASR,
		UpstreamPath: "/v1/tools/asr",
		Unit:         UnitHour,
		Multipart:    true,
		CountField:   "duration_ms",
	},
}

// SpecFor returns the specification for a tool and whether it is served. The
// lookup trims surrounding space so a route suffix with stray whitespace still
// resolves, while an unknown tool reports false.
func SpecFor(tool Tool) (Spec, bool) {
	spec, ok := Specs[Tool(strings.TrimSpace(string(tool)))]
	return spec, ok
}

// EndpointPath returns the client path a tool is served on. The client path and
// the vendor path currently coincide, so a proxy or SDK pointed at either form
// reaches the same handler.
func (s Spec) EndpointPath() string {
	return s.UpstreamPath
}
