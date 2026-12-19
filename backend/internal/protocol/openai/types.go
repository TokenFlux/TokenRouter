package openai

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

// types.go defines OpenAI Responses wire types and JSON codecs for polymorphic
// tool declarations, tool_search_call arguments, and usage aliases.
// Responses payloads carry string shorthand custom-tool declarations and
// object-valued tool_search_call arguments. Custom UnmarshalJSON and
// MarshalJSON methods normalize those wire forms into typed strings and values
// without rejecting valid upstream variations.
//
// Usage decoding reconciles canonical Responses counters, compatible Chat
// aliases, and nested cache details through OpenAIUsageFromGJSON and
// normalizeResponsesCacheUsage. Explicit nested zero counts take precedence
// over positive top-level aliases, while zero canonical totals fall back to
// nonzero Chat counts so stream accumulators, buffered readers, and prompt-cache
// helpers share consistent typed observations.

// Text protocol values, Codex headers, and fingerprint modes stay consistent
// across protocol exchange adapters, gateway routing, and WebSocket pools.
const (
	TextProtocolChatCompletions TextProtocol = "chat_completions" // Chat-compatible text endpoint
	TextProtocolResponses       TextProtocol = "responses"        // Responses text endpoint

	// Codex routing and continuation headers exchanged on HTTP and WebSocket turns.
	CodexTurnStateHeader   = "x-codex-turn-state"   // opaque continuation state header
	CodexRoutingHintHeader = "x-codex-routing-hint" // advisory model/tier routing hint header

	// Codex fingerprint modes shared between provider configuration and WebSocket
	// pool identity preparation.
	CodexFingerprintOff    = "off"    // disable stable installation identity
	CodexFingerprintDevice = "device" // bind installation device identity
)

// ResponsesContentPart represents supported text, image, and file parts in
// Responses messages.
type ResponsesContentPart struct {
	Type     string `json:"type"`                // typed content part discriminator
	Text     string `json:"text,omitempty"`      // input or output text
	ImageURL string `json:"image_url,omitempty"` // image URL or data URI

	Filename string `json:"filename,omitempty"`  // attached file display name
	FileData string `json:"file_data,omitempty"` // attached file data URI
	FileID   string `json:"file_id,omitempty"`   // upstream uploaded file identity
}

// ResponsesTool represents supported function, namespace, search, and client
// tool declaration fields.
type ResponsesTool struct {
	Type        string          `json:"type"`                  // Responses tool kind discriminator
	Name        string          `json:"name,omitempty"`        // declared client tool name
	Description string          `json:"description,omitempty"` // model-visible tool usage description
	Parameters  json.RawMessage `json:"parameters,omitempty"`  // raw function parameter schema
	// Strict uses pointer presence so an explicit false selection remains
	// serialized; nil omits the setting from the declaration.
	Strict *bool `json:"strict,omitempty"` // optional strict-schema selection

	// Tools and Children carry alternate namespace child-tool declaration
	// slices; JSON encoding retains whichever non-empty child collection the
	// caller populated on the namespace tool.
	Tools    []ResponsesTool `json:"tools,omitempty"`    // primary namespace child declarations
	Children []ResponsesTool `json:"children,omitempty"` // alternate namespace child declarations

	// permitted X account handles
	// AllowedXHandles and ExcludedXHandles filter x_search accounts, while
	// FromDate and ToDate bound its dates. EnableImageUnderstanding and
	// EnableVideoUnderstanding select supported media interpretation on that tool.
	AllowedXHandles []string `json:"allowed_x_handles,omitempty"`
	// excluded X account handles
	ExcludedXHandles []string `json:"excluded_x_handles,omitempty"`
	FromDate         string   `json:"from_date,omitempty"` // search lower date bound
	ToDate           string   `json:"to_date,omitempty"`   // search upper date bound
	// optional image analysis selection
	// EnableImageUnderstanding and EnableVideoUnderstanding keep explicit false
	// when their pointers are supplied. Nil omits the corresponding media setting
	// from the tool, leaving its upstream default unspecified here.
	EnableImageUnderstanding *bool `json:"enable_image_understanding,omitempty"`
	// optional video analysis selection
	EnableVideoUnderstanding *bool `json:"enable_video_understanding,omitempty"`
}

// ResponsesResponse represents the typed buffered response and terminal
// lifecycle snapshot inspected by OpenAI and Grok response readers.
type ResponsesResponse struct {
	// Store reports the storage policy when the adapter knows it. Nil omits
	// the field for responses whose upstream storage behavior is unspecified.
	Store  *bool  `json:"store,omitempty"`
	ID     string `json:"id"`     // upstream response object identity
	Object string `json:"object"` // response object kind label
	// CreatedAt remains present even when zero. The Responses event fixtures
	// check this required timestamp key during struct serialization and event
	// round trips.
	CreatedAt   int64             `json:"created_at"`             // Unix creation time in seconds
	Model       string            `json:"model"`                  // response model identity string
	Status      string            `json:"status"`                 // reported response lifecycle status
	Output      []ResponsesOutput `json:"output"`                 // ordered Responses output items
	Usage       *ResponsesUsage   `json:"usage,omitempty"`        // optional reported token usage
	ServiceTier string            `json:"service_tier,omitempty"` // reported upstream service tier

	// optional incomplete response explanation
	IncompleteDetails *ResponsesIncompleteDetails `json:"incomplete_details,omitempty"`

	Error *ResponsesError `json:"error,omitempty"` // optional failed response explanation
}

// ResponsesError carries a failed response's code, message, and optional
// diagnostic fields.
type ResponsesError struct {
	Code       string `json:"code"`                  // upstream error category code
	Type       string `json:"type,omitempty"`        // optional error type label
	Message    string `json:"message"`               // upstream error message text
	StatusCode int    `json:"status_code,omitempty"` // upstream HTTP status observation
}

// ResponsesIncompleteDetails carries the reported reason for an incomplete
// Responses result.
type ResponsesIncompleteDetails struct {
	Reason string `json:"reason"` // incomplete response reason label
}

// ResponsesOutput represents the known message, reasoning, search, and
// tool-call output fields in buffered responses and decoded stream events.
type ResponsesOutput struct {
	// Type selects the tool_search_call MarshalJSON and UnmarshalJSON codec
	// alongside ordinary struct fields for message, reasoning, and tool items.
	Type string `json:"type"` // output item kind discriminator

	ID string `json:"id,omitempty"` // upstream output item identity
	// Role, Content, and Status describe assistant message output items, pairing
	// speaker identity and typed content parts with optional upstream completion status.
	Role    string                 `json:"role,omitempty"`    // message output speaker role
	Content []ResponsesContentPart `json:"content,omitempty"` // typed message output parts
	Status  string                 `json:"status,omitempty"`  // output item lifecycle status

	// EncryptedContent and Summary describe reasoning output items, pairing
	// opaque replay ciphertext for continuation turns with visible summary text
	// blocks for downstream readers.
	EncryptedContent string             `json:"encrypted_content,omitempty"` // opaque reasoning replay data
	Summary          []ResponsesSummary `json:"summary,omitempty"`           // reasoning summary text blocks

	// CallID, Name, Namespace, and Arguments describe tool invocations: CallID
	// correlates results, Name and Namespace identify the tool, and Arguments
	// stores string parameters or raw discovery argument JSON for MarshalJSON.
	CallID    string `json:"call_id,omitempty"`   // tool result correlation identity
	Name      string `json:"name,omitempty"`      // called client tool name
	Arguments string `json:"arguments,omitempty"` // serialized tool argument text
	Namespace string `json:"namespace,omitempty"` // called tool namespace identity

	Input string `json:"input,omitempty"` // freeform custom tool input

	Action *WebSearchAction `json:"action,omitempty"` // optional hosted search action
}

// WebSearchAction carries the kind and query of a hosted web-search action.
type WebSearchAction struct {
	Type  string `json:"type,omitempty"`  // hosted search action kind
	Query string `json:"query,omitempty"` // primary hosted search query
}

// ResponsesSummary represents one typed plaintext block in a reasoning
// summary.
type ResponsesSummary struct {
	Type string `json:"type"` // reasoning summary block kind
	Text string `json:"text"` // reasoning summary text value
}

// ResponsesUsage represents token counts after Responses and Chat usage alias
// decoding.
type ResponsesUsage struct {
	// InputTokens and OutputTokens prefer canonical counts. UnmarshalJSON reads
	// nonzero prompt/completion aliases when the corresponding canonical count
	// is zero, including an explicitly supplied zero.
	InputTokens  int `json:"input_tokens"`  // total input token count
	OutputTokens int `json:"output_tokens"` // total output token count
	// TotalTokens retains a nonzero supplied aggregate. UnmarshalJSON recomputes
	// zero from the selected input and output counts after resolving their aliases.
	TotalTokens int `json:"total_tokens"` // reported aggregate token count
	// CacheCreationInputTokens is normalized by UnmarshalJSON. Present nested
	// cache-write or creation counts take precedence over top-level aliases,
	// including explicit zero.
	// selected cache creation token count
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`

	// optional input usage breakdown
	InputTokensDetails *ResponsesInputTokensDetails `json:"input_tokens_details,omitempty"`
	// optional output usage breakdown
	OutputTokensDetails *ResponsesOutputTokensDetails `json:"output_tokens_details,omitempty"`
}

// ResponsesInputTokensDetails represents cached, audio, and cache-write input
// token observations.
type ResponsesInputTokensDetails struct {
	CacheWriteDetails *CacheWriteTokensDetails `json:"cache_write_tokens_details,omitempty"` // upstream TTL write counters
	CachedTokens      int                      `json:"cached_tokens,omitempty"`              // cache-read input token count
	AudioTokens       int                      `json:"audio_tokens,omitempty"`               // audio input token count
	// cache-creation input token count
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	CacheWriteTokens    int `json:"cache_write_tokens,omitempty"` // cache-write input token count
}

// ResponsesOutputTokensDetails represents reasoning, audio, and prediction
// output token observations.
type ResponsesOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens,omitempty"` // reasoning output token count
	AudioTokens     int `json:"audio_tokens,omitempty"`     // audio output token count
	// accepted prediction token count
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens,omitempty"`
	// rejected prediction token count
	RejectedPredictionTokens int `json:"rejected_prediction_tokens,omitempty"`
}

// ResponsesStreamEvent represents decoded lifecycle, delta, tool, reasoning,
// and error fields observed on Responses SSE frames.
type ResponsesStreamEvent struct {
	Type string `json:"type"` // Responses stream event discriminator

	// Response and Usage carry terminal response snapshots and usage observations;
	// UsageAccumulator.ObserveResponsesEvent prefers a present Response.Usage
	// over the top-level Usage alias on terminal frames.
	Response *ResponsesResponse `json:"response,omitempty"` // optional response lifecycle snapshot
	Usage    *ResponsesUsage    `json:"usage,omitempty"`    // optional terminal usage alias

	Item *ResponsesOutput `json:"item,omitempty"` // optional output lifecycle item

	OutputIndex  int    `json:"output_index,omitempty"`  // output item position index
	ContentIndex int    `json:"content_index,omitempty"` // message content part index
	Delta        string `json:"delta,omitempty"`         // incremental text or argument fragment
	Text         string `json:"text,omitempty"`          // completed text event value
	ItemID       string `json:"item_id,omitempty"`       // associated output item identity

	CallID    string `json:"call_id,omitempty"`   // associated tool call identity
	Name      string `json:"name,omitempty"`      // associated tool function name
	Arguments string `json:"arguments,omitempty"` // completed function argument text
	Input     string `json:"input,omitempty"`     // completed custom tool input

	SummaryIndex int `json:"summary_index,omitempty"` // reasoning summary part index

	Part *ResponsesContentPart `json:"part,omitempty"` // optional content or summary part

	Code  string `json:"code,omitempty"`  // stream error category code
	Param string `json:"param,omitempty"` // stream error parameter name

	SequenceNumber int `json:"sequence_number,omitempty"` // stream event sequence index
}

// TextProtocol identifies the Chat or Responses endpoint used for a text
// exchange.
type TextProtocol string

// UnmarshalJSON accepts a JSON string as a custom-tool name and otherwise
// decodes the supported object fields. JSON null also succeeds in the string
// path and produces an empty-name custom tool. Object decoding publishes
// temporary state after success; errors retain the previous receiver.
func (t *ResponsesTool) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		*t = ResponsesTool{Type: "custom", Name: name}
		return nil
	}
	// alias exposes tool fields while preventing recursive ResponsesTool JSON
	// decoding.
	type alias ResponsesTool
	// A failed string decode can still be a valid object declaration. Decode
	// that alternate shape into temporary fields before replacing the receiver.
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*t = ResponsesTool(a)
	return nil
}

// MarshalJSON encodes tool_search_call as a client-executed discovery call and
// otherwise uses the ordinary item fields. The specialized object carries
// type, ID, call ID, arguments, and optional status; other modeled fields are
// outside that shape. Argument text is interpreted by
// ToolSearchCallArgumentsJSON.
//
// That interpretation keeps valid trimmed JSON as a value, uses an object for
// blank text, and quotes invalid text. Function calls retain string arguments
// through ordinary encoding, keeping function and discovery argument shapes
// distinct when ResponsesResponse values are marshaled.
func (o ResponsesOutput) MarshalJSON() ([]byte, error) {
	// responsesOutputAlias exposes output fields while bypassing the custom item
	// JSON codec.
	type responsesOutputAlias ResponsesOutput
	// Only discovery calls convert argument text to a JSON value. Ordinary
	// function items keep string arguments and the default typed output fields.
	if o.Type != "tool_search_call" {
		return json.Marshal(responsesOutputAlias(o))
	}
	m := map[string]any{
		"type":      o.Type,
		"id":        o.ID,
		"call_id":   o.CallID,
		"execution": "client",
		"arguments": ToolSearchCallArgumentsJSON(o.Arguments),
	}
	if o.Status != "" {
		m["status"] = o.Status
	}
	return json.Marshal(m)
}

// ToolSearchCallArgumentsJSON encodes discovery arguments as a JSON value.
// Blank text becomes an empty object, any valid trimmed JSON value stays raw,
// and invalid JSON becomes a quoted string of the supplied text.
func ToolSearchCallArgumentsJSON(arguments string) json.RawMessage {
	trimmed := strings.TrimSpace(arguments)
	if trimmed == "" {
		return json.RawMessage(`{}`)
	}
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	// A string encoder has no unsupported-value or cycle error path. Quoting
	// this text yields valid JSON even when the attempted raw argument value is invalid.
	fallback, _ := json.Marshal(arguments)
	return fallback
}

// UnmarshalJSON decodes an output item and accepts object-valued arguments for
// tool_search_call. Other item types use the ordinary string field decoding.
// Successful decoding replaces the receiver; failures before publication
// retain its prior value, and missing or null discovery arguments remain
// empty.
//
// The discovery path temporarily removes arguments before decoding the
// remaining typed fields. It stores a supplied JSON string as decoded text and
// stores any other argument value as raw JSON text. Numeric token spelling
// stays in that text until specialized marshaling; later encoding can compact
// whitespace and escape strings. A decoded string that itself spells valid
// JSON is subsequently emitted as that inner value, because Arguments retains
// text rather than the source token kind. Unknown output-item fields remain
// outside the typed representation.
func (o *ResponsesOutput) UnmarshalJSON(data []byte) error {
	// responsesOutputAlias exposes output fields while bypassing the custom item
	// JSON codec.
	type responsesOutputAlias ResponsesOutput

	var kind struct {
		Type string `json:"type"` // output item discriminator
	}
	if err := json.Unmarshal(data, &kind); err != nil {
		return err
	}
	if kind.Type != "tool_search_call" {
		var decoded responsesOutputAlias
		if err := json.Unmarshal(data, &decoded); err != nil {
			return err
		}
		*o = ResponsesOutput(decoded)
		return nil
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// Decode the surrounding typed fields separately because discovery arguments
	// can be objects that would fail ordinary string-field decoding for functions.
	arguments, hasArguments := fields["arguments"]
	delete(fields, "arguments")
	normalized, err := json.Marshal(fields)
	if err != nil {
		return err
	}

	var decoded responsesOutputAlias
	if err := json.Unmarshal(normalized, &decoded); err != nil {
		return err
	}
	*o = ResponsesOutput(decoded)
	if !hasArguments || string(arguments) == "null" {
		return nil
	}

	var argumentString string
	if err := json.Unmarshal(arguments, &argumentString); err == nil {
		o.Arguments = argumentString
	} else {
		// The parsed value is valid JSON of another type. Retain its bytes as
		// text so specialized discovery encoding can recover its value shape.
		o.Arguments = string(arguments)
	}
	return nil
}

// UnmarshalJSON decodes inclusive Responses usage and compatible Chat names.
// Canonical nonzero input/output values win; zero values permit their existing
// Chat aliases. Cache selectors share raw-accounting precedence, including
// authoritative nested zero values and supported top-level cache aliases.
//
// Decode into a temporary value before replacing the receiver so malformed
// typed fields cannot leave partially changed usage. Detail objects retain
// their non-cache categories, while overlapping cache-write aliases converge
// on one selected count. A zero total is derived after normalization, including
// prompt totals recovered from explicit DeepSeek hit/miss observations.
func (u *ResponsesUsage) UnmarshalJSON(data []byte) error {
	// responsesUsageAlias exposes wire fields without recursively invoking this
	// compatibility decoder while validating the supplied typed JSON values.
	type responsesUsageAlias ResponsesUsage
	var decoded struct {
		responsesUsageAlias                                   // canonical Responses usage fields
		PromptTokens            int                           `json:"prompt_tokens"`             // compatible inclusive prompt count
		CompletionTokens        int                           `json:"completion_tokens"`         // compatible generated token count
		PromptTokensDetails     *ResponsesInputTokensDetails  `json:"prompt_tokens_details"`     // compatible input detail object
		CompletionTokensDetails *ResponsesOutputTokensDetails `json:"completion_tokens_details"` // compatible output detail object
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	value := ResponsesUsage(decoded.responsesUsageAlias)
	if counters, ok := OpenAIUsageFromGJSON(gjson.ParseBytes(data)); ok {
		// Keep typed client totals aligned with raw accounting, including independent
		// reasoning reported through the total gap rather than the output bucket.
		value.InputTokens = counters.InputTokens
		value.OutputTokens = counters.OutputTokens
	}
	if value.InputTokensDetails == nil {
		value.InputTokensDetails = decoded.PromptTokensDetails
	}
	if value.OutputTokensDetails == nil {
		value.OutputTokensDetails = decoded.CompletionTokensDetails
	}
	normalizeResponsesCacheUsage(gjson.ParseBytes(data), &value)
	if value.TotalTokens == 0 {
		value.TotalTokens = value.InputTokens + value.OutputTokens
	}
	*u = value
	return nil
}
