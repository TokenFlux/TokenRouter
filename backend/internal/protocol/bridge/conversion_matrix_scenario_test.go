package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// conversion_matrix_scenario_test.go wraps the legacy protocol/bridge conversion
// functions and production driver pipelines in a testkit.Converter adapter and
// evaluates laws Q3, S3, and S7 across all 33 canonical wire scenarios in
// testdata/wire/. The scenarios exercise anthropic_to_responses.go,
// anthropic_to_responses_response.go, responses_to_anthropic.go,
// responses_to_anthropic_request.go, chatcompletions_to_responses.go,
// responses_to_chatcompletions.go, chatcompletions_anthropic_bridge.go,
// chatcompletions_responses_bridge.go, response_format.go,
// client_tools_json.go, responses_client_tools.go,
// responses_input_namespace.go, responses_namespace.go,
// responses_tool_identity.go, responses_tool_history.go,
// responses_tool_search_discoveries.go, gemini_native.go, gemini_contents.go,
// gemini_internal_options.go, gemini_internal_schema.go, gemini_thinking.go,
// gemini_response.go, gemini_response_chain.go, gemini_stream.go,
// gemini_messages_stream.go, runtime.go, request_options.go, and wire_types.go.
//
// Production gateway paths layer framing, usage merging, client-tool lowering,
// and abnormal stream error synthesis around the pure bridge state machines.
// Mirroring those driver pipelines inside legacyBridgeConverter records the
// genuine pass/fail baseline of the legacy engine in
// testkit/testdata/legacy_baseline.json with a verified single-line root-cause
// reason on every failing cell until stage 8 retires protocol/bridge.

const (
	// legacyBaselineRelativeDir points from backend/internal/protocol/bridge to
	// backend/internal/protocol/testkit/testdata so AssertLegacyBaseline reads and
	// writes legacy_baseline.json without importing os inside bridge tests.
	legacyBaselineRelativeDir = "../testkit/testdata"

	// legacySyntheticClockUnix fixes generated created_at and created Unix
	// timestamps across matrix runs so baseline snapshots remain deterministic.
	legacySyntheticClockUnix = 1760000000

	// missingFaultErrorTerminationRule names the S3 violation recorded when an
	// upstream stream_truncated or stream_error_event fixture is converted into
	// a normal client completion instead of a terminal error frame.
	missingFaultErrorTerminationRule = "missing_fault_error_termination"
)

var (
	// legacyMatrixRoutes enumerates the seven directed conversion routes covered
	// by Stage 0 Step 6: all six pairs among Messages, Responses, and Chat plus
	// Messages-to-Gemini request and Gemini-to-Messages stream conversion.
	legacyMatrixRoutes = []legacyMatrixRouteSpec{
		{
			name: "messages_to_responses",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIResponses,
			},
		},
		{
			name: "messages_to_chat",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIChatCompletions,
			},
		},
		{
			name: "responses_to_messages",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolAnthropicMessages,
			},
		},
		{
			name: "responses_to_chat",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolOpenAIChatCompletions,
			},
		},
		{
			name: "chat_to_responses",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolOpenAIResponses,
			},
		},
		{
			name: "chat_to_messages",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolAnthropicMessages,
			},
		},
		{
			name: "messages_to_gemini",
			route: testkit.ConvertRoute{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolGeminiGenerateContent,
			},
		},
	}

	// legacyMatrixScenarios lists all 33 canonical section 5.5 scenarios in
	// section order so baseline evaluation visits a fixed, complete catalog.
	legacyMatrixScenarios = []string{
		"text_basic",
		"text_unicode_split",
		"system_roles",
		"tool_single",
		"tool_parallel",
		"tool_parallel_interleaved",
		"tool_args_fragmented",
		"tool_args_empty",
		"tool_result_image",
		"tool_result_error",
		"tool_ids_missing",
		"reasoning_summary",
		"reasoning_tool_replay",
		"reasoning_token_foreign",
		"reasoning_carrier_roundtrip",
		"reasoning_carrier_native",
		"reasoning_encrypted_only",
		"legacy_history",
		"tools_custom",
		"tools_namespace",
		"tools_search",
		"tools_hosted_search",
		"image_input",
		"document_input",
		"structured_output",
		"stop_sequence",
		"max_tokens",
		"refusal",
		"usage_cache",
		"stream_truncated",
		"stream_error_event",
		"upstream_sse_quirks",
		"empty_response",
	}
)

// legacyMatrixRouteSpec pairs a stable baseline route slug with its testkit.ConvertRoute configuration.
type legacyMatrixRouteSpec struct {
	name  string               // stable route slug in legacy_baseline.json
	route testkit.ConvertRoute // client and upstream protocol pair
}

// legacyExchangeState carries per-request model, usage, and tool-mapping metadata
// from ConvertRequest into ConvertResponse and NewStream.
type legacyExchangeState struct {
	clientModel  string                     // client-visible model echoed in responses
	includeUsage bool                       // Chat stream_options.include_usage flag
	toolMapping  ResponsesClientToolMapping // lowered Responses client tool identities
}

// deterministicRuntimeSource supplies repeatable UTC timestamps and SHA-256
// random bytes for one conversion invocation.
type deterministicRuntimeSource struct {
	seq uint64 // monotonically increasing counter for synthetic IDs
}

// legacyBridgeConverter adapts legacy protocol/bridge conversion functions and
// production gateway driver pipelines to testkit.Converter.
type legacyBridgeConverter struct{}

// responsesToMessagesStream adapts ResponsesEventToAnthropicEvents and
// upstream/openai.ReadMessagesStreaming framing, sparse usage accumulation, and
// error rules to testkit.StreamConverter.
type responsesToMessagesStream struct {
	state       *ResponsesEventToAnthropicState // legacy bridge stream state
	usageAcc    protocolopenai.UsageAccumulator // sparse Responses usage accumulator
	sawTerminal bool                            // whether a terminal Responses event arrived
	terminated  bool                            // whether stream processing stopped
	errorSent   bool                            // whether an Anthropic SSE error frame was emitted
}

// chatToMessagesStream adapts upstream/openai.ScanCCStream chunk scanning,
// sparse usage accumulation, and ChatCompletionsChunkToAnthropicEvents
// conversion to testkit.StreamConverter.
type chatToMessagesStream struct {
	rt       Runtime                                // deterministic bridge runtime
	state    *ChatCompletionsToAnthropicStreamState // legacy Chat-to-Messages state
	usageAcc protocolopenai.UsageAccumulator        // sparse Chat usage accumulator
}

// messagesToResponsesStream adapts gateway/forward.ResponsesStreaming event
// framing, AnthropicEventToResponsesEvents conversion, and lowered client-tool
// restoration to testkit.StreamConverter.
type messagesToResponsesStream struct {
	rt       Runtime                            // deterministic bridge runtime
	state    *AnthropicEventToResponsesState    // legacy Messages-to-Responses state
	restorer *ResponsesClientToolStreamRestorer // lowered client-tool restorer
	usage    protocol.TokenUsage                // normalized Anthropic stream usage
}

// chatToResponsesStream adapts upstream/openai.ScanCCStream chunk scanning,
// ChatCompletionsChunkToResponsesEvents conversion, and tool-argument JSON
// validation to testkit.StreamConverter.
type chatToResponsesStream struct {
	rt          Runtime                                // deterministic bridge runtime
	clientModel string                                 // client-facing Responses model
	state       *ChatCompletionsToResponsesStreamState // legacy Chat-to-Responses state
	usageAcc    protocolopenai.UsageAccumulator        // sparse Chat usage accumulator
}

// responsesToChatStream adapts upstream/openai.ReadChatStreaming framing, sparse
// usage accumulation, and ResponsesEventToChatChunks conversion to
// testkit.StreamConverter.
type responsesToChatStream struct {
	state       *ResponsesEventToChatState      // legacy Responses-to-Chat state
	usageAcc    protocolopenai.UsageAccumulator // sparse Responses usage accumulator
	sawTerminal bool                            // whether a terminal Responses event arrived
	terminated  bool                            // whether stream processing stopped
	errorSent   bool                            // whether a Chat SSE error frame was emitted
}

// messagesToChatStream adapts gateway/forward.ChatStreaming's two-hop
// Anthropic-to-Responses-to-Chat stream conversion pipeline to testkit.StreamConverter.
type messagesToChatStream struct {
	rt        Runtime                         // deterministic bridge runtime
	anthState *AnthropicEventToResponsesState // first-hop Anthropic-to-Responses state
	ccState   *ResponsesEventToChatState      // second-hop Responses-to-Chat state
	usage     protocol.TokenUsage             // normalized Anthropic stream usage
}

// geminiToMessagesStream adapts upstream/gemini.HandleStreamingResponse usage
// merging, error framing, and NativeGeminiMessagesStream conversion to
// testkit.StreamConverter.
type geminiToMessagesStream struct {
	state       *NativeGeminiMessagesStream // legacy Gemini-to-Messages stream state
	clientModel string                      // client-visible Messages model
	msgID       string                      // deterministic message_start ID
	started     bool                        // whether Begin was already emitted
	completed   bool                        // whether finishReason or [DONE] arrived
	errorSent   bool                        // whether an error frame was already emitted
	mergedUsage map[string]json.RawMessage  // cross-frame merged usageMetadata fields
}

// newDeterministicRuntime constructs an isolated deterministicRuntimeSource
// starting at sequence zero for a single conversion step.
func newDeterministicRuntime() *deterministicRuntimeSource {
	return &deterministicRuntimeSource{}
}

// bridgeRuntime returns a bridge.Runtime backed by d with a fixed UTC clock
// and deterministic SHA-256 random byte generation.
func (d *deterministicRuntimeSource) bridgeRuntime() Runtime {
	return Runtime{
		Now:        func() time.Time { return time.Unix(legacySyntheticClockUnix, 0).UTC() },
		ReadRandom: d.readRandom,
	}
}

// geminiRuntime returns a NativeGeminiRuntime backed by d that mints sequential
// message IDs and deterministic hex tokens. Non-positive byte lengths passed to
// RandomHex return an empty string immediately without advancing d.seq.
func (d *deterministicRuntimeSource) geminiRuntime() NativeGeminiRuntime {
	return NativeGeminiRuntime{
		MessageID: func() string {
			d.seq++
			return fmt.Sprintf("msg_gem_%04d", d.seq)
		},
		RandomHex: func(n int) string {
			if n <= 0 {
				return ""
			}
			buf := make([]byte, n)
			_, _ = d.readRandom(buf)
			return hex.EncodeToString(buf)
		},
	}
}

// readRandom fills p with deterministic SHA-256 digests derived from
// monotonically incremented d.seq values. It always populates the entire slice
// and returns len(p) with a nil error.
func (d *deterministicRuntimeSource) readRandom(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		d.seq++
		var seed [8]byte
		binary.BigEndian.PutUint64(seed[:], d.seq)
		sum := sha256.Sum256(seed[:])
		n := copy(p[written:], sum[:])
		written += n
	}
	return len(p), nil
}

// ConvertRequest converts clientBody along route using the production legacy
// bridge pipeline for each supported (Client, Upstream) pair. Unsupported
// protocol pairs return an error without modifying caller slices.
func (legacyBridgeConverter) ConvertRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	switch {
	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolOpenAIResponses:
		return convertLegacyMessagesToResponsesRequest(route, clientBody)
	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolOpenAIChatCompletions:
		return convertLegacyMessagesToChatRequest(route, clientBody)
	case route.Client == protocol.ProtocolOpenAIResponses && route.Upstream == protocol.ProtocolAnthropicMessages:
		return convertLegacyResponsesToMessagesRequest(route, clientBody)
	case route.Client == protocol.ProtocolOpenAIResponses && route.Upstream == protocol.ProtocolOpenAIChatCompletions:
		return convertLegacyResponsesToChatRequest(route, clientBody)
	case route.Client == protocol.ProtocolOpenAIChatCompletions && route.Upstream == protocol.ProtocolOpenAIResponses:
		return convertLegacyChatToResponsesRequest(route, clientBody)
	case route.Client == protocol.ProtocolOpenAIChatCompletions && route.Upstream == protocol.ProtocolAnthropicMessages:
		return convertLegacyChatToMessagesRequest(route, clientBody)
	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolGeminiGenerateContent:
		return convertLegacyMessagesToGeminiRequest(route, clientBody)
	default:
		return testkit.ConvertedRequest{}, fmt.Errorf("unsupported legacy request route %s -> %s", route.Client, route.Upstream)
	}
}

// ConvertResponse converts a buffered upstream response body back into the
// client wire protocol along route. Per-request client model overrides and
// lowered client-tool mappings are read from req.State when present.
func (legacyBridgeConverter) ConvertResponse(route testkit.ConvertRoute, req testkit.ConvertedRequest, upstreamBody []byte) (testkit.ConvertedResponse, error) {
	st := extractLegacyExchangeState(route, req)
	rtSrc := newDeterministicRuntime()
	rt := rtSrc.bridgeRuntime()

	switch {
	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolOpenAIResponses:
		var resp ResponsesResponse
		if err := json.Unmarshal(upstreamBody, &resp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		out, err := json.Marshal(ResponsesToAnthropic(&resp, st.clientModel))
		return testkit.ConvertedResponse{Body: out}, err

	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolOpenAIChatCompletions:
		var ccResp ChatCompletionsResponse
		if err := json.Unmarshal(upstreamBody, &ccResp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		out, err := json.Marshal(ChatCompletionsResponseToAnthropic(rt, &ccResp, st.clientModel))
		return testkit.ConvertedResponse{Body: out}, err

	case route.Client == protocol.ProtocolOpenAIResponses && route.Upstream == protocol.ProtocolAnthropicMessages:
		var anthResp AnthropicResponse
		if err := json.Unmarshal(upstreamBody, &anthResp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		responsesResp := AnthropicToResponsesResponse(rt, &anthResp)
		if st.clientModel != "" {
			responsesResp.Model = st.clientModel
		}
		raw, err := json.Marshal(responsesResp)
		if err != nil {
			return testkit.ConvertedResponse{}, err
		}
		restored, _, err := RestoreResponsesClientToolPayload(raw, st.toolMapping)
		return testkit.ConvertedResponse{Body: restored}, err

	case route.Client == protocol.ProtocolOpenAIResponses && route.Upstream == protocol.ProtocolOpenAIChatCompletions:
		var ccResp ChatCompletionsResponse
		if err := json.Unmarshal(upstreamBody, &ccResp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		responsesResp := ChatCompletionsResponseToResponses(
			rt,
			&ccResp,
			st.clientModel,
			st.toolMapping.CustomTools,
			st.toolMapping.FunctionTools,
			st.toolMapping.ToolSearch,
			st.toolMapping.NamespaceTools,
		)
		out, err := json.Marshal(responsesResp)
		return testkit.ConvertedResponse{Body: out}, err

	case route.Client == protocol.ProtocolOpenAIChatCompletions && route.Upstream == protocol.ProtocolOpenAIResponses:
		var resp ResponsesResponse
		if err := json.Unmarshal(upstreamBody, &resp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		out, err := json.Marshal(ResponsesToChatCompletions(rt, &resp, st.clientModel))
		return testkit.ConvertedResponse{Body: out}, err

	case route.Client == protocol.ProtocolOpenAIChatCompletions && route.Upstream == protocol.ProtocolAnthropicMessages:
		var anthResp AnthropicResponse
		if err := json.Unmarshal(upstreamBody, &anthResp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		responsesResp := AnthropicToResponsesResponse(rt, &anthResp)
		out, err := json.Marshal(ResponsesToChatCompletions(rt, responsesResp, st.clientModel))
		return testkit.ConvertedResponse{Body: out}, err

	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolGeminiGenerateContent:
		var geminiResp map[string]any
		if err := json.Unmarshal(upstreamBody, &geminiResp); err != nil {
			return testkit.ConvertedResponse{}, err
		}
		msg, _ := NativeConvertGeminiToClaudeMessage(rtSrc.geminiRuntime(), geminiResp, st.clientModel, upstreamBody, false)
		out, err := json.Marshal(msg)
		return testkit.ConvertedResponse{Body: out}, err

	default:
		return testkit.ConvertedResponse{}, fmt.Errorf("unsupported legacy response route %s -> %s", route.Client, route.Upstream)
	}
}

// NewStream opens a stateful legacy stream converter matching the production
// gateway and upstream reader pipeline for route. Each stream starts with an
// isolated deterministic runtime source so repeated S7 cuts never share IDs.
func (legacyBridgeConverter) NewStream(route testkit.ConvertRoute, req testkit.ConvertedRequest) (testkit.StreamConverter, error) {
	st := extractLegacyExchangeState(route, req)
	rtSrc := newDeterministicRuntime()
	rt := rtSrc.bridgeRuntime()

	switch {
	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolOpenAIResponses:
		s := NewResponsesEventToAnthropicState(rt)
		s.Model = st.clientModel
		return &responsesToMessagesStream{state: s}, nil

	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolOpenAIChatCompletions:
		return &chatToMessagesStream{
			rt:    rt,
			state: NewChatCompletionsToAnthropicStreamState(rt, st.clientModel),
		}, nil

	case route.Client == protocol.ProtocolOpenAIResponses && route.Upstream == protocol.ProtocolAnthropicMessages:
		s := NewAnthropicEventToResponsesState(rt)
		s.Model = st.clientModel
		return &messagesToResponsesStream{
			rt:       rt,
			state:    s,
			restorer: NewResponsesClientToolStreamRestorer(st.toolMapping),
		}, nil

	case route.Client == protocol.ProtocolOpenAIResponses && route.Upstream == protocol.ProtocolOpenAIChatCompletions:
		s := NewChatCompletionsToResponsesStreamState(rt, st.clientModel)
		s.CustomTools = st.toolMapping.CustomTools
		s.FunctionTools = st.toolMapping.FunctionTools
		s.ToolSearchDeclared = st.toolMapping.ToolSearch
		s.NamespaceTools = st.toolMapping.NamespaceTools
		return &chatToResponsesStream{
			rt:          rt,
			clientModel: st.clientModel,
			state:       s,
		}, nil

	case route.Client == protocol.ProtocolOpenAIChatCompletions && route.Upstream == protocol.ProtocolOpenAIResponses:
		s := NewResponsesEventToChatState(rt)
		s.Model = st.clientModel
		// upstream/openai.ReadChatStreaming unconditionally sets IncludeUsage true even
		// when the Chat client omitted stream_options.include_usage so converted streams
		// emit a trailing usage chunk for downstream accounting unless route.IncludeUsage overrides it.
		s.IncludeUsage = true
		if route.IncludeUsage != nil {
			s.IncludeUsage = *route.IncludeUsage
		}
		return &responsesToChatStream{state: s}, nil

	case route.Client == protocol.ProtocolOpenAIChatCompletions && route.Upstream == protocol.ProtocolAnthropicMessages:
		anthState := NewAnthropicEventToResponsesState(rt)
		anthState.Model = st.clientModel
		ccState := NewResponsesEventToChatState(rt)
		ccState.Model = st.clientModel
		ccState.IncludeUsage = st.includeUsage
		if route.IncludeUsage != nil {
			ccState.IncludeUsage = *route.IncludeUsage
		}
		return &messagesToChatStream{
			rt:        rt,
			anthState: anthState,
			ccState:   ccState,
		}, nil

	case route.Client == protocol.ProtocolAnthropicMessages && route.Upstream == protocol.ProtocolGeminiGenerateContent:
		gemRt := rtSrc.geminiRuntime()
		return &geminiToMessagesStream{
			state:       NewNativeGeminiMessagesStream(gemRt),
			clientModel: st.clientModel,
			msgID:       gemRt.MessageID(),
		}, nil

	default:
		return nil, fmt.Errorf("unsupported legacy stream route %s -> %s", route.Client, route.Upstream)
	}
}

// convertLegacyMessagesToResponsesRequest mirrors openaiforward.RunMessages
// over an incoming Anthropic Messages JSON payload. ClientModel falls back from
// route.ClientModel to req.Model and "claude-sonnet-4-5", route.UpstreamModel
// overrides the outgoing model when set, and upstream Responses streaming is
// forced true.
func convertLegacyMessagesToResponsesRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	var req AnthropicRequest
	if err := json.Unmarshal(clientBody, &req); err != nil {
		return testkit.ConvertedRequest{}, err
	}
	clientModel := firstNonEmptyString(route.ClientModel, req.Model, "claude-sonnet-4-5")
	if route.UpstreamModel != "" {
		req.Model = route.UpstreamModel
	}
	responsesReq, err := AnthropicToResponses(&req, RequestOptions{SupportsMaxEffort: true})
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	responsesReq.Stream = true
	body, err := json.Marshal(responsesReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body:  body,
		State: legacyExchangeState{clientModel: clientModel},
	}, nil
}

// convertLegacyMessagesToChatRequest mirrors openaiforward.MessagesViaRawChat
// over an incoming Anthropic Messages JSON payload. ClientModel falls back from
// route.ClientModel to req.Model and "claude-sonnet-4-5", route.UpstreamModel
// overrides the outgoing Chat model when set, and streaming requests inject
// stream_options.include_usage.
func convertLegacyMessagesToChatRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	var req AnthropicRequest
	if err := json.Unmarshal(clientBody, &req); err != nil {
		return testkit.ConvertedRequest{}, err
	}
	clientModel := firstNonEmptyString(route.ClientModel, req.Model, "claude-sonnet-4-5")
	clientStream := req.Stream
	if route.UpstreamModel != "" {
		req.Model = route.UpstreamModel
	}
	chatReq, err := AnthropicToChatCompletionsRequest(&req, RequestOptions{SupportsMaxEffort: true})
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	if clientStream {
		chatReq.StreamOptions = &protocolopenai.ChatStreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(chatReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body:  body,
		State: legacyExchangeState{clientModel: clientModel},
	}, nil
}

// convertLegacyResponsesToMessagesRequest mirrors gateway/forward.AsResponses
// and openaiforward.ForwardNativeResponses, lowering custom, namespace, and
// tool_search client tools before calling ResponsesToAnthropicRequest. Outgoing
// Anthropic requests force stream true, honor route.UpstreamModel when
// non-empty, and store the client model fallback ("gpt-5") plus tool mappings
// in ConvertedRequest.State.
func convertLegacyResponsesToMessagesRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	adaptedBody, mapping, err := adaptLegacyResponsesClientToolsForMessages(clientBody)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	var req ResponsesRequest
	if err := json.Unmarshal(adaptedBody, &req); err != nil {
		return testkit.ConvertedRequest{}, err
	}
	clientModel := firstNonEmptyString(route.ClientModel, req.Model, "gpt-5")
	anthReq, err := ResponsesToAnthropicRequest(&req)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	anthReq.Stream = true
	if route.UpstreamModel != "" {
		anthReq.Model = route.UpstreamModel
	}
	body, err := json.Marshal(anthReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body: body,
		State: legacyExchangeState{
			clientModel: clientModel,
			toolMapping: mapping,
		},
	}, nil
}

// adaptLegacyResponsesClientToolsForMessages mirrors
// gateway/forward.AdaptResponsesClientToolsForAnthropic by lifting
// additional_tools items before lowering custom, namespace, and tool_search
// declarations into ordinary function tools. When neither pass mutates the
// payload, the original body bytes are returned unchanged.
func adaptLegacyResponsesClientToolsForMessages(body []byte) ([]byte, ResponsesClientToolMapping, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var requestBody map[string]any
	if err := dec.Decode(&requestBody); err != nil {
		return body, ResponsesClientToolMapping{}, err
	}
	additionalChanged, err := liftLegacyResponsesAdditionalTools(requestBody)
	if err != nil {
		return body, ResponsesClientToolMapping{}, err
	}
	mapping, changed, err := AdaptResponsesClientTools(requestBody)
	if err != nil {
		return body, ResponsesClientToolMapping{}, err
	}
	if !changed && !additionalChanged {
		return body, mapping, nil
	}
	rebuilt, err := json.Marshal(requestBody)
	if err != nil {
		return body, ResponsesClientToolMapping{}, err
	}
	return rebuilt, mapping, nil
}

// liftLegacyResponsesAdditionalTools mirrors gateway/forward.LiftResponsesAdditionalTools,
// moving inline input items of type "additional_tools" into top-level tools. It
// returns an error if an additional_tools item carries a non-array tools field.
func liftLegacyResponsesAdditionalTools(requestBody map[string]any) (bool, error) {
	input, ok := requestBody["input"].([]any)
	if !ok {
		return false, nil
	}
	tools, _ := requestBody["tools"].([]any)
	kept := make([]any, 0, len(input))
	changed := false
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(fmt.Sprint(item["type"])) != "additional_tools" {
			kept = append(kept, raw)
			continue
		}
		additional, ok := item["tools"].([]any)
		if !ok {
			return false, errors.New("additional_tools.tools must be an array")
		}
		tools = append(tools, additional...)
		changed = true
	}
	if !changed {
		return false, nil
	}
	requestBody["tools"] = tools
	requestBody["input"] = kept
	return true, nil
}

// convertLegacyResponsesToChatRequest mirrors openaiforward.ResponsesViaRawChat
// by indexing plaintext reasoning summaries in req.Input for
// ReasoningContentByID lookup before calling
// ResponsesToChatCompletionsRequestWithMapping. Streaming requests inject
// stream_options.include_usage, route.UpstreamModel overrides the outgoing
// model when set, and ConvertedRequest.State retains the client model fallback
// ("gpt-5") with lowered tool mappings.
func convertLegacyResponsesToChatRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	var req ResponsesRequest
	if err := json.Unmarshal(clientBody, &req); err != nil {
		return testkit.ConvertedRequest{}, err
	}
	clientModel := firstNonEmptyString(route.ClientModel, req.Model, "gpt-5")
	reasoningByID := indexPlaintextResponsesReasoningByID(req.Input)
	chatReq, mapping, err := ResponsesToChatCompletionsRequestWithMapping(&req, &ResponsesToChatOptions{
		ReasoningContentByID: func(id string) string { return reasoningByID[id] },
	})
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	if route.UpstreamModel != "" {
		chatReq.Model = route.UpstreamModel
	}
	if req.Stream {
		chatReq.StreamOptions = &protocolopenai.ChatStreamOptions{IncludeUsage: true}
	}
	body, err := json.Marshal(chatReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body: body,
		State: legacyExchangeState{
			clientModel: clientModel,
			toolMapping: mapping,
		},
	}, nil
}

// indexPlaintextResponsesReasoningByID mirrors session.ReasoningHistory.FromInput
// by indexing non-empty plaintext reasoning summaries from structured Responses
// input arrays by item ID. String shorthand or unparseable input payloads return
// nil without failing conversion, and items missing an ID or summary text are skipped.
func indexPlaintextResponsesReasoningByID(rawInput json.RawMessage) map[string]string {
	var items []json.RawMessage
	// Non-array Responses inputs (such as plain prompt strings) carry no
	// structured reasoning items and must fall through without failing request conversion.
	if err := json.Unmarshal(rawInput, &items); err != nil {
		return nil
	}
	var out map[string]string
	for _, raw := range items {
		id, text, ok := ExtractResponsesReasoningItem(raw)
		if !ok || id == "" || text == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[id] = text
	}
	return out
}

// convertLegacyChatToResponsesRequest mirrors openaiforward.RunChat over an
// incoming Chat Completions JSON payload. ClientModel falls back from
// route.ClientModel to req.Model and "gpt-4o", route.UpstreamModel overrides
// the outgoing Responses model when set, and stream_options.include_usage is
// saved in ConvertedRequest.State.
func convertLegacyChatToResponsesRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	var req ChatCompletionsRequest
	if err := json.Unmarshal(clientBody, &req); err != nil {
		return testkit.ConvertedRequest{}, err
	}
	clientModel := firstNonEmptyString(route.ClientModel, req.Model, "gpt-4o")
	includeUsage := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
	if route.UpstreamModel != "" {
		req.Model = route.UpstreamModel
	}
	responsesReq, err := ChatCompletionsToResponses(&req, RequestOptions{SupportsMaxEffort: true})
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	body, err := json.Marshal(responsesReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body: body,
		State: legacyExchangeState{
			clientModel:  clientModel,
			includeUsage: includeUsage,
		},
	}, nil
}

// convertLegacyChatToMessagesRequest mirrors gateway/forward.AsChat and
// openaiforward.ForwardNativeChat by converting Chat requests into Responses
// and then Anthropic Messages. Outgoing Anthropic requests force stream true,
// apply route.UpstreamModel when set, and record the client model fallback
// ("gpt-4o") plus stream_options.include_usage in ConvertedRequest.State.
func convertLegacyChatToMessagesRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	var ccReq ChatCompletionsRequest
	if err := json.Unmarshal(clientBody, &ccReq); err != nil {
		return testkit.ConvertedRequest{}, err
	}
	clientModel := firstNonEmptyString(route.ClientModel, ccReq.Model, "gpt-4o")
	includeUsage := ccReq.StreamOptions != nil && ccReq.StreamOptions.IncludeUsage
	responsesReq, err := ChatCompletionsToResponses(&ccReq, RequestOptions{SupportsMaxEffort: true})
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	anthReq, err := ResponsesToAnthropicRequest(responsesReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	anthReq.Stream = true
	if route.UpstreamModel != "" {
		anthReq.Model = route.UpstreamModel
	}
	body, err := json.Marshal(anthReq)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body: body,
		State: legacyExchangeState{
			clientModel:  clientModel,
			includeUsage: includeUsage,
		},
	}, nil
}

// convertLegacyMessagesToGeminiRequest mirrors googleforward.Gemini.Forward and
// gatewayprovider.GeminiThinking over raw Anthropic Messages JSON bytes. It
// resolves Gemini thinking controls, injects DummyThoughtSignature for replayed
// tool calls lacking native Gemini signatures, and stores the client model
// fallback ("claude-sonnet-4-5") in ConvertedRequest.State.
func convertLegacyMessagesToGeminiRequest(route testkit.ConvertRoute, clientBody []byte) (testkit.ConvertedRequest, error) {
	clientModel := firstNonEmptyString(
		route.ClientModel,
		strings.TrimSpace(gjson.GetBytes(clientBody, "model").String()),
		"claude-sonnet-4-5",
	)
	thinking, err := ResolveGeminiThinking(ParseGeminiThinkingInput(clientBody), GeminiThinkingOptions{})
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	body, err := NativeConvertClaudeMessagesToGeminiGenerateContent(NativeGeminiOptions{
		DummyThoughtSignature: DummyThoughtSignature,
		Thinking:              thinking,
	}, clientBody)
	if err != nil {
		return testkit.ConvertedRequest{}, err
	}
	return testkit.ConvertedRequest{
		Body:  body,
		State: legacyExchangeState{clientModel: clientModel},
	}, nil
}

// Write converts one upstream Responses SSE frame into Anthropic Messages SSE
// frames, mirroring upstream/openai.ReadMessagesStreaming and accumulating
// sparse usage via ObserveResponsesEvent. Blank frames, frames after
// termination, and malformed JSON lines return nil without error, while
// response.failed or error events emit an Anthropic error frame and halt conversion.
func (s *responsesToMessagesStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	trimmed := strings.TrimSpace(string(frame.Data))
	if trimmed == "" || s.terminated {
		return nil, nil, nil
	}
	if trimmed == "[DONE]" {
		if !s.sawTerminal {
			s.terminated = true
		}
		return nil, nil, nil
	}

	// upstream/openai.ReadMessagesStreaming decodes SSE lines via
	// OpenAICompatPayloadWithEventType without ResponseLifecycleNormalizer and
	// skips malformed JSON frames instead of aborting the stream so later valid
	// Responses events still convert.
	payload := protocolopenai.OpenAICompatPayloadWithEventType(string(frame.Data), frame.Event)
	var evt ResponsesStreamEvent
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		return nil, nil, nil
	}
	_ = s.usageAcc.ObserveResponsesEvent([]byte(payload), &evt)

	evType := strings.TrimSpace(evt.Type)
	if evType == "response.failed" || evType == "error" {
		s.terminated = true
		s.errorSent = true
		msg := extractLegacyOpenAIStreamErrorMessage([]byte(payload))
		return []testkit.SSEFrame{makeLegacyAnthropicErrorFrame("api_error", msg)}, nil, nil
	}
	if isLegacyResponsesTerminalEvent(evType) {
		s.sawTerminal = true
		s.terminated = true
	}

	events := ResponsesEventToAnthropicEvents(&evt, s.state)
	frames, err := marshalAnthropicStreamEvents(events)
	return frames, nil, err
}

// Close finalizes a Responses-to-Messages stream via
// FinalizeResponsesAnthropicStream at normal completion, or emits an Anthropic
// SSE error frame when cause is non-nil or no terminal Responses event arrived.
// Once message_stop or an error frame has already been emitted, Close returns
// nil slices as a no-op.
func (s *responsesToMessagesStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	if s.errorSent || s.state.MessageStopSent {
		return nil, nil, nil
	}
	// ReadMessagesStreaming returns an IncompleteStreamError when EOF arrives
	// before a terminal Responses event, which httpapi renders as event: error.
	if cause != nil || !s.sawTerminal {
		s.errorSent = true
		return []testkit.SSEFrame{makeLegacyAnthropicErrorFrame("api_error", "Upstream request failed")}, nil, nil
	}
	frames, err := marshalAnthropicStreamEvents(FinalizeResponsesAnthropicStream(s.state))
	return frames, nil, err
}

// Write converts one upstream Chat Completions SSE frame into Anthropic
// Messages SSE frames, mirroring upstream/openai.ScanCCStream and
// ReadCCAsMessagesStreaming. Blank frames, [DONE] sentinels, and malformed JSON
// chunks return nil without error while valid usage objects update the sparse
// usage accumulator before chunk conversion.
func (s *chatToMessagesStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	trimmed := strings.TrimSpace(string(frame.Data))
	if trimmed == "" || trimmed == "[DONE]" {
		return nil, nil, nil
	}
	var snapshot *protocolopenai.ResponsesUsage
	if node := gjson.Get(trimmed, "usage"); node.IsObject() {
		snapshot = s.usageAcc.Observe([]byte(node.Raw))
	}
	var chunk ChatCompletionsChunk
	// upstream/openai.ScanCCStream ignores JSON unmarshal failures on individual
	// SSE data lines so non-JSON keepalives or malformed chunks do not abort
	// subsequent Chat chunks.
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil, nil, nil
	}
	if snapshot != nil {
		chunk.Usage = protocolopenai.ChatUsageFromResponses(snapshot)
	}
	events := ChatCompletionsChunkToAnthropicEvents(s.rt, &chunk, s.state)
	frames, err := marshalAnthropicStreamEvents(events)
	return frames, nil, err
}

// Close finalizes a Chat-to-Messages stream via
// FinalizeChatCompletionsAnthropicStream on clean EOF, mirroring
// upstream/openai.ReadCCAsMessagesStreaming. If MessageStopSent is already set
// Close returns nil as a no-op, and a non-nil cause emits the gateway's
// Anthropic SSE error frame.
func (s *chatToMessagesStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	if s.state.MessageStopSent {
		return nil, nil, nil
	}
	if cause != nil {
		return []testkit.SSEFrame{makeLegacyAnthropicErrorFrame("api_error", "Upstream request failed")}, nil, nil
	}
	frames, err := marshalAnthropicStreamEvents(FinalizeChatCompletionsAnthropicStream(s.rt, s.state))
	return frames, nil, err
}

// Write converts one upstream Anthropic Messages SSE frame into Responses SSE
// frames, mirroring gateway/forward.ResponsesStreaming and restoring lowered
// client tools via ResponsesClientToolStreamRestorer. Empty or malformed JSON
// frames return nil without error, and frames omitting payload type fall back
// to frame.Event.
func (s *messagesToResponsesStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 {
		return nil, nil, nil
	}
	var evt AnthropicStreamEvent
	// gateway/forward.ResponsesStreaming logs and skips unparseable SSE JSON
	// payloads instead of aborting the scanner so subsequent Anthropic message
	// and usage events in the same stream still convert.
	if err := json.Unmarshal(trimmed, &evt); err != nil {
		return nil, nil, nil
	}
	if evt.Type == "" {
		evt.Type = frame.Event
	}
	protocolanthropic.NormalizeStreamUsage(trimmed, &evt, &s.usage)
	events := AnthropicEventToResponsesEvents(s.rt, &evt, s.state)
	frames, err := s.restoreAndFrameResponsesEvents(events)
	return frames, nil, err
}

// Close finalizes a Messages-to-Responses stream via
// FinalizeAnthropicResponsesStream and client-tool restoration at EOF or when
// StopReason was already observed. When cause is non-nil while CompletedSent is
// false and StopReason is empty, Close emits
// gateway/forward.writeConversionStreamError's response.failed frame.
func (s *messagesToResponsesStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	// gateway/forward.writeConversionStreamError synthesizes response.failed
	// directly from state.ResponseID and state.SequenceNumber, leaving ResponseID
	// empty before message_start and bypassing open-item closure and s.restorer.
	if cause != nil && !s.state.CompletedSent && s.state.StopReason == "" {
		failed := ResponsesStreamEvent{
			Type:           "response.failed",
			SequenceNumber: s.state.SequenceNumber,
			Response: &ResponsesResponse{
				ID:        s.state.ResponseID,
				Object:    "response",
				CreatedAt: s.state.Created,
				Model:     s.state.Model,
				Status:    "failed",
				Error: &protocolopenai.ResponsesError{
					Code:    "upstream_stream_error",
					Message: "Upstream stream could not be read completely",
				},
				Output: []ResponsesOutput{},
			},
		}
		raw, err := json.Marshal(failed)
		if err != nil {
			return nil, nil, err
		}
		return []testkit.SSEFrame{{Event: "response.failed", Data: raw, Terminal: true}}, nil, nil
	}
	frames, err := s.restoreAndFrameResponsesEvents(FinalizeAnthropicResponsesStream(s.state))
	return frames, nil, err
}

// restoreAndFrameResponsesEvents marshals bridge ResponsesStreamEvent values
// and passes each payload through s.restorer.RestoreEvent to expand lowered
// custom, namespace, and tool_search items. Each restored JSON payload is
// wrapped in an SSE frame whose Event header matches its top-level type field.
func (s *messagesToResponsesStream) restoreAndFrameResponsesEvents(events []ResponsesStreamEvent) ([]testkit.SSEFrame, error) {
	var out []testkit.SSEFrame
	for _, evt := range events {
		payload, err := json.Marshal(evt)
		if err != nil {
			return nil, err
		}
		restoredPayloads, _, err := s.restorer.RestoreEvent(payload)
		if err != nil {
			return nil, err
		}
		for _, restored := range restoredPayloads {
			evType := gjson.GetBytes(restored, "type").String()
			out = append(out, testkit.SSEFrame{Event: evType, Data: restored})
		}
	}
	return out, nil
}

// Write converts one upstream Chat Completions SSE frame into Responses SSE
// frames, mirroring upstream/openai.ScanCCStream and ReadCCAsResponsesStreaming.
// Blank frames, [DONE] sentinels, and malformed JSON chunks return nil without
// error while valid usage objects update the sparse usage accumulator.
func (s *chatToResponsesStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	trimmed := strings.TrimSpace(string(frame.Data))
	if trimmed == "" || trimmed == "[DONE]" {
		return nil, nil, nil
	}
	var snapshot *protocolopenai.ResponsesUsage
	if node := gjson.Get(trimmed, "usage"); node.IsObject() {
		snapshot = s.usageAcc.Observe([]byte(node.Raw))
	}
	var chunk ChatCompletionsChunk
	// upstream/openai.ScanCCStream ignores JSON decode errors on individual SSE
	// data lines and continues scanning so isolated malformed frames do not drop
	// later Chat chunks.
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil, nil, nil
	}
	if snapshot != nil {
		chunk.Usage = protocolopenai.ChatUsageFromResponses(snapshot)
	}
	events := ChatCompletionsChunkToResponsesEvents(s.rt, &chunk, s.state)
	frames, err := marshalResponsesStreamEvents(events)
	return frames, nil, err
}

// Close returns nil immediately when CompletedSent is already true, or emits
// FinalizeChatCompletionsResponsesStream events followed by [DONE] on valid
// normal completion. When cause is non-nil or ValidateToolCallArguments rejects
// incomplete tool JSON, Close emits httpapi.WriteResponsesFailedSSE's fallback
// response.failed frame.
func (s *chatToResponsesStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	if s.state.CompletedSent {
		return nil, nil, nil
	}
	if cause != nil {
		return []testkit.SSEFrame{makeLegacyGatewayResponsesFailedFrame(s.clientModel, s.state.Created, "Upstream request failed")}, nil, nil
	}
	// upstream/openai.ReadCCAsResponsesStreaming rejects incomplete tool call
	// JSON via ValidateToolCallArguments at EOF, causing httpapi to emit
	// WriteResponsesFailedSSE instead of finalizing response.completed with broken arguments.
	if err := s.state.ValidateToolCallArguments(); err != nil {
		return []testkit.SSEFrame{makeLegacyGatewayResponsesFailedFrame(s.clientModel, s.state.Created, "Upstream request failed")}, nil, nil
	}
	frames, err := marshalResponsesStreamEvents(FinalizeChatCompletionsResponsesStream(s.rt, s.state))
	if err != nil {
		return nil, nil, err
	}
	frames = append(frames, testkit.SSEFrame{Data: []byte("[DONE]"), Terminal: true})
	return frames, nil, nil
}

// Write converts one upstream Responses SSE frame into Chat Completions SSE
// chunks, mirroring upstream/openai.ReadChatStreaming and merging sparse usage
// via ObserveResponsesEvent. Blank frames, post-termination frames, and
// malformed JSON lines return nil without error, while response.failed or error
// events emit a Chat error frame and halt conversion.
func (s *responsesToChatStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	trimmed := strings.TrimSpace(string(frame.Data))
	if trimmed == "" || s.terminated {
		return nil, nil, nil
	}
	if trimmed == "[DONE]" {
		if !s.sawTerminal {
			s.terminated = true
		}
		return nil, nil, nil
	}

	// upstream/openai.ReadChatStreaming runs OpenAICompatPayloadWithEventType
	// without ResponseLifecycleNormalizer and skips malformed JSON frames so
	// non-JSON lines do not abort subsequent Responses stream events.
	payload := protocolopenai.OpenAICompatPayloadWithEventType(string(frame.Data), frame.Event)
	var evt ResponsesStreamEvent
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		return nil, nil, nil
	}
	_ = s.usageAcc.ObserveResponsesEvent([]byte(payload), &evt)

	evType := strings.TrimSpace(evt.Type)
	if evType == "response.failed" || evType == "error" {
		s.terminated = true
		s.errorSent = true
		msg := extractLegacyOpenAIStreamErrorMessage([]byte(payload))
		return []testkit.SSEFrame{makeLegacyChatErrorFrame("upstream_error", "", msg)}, nil, nil
	}
	if isLegacyResponsesTerminalEvent(evType) {
		s.sawTerminal = true
		s.terminated = true
	}

	chunks := ResponsesEventToChatChunks(&evt, s.state)
	frames, err := marshalChatChunks(chunks)
	return frames, nil, err
}

// Close returns nil as a no-op once an error frame was already sent, or emits
// FinalizeResponsesChatStream chunks followed by [DONE] after a terminal
// Responses event. A non-nil cause emits an upstream_stream_read_error Chat
// error frame, while EOF without sawTerminal emits a generic upstream_error frame.
func (s *responsesToChatStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	if s.errorSent {
		return nil, nil, nil
	}
	if cause != nil {
		s.errorSent = true
		return []testkit.SSEFrame{makeLegacyChatErrorFrame("upstream_error", "upstream_stream_read_error", "Upstream stream interrupted before completion")}, nil, nil
	}
	if !s.sawTerminal {
		s.errorSent = true
		return []testkit.SSEFrame{makeLegacyChatErrorFrame("upstream_error", "", "Upstream request failed")}, nil, nil
	}
	frames, err := marshalChatChunks(FinalizeResponsesChatStream(s.state))
	if err != nil {
		return nil, nil, err
	}
	frames = append(frames, testkit.SSEFrame{Data: []byte("[DONE]"), Terminal: true})
	return frames, nil, nil
}

// Write converts one upstream Anthropic Messages SSE frame through
// AnthropicEventToResponsesEvents and ResponsesEventToChatChunks into Chat SSE
// frames, mirroring gateway/forward.ChatStreaming. Empty or malformed JSON
// frames return nil without error, and frames omitting payload type fall back
// to frame.Event.
func (s *messagesToChatStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 {
		return nil, nil, nil
	}
	var evt AnthropicStreamEvent
	// gateway/forward.ChatStreaming logs and ignores malformed SSE JSON payloads
	// instead of aborting the scanner so later Anthropic content and usage frames
	// still convert.
	if err := json.Unmarshal(trimmed, &evt); err != nil {
		return nil, nil, nil
	}
	if evt.Type == "" {
		evt.Type = frame.Event
	}
	protocolanthropic.NormalizeStreamUsage(trimmed, &evt, &s.usage)

	var out []testkit.SSEFrame
	for _, resEvt := range AnthropicEventToResponsesEvents(s.rt, &evt, s.anthState) {
		chunks := ResponsesEventToChatChunks(&resEvt, s.ccState)
		frames, err := marshalChatChunks(chunks)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, frames...)
	}
	return out, nil, nil
}

// Close flushes FinalizeAnthropicResponsesStream through
// ResponsesEventToChatChunks and FinalizeResponsesChatStream followed by [DONE]
// at normal EOF or after StopReason was observed. When cause is non-nil while
// CompletedSent is false and StopReason is empty, Close emits
// gateway/forward.writeConversionStreamError's Chat JSON error frame.
func (s *messagesToChatStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	if cause != nil && !s.anthState.CompletedSent && s.anthState.StopReason == "" {
		errPayload, err := json.Marshal(map[string]any{
			"error": &protocolopenai.ResponsesError{
				Code:    "upstream_stream_error",
				Message: "Upstream stream could not be read completely",
			},
		})
		if err != nil {
			return nil, nil, err
		}
		return []testkit.SSEFrame{{Data: errPayload, Terminal: true}}, nil, nil
	}

	var out []testkit.SSEFrame
	for _, resEvt := range FinalizeAnthropicResponsesStream(s.anthState) {
		chunks := ResponsesEventToChatChunks(&resEvt, s.ccState)
		frames, err := marshalChatChunks(chunks)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, frames...)
	}
	finalFrames, err := marshalChatChunks(FinalizeResponsesChatStream(s.ccState))
	if err != nil {
		return nil, nil, err
	}
	out = append(out, finalFrames...)
	out = append(out, testkit.SSEFrame{Data: []byte("[DONE]"), Terminal: true})
	return out, nil, nil
}

// Write converts one upstream Gemini SSE frame into Messages SSE frames,
// mirroring upstream/gemini.HandleStreamingResponse and ReadGeminiStream.
// Begin is emitted before the first frame, and non-object or error payloads
// emit an Anthropic SSE error frame without closing open blocks.
func (s *geminiToMessagesStream) Write(frame testkit.SSEFrame) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	var out []testkit.SSEFrame
	if !s.started {
		s.started = true
		beginFrames, err := marshalNativeGeminiMessageEvents(s.state.Begin(s.msgID, s.clientModel))
		if err != nil {
			return nil, nil, err
		}
		out = append(out, beginFrames...)
	}
	if s.errorSent {
		return out, nil, nil
	}

	trimmed := bytes.TrimSpace(frame.Data)
	if len(trimmed) == 0 {
		return out, nil, nil
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		s.completed = true
		return out, nil, nil
	}

	root := gjson.ParseBytes(trimmed)
	if !root.IsObject() {
		s.errorSent = true
		out = append(out, makeLegacyAnthropicErrorFrame("upstream_error", "Upstream stream contained invalid JSON"))
		return out, nil, nil
	}
	errVal := root.Get("error")
	if frame.Event == "error" || (errVal.Exists() && errVal.Type != gjson.Null) {
		s.errorSent = true
		msg := strings.TrimSpace(errVal.Get("message").String())
		if msg == "" {
			msg = "Upstream stream failed"
		}
		out = append(out, makeLegacyAnthropicErrorFrame("upstream_error", msg))
		return out, nil, nil
	}

	if usage := root.Get("usageMetadata"); usage.IsObject() {
		if s.mergedUsage == nil {
			s.mergedUsage = make(map[string]json.RawMessage)
		}
		usage.ForEach(func(key, value gjson.Result) bool {
			if value.Type != gjson.Null {
				s.mergedUsage[key.String()] = json.RawMessage(value.Raw)
			}
			return true
		})
	}
	root.Get("candidates").ForEach(func(_, cand gjson.Result) bool {
		fr := strings.TrimSpace(cand.Get("finishReason").String())
		if fr != "" && fr != "FINISH_REASON_UNSPECIFIED" {
			s.completed = true
		}
		return true
	})

	var payload map[string]any
	// ReadGeminiStream converts malformed JSON chunks into an Anthropic SSE
	// error event rather than returning a Go error before writing to the stream.
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		s.errorSent = true
		out = append(out, makeLegacyAnthropicErrorFrame("upstream_error", "Upstream stream contained invalid JSON"))
		return out, nil, nil
	}
	stepFrames, err := marshalNativeGeminiMessageEvents(s.state.Process(payload, trimmed))
	if err != nil {
		return nil, nil, err
	}
	out = append(out, stepFrames...)
	return out, nil, nil
}

// Close emits Begin first when no frame was written before closure, returns
// early if an error frame was already sent, and replays merged usageMetadata
// before finishing. Streams that observed finishReason or [DONE] emit
// NativeGeminiMessagesStream.Finish, whereas incomplete or truncated streams
// emit an Anthropic upstream_error frame.
func (s *geminiToMessagesStream) Close(cause error) ([]testkit.SSEFrame, []testkit.ConversionLoss, error) {
	var out []testkit.SSEFrame
	if !s.started {
		s.started = true
		beginFrames, err := marshalNativeGeminiMessageEvents(s.state.Begin(s.msgID, s.clientModel))
		if err != nil {
			return nil, nil, err
		}
		out = append(out, beginFrames...)
	}
	if s.errorSent {
		return out, nil, nil
	}

	if len(s.mergedUsage) > 0 {
		usageBytes, err := json.Marshal(map[string]any{"usageMetadata": s.mergedUsage})
		if err != nil {
			return nil, nil, err
		}
		var usagePayload map[string]any
		if err := json.Unmarshal(usageBytes, &usagePayload); err != nil {
			return nil, nil, err
		}
		// HandleStreamingResponse replays merged usageMetadata into Process while
		// discarding its yielded events so Finish emits complete sparse counters.
		for range s.state.Process(usagePayload, usageBytes) {
		}
	}

	// ReadGeminiStream treats a post-finishReason tail read error as
	// incompleteTail rather than revoking completion, whereas missing
	// finishReason on either EOF or read error emits an Anthropic error frame.
	if !s.completed {
		s.errorSent = true
		msg := "Upstream stream ended before completion"
		if cause != nil {
			msg = "Failed to read upstream stream"
		}
		out = append(out, makeLegacyAnthropicErrorFrame("upstream_error", msg))
		return out, nil, nil
	}

	finishFrames, err := marshalNativeGeminiMessageEvents(s.state.Finish())
	if err != nil {
		return nil, nil, err
	}
	out = append(out, finishFrames...)
	return out, nil, nil
}

// extractLegacyExchangeState returns the legacyExchangeState stored in
// req.State by ConvertRequest when present. When req.State is nil or holds
// another type, it falls back to route.ClientModel or "test-model" with
// zero-valued usage and tool mappings.
func extractLegacyExchangeState(route testkit.ConvertRoute, req testkit.ConvertedRequest) legacyExchangeState {
	if st, ok := req.State.(legacyExchangeState); ok {
		return st
	}
	return legacyExchangeState{
		clientModel: firstNonEmptyString(route.ClientModel, "test-model"),
	}
}

// firstNonEmptyString trims leading and trailing whitespace from each entry in
// candidates and returns the first non-empty value. When every candidate is
// empty or whitespace-only, it returns the empty string.
func firstNonEmptyString(candidates ...string) string {
	for _, c := range candidates {
		if trimmed := strings.TrimSpace(c); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// isLegacyResponsesTerminalEvent reports whether eventType ends an OpenAI
// Responses SSE lifecycle according to upstream/openai.IsCompatResponsesTerminalEvent.
func isLegacyResponsesTerminalEvent(eventType string) bool {
	switch strings.TrimSpace(eventType) {
	case "response.completed", "response.done", "response.incomplete",
		"response.failed", "response.cancelled", "response.canceled":
		return true
	default:
		return false
	}
}

// extractLegacyOpenAIStreamErrorMessage extracts a trimmed error description
// from payload by checking error.message before response.error.message. When
// neither path yields a non-empty string, it returns the gateway fallback
// message "Upstream stream failed".
func extractLegacyOpenAIStreamErrorMessage(payload []byte) string {
	if msg := strings.TrimSpace(gjson.GetBytes(payload, "error.message").String()); msg != "" {
		return msg
	}
	if msg := strings.TrimSpace(gjson.GetBytes(payload, "response.error.message").String()); msg != "" {
		return msg
	}
	return "Upstream stream failed"
}

// makeLegacyAnthropicErrorFrame builds a terminal Anthropic SSE error frame
// with event header "error", matching httpapi.WriteAnthropicStreamingError.
func makeLegacyAnthropicErrorFrame(errType, message string) testkit.SSEFrame {
	raw, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errType,
			"message": message,
		},
	})
	return testkit.SSEFrame{Event: "error", Data: raw, Terminal: true}
}

// makeLegacyChatErrorFrame builds a terminal unnamed Chat Completions SSE error
// frame matching httpapi.writeOpenAIGenericErrorSSE. Non-empty code values
// populate error.code, whereas an empty code omits that member from the
// serialized error object.
func makeLegacyChatErrorFrame(errType, code, message string) testkit.SSEFrame {
	errObj := map[string]any{
		"type":    errType,
		"message": message,
	}
	if code != "" {
		errObj["code"] = code
	}
	raw, _ := json.Marshal(map[string]any{"error": errObj})
	return testkit.SSEFrame{Data: raw, Terminal: true}
}

// makeLegacyGatewayResponsesFailedFrame builds a terminal response.failed SSE
// frame matching httpapi.WriteResponsesFailedSSE, which omits top-level sequence_number.
func makeLegacyGatewayResponsesFailedFrame(model string, createdAt int64, message string) testkit.SSEFrame {
	raw, _ := json.Marshal(map[string]any{
		"type": "response.failed",
		"response": map[string]any{
			"id":         "resp_legacy_fallback",
			"object":     "response",
			"created_at": createdAt,
			"model":      model,
			"status":     "failed",
			"output":     []any{},
			"error": map[string]any{
				"code":    "server_error",
				"message": message,
			},
		},
	})
	return testkit.SSEFrame{Event: "response.failed", Data: raw, Terminal: true}
}

// marshalAnthropicStreamEvents serializes typed AnthropicStreamEvent values
// into SSE frames using each event's Type field as the SSE event header.
func marshalAnthropicStreamEvents(events []AnthropicStreamEvent) ([]testkit.SSEFrame, error) {
	var out []testkit.SSEFrame
	for _, evt := range events {
		raw, err := json.Marshal(evt)
		if err != nil {
			return nil, err
		}
		out = append(out, testkit.SSEFrame{Event: evt.Type, Data: raw})
	}
	return out, nil
}

// marshalResponsesStreamEvents serializes typed ResponsesStreamEvent values
// into SSE frames using each event's Type field as the SSE event header.
func marshalResponsesStreamEvents(events []ResponsesStreamEvent) ([]testkit.SSEFrame, error) {
	var out []testkit.SSEFrame
	for _, evt := range events {
		raw, err := json.Marshal(evt)
		if err != nil {
			return nil, err
		}
		out = append(out, testkit.SSEFrame{Event: evt.Type, Data: raw})
	}
	return out, nil
}

// marshalChatChunks serializes typed ChatCompletionsChunk values into unnamed
// data-only SSE frames.
func marshalChatChunks(chunks []ChatCompletionsChunk) ([]testkit.SSEFrame, error) {
	var out []testkit.SSEFrame
	for _, ch := range chunks {
		raw, err := json.Marshal(ch)
		if err != nil {
			return nil, err
		}
		out = append(out, testkit.SSEFrame{Data: raw})
	}
	return out, nil
}

// marshalNativeGeminiMessageEvents drains seq and serializes each yielded
// NativeMessageEvent into a named SSE frame. Events with an empty Name are
// skipped, and any JSON marshaling failure aborts iteration immediately and
// returns that error.
func marshalNativeGeminiMessageEvents(seq func(func(NativeMessageEvent) bool)) ([]testkit.SSEFrame, error) {
	var out []testkit.SSEFrame
	var marshalErr error
	seq(func(ev NativeMessageEvent) bool {
		if ev.Name == "" {
			return true
		}
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			marshalErr = err
			return false
		}
		out = append(out, testkit.SSEFrame{Event: ev.Name, Data: raw})
		return true
	})
	return out, marshalErr
}

// requestValidationOptionsForRoute builds strict upstream request validation
// options for route and clientBody. Strict top-level Anthropic field checks,
// DeepSeek thinking replay checks on reasoning-enabled Chat requests, and
// Gemini thoughtSignature replay checks are enabled automatically.
func requestValidationOptionsForRoute(route testkit.ConvertRoute, clientBody []byte) testkit.RequestValidationOptions {
	opts := testkit.RequestValidationOptions{
		StrictTopLevel: route.Upstream == protocol.ProtocolAnthropicMessages,
		DialectRules:   slices.Clone(route.DialectRules),
	}
	switch route.Upstream {
	case protocol.ProtocolOpenAIChatCompletions:
		// Activate deepseek-thinking whenever the client request enables reasoning
		// so missing reasoning_content on tool-call history turns fails Q3 (b567a28f9).
		if clientRequestEnablesReasoning(clientBody) && !slices.Contains(opts.DialectRules, "deepseek-thinking") {
			opts.DialectRules = append(opts.DialectRules, "deepseek-thinking")
		}
	case protocol.ProtocolGeminiGenerateContent:
		// Always enable gemini-signature validation when targeting Gemini GenerateContent
		// upstreams so missing thoughtSignature tokens on replayed model functionCall parts fail Q3.
		if !slices.Contains(opts.DialectRules, "gemini-signature") {
			opts.DialectRules = append(opts.DialectRules, "gemini-signature")
		}
	}
	return opts
}

// clientRequestEnablesReasoning reports whether clientBody explicitly activates
// reasoning or thinking controls via ParseGeminiThinkingInput. Explicit boolean
// thinking flags must be true, and reasoning effort strings enable reasoning
// unless empty or set to "none".
func clientRequestEnablesReasoning(clientBody []byte) bool {
	ti := ParseGeminiThinkingInput(clientBody)
	if ti.Enabled != nil && *ti.Enabled {
		return true
	}
	return ti.Effort != "" && ti.Effort != "none"
}

// isUpstreamFaultScenario reports whether scenario's upstream SSE fixture
// intentionally terminates via silent truncation or an in-stream error event.
func isUpstreamFaultScenario(scenario string) bool {
	return scenario == "stream_truncated" || scenario == "stream_error_event"
}

// hasAbnormalTerminalErrorFrame reports whether frames contain a
// protocol-appropriate terminal error frame for clientProto rather than only
// normal completion events. Blank frames and [DONE] sentinels are ignored while
// scanning for Anthropic error events, Responses failed/error events, or Chat
// error objects.
func hasAbnormalTerminalErrorFrame(clientProto protocol.ProtocolID, frames []testkit.SSEFrame) bool {
	for _, f := range frames {
		trimmed := bytes.TrimSpace(f.Data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
			continue
		}
		switch clientProto {
		case protocol.ProtocolAnthropicMessages:
			if f.Event == "error" || gjson.GetBytes(trimmed, "type").String() == "error" {
				return true
			}
		case protocol.ProtocolOpenAIResponses:
			evType := gjson.GetBytes(trimmed, "type").String()
			if evType == "response.failed" || evType == "error" {
				return true
			}
		case protocol.ProtocolOpenAIChatCompletions:
			errNode := gjson.GetBytes(trimmed, "error")
			if errNode.Exists() && errNode.Type != gjson.Null {
				return true
			}
		}
	}
	return false
}

// appendUniqueString appends s to list when s is non-empty and not already
// present in list. Empty strings and duplicate entries leave list unchanged and
// return the original slice.
func appendUniqueString(list []string, s string) []string {
	if s == "" || slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// evaluateLegacyMatrix executes laws Q3, S3, and S7 across every route in
// legacyMatrixRoutes and every scenario in legacyMatrixScenarios, returning a
// complete LegacyBaseline snapshot in deterministic cell order.
//
// Scenarios lacking a client request fixture skip Q3, and scenarios lacking
// either the client request fixture or the upstream stream fixture skip S3 and
// S7 so unsupported protocol features remain explicit in the snapshot.
//
// Every failing cell must match a verified single-line root-cause explanation
// in describeLegacyFailureReason; any unclassified failure aborts t immediately
// so new regressions cannot enter legacy_baseline.json with a generic placeholder.
func evaluateLegacyMatrix(t *testing.T, conv testkit.Converter) testkit.LegacyBaseline {
	t.Helper()
	corpus := testkit.DefaultCorpus()
	entries := make([]testkit.LegacyBaselineEntry, 0, len(legacyMatrixRoutes)*len(legacyMatrixScenarios)*3)
	var summary testkit.LegacyBaselineSummary

	var unclassified []string
	record := func(entry testkit.LegacyBaselineEntry) {
		if entry.Status == testkit.BaselineStatusFail {
			reason := describeLegacyFailureReason(entry.Route, entry.Scenario, entry.Law, entry.Rules)
			if reason == "" {
				unclassified = append(unclassified, fmt.Sprintf("%s/%s/%s rules=%v", entry.Route, entry.Scenario, entry.Law, entry.Rules))
			}
			entry.Reason = reason
		}
		summary.Total++
		switch entry.Status {
		case testkit.BaselineStatusPass:
			summary.Passed++
		case testkit.BaselineStatusFail:
			summary.Failed++
		case testkit.BaselineStatusSkip:
			summary.Skipped++
		}
		entries = append(entries, entry)
	}

	for _, rSpec := range legacyMatrixRoutes {
		for _, scenario := range legacyMatrixScenarios {
			reqMatches, err := corpus.QueryFixtures(testkit.FixtureQuery{
				Source:   testkit.SourceWire,
				Protocol: rSpec.route.Client,
				Kind:     testkit.FixtureRequest,
				Scenario: scenario,
			})
			require.NoError(t, err)
			streamMatches, err := corpus.QueryFixtures(testkit.FixtureQuery{
				Source:   testkit.SourceWire,
				Protocol: rSpec.route.Upstream,
				Kind:     testkit.FixtureStream,
				Scenario: scenario,
			})
			require.NoError(t, err)

			baseEntry := func(law string) testkit.LegacyBaselineEntry {
				return testkit.LegacyBaselineEntry{
					Route:    rSpec.name,
					Client:   rSpec.route.Client,
					Upstream: rSpec.route.Upstream,
					Scenario: scenario,
					Law:      law,
				}
			}

			var convertedReq testkit.ConvertedRequest
			if len(reqMatches) == 0 {
				q3 := baseEntry("Q3")
				q3.Status = testkit.BaselineStatusSkip
				record(q3)
			} else {
				cr, convErr := conv.ConvertRequest(rSpec.route, reqMatches[0].Data)
				q3 := baseEntry("Q3")
				if convErr != nil {
					q3.Status = testkit.BaselineStatusFail
					q3.Rules = []string{"convert_request_error"}
				} else {
					convertedReq = cr
					violations := testkit.ValidateRequestRules(
						rSpec.route.Upstream,
						cr.Body,
						requestValidationOptionsForRoute(rSpec.route, reqMatches[0].Data),
					)
					if len(violations) > 0 {
						q3.Status = testkit.BaselineStatusFail
						for _, v := range violations {
							q3.Rules = appendUniqueString(q3.Rules, v.RuleID)
						}
					} else {
						q3.Status = testkit.BaselineStatusPass
					}
				}
				record(q3)
			}

			if len(reqMatches) == 0 || len(streamMatches) == 0 {
				for _, law := range []string{"S3", "S7"} {
					skipped := baseEntry(law)
					skipped.Status = testkit.BaselineStatusSkip
					record(skipped)
				}
				continue
			}

			upstreamFrames, err := streamMatches[0].Frames()
			require.NoError(t, err)

			s3 := baseEntry("S3")
			sc, err := conv.NewStream(rSpec.route, convertedReq)
			require.NoError(t, err)
			runRes, runErr := testkit.RunStream(sc, upstreamFrames, nil)
			if runErr != nil {
				s3.Status = testkit.BaselineStatusFail
				s3.Rules = []string{"stream_run_error"}
			} else {
				allowAbnormal := isUpstreamFaultScenario(scenario)
				violations := testkit.ValidateStreamGrammar(
					rSpec.route.Client,
					runRes.Frames,
					testkit.GrammarOptions{AllowAbnormal: allowAbnormal},
				)
				for _, v := range violations {
					s3.Rules = appendUniqueString(s3.Rules, v.Rule)
				}
				if allowAbnormal && !hasAbnormalTerminalErrorFrame(rSpec.route.Client, runRes.Frames) {
					s3.Rules = appendUniqueString(s3.Rules, missingFaultErrorTerminationRule)
				}
				if len(s3.Rules) > 0 {
					s3.Status = testkit.BaselineStatusFail
				} else {
					s3.Status = testkit.BaselineStatusPass
				}
			}
			record(s3)

			s7 := baseEntry("S7")
			steps := testkit.RunTruncatedStreams(
				conv,
				rSpec.route,
				convertedReq,
				upstreamFrames,
				errors.New("simulated upstream stream truncation"),
			)
			for _, st := range steps {
				if !st.Panicked && st.Err == nil && len(st.GrammarViolations) == 0 {
					continue
				}
				s7.FailedCuts = append(s7.FailedCuts, st.CutAt)
				if st.Panicked {
					s7.Rules = appendUniqueString(s7.Rules, "panic")
				}
				if st.Err != nil {
					s7.Rules = appendUniqueString(s7.Rules, "stream_error")
				}
				for _, gv := range st.GrammarViolations {
					s7.Rules = appendUniqueString(s7.Rules, gv.Rule)
				}
			}
			if len(s7.FailedCuts) > 0 {
				s7.Status = testkit.BaselineStatusFail
			} else {
				s7.Status = testkit.BaselineStatusPass
			}
			record(s7)
		}
	}

	if len(unclassified) > 0 {
		t.Fatalf(
			"unclassified legacy failures (%d):\n  %s",
			len(unclassified),
			strings.Join(unclassified, "\n  "),
		)
	}

	return testkit.LegacyBaseline{
		Version: 1,
		Summary: summary,
		Entries: entries,
	}
}

// describeLegacyFailureReason maps a failing (routeSlug, scenario, law, rules)
// cell to a single-line root-cause explanation grounded in the legacy bridge
// and gateway implementations.
//
// Each branch checks the exact rule combination observed on that route and law
// so multi-defect cells explain every violated invariant rather than hiding
// secondary violations behind one generic label.
//
// Unrecognized combinations return the empty string, causing evaluateLegacyMatrix
// to fail immediately until the root cause is audited.
func describeLegacyFailureReason(routeSlug, scenario, law string, rules []string) string {
	only := func(expected ...string) bool {
		if len(rules) != len(expected) {
			return false
		}
		for _, r := range expected {
			if !slices.Contains(rules, r) {
				return false
			}
		}
		return true
	}

	switch law {
	case "Q3":
		return describeLegacyQ3Failure(routeSlug, scenario, only)
	case "S3":
		return describeLegacyS3Failure(routeSlug, only)
	case "S7":
		return describeLegacyS7Failure(routeSlug, only)
	default:
		return ""
	}
}

// describeLegacyQ3Failure maps a failing Q3 request validation rule set on
// routeSlug and scenario to its verified single-line legacy root-cause explanation.
// Unrecognized routes or rule combinations return an empty string so
// evaluateLegacyMatrix fails the test run immediately.
func describeLegacyQ3Failure(routeSlug, scenario string, only func(...string) bool) string {
	switch routeSlug {
	case "messages_to_responses":
		if only("RSP-REASONING-FOLLOWER") {
			return "AnthropicToResponses converts an assistant turn containing only thinking and redacted_thinking into a standalone reasoning input item with no following assistant output item."
		}
	case "messages_to_chat":
		if only("CHAT-ASSISTANT-BODY") {
			return "AnthropicToChatCompletionsRequest emits an empty assistant message without content, refusal, or tool_calls when the assistant turn contains only thinking blocks."
		}
	case "responses_to_messages":
		if only("MSG-MAX-TOKENS", "MSG-THINKING") {
			return "ResponsesToAnthropicRequest maps high effort to fixed budget_tokens 10240 without raising max_tokens 4096 and drops historical reasoning items before assistant tool_use turns."
		}
		if only("MSG-MAX-TOKENS") {
			return "ResponsesToAnthropicRequest maps medium effort to fixed budget_tokens 4096 without ensuring max_tokens exceeds budget_tokens."
		}
	case "responses_to_chat":
		if only("CHAT-DEEPSEEK-THINKING") {
			if scenario == "reasoning_encrypted_only" {
				return "ResponsesToChatCompletionsRequestWithMapping cannot recover reasoning_content from summary-less encrypted_content without external Redis history."
			}
			return "ResponsesToChatCompletionsRequestWithMapping attaches reasoning_content onto completed assistant messages without tool_calls."
		}
		if only("CHAT-ASSISTANT-BODY") {
			return "ResponsesToChatCompletionsRequestWithMapping ignores assistant refusal parts and emits an assistant message without content, refusal, or tool_calls."
		}
	case "chat_to_messages":
		if only("MSG-MAX-TOKENS", "MSG-THINKING") {
			return "ChatCompletionsToResponses wraps reasoning_content in text tags instead of thinking blocks while ResponsesToAnthropicRequest sets budget_tokens 10240 above max_tokens 4096."
		}
		if only("MSG-MAX-TOKENS") {
			return "ResponsesToAnthropicRequest maps medium effort from ChatCompletionsToResponses to fixed budget_tokens 4096 without raising max_tokens above budget_tokens."
		}
	}
	return ""
}

// describeLegacyS3Failure maps a failing S3 stream grammar or fault-termination
// rule set on routeSlug to its verified single-line legacy root-cause
// explanation. Unrecognized routes or rule combinations return an empty string
// so evaluateLegacyMatrix fails the test run immediately.
func describeLegacyS3Failure(routeSlug string, only func(...string) bool) string {
	switch routeSlug {
	case "messages_to_responses":
		if only("missing_message_id") {
			return "ReadMessagesStreaming decodes bare response objects on response.created without ResponseLifecycleNormalizer and emits message_start with an empty message.id."
		}
		if only("dangling_block_before_error") {
			return "ReadMessagesStreaming emits a terminal Anthropic error event on upstream truncation without first closing the open content block via content_block_stop."
		}

	case "messages_to_chat":
		if only("invalid_tool_input_json", missingFaultErrorTerminationRule) {
			return "ReadCCAsMessagesStreaming treats upstream EOF without [DONE] or finish_reason as normal completion and closes truncated non-JSON tool_use input with message_stop."
		}
		if only(missingFaultErrorTerminationRule) {
			return "ScanCCStream unmarshals an upstream Chat error SSE frame into an empty chunk and finalizes the Anthropic stream with message_stop instead of an error event."
		}

	case "responses_to_messages":
		return describeResponsesToMessagesS3Failure(only)

	case "responses_to_chat":
		return describeResponsesToChatS3Failure(only)

	case "chat_to_messages":
		if only("invalid_tool_arguments_json", missingFaultErrorTerminationRule) {
			return "ChatStreaming finalizes Anthropic streams unconditionally at EOF without message_stop and emits finish_reason and [DONE] over truncated non-JSON tool arguments."
		}
		if only(missingFaultErrorTerminationRule) {
			return "AnthropicEventToResponsesEvents ignores upstream Anthropic error events and ChatStreaming finalizes the Chat stream with finish_reason stop and [DONE]."
		}

	case "messages_to_gemini":
		if only("dangling_block_before_error") {
			return "HandleStreamingResponse emits a terminal Anthropic error event on Gemini stream failure or missing finishReason without closing the open content block in NativeGeminiMessagesStream."
		}
	}
	return ""
}

// describeResponsesToMessagesS3Failure classifies S3 stream grammar rule sets
// emitted by AnthropicEventToResponsesEvents and
// FinalizeAnthropicResponsesStream into verified single-line root-cause
// explanations. Unrecognized rule combinations return an empty string so
// evaluateLegacyMatrix flags unaudited regressions.
func describeResponsesToMessagesS3Failure(only func(...string) bool) string {
	switch {
	case only("missing_input_tokens_details", "missing_output_tokens_details"):
		return "FinalizeAnthropicResponsesStream omits usage.input_tokens_details.cached_tokens when zero and always omits usage.output_tokens_details.reasoning_tokens on response.completed."
	case only("missing_output_tokens_details"):
		return "FinalizeAnthropicResponsesStream omits usage.output_tokens_details.reasoning_tokens on response.completed even when input_tokens_details.cached_tokens is populated."
	case only("unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents attaches a non-standard name field to response.function_call_arguments.delta and omits terminal usage token detail objects on response.completed."
	case only("summary_index_mismatch", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents emits reasoning_summary_text deltas without surrounding reasoning_summary_part.added and done events and omits terminal usage token detail objects."
	case only("summary_index_mismatch", "unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents omits reasoning_summary_part.added and done around summary deltas, attaches name to function_call_arguments.delta, and omits terminal usage token detail objects."
	case only("invalid_output_index", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents skips server_tool_use on content_block_start yet emits function_call_arguments.delta for an unannounced output_index, and omits terminal usage token detail objects."
	case only("invalid_output_index", "unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents skips server_tool_use on content_block_start yet emits function_call_arguments.delta with an unannounced output_index and name field, and omits terminal usage token detail objects."
	case only("unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details", missingFaultErrorTerminationRule):
		return "AnthropicEventToResponsesEvents attaches name to function_call_arguments.delta, swallows truncated EOF without message_stop into response.completed, and omits terminal usage token detail objects."
	case only("missing_input_tokens_details", "missing_output_tokens_details", missingFaultErrorTerminationRule):
		return "AnthropicEventToResponsesEvents ignores upstream Anthropic error events so FinalizeAnthropicResponsesStream emits response.completed without terminal usage token detail objects."
	default:
		return ""
	}
}

// describeResponsesToChatS3Failure classifies S3 stream grammar rule sets
// emitted by ScanCCStream, ChatCompletionsChunkToResponsesEvents,
// FinalizeChatCompletionsResponsesStream, and WriteResponsesFailedSSE into
// verified single-line explanations. Unrecognized rule combinations return an
// empty string so evaluateLegacyMatrix flags unaudited regressions.
func describeResponsesToChatS3Failure(only func(...string) bool) string {
	switch {
	case only("missing_input_tokens_details", "missing_output_tokens_details"):
		return "FinalizeChatCompletionsResponsesStream omits usage.input_tokens_details.cached_tokens when zero and always omits usage.output_tokens_details.reasoning_tokens on response.completed."
	case only("missing_output_tokens_details"):
		return "FinalizeChatCompletionsResponsesStream omits usage.output_tokens_details.reasoning_tokens on response.completed when reasoning_tokens is zero."
	case only("unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "ChatCompletionsChunkToResponsesEvents attaches a non-standard name field to response.function_call_arguments.delta and omits terminal usage token detail objects on response.completed."
	case only("unexpected_name_on_arguments_delta", "dangling_item_before_failed", "missing_sequence_number"):
		return "ChatCompletionsChunkToResponsesEvents attaches name to function_call_arguments.delta, and WriteResponsesFailedSSE emits response.failed on truncated tool JSON without closing open output items or setting sequence_number."
	case only(missingFaultErrorTerminationRule):
		return "ScanCCStream unmarshals an upstream Chat error SSE frame into an empty chunk and FinalizeChatCompletionsResponsesStream closes the stream with response.completed."
	case only("missing_input_tokens_details", "missing_output_tokens_details", missingFaultErrorTerminationRule):
		return "ScanCCStream unmarshals an upstream Chat error SSE frame into an empty chunk and finalizes response.completed while omitting terminal usage token detail objects."
	default:
		return ""
	}
}

// describeLegacyS7Failure maps a failing S7 prefix-truncation rule set on
// routeSlug to its verified single-line legacy root-cause explanation.
// Unrecognized routes or rule combinations return an empty string so
// evaluateLegacyMatrix fails the test run immediately.
func describeLegacyS7Failure(routeSlug string, only func(...string) bool) string {
	switch routeSlug {
	case "messages_to_responses":
		if only("missing_message_id") {
			return "ReadMessagesStreaming decodes bare response objects on response.created without ResponseLifecycleNormalizer and emits message_start with an empty message.id before truncation."
		}
		if only("missing_message_id", "dangling_block_before_error") {
			return "ReadMessagesStreaming emits message_start with empty message.id on bare response.created payloads and emits error on truncation without closing open content blocks."
		}
		if only("dangling_block_before_error") {
			return "ReadMessagesStreaming emits a terminal Anthropic error event on mid-stream truncation without first emitting content_block_stop for the open content block."
		}

	case "messages_to_chat":
		if only("dangling_block_before_error") {
			return "ReadCCAsMessagesStreaming emits a terminal Anthropic error event on mid-stream truncation without first emitting content_block_stop for the open content block."
		}

	case "messages_to_gemini":
		if only("dangling_block_before_error") {
			return "HandleStreamingResponse emits a terminal Anthropic error event on mid-stream truncation without first closing the open content block in NativeGeminiMessagesStream."
		}

	case "responses_to_messages":
		return describeResponsesToMessagesS7Failure(only)

	case "responses_to_chat":
		switch {
		case only("missing_sequence_number"):
			return "WriteResponsesFailedSSE emits a fallback response.failed event without sequence_number after numbered Responses events have already been sent."
		case only("dangling_item_before_failed", "missing_sequence_number"):
			return "WriteResponsesFailedSSE emits a fallback response.failed event on mid-stream truncation without closing open output items or setting sequence_number."
		case only("unexpected_name_on_arguments_delta", "dangling_item_before_failed", "missing_sequence_number"):
			return "ChatCompletionsChunkToResponsesEvents attaches name to function_call_arguments.delta, and WriteResponsesFailedSSE emits response.failed without closing open output items or setting sequence_number."
		}
	}
	return ""
}

// describeResponsesToMessagesS7Failure classifies S7 truncation rule sets
// produced across AnthropicEventToResponsesEvents,
// ResponsesClientToolStreamRestorer, writeConversionStreamError, and
// post-message_delta FinalizeAnthropicResponsesStream calls. Unrecognized rule
// combinations return an empty string so evaluateLegacyMatrix flags unaudited
// regressions.
func describeResponsesToMessagesS7Failure(only func(...string) bool) string {
	switch {
	case only("missing_response_id"):
		return "writeConversionStreamError emits response.failed with an empty response.id when upstream truncation occurs before message_start."
	case only("missing_response_id", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "writeConversionStreamError emits response.failed with empty response.id before message_start, and FinalizeAnthropicResponsesStream after message_delta omits terminal usage token detail objects."
	case only("missing_response_id", "dangling_item_before_failed"):
		return "writeConversionStreamError emits response.failed with an empty response.id before message_start and without closing open output items on mid-stream truncation."
	case only("missing_response_id", "dangling_item_before_failed", "missing_output_tokens_details"):
		return "writeConversionStreamError emits response.failed with empty initial response.id and unclosed output items, and post-message_delta finalization omits usage.output_tokens_details.reasoning_tokens."
	case only("missing_response_id", "dangling_item_before_failed", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "writeConversionStreamError emits response.failed with empty initial response.id and unclosed output items, and post-message_delta finalization omits terminal usage token detail objects."
	case only("missing_response_id", "dangling_item_before_failed", "unexpected_name_on_arguments_delta"):
		return "AnthropicEventToResponsesEvents attaches name to function_call_arguments.delta, and writeConversionStreamError emits response.failed with empty initial response.id and unclosed output items."
	case only("missing_response_id", "dangling_item_before_failed", "unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents attaches name to function_call_arguments.delta, writeConversionStreamError leaves initial response.id empty and output items unclosed, and post-message_delta finalization omits usage token details."
	case only("missing_response_id", "dangling_item_before_failed", "summary_index_mismatch", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents omits reasoning_summary_part wrappers, writeConversionStreamError leaves initial response.id empty and output items unclosed, and post-message_delta finalization omits usage token details."
	case only("missing_response_id", "dangling_item_before_failed", "summary_index_mismatch", "unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents omits reasoning_summary_part wrappers and attaches name to arguments deltas, writeConversionStreamError leaves initial response.id empty and output items unclosed, and finalization omits usage token details."
	case only("missing_response_id", "dangling_item_before_failed", "non_contiguous_sequence_number", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "writeConversionStreamError bypasses ResponsesClientToolStreamRestorer sequence numbering, leaves initial response.id empty and custom tool items unclosed, and post-message_delta finalization omits usage token details."
	case only("missing_response_id", "dangling_item_before_failed", "non_contiguous_sequence_number", "unexpected_name_on_arguments_delta", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "writeConversionStreamError bypasses ResponsesClientToolStreamRestorer sequence numbering, leaves initial response.id empty and output items unclosed, AnthropicEventToResponsesEvents attaches name to arguments deltas, and finalization omits usage details."
	case only("missing_response_id", "invalid_output_index", "dangling_item_before_failed", "missing_input_tokens_details", "missing_output_tokens_details"):
		return "AnthropicEventToResponsesEvents emits unindexed server_tool_use deltas, writeConversionStreamError leaves initial response.id empty and output items unclosed, and post-message_delta finalization omits usage token details."
	default:
		return ""
	}
}

// TestLegacyConversionMatrixBaseline evaluates laws Q3, S3, and S7 across all
// seven legacy routes and 33 canonical wire scenarios and compares the result
// against testkit/testdata/legacy_baseline.json. Skipped cells are surfaced via
// t.Skipf, mismatches fail both the cell subtest and golden snapshot check, and
// TOKENROUTER_UPDATE_GOLDEN=1 writes the deterministic snapshot back to disk.
func TestLegacyConversionMatrixBaseline(t *testing.T) {
	conv := legacyBridgeConverter{}
	got := evaluateLegacyMatrix(t, conv)

	if testkit.GoldenUpdateEnabled() {
		testkit.AssertLegacyBaseline(t, legacyBaselineRelativeDir, got)
	}

	var expectedByKey map[string]testkit.LegacyBaselineEntry
	if !testkit.GoldenUpdateEnabled() {
		embedded, err := testkit.ReadEmbeddedLegacyBaseline()
		require.NoError(t, err, "embedded legacy_baseline.json must exist and pass structural validation")
		expectedByKey = make(map[string]testkit.LegacyBaselineEntry, len(embedded.Entries))
		for _, e := range embedded.Entries {
			expectedByKey[e.Route+"|"+e.Scenario+"|"+e.Law] = e
		}
	}

	for _, entry := range got.Entries {
		cellName := entry.Route + "/" + entry.Scenario + "/" + entry.Law
		t.Run(cellName, func(t *testing.T) {
			if expectedByKey != nil {
				key := entry.Route + "|" + entry.Scenario + "|" + entry.Law
				want, ok := expectedByKey[key]
				if !ok {
					t.Fatalf("cell %s missing from legacy_baseline.json; set %s=1 to update", cellName, testkit.GoldenUpdateEnv)
				}
				if entry.Status != want.Status || !slices.Equal(entry.Rules, want.Rules) || !slices.Equal(entry.FailedCuts, want.FailedCuts) {
					t.Fatalf(
						"legacy baseline mismatch for %s:\n  got:  status=%s rules=%v cuts=%v reason=%q\n  want: status=%s rules=%v cuts=%v reason=%q",
						cellName,
						entry.Status, entry.Rules, entry.FailedCuts, entry.Reason,
						want.Status, want.Rules, want.FailedCuts, want.Reason,
					)
				}
			}
			if entry.Status == testkit.BaselineStatusSkip {
				t.Skipf("skipping %s: wire fixture intentionally absent for (%s -> %s)", cellName, entry.Client, entry.Upstream)
			}
		})
	}

	if !testkit.GoldenUpdateEnabled() {
		testkit.AssertLegacyBaseline(t, legacyBaselineRelativeDir, got)
	}
}

// TestLegacyBridgeConverterBufferedResponses converts buffered text_basic and
// tool_single upstream responses across all seven legacy routes and feeds each
// converted payload into testkit.SimulateNextTurn. Buffered response conversion
// must produce client-consumable JSON envelopes on every supported route.
func TestLegacyBridgeConverterBufferedResponses(t *testing.T) {
	corpus := testkit.DefaultCorpus()
	conv := legacyBridgeConverter{}

	for _, rSpec := range legacyMatrixRoutes {
		for _, scenario := range []string{"text_basic", "tool_single"} {
			t.Run(rSpec.name+"/"+scenario, func(t *testing.T) {
				reqFix, err := corpus.QueryFixtures(testkit.FixtureQuery{
					Source:   testkit.SourceWire,
					Protocol: rSpec.route.Client,
					Kind:     testkit.FixtureRequest,
					Scenario: scenario,
				})
				require.NoError(t, err)
				require.Len(t, reqFix, 1)

				respFix, err := corpus.QueryFixtures(testkit.FixtureQuery{
					Source:   testkit.SourceWire,
					Protocol: rSpec.route.Upstream,
					Kind:     testkit.FixtureResponse,
					Scenario: scenario,
				})
				require.NoError(t, err)
				require.Len(t, respFix, 1)

				convertedReq, err := conv.ConvertRequest(rSpec.route, reqFix[0].Data)
				require.NoError(t, err)

				convertedResp, err := conv.ConvertResponse(rSpec.route, convertedReq, respFix[0].Data)
				require.NoError(t, err)
				require.NotEmpty(t, convertedResp.Body)

				nextReq, err := testkit.SimulateNextTurn(rSpec.route.Client, testkit.TurnInput{
					PrevRequest:              reqFix[0].Data,
					ResponseBody:             convertedResp.Body,
					SynthesizeMissingOutputs: true,
					FollowUpUserText:         "Please continue.",
				})
				require.NoError(t, err)
				require.NotEmpty(t, nextReq)
			})
		}
	}
}

// TestLegacyResponsesStreamSparseUsageAccumulation feeds split Responses usage
// counters across response.in_progress and response.completed into both
// responsesToMessagesStream and responsesToChatStream. Terminal Messages and
// Chat frames must retain earlier input_tokens and cached_tokens observations
// through UsageAccumulator.ObserveResponsesEvent.
func TestLegacyResponsesStreamSparseUsageAccumulation(t *testing.T) {
	conv := legacyBridgeConverter{}
	sparseUpstream := []testkit.SSEFrame{
		{
			Event: "response.created",
			Data:  []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_sparse_1","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5","output":[]}}`),
		},
		{
			Event: "response.in_progress",
			Data:  []byte(`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_sparse_1","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5","output":[],"usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":20}}}}`),
		},
		{
			Event: "response.output_item.added",
			Data:  []byte(`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"msg_sparse_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`),
		},
		{
			Event: "response.content_part.added",
			Data:  []byte(`{"type":"response.content_part.added","sequence_number":3,"item_id":"msg_sparse_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":""}}`),
		},
		{
			Event: "response.output_text.delta",
			Data:  []byte(`{"type":"response.output_text.delta","sequence_number":4,"item_id":"msg_sparse_1","output_index":0,"content_index":0,"delta":"ok"}`),
		},
		{
			Event: "response.output_text.done",
			Data:  []byte(`{"type":"response.output_text.done","sequence_number":5,"item_id":"msg_sparse_1","output_index":0,"content_index":0,"text":"ok"}`),
		},
		{
			Event: "response.content_part.done",
			Data:  []byte(`{"type":"response.content_part.done","sequence_number":6,"item_id":"msg_sparse_1","output_index":0,"content_index":0,"part":{"type":"output_text","annotations":[],"text":"ok"}}`),
		},
		{
			Event: "response.output_item.done",
			Data:  []byte(`{"type":"response.output_item.done","sequence_number":7,"output_index":0,"item":{"id":"msg_sparse_1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","annotations":[],"text":"ok"}]}}`),
		},
		{
			Event: "response.completed",
			Data:  []byte(`{"type":"response.completed","sequence_number":8,"response":{"id":"resp_sparse_1","object":"response","created_at":1760000000,"status":"completed","model":"gpt-5","output":[],"usage":{"output_tokens":7}}}`),
		},
	}

	msgRoute := testkit.ConvertRoute{
		Client:   protocol.ProtocolAnthropicMessages,
		Upstream: protocol.ProtocolOpenAIResponses,
	}
	msgStream, err := conv.NewStream(msgRoute, testkit.ConvertedRequest{})
	require.NoError(t, err)
	msgRes, err := testkit.RunStream(msgStream, sparseUpstream, nil)
	require.NoError(t, err)
	var sawMsgDelta bool
	for _, f := range msgRes.Frames {
		if f.Event == "message_delta" {
			sawMsgDelta = true
			require.Equal(t, int64(30), gjson.GetBytes(f.Data, "usage.input_tokens").Int())
			require.Equal(t, int64(20), gjson.GetBytes(f.Data, "usage.cache_read_input_tokens").Int())
			require.Equal(t, int64(7), gjson.GetBytes(f.Data, "usage.output_tokens").Int())
		}
	}
	require.True(t, sawMsgDelta)

	chatRoute := testkit.ConvertRoute{
		Client:   protocol.ProtocolOpenAIChatCompletions,
		Upstream: protocol.ProtocolOpenAIResponses,
	}
	chatStream, err := conv.NewStream(chatRoute, testkit.ConvertedRequest{})
	require.NoError(t, err)
	chatRes, err := testkit.RunStream(chatStream, sparseUpstream, nil)
	require.NoError(t, err)
	var sawChatUsage bool
	for _, f := range chatRes.Frames {
		if gjson.GetBytes(f.Data, "usage").IsObject() {
			sawChatUsage = true
			require.Equal(t, int64(50), gjson.GetBytes(f.Data, "usage.prompt_tokens").Int())
			require.Equal(t, int64(20), gjson.GetBytes(f.Data, "usage.prompt_tokens_details.cached_tokens").Int())
			require.Equal(t, int64(7), gjson.GetBytes(f.Data, "usage.completion_tokens").Int())
			require.Equal(t, int64(57), gjson.GetBytes(f.Data, "usage.total_tokens").Int())
		}
	}
	require.True(t, sawChatUsage)
}
