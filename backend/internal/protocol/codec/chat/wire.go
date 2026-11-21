package chat

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// wire.go defines private OpenAI Chat Completions JSON wire structures,
// deterministic JSON v2 encoding helpers, data-URI media parsers, and Extra
// member preservation containers for the chat codec package. Keeping wire
// schemas private to this package prevents protocol-specific JSON shapes from
// leaking into ir or cross-protocol callers.
//
// Each wire object embeds a map[string]jsontext.Value fallback tagged with
// json:",embed" so unmodeled vendor extensions survive same-protocol round
// trips as raw bytes without float64 numeric coercion or HTML escaping. Request
// and response decoders accept invalid UTF-8 inside JSON strings while keeping
// json/v2 duplicate-key rejection enabled across every nested object, and
// restoreOrDropExtra writes unknown members back only when Extra.Origin matches
// OpenAI Chat Completions.

const (
	// chatObjectCompletion and chatObjectChunk identify the canonical OpenAI
	// object discriminators written on buffered and streaming Chat responses.
	chatObjectCompletion = "chat.completion"       // non-streaming completion object tag
	chatObjectChunk      = "chat.completion.chunk" // streaming chunk object tag

	// defaultResponseSchemaName supplies a valid identifier when a cross-protocol
	// json_schema OutputFormat arrives without a schema name.
	defaultResponseSchemaName = "response_schema" // fallback json_schema wrapper name

	// toolMediaAttributionFmt formats the synthetic user text part prepended
	// ahead of tool-result images relocated out of role="tool" messages.
	toolMediaAttributionFmt = "[Tool output media for call %s]" // call attribution marker
)

// Codec implements client-side and upstream-side protocol encoding and decoding
// for OpenAI Chat Completions (protocol.ProtocolOpenAIChatCompletions).
type Codec struct{}

// wireInboundRequest decodes a Chat Completions request while keeping raw tool
// bytes available for lossless hosted-tool OpaqueItem capture.
type wireInboundRequest struct {
	Model               string                    `json:"model"`                          // target model identifier
	Messages            []wireMessage             `json:"messages"`                       // ordered conversation turns
	Tools               []jsontext.Value          `json:"tools,omitzero"`                 // raw tool declaration objects
	Functions           []wireFunction            `json:"functions,omitzero"`             // legacy function declarations
	ToolChoice          jsontext.Value            `json:"tool_choice,omitzero"`           // string or object tool choice
	FunctionCall        jsontext.Value            `json:"function_call,omitzero"`         // legacy function_call choice
	ParallelToolCalls   *bool                     `json:"parallel_tool_calls,omitzero"`   // parallel tool-call toggle
	MaxCompletionTokens *int64                    `json:"max_completion_tokens,omitzero"` // preferred output token cap
	MaxTokens           *int64                    `json:"max_tokens,omitzero"`            // legacy output token cap
	Temperature         *float64                  `json:"temperature,omitzero"`           // sampling temperature
	TopP                *float64                  `json:"top_p,omitzero"`                 // nucleus sampling mass
	Seed                *int64                    `json:"seed,omitzero"`                  // deterministic sampling seed
	FrequencyPenalty    *float64                  `json:"frequency_penalty,omitzero"`     // frequency penalty
	PresencePenalty     *float64                  `json:"presence_penalty,omitzero"`      // presence penalty
	N                   *int64                    `json:"n,omitzero"`                     // candidate completion count
	Stop                jsontext.Value            `json:"stop,omitzero"`                  // string or array stop sequences
	ReasoningEffort     string                    `json:"reasoning_effort,omitzero"`      // top-level reasoning effort
	Reasoning           *wireReasoning            `json:"reasoning,omitzero"`             // nested reasoning effort object
	ResponseFormat      *wireResponseFormat       `json:"response_format,omitzero"`       // structured output format
	Stream              bool                      `json:"stream,omitzero"`                // SSE streaming flag
	StreamOptions       *wireStreamOptions        `json:"stream_options,omitzero"`        // streaming usage options
	ServiceTier         string                    `json:"service_tier,omitzero"`          // requested processing tier
	PromptCacheKey      string                    `json:"prompt_cache_key,omitzero"`      // prompt cache routing key
	User                string                    `json:"user,omitzero"`                  // end-user identifier
	Metadata            *wireMetadata             `json:"metadata,omitzero"`              // request metadata wrapper
	SessionID           string                    `json:"session_id,omitzero"`            // session continuity identifier
	ConversationID      string                    `json:"conversation_id,omitzero"`       // conversation identifier
	Store               *bool                     `json:"store,omitzero"`                 // completion storage toggle
	Unknown             map[string]jsontext.Value `json:",embed"`                         // unmodeled top-level members
}

// wireOutRequest serializes a normalized OpenAI Chat Completions request body.
type wireOutRequest struct {
	Model               string                    `json:"model"`                          // target model identifier
	Messages            []wireMessage             `json:"messages"`                       // legalized conversation turns
	Tools               []jsontext.Value          `json:"tools,omitzero"`                 // serialized tool declarations
	ToolChoice          jsontext.Value            `json:"tool_choice,omitzero"`           // serialized tool selection rule
	ParallelToolCalls   *bool                     `json:"parallel_tool_calls,omitzero"`   // parallel tool-call toggle
	MaxCompletionTokens *int64                    `json:"max_completion_tokens,omitzero"` // maximum completion tokens
	Temperature         *float64                  `json:"temperature,omitzero"`           // sampling temperature
	TopP                *float64                  `json:"top_p,omitzero"`                 // nucleus sampling probability
	Seed                *int64                    `json:"seed,omitzero"`                  // deterministic sampling seed
	FrequencyPenalty    *float64                  `json:"frequency_penalty,omitzero"`     // frequency penalty
	PresencePenalty     *float64                  `json:"presence_penalty,omitzero"`      // presence penalty
	N                   *int64                    `json:"n,omitzero"`                     // candidate count
	Stop                []string                  `json:"stop,omitzero"`                  // stop sequences array
	ReasoningEffort     string                    `json:"reasoning_effort,omitzero"`      // normalized reasoning effort
	ResponseFormat      *wireResponseFormat       `json:"response_format,omitzero"`       // structured output format
	Stream              bool                      `json:"stream,omitzero"`                // SSE streaming flag
	StreamOptions       *wireStreamOptions        `json:"stream_options,omitzero"`        // streaming usage options
	ServiceTier         string                    `json:"service_tier,omitzero"`          // requested processing tier
	PromptCacheKey      string                    `json:"prompt_cache_key,omitzero"`      // prompt cache routing key
	User                string                    `json:"user,omitzero"`                  // end-user identifier
	Metadata            *wireMetadata             `json:"metadata,omitzero"`              // metadata.user_id wrapper
	SessionID           string                    `json:"session_id,omitzero"`            // session continuity identifier
	ConversationID      string                    `json:"conversation_id,omitzero"`       // conversation identifier
	Store               *bool                     `json:"store,omitzero"`                 // completion storage toggle
	Unknown             map[string]jsontext.Value `json:",embed"`                         // preserved same-origin Extra members
}

// wireStreamOptions represents Chat stream_options settings.
type wireStreamOptions struct {
	IncludeUsage *bool                     `json:"include_usage,omitzero"` // emit final usage-only chunk
	Unknown      map[string]jsontext.Value `json:",embed"`                 // unmodeled stream_options members
}

// wireMetadata represents Chat request metadata carrying an optional user_id.
type wireMetadata struct {
	UserID  string                    `json:"user_id,omitzero"` // nested metadata user identifier
	Unknown map[string]jsontext.Value `json:",embed"`           // unmodeled metadata members
}

// wireReasoning represents the compatible nested reasoning configuration object on Chat requests.
type wireReasoning struct {
	Effort  string                    `json:"effort,omitzero"`  // nested reasoning effort label
	Summary string                    `json:"summary,omitzero"` // optional reasoning summary mode
	Unknown map[string]jsontext.Value `json:",embed"`           // unmodeled nested reasoning members
}

// wireResponseFormat represents Chat structured output configuration.
type wireResponseFormat struct {
	Type       string                    `json:"type"`                 // text, json_object, or json_schema
	JSONSchema *wireJSONSchemaSpec       `json:"json_schema,omitzero"` // nested schema wrapper when type is json_schema
	Unknown    map[string]jsontext.Value `json:",embed"`               // unmodeled response_format members
}

// wireJSONSchemaSpec represents the nested json_schema definition inside response_format.
type wireJSONSchemaSpec struct {
	Name    string                    `json:"name"`            // schema identifier
	Schema  jsontext.Value            `json:"schema,omitzero"` // raw JSON Schema object
	Strict  *bool                     `json:"strict,omitzero"` // strict schema adherence flag
	Unknown map[string]jsontext.Value `json:",embed"`          // unmodeled json_schema members
}

// wireMessage represents one message entry in a Chat Completions request or buffered response.
type wireMessage struct {
	Role             string                    `json:"role"`                       // speaker role label
	Content          jsontext.Value            `json:"content,omitzero"`           // string, part array, or explicit null
	ReasoningContent *string                   `json:"reasoning_content,omitzero"` // primary plaintext reasoning field
	Reasoning        *string                   `json:"reasoning,omitzero"`         // compatible fallback reasoning alias
	Refusal          string                    `json:"refusal,omitzero"`           // assistant safety refusal text
	Name             string                    `json:"name,omitzero"`              // legacy function-role or speaker name
	ToolCalls        []wireToolCall            `json:"tool_calls,omitzero"`        // assistant tool call invocations
	FunctionCall     *wireFunctionCall         `json:"function_call,omitzero"`     // legacy single function call
	ToolCallID       string                    `json:"tool_call_id,omitzero"`      // correlated call ID on role="tool"
	Annotations      []wireAnnotation          `json:"annotations,omitzero"`       // citation annotations on assistant messages
	Unknown          map[string]jsontext.Value `json:",embed"`                     // unmodeled message members
}

// wireContentPart represents one typed element inside an array-valued Chat message content field.
type wireContentPart struct {
	Type        string                    `json:"type"`                 // text, image_url, input_audio, file, or refusal
	Text        string                    `json:"text,omitzero"`        // text payload when type is text
	Refusal     string                    `json:"refusal,omitzero"`     // refusal payload when type is refusal
	ImageURL    jsontext.Value            `json:"image_url,omitzero"`   // object or string URL when type is image_url
	InputAudio  *wireInputAudio           `json:"input_audio,omitzero"` // audio payload when type is input_audio
	File        *wireFile                 `json:"file,omitzero"`        // document payload when type is file
	Annotations []wireAnnotation          `json:"annotations,omitzero"` // optional text-part citation annotations
	Unknown     map[string]jsontext.Value `json:",embed"`               // unmodeled content-part members
}

// wireImageURL represents the nested image_url object on a Chat image content part.
type wireImageURL struct {
	URL     string                    `json:"url"`             // remote HTTPS URL or data URI
	Detail  string                    `json:"detail,omitzero"` // optional resolution detail hint
	Unknown map[string]jsontext.Value `json:",embed"`          // unmodeled image_url members
}

// wireInputAudio represents the nested input_audio object on a Chat audio content part.
type wireInputAudio struct {
	Data    string                    `json:"data"`   // base64-encoded audio payload
	Format  string                    `json:"format"` // audio format such as wav or mp3
	Unknown map[string]jsontext.Value `json:",embed"` // unmodeled input_audio members
}

// wireFile represents the nested file attachment object on a Chat document content part.
type wireFile struct {
	Filename string                    `json:"filename,omitzero"`  // optional document filename
	FileData string                    `json:"file_data,omitzero"` // base64 payload or data URI
	FileID   string                    `json:"file_id,omitzero"`   // uploaded file identifier
	Unknown  map[string]jsontext.Value `json:",embed"`             // unmodeled file members
}

// wireAnnotation represents a Chat citation annotation entry such as url_citation.
type wireAnnotation struct {
	Type        string                    `json:"type"`                  // citation discriminator such as url_citation
	URLCitation *wireURLCitation          `json:"url_citation,omitzero"` // nested url_citation payload
	URL         string                    `json:"url,omitzero"`          // flat fallback citation URL
	Title       string                    `json:"title,omitzero"`        // flat fallback citation title
	StartIndex  *int64                    `json:"start_index,omitzero"`  // flat fallback start offset
	EndIndex    *int64                    `json:"end_index,omitzero"`    // flat fallback end offset
	Unknown     map[string]jsontext.Value `json:",embed"`                // unmodeled annotation members
}

// wireURLCitation represents the nested url_citation object on a Chat message annotation.
type wireURLCitation struct {
	URL        string                    `json:"url,omitzero"`         // cited web URL
	Title      string                    `json:"title,omitzero"`       // cited document title
	StartIndex *int64                    `json:"start_index,omitzero"` // span start index
	EndIndex   *int64                    `json:"end_index,omitzero"`   // span end index
	Unknown    map[string]jsontext.Value `json:",embed"`               // unmodeled url_citation members
}

// wireTool represents an entry in the top-level Chat tools array.
type wireTool struct {
	Type     string                    `json:"type"`              // function or hosted tool type
	Function *wireFunction             `json:"function,omitzero"` // function specification when type is function
	Unknown  map[string]jsontext.Value `json:",embed"`            // unmodeled tool declaration members
}

// wireFunction represents a Chat function specification inside tools[].function or legacy functions[].
type wireFunction struct {
	Name        string                    `json:"name"`                 // callable function identifier
	Description string                    `json:"description,omitzero"` // human-readable tool description
	Parameters  jsontext.Value            `json:"parameters,omitzero"`  // raw JSON Schema object
	Strict      *bool                     `json:"strict,omitzero"`      // strict schema adherence toggle
	Unknown     map[string]jsontext.Value `json:",embed"`               // unmodeled function members
}

// wireToolCall represents an assistant tool call in requests, buffered responses, or stream deltas.
type wireToolCall struct {
	Index    *int                      `json:"index,omitzero"` // zero-based tool slot index in streaming chunks
	ID       string                    `json:"id,omitzero"`    // call correlation identifier
	Type     string                    `json:"type,omitzero"`  // tool call category, normally "function"
	Function wireFunctionCall          `json:"function"`       // invoked function name and argument fragment
	Unknown  map[string]jsontext.Value `json:",embed"`         // unmodeled tool_call members
}

// wireFunctionCall represents the nested function object on a tool_call or legacy function_call.
type wireFunctionCall struct {
	Name      string         `json:"name,omitzero"`      // invoked function name
	Arguments string         `json:"-"`                  // decoded string or raw JSON argument text
	RawArgs   jsontext.Value `json:"arguments,omitzero"` // raw JSON wire representation of arguments
}

// wireToolCallWrite serializes one complete or incremental tool_call with explicit string arguments.
type wireToolCallWrite struct {
	Index    *int                      `json:"index,omitzero"` // streaming tool slot index
	ID       string                    `json:"id,omitzero"`    // call correlation ID on opening/request items
	Type     string                    `json:"type,omitzero"`  // "function" on opening/request items
	Function wireFunctionCallWrite     `json:"function"`       // serialized function name and string arguments
	Unknown  map[string]jsontext.Value `json:",embed"`         // preserved same-origin Extra members
}

// wireFunctionCallWrite serializes function name and string arguments on outgoing tool_calls.
type wireFunctionCallWrite struct {
	Name      string  `json:"name,omitzero"`      // omitted on follow-up argument delta chunks
	Arguments *string `json:"arguments,omitzero"` // non-nil emits exact string including ""
}

// wireResponse represents a non-streaming OpenAI Chat Completions JSON response.
type wireResponse struct {
	ID          string                    `json:"id"`                    // completion identifier
	Object      string                    `json:"object"`                // "chat.completion"
	Created     int64                     `json:"created"`               // Unix creation timestamp in seconds
	Model       string                    `json:"model"`                 // model identifier
	Choices     []wireChoice              `json:"choices"`               // completion candidate choices
	Usage       jsontext.Value            `json:"usage,omitzero"`        // raw usage object for wirejson validation
	ServiceTier string                    `json:"service_tier,omitzero"` // processing service tier
	Error       jsontext.Value            `json:"error,omitzero"`        // non-200 or compatible error object
	Unknown     map[string]jsontext.Value `json:",embed"`                // unmodeled top-level response members
}

// wireChoice represents one completion choice inside a non-streaming Chat response.
type wireChoice struct {
	Index        int         `json:"index"`         // zero-based choice position
	Message      wireMessage `json:"message"`       // completed assistant message
	FinishReason string      `json:"finish_reason"` // completion stop reason
}

// wireResponseMessage serializes a completed assistant message inside choices[0].message.
type wireResponseMessage struct {
	Role             string              `json:"role"`                       // "assistant"
	Content          jsontext.Value      `json:"content"`                    // string or explicit null
	ReasoningContent string              `json:"reasoning_content,omitzero"` // optional plaintext reasoning
	Refusal          string              `json:"refusal,omitzero"`           // optional safety refusal text
	ToolCalls        []wireToolCallWrite `json:"tool_calls,omitzero"`        // optional tool call list
	FunctionCall     *wireFunctionCall   `json:"function_call,omitzero"`     // legacy function call on decode
	Annotations      []wireAnnotation    `json:"annotations,omitzero"`       // optional citation annotations on decode
}

// wireResponseWrite serializes an outgoing non-streaming Chat Completions JSON response.
type wireResponseWrite struct {
	ID          string                    `json:"id"`                    // completion identifier
	Object      string                    `json:"object"`                // "chat.completion"
	Created     int64                     `json:"created"`               // Unix creation timestamp
	Model       string                    `json:"model"`                 // presented client model name
	ServiceTier string                    `json:"service_tier,omitzero"` // optional service tier
	Choices     []wireChoiceWrite         `json:"choices"`               // single assistant choice array
	Usage       *wireUsageWrite           `json:"usage,omitzero"`        // normalized Chat usage object
	Unknown     map[string]jsontext.Value `json:",embed"`                // preserved same-origin Extra members
}

// wireChoiceWrite serializes one completion choice on an outgoing Chat response.
type wireChoiceWrite struct {
	Index        int                 `json:"index"`         // zero-based choice index
	Message      wireResponseMessage `json:"message"`       // completed assistant message
	FinishReason string              `json:"finish_reason"` // normalized Chat finish_reason
}

// wireStreamChunk represents an incoming or outgoing Chat Completions SSE JSON chunk.
type wireStreamChunk struct {
	ID          string            `json:"id"`                    // consistent stream identifier
	Object      string            `json:"object"`                // "chat.completion.chunk"
	Created     int64             `json:"created"`               // Unix creation timestamp
	Model       string            `json:"model"`                 // model identifier
	ServiceTier string            `json:"service_tier,omitzero"` // optional service tier
	Choices     []wireChunkChoice `json:"choices"`               // choice deltas or empty slice on usage tail
	Usage       jsontext.Value    `json:"usage,omitzero"`        // raw usage object on incoming chunks
	Error       jsontext.Value    `json:"error,omitzero"`        // mid-stream error payload when present
}

// wireStreamChunkWrite serializes an outgoing Chat Completions SSE chunk.
type wireStreamChunkWrite struct {
	ID          string                 `json:"id"`                    // stream completion identifier
	Object      string                 `json:"object"`                // "chat.completion.chunk"
	Created     int64                  `json:"created"`               // Unix creation timestamp
	Model       string                 `json:"model"`                 // presented client model name
	ServiceTier string                 `json:"service_tier,omitzero"` // optional service tier
	Choices     []wireChunkChoiceWrite `json:"choices"`               // single delta choice or empty usage slice
	Usage       *wireUsageWrite        `json:"usage,omitzero"`        // optional usage tail object
}

// wireChunkChoice represents one choice entry inside an incoming Chat SSE chunk.
type wireChunkChoice struct {
	Index        int       `json:"index"`         // zero-based choice index
	Delta        wireDelta `json:"delta"`         // incremental assistant delta
	FinishReason *string   `json:"finish_reason"` // nil until completion chunk
}

// wireChunkChoiceWrite serializes one choice entry inside an outgoing Chat SSE chunk.
type wireChunkChoiceWrite struct {
	Index        int            `json:"index"`         // zero-based choice index
	Delta        wireDeltaWrite `json:"delta"`         // incremental assistant delta
	FinishReason *string        `json:"finish_reason"` // serializes null when nil
}

// wireDelta represents incremental assistant fields inside an incoming Chat SSE chunk.
type wireDelta struct {
	Role             string            `json:"role,omitzero"`              // "assistant" on initial chunk
	Content          *string           `json:"content,omitzero"`           // visible text fragment
	ReasoningContent *string           `json:"reasoning_content,omitzero"` // primary reasoning fragment
	Reasoning        *string           `json:"reasoning,omitzero"`         // fallback reasoning fragment
	Refusal          *string           `json:"refusal,omitzero"`           // refusal text fragment
	ToolCalls        []wireToolCall    `json:"tool_calls,omitzero"`        // indexed tool call fragments
	FunctionCall     *wireFunctionCall `json:"function_call,omitzero"`     // legacy function_call fragment
}

// wireDeltaWrite serializes incremental assistant fields inside an outgoing Chat SSE chunk.
type wireDeltaWrite struct {
	Role             string              `json:"role,omitzero"`              // "assistant" on initial chunk
	Content          *string             `json:"content,omitzero"`           // visible text fragment
	ReasoningContent *string             `json:"reasoning_content,omitzero"` // reasoning text fragment
	Refusal          *string             `json:"refusal,omitzero"`           // safety refusal fragment
	ToolCalls        []wireToolCallWrite `json:"tool_calls,omitzero"`        // indexed tool call fragments
}

// marshalDeterministic encodes v with sorted map keys so identical IR inputs
// always produce byte-identical wire JSON. Invalid UTF-8 inside caller strings
// is preserved without failing serialization.
func marshalDeterministic(v any) ([]byte, error) {
	return json.Marshal(v, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
}

// unmarshalJSONObject decodes data into dst after verifying that data starts
// with a top-level JSON object brace '{' and contains no trailing tokens.
// Invalid UTF-8 inside strings is tolerated while duplicate object keys fail.
func unmarshalJSONObject(data []byte, dst any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("empty JSON payload")
	}
	if trimmed[0] != '{' {
		return errors.New("JSON payload must be an object")
	}
	return json.Unmarshal(trimmed, dst, jsontext.AllowInvalidUTF8(true))
}

// unmarshalJSONValue decodes raw into dst with invalid-UTF-8 string tolerance.
// Duplicate object member names and trailing tokens still return an error.
func unmarshalJSONValue(raw []byte, dst any) error {
	return json.Unmarshal(raw, dst, jsontext.AllowInvalidUTF8(true))
}

// isValidSingleJSON reports whether raw encodes exactly one syntactically valid
// JSON value without duplicate object member names. Empty inputs and payloads
// with trailing tokens return false.
func isValidSingleJSON(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	if _, err := dec.ReadValue(); err != nil {
		return false
	}
	_, err := dec.ReadToken()
	return err == io.EOF
}

// decodeFunctionArguments extracts string-encoded or raw JSON-encoded function
// arguments from rawArgs. Absent or literal null tokens normalize to "", while
// malformed JSON strings or invalid raw JSON values return an error.
func decodeFunctionArguments(rawArgs jsontext.Value) (string, error) {
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := unmarshalJSONValue(trimmed, &s); err != nil {
			return "", fmt.Errorf("decode function arguments string: %w", err)
		}
		return s, nil
	}
	if !isValidSingleJSON(trimmed) {
		return "", errors.New("invalid raw JSON function arguments")
	}
	return string(trimmed), nil
}

// parseBase64DataURI splits "data:<mime>;base64,<payload>" into its lowercase
// MIME type and base64 payload. Regular remote URLs return isDataURI=false,
// while malformed "data:" prefixes return isDataURI=true and valid=false.
func parseBase64DataURI(raw string) (mime string, data string, isDataURI bool, valid bool) {
	if !strings.HasPrefix(raw, "data:") {
		return "", "", false, false
	}
	rest := raw[len("data:"):]
	meta, payload, hasComma := strings.Cut(rest, ",")
	if !hasComma {
		return "", "", true, false
	}
	if !strings.HasSuffix(strings.ToLower(meta), ";base64") {
		return "", "", true, false
	}
	rawMIME := strings.TrimSpace(meta[:len(meta)-len(";base64")])
	if rawMIME == "" || payload == "" {
		return "", "", true, false
	}
	return strings.ToLower(rawMIME), payload, true, true
}

// formatBase64DataURI formats mime and base64 data into a canonical data URI.
// Blank mime strings fall back to defaultMIME so wire URLs remain well-formed.
func formatBase64DataURI(mime, defaultMIME, data string) string {
	resolved := strings.TrimSpace(mime)
	if resolved == "" {
		resolved = defaultMIME
	}
	return "data:" + resolved + ";base64," + data
}

// compactRawJSON clones trimmed JSON bytes and strips insignificant whitespace.
// Decoded schemas, opaque items, and Extra values then match post-marshal compact
// bytes on fixed-point round trips, while blank inputs return nil.
func compactRawJSON(raw jsontext.Value) jsontext.Value {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	v := jsontext.Value(bytes.Clone(trimmed))
	// Callers pass slices already parsed by json/v2; if Compact ever rejects a
	// fragment, retaining the cloned trimmed bytes preserves the original value.
	_ = v.Compact(jsontext.AllowInvalidUTF8(true))
	return v
}

// toExtra wraps unknown JSON members decoded from a Chat wire object into an
// ir.Extra tagged with ProtocolOpenAIChatCompletions. Empty maps return a zero
// ir.Extra so structs without vendor extensions stay comparable.
func toExtra(unknown map[string]jsontext.Value) ir.Extra {
	if len(unknown) == 0 {
		return ir.Extra{}
	}
	cloned := make(map[string]jsontext.Value, len(unknown))
	for k, v := range unknown {
		cloned[k] = compactRawJSON(v)
	}
	return ir.Extra{
		Origin:  protocol.ProtocolOpenAIChatCompletions,
		Members: cloned,
	}
}

// restoreOrDropExtra returns deep-cloned Extra members when extra originated
// from OpenAI Chat Completions. Foreign non-zero Extra payloads are omitted and
// recorded as an extra_dropped Loss at path.
func restoreOrDropExtra(extra ir.Extra, path string, losses *[]ir.Loss) map[string]jsontext.Value {
	if extra.IsZero() {
		return nil
	}
	if extra.Origin == protocol.ProtocolOpenAIChatCompletions {
		out := make(map[string]jsontext.Value, len(extra.Members))
		maps.Copy(out, extra.Members)
		for k, v := range out {
			out[k] = jsontext.Value(bytes.Clone(v))
		}
		return out
	}
	*losses = append(*losses, ir.Loss{
		Kind: ir.LossExtraDropped,
		Path: path,
	})
	return nil
}
