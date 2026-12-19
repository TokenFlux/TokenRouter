package anthropic

import (
	"encoding/json"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// types.go defines Anthropic Messages wire types and Claude Code system-prompt
// markers used by client attribution, response decoding, and compatible usage
// normalization.
// Content block fields whose wire representation can be either strings or
// structured JSON objects retain json.RawMessage so conversion and replay
// inspection avoid reserializing polymorphic values.
//
// AnthropicUsage, AnthropicCacheCreation, and AnthropicPromptTokensDetails
// capture canonical Messages token counters alongside compatible-provider
// prompt and cache aliases resolved by MergeAnthropicUsage and
// NormalizeStreamUsage before billing. AnthropicStreamEvent and
// AnthropicResponse use optional pointers so stream usage observers distinguish
// message_start envelopes, message_delta updates, and unfinished null stop
// reasons.

// These markers and surface constants identify Claude Code billing attribution,
// entrypoint fields, and classified client categories when request fingerprints
// and client-validation policies inspect Messages headers and system prompts.
const (
	ClaudeCodeBillingHeaderPrefix = "x-anthropic-billing-header"     // billing-attribution system prompt prefix
	ClaudeCodeEntrypointMarker    = "cc_entrypoint="                 // Claude Code entrypoint field marker
	ClaudeCodeClientCLI           = protocol.ClaudeCodeClientCLI     // interactive and remote terminal CLI
	ClaudeCodeClientDesktop       = protocol.ClaudeCodeClientDesktop // Claude Desktop Code and local-agent workspaces
	ClaudeCodeClientVSCode        = protocol.ClaudeCodeClientVSCode  // VS Code and IDE extension harnesses
	ClaudeCodeClientSDK           = protocol.ClaudeCodeClientSDK     // TypeScript, Python, and CLI Agent SDK runners
	ClaudeCodeClientOther         = protocol.ClaudeCodeClientOther   // GitHub Action, MCP, remote, and other official surfaces
)

// ClaudeCodeClientType aliases the persisted protocol client-surface identifier
// for Anthropic client-recognition callers.
type ClaudeCodeClientType = protocol.ClaudeCodeClientType

// AnthropicContentBlock is one block inside a message's content array.
type AnthropicContentBlock struct {
	Type string `json:"type"` // wire block discriminator

	CacheControl *AnthropicCacheControl `json:"cache_control,omitempty"` // optional cache directive

	Text     string `json:"text,omitempty"`     // readable text block content
	Thinking string `json:"thinking,omitempty"` // readable reasoning block text
	// Signature carries opaque reasoning replay data or a trc1 continuity
	// envelope alongside thinking blocks; callers inspect or strip it according
	// to target replay rules.
	Signature string `json:"signature,omitempty"`

	// Source supplies encoded image data when Type is image. A nil source is
	// omitted by the JSON encoder; callers validate the usable image representation.
	Source *AnthropicImageSource `json:"source,omitempty"`

	// ID, Name, and Input describe a tool_use invocation. ID connects later
	// tool_result blocks to this call, Name selects the tool, and Input retains
	// its JSON arguments for conversion or upstream replay.
	ID    string          `json:"id,omitempty"`    // tool invocation identifier
	Name  string          `json:"name,omitempty"`  // invoked tool name
	Input json.RawMessage `json:"input,omitempty"` // JSON tool arguments

	// ToolUseID, Content, and IsError describe a tool_result block. ToolUseID
	// links to the originating call, Content retains its JSON output, and IsError
	// reports whether the tool marked that execution as failed.
	ToolUseID string          `json:"tool_use_id,omitempty"` // originating tool-call identifier
	Content   json.RawMessage `json:"content,omitempty"`     // JSON string or block array
	IsError   bool            `json:"is_error,omitempty"`    // tool execution failure
}

// AnthropicImageSource describes the source data for an image content block.
type AnthropicImageSource struct {
	Type      string `json:"type"`       // base64 source encoding
	MediaType string `json:"media_type"` // image MIME type
	Data      string `json:"data"`       // base64
}

// AnthropicCacheControl represents the Messages API cache_control directive
// attached to tools, system blocks, or message content blocks.
type AnthropicCacheControl struct {
	Type string `json:"type"` // ephemeral cache directive
	// TTL selects "5m" or "1h" when supplied. Omission leaves lifetime selection
	// to the upstream; gateway-generated directives set their TTL when constructed.
	TTL string `json:"ttl,omitempty"` // "5m" or "1h"
}

// AnthropicResponse represents complete Messages output or the initial
// message_start payload supplied before streamed content and final usage arrive.
type AnthropicResponse struct {
	ID      string                  `json:"id"`      // response message identifier
	Type    string                  `json:"type"`    // message response type
	Role    string                  `json:"role"`    // assistant response role
	Content []AnthropicContentBlock `json:"content"` // ordered output blocks
	Model   string                  `json:"model"`   // client-visible model identifier
	// StopReason encodes nil as JSON null while the message is unfinished.
	// A nonnil pointer supplies the completed reason; even an empty pointed-to
	// string is serialized, so callers choose the appropriate protocol value.
	StopReason   *string        `json:"stop_reason"`
	StopSequence *string        `json:"stop_sequence,omitempty"` // matched stopping sequence
	Usage        AnthropicUsage `json:"usage"`                   // reported token buckets
}

// AnthropicPromptTokensDetails contains OpenAI-style prompt details returned
// by some Anthropic-compatible providers.
type AnthropicPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens,omitempty"` // cached prompt tokens
}

// AnthropicUsage holds Messages token counts and compatible-provider prompt aliases.
type AnthropicUsage struct {
	// InputTokens, CacheCreationInputTokens, and CacheReadInputTokens describe
	// the canonical prompt buckets. Compatible providers can also report totals
	// below; MergeAnthropicUsage normalizes their overlapping quantities before billing.
	InputTokens              int `json:"input_tokens"`                // reported input tokens
	OutputTokens             int `json:"output_tokens"`               // generated response tokens
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"` // cache-written prompt tokens
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`     // cache-read prompt tokens
	// CacheCreation preserves reported lifetime buckets. Nil means no lifetime
	// details were supplied; individual pointers retain explicit zero observations.
	CacheCreation *AnthropicCacheCreation `json:"cache_creation,omitempty"`
	// Speed reports the upstream processing mode, such as fast or standard.
	// MergeAnthropicUsage retains a previous observation when this string is blank.
	Speed string `json:"speed,omitempty"`
	// PromptTokens reports total prompt work, while CachedTokens,
	// PromptTokensDetails, and PromptCacheHitTokens can identify cache reads.
	// PromptCacheMissTokens supplies an uncached bucket directly. The merge
	// helpers resolve these aliases before subtracting cached work from a total.
	PromptTokens        int                           `json:"prompt_tokens,omitempty"`         // total prompt tokens
	CachedTokens        int                           `json:"cached_tokens,omitempty"`         // cached prompt tokens
	PromptTokensDetails *AnthropicPromptTokensDetails `json:"prompt_tokens_details,omitempty"` // nested prompt details
	// PromptCacheHitTokens distinguishes an omitted observation from an
	// explicit zero count when MergeAnthropicUsage selects compatible-provider normalization.
	PromptCacheHitTokens *int `json:"prompt_cache_hit_tokens,omitempty"` // observed cache-hit tokens
	// PromptCacheMissTokens is authoritative when present, including zero.
	// MergeAnthropicUsage uses that uncached bucket directly rather than subtracting cache reads again.
	PromptCacheMissTokens *int `json:"prompt_cache_miss_tokens,omitempty"` // observed uncached tokens
	// ServerToolUse records server-side web tool counters reported by compatible providers.
	ServerToolUse *AnthropicServerToolUse `json:"server_tool_use,omitempty"`
}

// AnthropicServerToolUse carries provider-reported server-side tool counters on
// Messages usage payloads. Only tool_search, tool_fetch, and tool_image_search
// count successful operations; web_search_requests and web_fetch_requests can
// include failed attempts and are not treated as billable counts.
type AnthropicServerToolUse struct {
	WebSearchRequests int `json:"web_search_requests,omitempty"` // total search attempts including errors
	WebFetchRequests  int `json:"web_fetch_requests,omitempty"`  // total fetch attempts including errors
	ToolSearch        int `json:"tool_search,omitempty"`         // successful text web searches
	ToolFetch         int `json:"tool_fetch,omitempty"`          // successful webpage fetches
	ToolImageSearch   int `json:"tool_image_search,omitempty"`   // successful image searches
}

// AnthropicCacheCreation retains the independently reported cache-write lifetimes
// used by Messages responses and their streaming usage updates.
type AnthropicCacheCreation struct {
	// Ephemeral5mInputTokens replaces the five-minute bucket when present, including
	// zero when an upstream moves the same writes to another lifetime.
	Ephemeral5mInputTokens *int `json:"ephemeral_5m_input_tokens,omitempty"`
	// Ephemeral1hInputTokens replaces the one-hour bucket when present, including
	// zero when an upstream moves the same writes to another lifetime.
	Ephemeral1hInputTokens *int `json:"ephemeral_1h_input_tokens,omitempty"`
}

// AnthropicStreamEvent is a single SSE event in the Anthropic streaming protocol.
type AnthropicStreamEvent struct {
	Type string `json:"type"` // wire event discriminator

	// Message supplies the initial response in message_start events. A nil
	// message is omitted when this event type carries a block or delta instead.
	Message *AnthropicResponse `json:"message,omitempty"`

	// Index and ContentBlock describe a content_block_start event together.
	// Index also accompanies later block events, while ContentBlock supplies
	// the opening block shape before subsequent deltas fill its content.
	// Index uses a pointer so index zero is serialized while nil omits the
	// field for events that have no associated content-block position.
	Index        *int                   `json:"index,omitempty"`         // content block position
	ContentBlock *AnthropicContentBlock `json:"content_block,omitempty"` // initial block shape

	// Delta supplies incremental block or message information. The payload
	// fields depend on its type, and nil omits it from events without a delta.
	Delta *AnthropicDelta `json:"delta,omitempty"`

	// Usage supplies message_delta observations for stream accounting. A nil
	// pointer omits usage when an event carries no new token-count observation.
	Usage *AnthropicUsage `json:"usage,omitempty"`
}

// AnthropicDelta carries incremental content changes in Messages streaming events.
type AnthropicDelta struct {
	Type string `json:"type,omitempty"` // "text_delta" | "input_json_delta" | "thinking_delta" | "signature_delta"

	// Text supplies a text_delta fragment. Empty strings are omitted when
	// this delta instead carries reasoning, arguments, a signature, or completion information.
	Text string `json:"text,omitempty"`

	// PartialJSON supplies an input_json_delta argument fragment. Consumers
	// concatenate fragments for one tool call before decoding its complete argument object.
	PartialJSON string `json:"partial_json,omitempty"`

	// Thinking supplies a thinking_delta fragment. Consumers accumulate it
	// with reasoning fragments for the same content block in their stream state.
	Thinking string `json:"thinking,omitempty"`

	// Signature supplies a signature_delta fragment. Clients retain the
	// accumulated opaque signature separately from readable reasoning for later conversation replay.
	Signature string `json:"signature,omitempty"`

	// StopReason and StopSequence describe message completion in message_delta.
	// An empty reason is omitted; a nil stopping-sequence pointer is omitted,
	// while a supplied pointer retains even an empty matched sequence.
	StopReason   string  `json:"stop_reason,omitempty"`   // generation stop reason
	StopSequence *string `json:"stop_sequence,omitempty"` // matched stopping sequence
}
