package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// response.go reads buffered Messages responses and prepares client-visible
// models, tools, and cache usage.
// Buffered Messages responses carry cache counts used both for billing and
// client-visible usage. Ordinary processing resolves compatible cached_tokens
// aliases, then restores a matching mapped model and tool aliases before
// sending the body.
//
// Passthrough reads compatible usage from the same response that reaches
// the client. Tool name restoration leaves the reported counts intact. Raw
// response observations precede presentation edits in both paths. Body reads
// and JSON validation finish before output, while header and content-type
// policy come from the options. These readers borrow the response body; the
// executor owns closing it, and OutputContext retains errors from its
// convenience writes.

// ResponseOptions combines stream observations with buffered body reading,
// validation, and response-presentation choices for Messages readers.
type ResponseOptions struct {
	ClientStream  bool // a streaming request can receive a unary response
	StreamOptions      // shared stream observation options
	// ReadBody reads the buffered response under the caller's configured
	// limits. Readers require this callback; closing resp.Body remains the
	// executor or direct caller's responsibility.
	ReadBody func(io.Reader) ([]byte, error)
	// InvalidJSON classifies malformed successful response bodies. Readers
	// require it on that error path and return its result before any body is
	// sent to the output.
	InvalidJSON func(context.Context, *http.Response, []byte, error) error
	// PreserveContentType permits the ordinary reader to use a nonempty
	// upstream Content-Type. Passthrough independently prefers the trimmed
	// upstream value, defaulting it when absent.
	PreserveContentType bool
}

// NonStreamResponse reads and emits a buffered Messages response and returns
// its parsed usage. Callers provide ReadBody and InvalidJSON, serialize the
// output context, and close resp.Body after processing. Malformed successful
// responses use InvalidJSON; other malformed JSON returns a parse error.
//
// Raw observations run before cache, model, and tool presentation edits.
// Positive cached_tokens fills a zero cache-read count. TTL details come
// from the upstream usage. A mapped model is replaced only at the matching
// model path. Header policy and PreserveContentType choose the output metadata.
// OutputContext.Data retains sink failures in that context; this function
// returns the read or parse result alongside the accumulated usage.
func NonStreamResponse(ctx context.Context, resp *http.Response, c *upstream.OutputContext, options ResponseOptions, originalModel, mappedModel string) (*protocol.TokenUsage, error) {
	if options.UpdateWindow != nil {
		options.UpdateWindow(ctx, resp.Header)
	}

	body, err := options.ReadBody(resp.Body)
	if err != nil {
		return nil, err
	}
	if failure := bufferedMessageFailure(body); failure != nil {
		return nil, failure
	}

	var response struct {
		Usage protocol.TokenUsage `json:"usage"` // decoded upstream token usage
	}
	if err := json.Unmarshal(body, &response); err != nil {
		if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
			return nil, options.InvalidJSON(ctx, resp, body, err)
		}
		return nil, fmt.Errorf("parse response: %w", err)
	}

	if options.Observe != nil {
		options.Observe(wire.ObserveMessage(string(body)))
	}
	// Buffered JSON keeps TTL detail under cache_creation rather than the flat
	// usage tags. Read both categories when either appears so billing sees
	// their paired breakdown.
	cc5m := gjson.GetBytes(body, "usage.cache_creation.ephemeral_5m_input_tokens")
	cc1h := gjson.GetBytes(body, "usage.cache_creation.ephemeral_1h_input_tokens")
	if cc5m.Exists() || cc1h.Exists() {
		response.Usage.CacheCreation5mTokens = int(cc5m.Int())
		response.Usage.CacheCreation1hTokens = int(cc1h.Int())
	}
	// TokenUsage.ServerToolUse is excluded from JSON tags so downstream
	// re-marshaling does not synthesize it; extract it from raw JSON for billing.
	wire.ApplyAnthropicServerToolUse(gjson.GetBytes(body, "usage"), &response.Usage)

	// Compatible responses can name cache reads cached_tokens. A positive alias
	// fills an empty canonical count before billing and client JSON use the
	// selected observation.
	if response.Usage.CacheReadInputTokens == 0 {
		cachedTokens := gjson.GetBytes(body, "usage.cached_tokens").Int()
		if cachedTokens > 0 {
			response.Usage.CacheReadInputTokens = int(cachedTokens)
			// Keep the local alias count even if its client JSON path update
			// fails. Successful editing exposes the same selected cache-read
			// count to the downstream consumer.
			if newBody, err := sjson.SetBytes(body, "usage.cache_read_input_tokens", cachedTokens); err == nil {
				body = newBody
			}
		}
	}

	// Provider mapping can change the response's model identity. Restore the
	// client name only at a matching model path so other text containing that
	// name retains its own content.
	if originalModel != mappedModel {
		body = ReplaceModelInResponseBody(body, mappedModel, originalModel)
	}

	if options.WriteHeaders != nil {
		options.WriteHeaders(c.Writer.Header(), resp.Header)
	}

	contentType := "application/json"
	if options.PreserveContentType {
		if upstreamType := resp.Header.Get("Content-Type"); upstreamType != "" {
			contentType = upstreamType
		}
	}

	body = RestoreToolNamesInMessagesPayload(body, options.ToolNames)

	observation := wire.ObserveMessage(string(body))
	c.NextEvent(observation.Semantic, true)
	if err := c.NativeJSON(protocol.ProtocolAnthropicMessages, options.ClientStream, resp.StatusCode, contentType, body); err != nil {
		return nil, err
	}

	return &response.Usage, nil
}

// NonStreamResponsePassthrough emits a buffered API-key response and returns
// compatible-provider usage parsed from its body. Callers provide ReadBody and
// InvalidJSON and retain responsibility for closing the response. Successful
// HTTP responses must contain valid JSON before observations and output
// proceed.
//
// The reader extracts ordinary input, cache reads, and cache creation from
// the upstream body before restoring tool names. Those counts stay separate
// in the client response and returned usage. The upstream content type is
// trimmed and defaults to application/json. OutputContext.Data retains sink
// errors separately from this function's read and validation errors.
func NonStreamResponsePassthrough(
	ctx context.Context,
	resp *http.Response,
	c *upstream.OutputContext,
	options ResponseOptions,
) (*protocol.TokenUsage, error) {
	if options.UpdateWindow != nil {
		options.UpdateWindow(ctx, resp.Header)
	}

	body, err := options.ReadBody(resp.Body)
	if err != nil {
		return nil, err
	}
	if failure := bufferedMessageFailure(body); failure != nil {
		return nil, failure
	}

	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		var raw json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, options.InvalidJSON(ctx, resp, body, err)
		}
	}

	if options.Observe != nil {
		options.Observe(wire.ObserveMessage(string(body)))
	}
	usage := wire.ParseClaudeUsageFromResponseBody(body)

	if options.WriteHeaders != nil {
		options.WriteHeaders(c.Writer.Header(), resp.Header)
	}
	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "application/json"
	}
	body = RestoreToolNamesInMessagesPayload(body, options.ToolNames)
	observation := wire.ObserveMessage(string(body))
	c.NextEvent(observation.Semantic, true)
	if err := c.NativeJSON(protocol.ProtocolAnthropicMessages, options.ClientStream, resp.StatusCode, contentType, body); err != nil {
		return nil, err
	}
	return usage, nil
}

// ReplaceModelInResponseBody updates model when its gjson Str value equals
// fromModel. A missing field keeps body; nonstring field values have an empty
// Str slot, so an empty fromModel can match them. A failed JSON update retains
// the supplied bytes for downstream output.
func ReplaceModelInResponseBody(body []byte, fromModel, toModel string) []byte {
	if m := gjson.GetBytes(body, "model"); m.Exists() && m.Str == fromModel {
		newBody, err := sjson.SetBytes(body, "model", toModel)
		if err != nil {
			// A failed model path update leaves the response bytes available
			// for output. The caller can still deliver the upstream model field
			// while other response processing continues.
			return body
		}
		return newBody
	}
	return body
}

// bufferedMessageFailure handles a unary error or the first non-heartbeat
// frame of a compatible endpoint that streams despite a buffered request.
func bufferedMessageFailure(body []byte) *StreamErrorEventError {
	if protocol.HasErrorObject(body) && gjson.GetBytes(body, "type").String() == "error" {
		return &StreamErrorEventError{RawData: string(body)}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] == '{' || trimmed[0] == '[' {
		return nil
	}
	reader := sse.NewReader(bytes.NewReader(trimmed))
	for reader.Scan() {
		f := reader.Frame()
		if upstream.IsSSEHeartbeatEvent(f.Event, string(f.Data)) {
			continue
		}
		if isError, _, _ := parseAnthropicErrorFrame(f.Event, f.Data); isError {
			return &StreamErrorEventError{RawData: string(f.Data)}
		}
		break
	}
	return nil
}
