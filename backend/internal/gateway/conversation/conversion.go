package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	protocolcore "github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// conversion.go forwards OpenAI Responses, Chat Completions, and Gemini
// GenerateContent requests through Anthropic, Vertex, and Bedrock Messages
// targets via IR exchanges and extracts normalized client reasoning effort.
// Conversion preserves the client's logical model and stream mode (including
// URL-routed out-of-band metadata) while patching the encoded Messages body to
// stream upstream under the mapped provider model, running OAuth mimicry and
// cache limits before Build and Send, and stripping rejected thinking
// signatures once on HTTP 400 before applying provider health and failover policy.
//
// Recorded effort combines client syntax, mapped model precedence, converted
// Anthropic output_config.effort, pre-stripping IR effort when StripEffort is
// active, and model-specific thinking fallbacks. Selected wire speed fills
// missing result speed metadata after response reading without overriding any
// speed reported by the upstream response stream.

// rawForwardJSONMember holds one JSON object key and its cloned raw value slice
// in wire encounter order during lossless converted Messages patching.
type rawForwardJSONMember struct {
	name  string         // decoded JSON object key
	value jsontext.Value // verbatim raw JSON value bytes
}

// MessagesConversion captures the identities resolved by the caller before
// encoding. A recovery reuses this input and the same exchange.
type MessagesConversion struct {
	Source                     protocolcore.ProtocolID
	Body                       []byte
	ClientModel, UpstreamModel string
	ClientStream               *bool
	Dialect                    convert.Dialect
	Passback, Mimic            bool
	StartedAt                  time.Time
}

// MessagesTarget owns credentials, request construction and the current
// response. The exchange owns response closure, including the first rejection.
type MessagesTarget interface {
	ConversionRuntime() convert.Runtime
	WriteClientError(int, string, string)
	Open(context.Context, MessagesConversion, bool) error
	Mimic(context.Context, []byte, json.RawMessage, string) []byte
	Prepare(context.Context, []byte, string, bool) ([]byte, error)
	Send(context.Context) (Response, error)
	ReadRejection() ([]byte, string)
	IsSignatureError(context.Context, []byte) bool
	ObserveSignatureRetry(int, []byte, string)
	Reject(context.Context, int, string, []byte, string) error
	ClientEffort([]byte, bool, string, string) *string
	ThinkingFallback(*string, []byte, string) *string
	ReadConverted(context.Context, *convert.Exchange, bool, string, string, *string, time.Time) (*gatewayexecution.NativeResult, error)
}

type platformMessages struct{ ConvertedMessagesPorts }

// AsConverted executes one IR-based OpenAI Responses, Chat, or Gemini
// GenerateContent attempt against an Anthropic, Vertex, or Bedrock Messages
// provider and delegates response reading to the merged output reader. Legacy
// Responses ingress normalization runs only on Responses input, out-of-band
// ConversionInput fields supply URL-routed model and streaming metadata when
// omitted from client JSON, and ResolveModel errors (such as Bedrock regional
// routing rejections) stop execution before credentials or upstream exchanges run.
//
// Post-encoding preparation preserves Mimic -> CachePolicy -> Build ordering,
// where CachePolicy applies group breakpoint placement, four-breakpoint quota
// enforcement, and ephemeral TTL rewriting before Build constructs the target
// request. Rejected cross-model thinking signatures on HTTP 400 trigger one
// lossless jsontext stripping retry on the same provider before health policy
// and failover run.
func AsConverted(
	ctx context.Context,
	source protocolcore.ProtocolID,
	p ConvertedMessagesPorts,
	in ConversionInput,
	body []byte,
) (*gatewayexecution.NativeResult, error) {
	if source != protocolcore.ProtocolOpenAIResponses &&
		source != protocolcore.ProtocolOpenAIChatCompletions &&
		source != protocolcore.ProtocolGeminiGenerateContent {
		return nil, fmt.Errorf("unsupported converted messages source protocol %q", source)
	}
	startTime := time.Now()

	if source == protocolcore.ProtocolOpenAIResponses {
		normalizedBody, normalized, err := p.NormalizeResponses(body)
		if err != nil {
			p.WriteClientError(400, "invalid_request_error", "Failed to parse request body")
			return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "Failed to parse request body").WithCause(err)
		}
		if normalized {
			body = normalizedBody
		}
	}

	originalModel, ok := extractConvertedClientModelBytes(body)
	if !ok {
		p.WriteClientError(400, "invalid_request_error", "Failed to parse request body")
		parseErr := fmt.Errorf("parse %s request: invalid JSON object", source)
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "Failed to parse request body").WithCause(parseErr)
	}
	if source == protocolcore.ProtocolGeminiGenerateContent {
		if trimmedClient := strings.TrimSpace(in.ClientModel); trimmedClient != "" {
			originalModel = trimmedClient
		}
	} else if strings.TrimSpace(originalModel) == "" {
		originalModel = strings.TrimSpace(in.ClientModel)
	}
	if strings.TrimSpace(originalModel) == "" {
		p.WriteClientError(400, "invalid_request_error", "model is required")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "model is required")
	}

	resolveTarget := originalModel
	if strings.TrimSpace(in.MappedModel) != "" {
		resolveTarget = strings.TrimSpace(in.MappedModel)
	}
	mappedModel, err := p.ResolveModel(ctx, resolveTarget)
	if err != nil {
		return nil, err
	}
	if mappedModel == "" {
		mappedModel = resolveTarget
	}

	dialect, passback, err := p.ResolveDialect(ctx, mappedModel, body)
	if err != nil {
		return nil, fmt.Errorf("resolve anthropic conversion dialect: %w", err)
	}

	return RunMessagesConversion(ctx, MessagesConversion{
		Source: source, Body: body, ClientModel: originalModel, UpstreamModel: mappedModel,
		ClientStream: in.ClientStream, Dialect: dialect, Passback: passback,
		Mimic: in.OAuth && !in.Bedrock, StartedAt: startTime,
	}, platformMessages{p})
}

// RunMessagesConversion converts once, then rebuilds the signed request for
// at most one recoverable rejection. A failed rebuild never reuses the first
// response, and a final rejection is read only once even after partial I/O.
func RunMessagesConversion(ctx context.Context, in MessagesConversion, p MessagesTarget) (*gatewayexecution.NativeResult, error) {
	source, body := in.Source, in.Body
	originalModel, mappedModel := in.ClientModel, in.UpstreamModel
	dialect := in.Dialect
	exchange, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   source,
			Upstream: protocolcore.ProtocolAnthropicMessages,
			Dialect:  dialect,
		},
		ClientModel:  originalModel,
		ClientStream: in.ClientStream,
		Runtime:      p.ConversionRuntime(),
	})
	if err != nil {
		p.WriteClientError(400, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("convert %s to anthropic: %w", source, err))
	}

	baseAnthropicBody, err := exchange.UpstreamRequest()
	if err != nil {
		p.WriteClientError(400, "invalid_request_error", err.Error())
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", err.Error()).WithCause(fmt.Errorf("encode converted anthropic request: %w", err))
	}
	upstream.ObserveExchangeConversion(ctx, exchange)

	baseAnthropicBody, err = patchConvertedMessagesBodyBytes(baseAnthropicBody, mappedModel)
	if err != nil {
		return nil, fmt.Errorf("patch converted anthropic request: %w", err)
	}

	clientStream := exchange.Info().Stream
	if err := p.Open(ctx, in, clientStream); err != nil {
		return nil, err
	}

	dispatchOnce := func(candidateBase []byte, losses protocolanthropic.SignatureRetryLosses) (Response, []byte, error) {
		prepared := candidateBase
		if in.Mimic {
			systemRaw := extractConvertedMessagesSystemBytes(candidateBase)
			prepared = p.Mimic(ctx, prepared, systemRaw, mappedModel)
		}
		wire, buildErr := p.Prepare(ctx, prepared, mappedModel, in.Mimic)
		if buildErr != nil {
			return Response{}, nil, fmt.Errorf("build upstream request: %w", buildErr)
		}
		if losses.Tokens > 0 || losses.Reasoning > 0 {
			// Prepare the diagnostic snapshot only after the replacement payload
			// builds successfully and before the transport assigns its dispatch ordinal.
			upstream.StageSignatureRetry(ctx, exchange, losses.Tokens, losses.Reasoning)
		}
		sentResp, sendErr := p.Send(ctx)
		if sendErr != nil {
			return Response{}, nil, sendErr
		}
		return sentResp, wire, nil
	}

	resp, wireBody, err := dispatchOnce(baseAnthropicBody, protocolanthropic.SignatureRetryLosses{})
	if err != nil {
		return nil, err
	}
	defer func() {
		if resp.Close != nil {
			resp.Close()
		}
	}()

	if resp.StatusCode >= 400 {
		payload, message := p.ReadRejection()
		if resp.StatusCode != 400 || !protocolanthropic.CompleteErrorObject(payload) || !p.IsSignatureError(ctx, payload) {
			return nil, p.Reject(ctx, resp.StatusCode, mappedModel, payload, message)
		}
		stripped, changed, losses := protocolanthropic.StripMessagesSignatureBlocksWithLosses(baseAnthropicBody, in.Passback)
		if !changed {
			return nil, p.Reject(ctx, resp.StatusCode, mappedModel, payload, message)
		}
		p.ObserveSignatureRetry(resp.StatusCode, payload, message)
		if resp.Close != nil {
			resp.Close()
			resp.Close = nil
		}
		baseAnthropicBody = stripped
		resp, wireBody, err = dispatchOnce(stripped, losses)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			payload, message = p.ReadRejection()
			return nil, p.Reject(ctx, resp.StatusCode, mappedModel, payload, message)
		}
	}

	isChat := source == protocolcore.ProtocolOpenAIChatCompletions
	var reasoningEffort *string
	if source != protocolcore.ProtocolGeminiGenerateContent {
		reasoningEffort = p.ClientEffort(body, isChat, mappedModel, originalModel)
	}
	if convertedEffort := extractConvertedMessagesEffortBytes(baseAnthropicBody); convertedEffort != nil {
		reasoningEffort = convertedEffort
	}
	// Retain pre-stripping or Gemini thinkingLevel effort for billing when
	// outgoing Anthropic wire encoding omits output_config.effort.
	if reasoningEffort == nil && (dialect.StripEffort || source == protocolcore.ProtocolGeminiGenerateContent) {
		if preStrip := protocolcore.NormalizeClaudeOutputEffort(exchange.Info().Effort); preStrip != nil {
			reasoningEffort = preStrip
		}
	}
	fallbackBody := body
	if source == protocolcore.ProtocolGeminiGenerateContent {
		fallbackBody = baseAnthropicBody
	}
	reasoningEffort = p.ThinkingFallback(reasoningEffort, fallbackBody, mappedModel)

	result, handleErr := p.ReadConverted(ctx, exchange, clientStream, originalModel, mappedModel, reasoningEffort, in.StartedAt)
	// Fill missing response speed from the outgoing wire hint without overriding
	// any explicit speed reported by the upstream stream.
	if result != nil && strings.TrimSpace(result.Usage.Speed) == "" &&
		strings.EqualFold(extractConvertedMessagesSpeedBytes(wireBody), "fast") {
		result.Usage.Speed = "fast"
	}
	return result, handleErr
}

// ExtractEffort returns normalized recorded effort or nil when no usable value
// exists. Nested reasoning.effort wins; Chat input alone can use reasoning_effort
// when the nested value is blank. A nonnil normalizer is required once a raw
// effort is available.
//
// The first trimmed nonempty model candidate wins over the request's model,
// allowing mapped identity to govern capability-sensitive normalization. Blank
// normalized output becomes nil even when input effort was present. The result
// points to a local string value, and gjson extraction does not validate the
// entire request body.
func ExtractEffort(body []byte, chat bool, normalize func(string, string) string, models ...string) *string {
	raw := strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String())
	// A nonempty nested value blocks the Chat alias even if normalization later
	// rejects it. This makes field precedence a syntax decision before model
	// capability filtering decides whether the selected effort is usable.
	if raw == "" && chat {
		raw = strings.TrimSpace(gjson.GetBytes(body, "reasoning_effort").String())
	}
	if raw == "" {
		return nil
	}
	model := ""
	for _, candidate := range models {
		if value := strings.TrimSpace(candidate); value != "" {
			model = value
			break
		}
	}
	// Supplied candidates establish execution identity; request model is the
	// final default when none is usable. The normalizer can therefore interpret
	// client effort using a mapped model instead of an unresolved input alias.
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	value := normalize(raw, model)
	if value == "" {
		return nil
	}
	return &value
}

func (p platformMessages) Open(ctx context.Context, in MessagesConversion, stream bool) error {
	source, originalModel, mappedModel, clientStream := in.Source, in.ClientModel, in.UpstreamModel, stream
	noticeLabel := "gateway forward_as_chat_completions: model mapping applied"
	switch source {
	case protocolcore.ProtocolOpenAIResponses:
		noticeLabel = "gateway forward_as_responses: model mapping applied"
	case protocolcore.ProtocolGeminiGenerateContent:
		noticeLabel = "gateway forward_as_gemini_generate_content: model mapping applied"
	}
	p.ModelNotice(noticeLabel, originalModel, mappedModel, clientStream)

	if err := p.Credential(ctx); err != nil {
		return fmt.Errorf("get access token: %w", err)
	}
	return nil
}

func (p platformMessages) Prepare(ctx context.Context, body []byte, model string, mimic bool) ([]byte, error) {
	return p.Build(ctx, p.CachePolicy(ctx, body, model), model, true, mimic)
}

func (p platformMessages) ClientEffort(body []byte, chat bool, upstreamModel, originalModel string) *string {
	return p.Effort(body, chat, upstreamModel, originalModel)
}

func (p platformMessages) ReadRejection() ([]byte, string) {
	body, _ := p.ReadErrorBody()
	return body, p.ErrorMessage(body)
}

func (p platformMessages) Reject(ctx context.Context, status int, mappedModel string, respBody []byte, upstreamMsg string) error {
	decision := p.Health(ctx, status, respBody, mappedModel)

	if decision.Generic {
		p.WriteClientError(500, "server_error", "Upstream gateway error")
		return fmt.Errorf("upstream error: %d (not in custom error codes)", status)
	}

	if decision.Failover {
		p.FailoverNotice(status, upstreamMsg)
		return p.FailoverError(status, respBody, decision.RetrySameProvider)
	}

	p.WriteClientError(failover.MapStatus(status), "server_error", upstreamMsg)
	return fmt.Errorf("upstream error: %d %s", status, upstreamMsg)
}

// extractConvertedClientModelBytes scans a top-level client JSON object via
// jsontext with invalid UTF-8 tolerated and returns its string model field. The
// boolean reports whether body is a syntactically valid top-level JSON object.
func extractConvertedClientModelBytes(body []byte) (string, bool) {
	members, err := parseForwardJSONObject(body)
	if err != nil {
		return "", false
	}
	for _, m := range slices.Backward(members) {
		if m.name != "model" {
			continue
		}
		var model string
		if jsonv2.Unmarshal(m.value, &model, jsontext.AllowInvalidUTF8(true)) == nil {
			return model, true
		}
		return "", true
	}
	return "", true
}

// patchConvertedMessagesBodyBytes sets top-level model to mappedModel and
// stream to true on an encoded Anthropic Messages JSON object via ordered
// jsontext members. Unknown Extra fields and 64-bit integer literals survive
// verbatim, while malformed JSON objects return a decoding error.
func patchConvertedMessagesBodyBytes(body []byte, mappedModel string) ([]byte, error) {
	members, err := parseForwardJSONObject(body)
	if err != nil {
		return nil, err
	}
	if mappedModel != "" {
		rawModel, err := jsonv2.Marshal(mappedModel, jsontext.AllowInvalidUTF8(true))
		if err != nil {
			return nil, err
		}
		members = upsertForwardJSONMember(members, "model", rawModel)
	}
	members = upsertForwardJSONMember(members, "stream", jsontext.Value("true"))
	return encodeForwardJSONObject(members)
}

// extractConvertedMessagesSystemBytes extracts a cloned raw JSON value of
// top-level "system" from an Anthropic Messages body via jsontext. Absent
// system fields or malformed JSON objects return nil.
func extractConvertedMessagesSystemBytes(body []byte) json.RawMessage {
	members, err := parseForwardJSONObject(body)
	if err != nil {
		return nil
	}
	for _, m := range slices.Backward(members) {
		if m.name == "system" {
			return json.RawMessage(bytes.Clone(m.value))
		}
	}
	return nil
}

// extractConvertedMessagesEffortBytes extracts and normalizes top-level
// output_config.effort from an Anthropic Messages body via jsontext. Missing
// output_config objects, non-string effort fields, or unrecognized effort
// levels return nil so earlier caller observations remain intact.
func extractConvertedMessagesEffortBytes(body []byte) *string {
	members, err := parseForwardJSONObject(body)
	if err != nil {
		return nil
	}
	for _, m := range slices.Backward(members) {
		if m.name != "output_config" || len(m.value) == 0 || m.value[0] != '{' {
			continue
		}
		subMembers, subErr := parseForwardJSONObject(m.value)
		if subErr != nil {
			return nil
		}
		for _, sub := range slices.Backward(subMembers) {
			if sub.name != "effort" {
				continue
			}
			var effort string
			if jsonv2.Unmarshal(sub.value, &effort, jsontext.AllowInvalidUTF8(true)) != nil {
				return nil
			}
			return protocolcore.NormalizeClaudeOutputEffort(effort)
		}
	}
	return nil
}

// extractConvertedMessagesSpeedBytes reads top-level "speed" from wireBody via
// jsontext and returns its trimmed string value. Missing fields, non-string
// values, or non-object payloads return an empty string.
func extractConvertedMessagesSpeedBytes(wireBody []byte) string {
	members, err := parseForwardJSONObject(wireBody)
	if err != nil {
		return ""
	}
	for _, m := range slices.Backward(members) {
		if m.name != "speed" {
			continue
		}
		var speed string
		if jsonv2.Unmarshal(m.value, &speed, jsontext.AllowInvalidUTF8(true)) == nil {
			return strings.TrimSpace(speed)
		}
	}
	return ""
}

// parseForwardJSONObject decodes one top-level JSON object into ordered raw
// members with invalid UTF-8 permitted. Empty slices, non-object roots, or
// trailing tokens after the closing brace return an error.
func parseForwardJSONObject(raw []byte) ([]rawForwardJSONMember, error) {
	if len(raw) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	if tok.Kind() != '{' {
		return nil, io.ErrUnexpectedEOF
	}
	var members []rawForwardJSONMember
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return nil, kErr
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return nil, vErr
		}
		members = append(members, rawForwardJSONMember{
			name:  key,
			value: val.Clone(),
		})
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	return members, nil
}

// upsertForwardJSONMember replaces the first existing member named name in
// place while dropping duplicate keys, or appends it at the end of members when
// absent. Unrelated member slices remain shared with the input slice.
func upsertForwardJSONMember(members []rawForwardJSONMember, name string, val jsontext.Value) []rawForwardJSONMember {
	out := make([]rawForwardJSONMember, 0, len(members)+1)
	replaced := false
	for _, m := range members {
		if m.name == name {
			if !replaced {
				out = append(out, rawForwardJSONMember{name: name, value: val})
				replaced = true
			}
			continue
		}
		out = append(out, m)
	}
	if !replaced {
		out = append(out, rawForwardJSONMember{name: name, value: val})
	}
	return out
}

// encodeForwardJSONObject serializes ordered raw JSON object members into a
// single compact JSON object slice with invalid UTF-8 preserved.
func encodeForwardJSONObject(members []rawForwardJSONMember) ([]byte, error) {
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf, jsontext.AllowInvalidUTF8(true))
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return nil, err
	}
	for _, m := range members {
		if err := enc.WriteToken(jsontext.String(m.name)); err != nil {
			return nil, err
		}
		if err := enc.WriteValue(m.value); err != nil {
			return nil, err
		}
	}
	if err := enc.WriteToken(jsontext.EndObject); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
