package qoder

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolqoder "github.com/TokenFlux/TokenRouter/internal/protocol/qoder"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/provider/qodermodel"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// legacy_diff_scenario_test.go executes Stage 6 Step 3 and section 6.2.4
// four-dimensional differential verification across payload.go,
// payload_converted.go, stream_conversion.go, stream_tool_text.go,
// response_converted.go, output_observation.go, thinking.go, and execute.go
// across all three Qoder client routes (messages_to_qoder, responses_to_qoder,
// and chat_to_qoder) over wire fixtures, recorded client corpora, and Qoder
// capability probes.
//
// Request comparisons verify Laws Q3, Q4, and Q5 while diffing canonical
// QoderPayloadRequest semantics, system cch=<cch>; fingerprints,
// session/cache/user metadata, allowed_tools subsets, thinking directives,
// capability rejections, and message wire shapes against
// ParseQoderAnthropicMessagesPayload, ParseQoderResponsesPayload, and
// ParseQoderChatCompletionsPayload. Stream and buffered comparisons diff
// WriteQoderAnthropicStreamResponse, WriteQoderResponsesStreamResponse,
// WriteQoderOpenAIStreamResponse, BuildQoderAnthropicMessage,
// BuildQoderResponsesResponseWithID, and BuildQoderOpenAICompletion against
// ReadConvertedStreaming and ReadConvertedBuffered across seven independent
// dimensions; per-frame (Semantic, Terminal) flags align 1-to-1 against
// executionOutput after localized D3 and D12 frame projections; billing
// TokenUsage requires strictly zero divergence; and tool-name comparisons
// verify unconditional round-trip client identity restoration while updating
// testdata/golden/stage6_tool_names.json and the stage6_qoder scope inside
// protocol/testkit/testdata/diff_ledger.json with zero pending items.

const (
	// stage6QoderLedgerScope, stage6DiffLedgerTestdataDir, stage6ToolNameGolden,
	// and fixedQoderDiffResponseID locate the Stage 6 ledger slice inside
	// protocol/testkit/testdata/diff_ledger.json, the tool-name golden report,
	// and the deterministic Responses envelope ID used during parity runs.
	stage6QoderLedgerScope      = "stage6_qoder"                     // DiffLedger scope tag for Stage 6 Qoder routes
	stage6DiffLedgerTestdataDir = "../../protocol/testkit/testdata"  // relative directory holding diff_ledger.json
	stage6ToolNameGolden        = "stage6_tool_names.json"           // golden report path beneath testdata/golden/
	fixedQoderDiffResponseID    = "resp_qoder_stage6_diff_000000001" // deterministic Responses ID for parity runs

	// Official API specification URLs cited by D3 ledger entries when legacy Qoder
	// stream writers or CompatOutputMeaning violated target protocol contracts.
	qoderRefOpenAIResponsesSpec = "https://platform.openai.com/docs/api-reference/responses" // OpenAI Responses API specification
	qoderRefOpenAIChatSpec      = "https://platform.openai.com/docs/api-reference/chat"      // OpenAI Chat Completions API specification
	qoderRefAnthropicSpec       = "https://docs.anthropic.com/en/api/messages"               // Anthropic Messages API specification
)

// stage6QoderDiffRoutes enumerates all three Qoder client-to-upstream routes
// matching backend/internal/app/testdata/golden/routes.txt.
var stage6QoderDiffRoutes = []qoderDiffRouteSpec{
	{
		slug: "messages_to_qoder",
		route: convert.Route{
			Client:   protocol.ProtocolAnthropicMessages,
			Upstream: protocol.ProtocolQoderChat,
			Dialect: convert.Dialect{
				Name:               "qoder",
				Tools:              convert.ToolSupportFunction,
				AllowBillingHeader: true,
			},
		},
		clientModel: "claude-sonnet-4-5",
	},
	{
		slug: "responses_to_qoder",
		route: convert.Route{
			Client:   protocol.ProtocolOpenAIResponses,
			Upstream: protocol.ProtocolQoderChat,
			Dialect: convert.Dialect{
				Name:               "qoder",
				Tools:              convert.ToolSupportFunction,
				AllowBillingHeader: true,
				StatelessResponses: true,
			},
		},
		clientModel: "gpt-5",
	},
	{
		slug: "chat_to_qoder",
		route: convert.Route{
			Client:   protocol.ProtocolOpenAIChatCompletions,
			Upstream: protocol.ProtocolQoderChat,
			Dialect: convert.Dialect{
				Name:               "qoder",
				Tools:              convert.ToolSupportFunction,
				AllowBillingHeader: true,
			},
		},
		clientModel: "gpt-4o",
	},
}

// qoderDiffRouteSpec pairs a stable Qoder route slug with its convert.Route and echoed client model.
type qoderDiffRouteSpec struct {
	slug        string        // stable route identifier
	route       convert.Route // client protocol, ProtocolQoderChat upstream, and default Dialect
	clientModel string        // client-visible model echoed in responses
}

// qoderLedgerAccumulator collects deduplicated Stage 6 DiffLedgerEntry records in insertion order.
type qoderLedgerAccumulator struct {
	seen  map[string]bool           // composite key deduplicating identical (Category, Route, Direction, Fixture) tuples
	items []testkit.DiffLedgerEntry // ordered ledger entries for stage6_qoder
}

// qoderPayloadSnapshot captures every semantic and fingerprinting field of a
// QoderPayloadRequest for canonical JSONDiff comparison.
type qoderPayloadSnapshot struct {
	Model             string                  `json:"model"`                      // effective upstream model key
	System            string                  `json:"system"`                     // normalized cch=<cch>; system prompt
	SystemFingerprint string                  `json:"system_fingerprint"`         // normalized system SHA-256 fingerprint
	MaxTokens         int                     `json:"max_tokens"`                 // positive completion token limit
	Thinking          QoderThinkingDirective  `json:"thinking"`                   // effective thinking switch and effort
	ToolChoice        any                     `json:"tool_choice,omitempty"`      // effective Qoder tool_choice policy
	ExplicitSession   string                  `json:"explicit_session,omitempty"` // explicit session_id or conversation_id
	PromptCacheKey    string                  `json:"prompt_cache_key,omitempty"` // client prompt_cache_key routing hint
	MetadataUserID    string                  `json:"metadata_user_id,omitempty"` // extracted metadata user identifier
	Tools             []any                   `json:"tools"`                      // outbound function tool definitions
	ToolsFingerprint  string                  `json:"tools_fingerprint"`          // serialized outbound tools SHA-256 hash
	Messages          []qoderMsgFieldSnapshot `json:"messages"`                   // normalized conversation history
}

// qoderMsgFieldSnapshot captures both in-memory fields and wire serialization of one QoderMessage.
type qoderMsgFieldSnapshot struct {
	Role        string           `json:"role"`                   // "user", "assistant", or "tool"
	Text        string           `json:"text"`                   // scalar text content
	ToolCallID  string           `json:"tool_call_id,omitempty"` // tool result correlation ID
	TextContent []map[string]any `json:"text_content,omitempty"` // discrete text blocks when preserved
	Wire        map[string]any   `json:"wire"`                   // outgoing wire message map
}

// qoderReqExemption pairs a categorized DiffLedgerEntry with a narrow JSONDiff path predicate.
type qoderReqExemption struct {
	entry testkit.DiffLedgerEntry         // categorized D2, D4, D5, D7, or D8 request ledger entry
	allow func(testkit.JSONDiffItem) bool // leaf-path predicate consuming only explained diffs
}

// qoderRecordingSink records HTTP status, headers, raw payload bytes, and per-event
// (Semantic, Terminal) SSE frames emitted through executionOutput.
type qoderRecordingSink struct {
	status int          // recorded HTTP status code from Begin
	header http.Header  // cloned HTTP headers from Begin
	body   bytes.Buffer // concatenated raw bytes across all non-empty Emit calls
	frames []sse.Frame  // parsed SSE frames annotated with Emit's (Semantic, Terminal) flags
}

// qoderStreamScenario defines one deterministic Qoder upstream SSE and buffered scenario.
type qoderStreamScenario struct {
	name       string // deterministic scenario slug
	sseBytes   []byte // wrapped Qoder SSE stream bytes
	abnormal   bool   // true when the stream terminates via wrapped APIError or truncated EOF
	hasTools   bool   // whether the paired client request declares tools
	reqVariant string // optional specialized client request selector ("custom", "namespace", "search", "empty_args", "alias")
}

// qoderStreamEval bundles legacy and new streaming and buffered outputs for one (route, scenario) pair.
type qoderStreamEval struct {
	spec       qoderDiffRouteSpec  // evaluated Qoder route
	scenario   qoderStreamScenario // upstream Qoder stream scenario
	fixPath    string              // synthetic fixture path recorded in diff_ledger.json
	clientBody []byte              // client wire request JSON bytes
	toolMap    *convert.ToolMap    // lowered client tool mapping from convert.Exchange
	newMapper  QoderToolNameMapper // case-insensitive declared tool restorer
	legFrames  []sse.Frame         // legacy SSE frames after executionOutput(CompatOutputMeaning)
	newFrames  []sse.Frame         // ReadConvertedStreaming SSE frames after executionOutput(skipCompatMeaning)
	legErr     error               // error returned by WriteQoder*StreamResponse
	newErr     error               // error returned by ReadConvertedStreaming
	legUsage   upstream.TokenUsage // TokenUsage reported by WriteQoder*StreamResponse
	newUsage   upstream.TokenUsage // TokenUsage reported by ReadConvertedStreaming
	legHasUse  bool                // HasUsage reported by WriteQoder*StreamResponse
	newHasUse  bool                // HasUsage reported by ReadConvertedStreaming
	legResp    *ir.Response        // decoded legacy client stream response when parseable
	newResp    *ir.Response        // decoded new client stream response when normal
	legBufJSON []byte              // buffered JSON returned by BuildQoder*
	newBufJSON []byte              // buffered JSON written by ReadConvertedBuffered
	legBufResp *ir.Response        // decoded legacy buffered response when parseable
	newBufResp *ir.Response        // decoded new buffered response when normal
	newLosses  []ir.Loss           // accumulated convert.Exchange losses after stream close
}

// qoderComparableToolCall captures client-visible tool identity, call ID, and
// raw plus canonicalized arguments for dimension-by-dimension stream/buffer checks.
type qoderComparableToolCall struct {
	Kind          ir.ToolKind // client-visible tool kind
	Namespace     string      // client-visible namespace when present
	Name          string      // client-visible tool name
	ID            string      // wire tool call correlation identifier
	RawArgs       string      // raw wire arguments or custom input string
	CanonicalArgs string      // canonical compact JSON or raw custom text
}

// qoderComparableResp projects a streamed or buffered client response into
// independent semantic dimensions for granular D2, D3, and D6 verification.
type qoderComparableResp struct {
	visibleTexts   []string                  // ordered visible assistant text segments
	reasoningTexts []string                  // ordered visible reasoning or summary segments
	toolCalls      []qoderComparableToolCall // ordered client-visible tool calls
	finish         ir.FinishReason           // normalized stop/length/tool_calls finish reason
	usage          ir.Usage                  // client-visible token usage buckets
	hasUsage       bool                      // whether client output carried usage metadata
}

// qoderFlagToken projects a single client SSE frame onto its logical kind and (Semantic, Terminal) flags.
type qoderFlagToken struct {
	kind     string // protocol-specific frame kind label
	semantic bool   // observed Semantic flag
	terminal bool   // observed Terminal flag
}

// qoderFlagPlan declares the localized D3 and D12 frame alignment rules active on a normal stream.
type qoderFlagPlan struct {
	d3CompatMisflagged          bool // CompatOutputMeaning misflagged signature_delta, custom_tool_call, tool_search_call, or response.incomplete
	d3MissingRespLifecycle      bool // legacy WriteQoderResponsesStreamResponse omitted response.in_progress and response.content_part.{added,done}
	d3FinishReasonMismatch      bool // legacy emitted response.completed instead of response.incomplete on length finish
	d3ChatUsageBeforeFinish     bool // legacy WriteQoderOpenAIStreamResponse emitted chat_usage before chat_finish
	d3EmptyToolArgsDelta        bool // legacy omitted "{}" arguments delta on empty-arg Chat or Responses tool calls
	d12PlainSignatureDelta      bool // convert seals tokenless Qoder reasoning with signature_delta(true,false)
	d12EmptyTextBlockOmitted    bool // convert omits legacy empty text("") block on empty_response
	d12MessagesEmptyInputDelta  bool // convert emits standard input_json_delta("{}") on parameterless Messages tool_use
	d12ChatReasoningPreserved   bool // convert preserves chat_reasoning_delta(true,false) omitted by legacy Chat writer
	d12ChatEmptyToolPlaceholder bool // legacy Chat writer emitted an empty function:{} tool_calls placeholder frame
	d12ToolArgsBuffered         bool // convert buffers Qoder tool deltas per call, coalescing chunks and ordering parallel items sequentially
	d12RestoredCustomTool       bool // convert emits custom_tool_call item and input deltas instead of function_call
	d12RestoredSearchTool       bool // convert emits tool_search_call without stringified argument deltas
}

// qoderFlagPlanHits counts how many frames were touched by D3 and D12 rules.
type qoderFlagPlanHits struct {
	d3  int // frames normalized or excised under D3
	d12 int // frames coalesced or excised under D12
}

// qoderToolCallRecord captures one historical tool call ID and outbound function name.
type qoderToolCallRecord struct {
	CallID string `json:"call_id"` // tool call correlation ID
	Name   string `json:"name"`    // outbound Qoder function name
}

// qoderToolNameDiffItem records one declared tool or historical call whose outbound Qoder name changed.
type qoderToolNameDiffItem struct {
	Surface    string `json:"surface"`     // "declared_tool" or "history_call"
	Slot       string `json:"slot"`        // index or call_id
	LegacyName string `json:"legacy_name"` // legacy outbound tool name (empty when legacy dropped the tool)
	NewName    string `json:"new_name"`    // new outbound Qoder tool name
}

// qoderRestoredToolRecord captures the client-visible tool identity restored from an upstream Qoder call.
type qoderRestoredToolRecord struct {
	UpstreamAlias string      `json:"upstream_alias"`       // simulated Qoder upstream function name
	LoweredName   string      `json:"lowered_name"`         // reverse-mapped declared function name
	ClientKind    ir.ToolKind `json:"client_kind"`          // restored client ToolKind
	Namespace     string      `json:"namespace,omitzero"`   // restored client namespace when scoped
	ClientName    string      `json:"client_name,omitzero"` // restored client-visible tool name
}

// qoderToolNameCaseEntry summarizes one (route, fixture) tool-name comparison in stage6_tool_names.json.
type qoderToolNameCaseEntry struct {
	Route           string                    `json:"route"`                   // Qoder route slug
	Fixture         string                    `json:"fixture"`                 // source fixture path
	LegacyTools     []string                  `json:"legacy_tools"`            // outbound tool names from ParseQoder*Payload
	NewTools        []string                  `json:"new_tools"`               // outbound tool names from PayloadRequestFromIR
	LegacyCalls     []qoderToolCallRecord     `json:"legacy_calls,omitzero"`   // historical call names from ParseQoder*Payload
	NewCalls        []qoderToolCallRecord     `json:"new_calls,omitzero"`      // historical call names from PayloadRequestFromIR
	RestoredTools   []qoderRestoredToolRecord `json:"restored_tools,omitzero"` // verified round-trip client tool restorations
	NameDiffs       []qoderToolNameDiffItem   `json:"name_diffs,omitzero"`     // outbound tool name differences against legacy
	ClientNamesSame bool                      `json:"client_names_same"`       // true when all client tool identities restore identically
}

// qoderToolNameDiffReport is the top-level golden document written to testdata/golden/stage6_tool_names.json.
type qoderToolNameDiffReport struct {
	Scope         string                   `json:"scope"`           // stage6_qoder ledger scope identifier
	TotalCases    int                      `json:"total_cases"`     // total evaluated (route, fixture) cases
	DiffCaseCount int                      `json:"diff_case_count"` // cases with non-empty NameDiffs
	Cases         []qoderToolNameCaseEntry `json:"cases"`           // deterministic sorted case entries
}

// TestStage6QoderLegacyDifferentialAndLedger executes the complete Stage 6 Step 3
// four-dimensional differential verification across requests, streams and
// buffered responses, per-frame (Semantic, Terminal) flags, billing TokenUsage,
// and tool names. Every observed divergence must map to an authorized D1..D14
// category in diff_ledger.json under stage6_qoder with zero pending items and
// zero billing usage drift.
func TestStage6QoderLegacyDifferentialAndLedger(t *testing.T) {
	acc := &qoderLedgerAccumulator{seen: make(map[string]bool)}

	t.Run("requests", func(t *testing.T) {
		diffStage6QoderRequests(t, acc)
	})
	t.Run("streams_buffered_flags_and_billing_usage", func(t *testing.T) {
		diffStage6QoderStreamsBufferedFlagsAndUsage(t, acc)
	})
	t.Run("tool_names", func(t *testing.T) {
		diffStage6QoderToolNames(t, acc)
	})

	entries := acc.entries()
	require.NotEmpty(t, entries, "expected categorized stage6_qoder ledger entries")
	testkit.AssertDiffLedgerScope(t, stage6DiffLedgerTestdataDir, stage6QoderLedgerScope, entries)
}

// add records entry in a when its composite (Category, Route, Direction, Fixture)
// key has not been recorded yet. Duplicate composite keys are ignored so
// multi-cause callers merge distinct summaries before invoking add.
func (a *qoderLedgerAccumulator) add(entry testkit.DiffLedgerEntry) {
	key := fmt.Sprintf("%s|%s|%s|%s", entry.Category, entry.Route, entry.Direction, entry.Fixture)
	if a.seen[key] {
		return
	}
	a.seen[key] = true
	a.items = append(a.items, entry)
}

// entries returns a detached copy of all accumulated Stage 6 ledger entries in insertion order.
func (a *qoderLedgerAccumulator) entries() []testkit.DiffLedgerEntry {
	return slices.Clone(a.items)
}

// Begin records the downstream HTTP status code from h and clones non-nil
// h.Header maps onto s.header for later test inspection. Nil header maps leave
// s.header unset while still returning a nil error.
func (s *qoderRecordingSink) Begin(h upstream.OutputHead) error {
	s.status = h.Status
	if h.Header != nil {
		s.header = h.Header.Clone()
	}
	return nil
}

// Emit appends non-empty event bytes onto s.body and parses SSE wire frames
// annotated with event.Semantic and event.Terminal. Flush-only events carrying
// empty Data slices return nil immediately without mutating s.frames.
func (s *qoderRecordingSink) Emit(event upstream.OutputEvent) error {
	if len(event.Data) == 0 {
		return nil
	}
	_, _ = s.body.Write(event.Data)
	parsed, err := testkit.ParseSSEBytes(event.Data)
	// Non-streaming ReadConvertedBuffered writes plain application/json bytes
	// through the same sink, so ignore non-SSE parse errors while keeping s.body intact.
	if err == nil {
		for _, f := range parsed {
			f.Semantic = event.Semantic
			f.Terminal = event.Terminal
			s.frames = append(s.frames, f)
		}
	}
	return nil
}

// newDeterministicQoderExchangeRuntime returns a repeatable convert.Runtime
// fixed at Unix timestamp 1760000000 UTC with sequential counters. When
// responseID is non-empty, "resp_" prefix requests return responseID verbatim so
// legacy and converted Responses envelopes share identical response identifiers.
func newDeterministicQoderExchangeRuntime(responseID string) convert.Runtime {
	seq := 0
	return convert.Runtime{
		Now: func() time.Time {
			return time.Unix(1760000000, 0).UTC()
		},
		NewID: func(prefix string) string {
			if prefix == "resp_" && responseID != "" {
				return responseID
			}
			seq++
			if prefix == "" {
				return fmt.Sprintf("qoder_id_%d", seq)
			}
			if prefix[len(prefix)-1] == '_' || prefix[len(prefix)-1] == '-' {
				return fmt.Sprintf("%s%d", prefix, seq)
			}
			return fmt.Sprintf("%s_%d", prefix, seq)
		},
	}
}

// parseLegacyQoderRequest invokes the legacy protocol-specific Qoder request
// parser and applies capability overrides plus withEffectiveControls. Non-typed
// parser errors wrap into *RequestError{Code: "invalid_request"} to match
// Executor.Execute pre-dispatch error normalization.
func parseLegacyQoderRequest(proto protocol.ProtocolID, body []byte, caps *modelrules.Resolution) (QoderPayloadRequest, error) {
	var req QoderPayloadRequest
	var err error
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		req, err = ParseQoderAnthropicMessagesPayload(body)
	case protocol.ProtocolOpenAIResponses:
		req, err = ParseQoderResponsesPayload(body)
	case protocol.ProtocolOpenAIChatCompletions:
		req, err = ParseQoderChatCompletionsPayload(body)
	default:
		return QoderPayloadRequest{}, fmt.Errorf("unsupported protocol %s", proto)
	}
	if err != nil {
		if !IsRequestError(err) {
			err = &RequestError{Code: "invalid_request", Message: err.Error()}
		}
		return QoderPayloadRequest{}, err
	}
	if caps != nil {
		req.Capabilities = caps
		if caps.Target.Model != "" {
			req.Model = caps.Target.Model
		}
	}
	return req.withEffectiveControls()
}

// parseNewQoderRequest executes convert.NewExchange, protocolqoder.DecodePayload,
// PayloadRequestFromIR, and withEffectiveControls matching Executor.executeConverted.
// Decode, stateless preflight, or capability errors translate into upstream/qoder
// *RequestError values so rejection codes compare directly against legacy parsers.
func parseNewQoderRequest(
	spec qoderDiffRouteSpec,
	body []byte,
	caps *modelrules.Resolution,
) (QoderPayloadRequest, []byte, []ir.Loss, error) {
	respID := ""
	if spec.route.Client == protocol.ProtocolOpenAIResponses {
		respID = fixedQoderDiffResponseID
	}
	ex, err := convert.NewExchange(body, convert.Options{
		Route:       spec.route,
		ClientModel: spec.clientModel,
		Runtime:     newDeterministicQoderExchangeRuntime(respID),
	})
	if err != nil {
		return QoderPayloadRequest{}, nil, nil, translateClientRequestError(err)
	}
	upBytes, err := ex.UpstreamRequest()
	if err != nil {
		return QoderPayloadRequest{}, nil, nil, translateClientRequestError(err)
	}
	protoReq, err := protocolqoder.DecodePayload(upBytes)
	if err != nil {
		return QoderPayloadRequest{}, nil, nil, translateClientRequestError(err)
	}
	req, err := PayloadRequestFromIR(protoReq)
	if err != nil {
		return QoderPayloadRequest{}, nil, nil, translateClientRequestError(err)
	}
	req.ResponseID = respID
	if caps != nil {
		req.Capabilities = caps
		if caps.Target.Model != "" {
			req.Model = caps.Target.Model
		}
	}
	effReq, err := req.withEffectiveControls()
	if err != nil {
		return QoderPayloadRequest{}, nil, nil, translateProtocolQoderError(err)
	}
	return effReq, upBytes, ex.Losses(), nil
}

// snapshotQoderPayloadRequest serializes req into a deterministic JSON snapshot
// with parsed JSON Schema parameters and canonicalized tool_call argument strings.
// Single unmarked user TextContent slices are omitted from the intermediate field
// because QoderPayloadMessageFromMessage emits identical wire content for both forms.
func snapshotQoderPayloadRequest(t *testing.T, req QoderPayloadRequest) []byte {
	t.Helper()
	normTools := make([]any, 0, len(req.Tools))
	for _, rawTool := range req.Tools {
		b, err := json.Marshal(rawTool)
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, jsonv2.Unmarshal(b, &m, jsontext.AllowInvalidUTF8(true)))
		normTools = append(normTools, m)
	}

	normMsgs := make([]qoderMsgFieldSnapshot, 0, len(req.Messages))
	for _, m := range req.Messages {
		wire := QoderPayloadMessageFromMessage(m)
		b, err := json.Marshal(wire)
		require.NoError(t, err)
		var wireMap map[string]any
		require.NoError(t, jsonv2.Unmarshal(b, &wireMap, jsontext.AllowInvalidUTF8(true)))
		canonicalizeMapArgumentsInPlace(wireMap)

		var blocks []map[string]any
		if len(m.TextContent) > 1 || hasMapBlockCacheControl(m.TextContent) {
			tbBytes, tbErr := json.Marshal(m.TextContent)
			require.NoError(t, tbErr)
			require.NoError(t, jsonv2.Unmarshal(tbBytes, &blocks, jsontext.AllowInvalidUTF8(true)))
		}
		normMsgs = append(normMsgs, qoderMsgFieldSnapshot{
			Role:        m.Role,
			Text:        m.Text,
			ToolCallID:  m.ToolCallID,
			TextContent: blocks,
			Wire:        wireMap,
		})
	}

	snap := qoderPayloadSnapshot{
		Model:             req.Model,
		System:            req.System,
		SystemFingerprint: QoderSystemFingerprint(req.System),
		MaxTokens:         req.MaxTokens,
		Thinking:          req.Thinking,
		ToolChoice:        req.ToolChoice,
		ExplicitSession:   req.ExplicitSession,
		PromptCacheKey:    req.PromptCacheKey,
		MetadataUserID:    req.MetadataUserID,
		Tools:             normTools,
		ToolsFingerprint:  QoderFingerprintAny(normTools),
		Messages:          normMsgs,
	}
	out, err := jsonv2.Marshal(snap, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, err)
	return out
}

// canonicalizeMapArgumentsInPlace walks nested JSON maps and slices in place,
// rewriting valid JSON strings stored under key "arguments" into compact
// deterministic JSON. Non-JSON or malformed argument strings remain untouched so
// structural defects still surface during comparison.
func canonicalizeMapArgumentsInPlace(node any) {
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			if k == "arguments" {
				if s, ok := child.(string); ok {
					var parsed any
					// Leave malformed or non-JSON argument strings unrewritten so structural
					// syntax defects remain visible to downstream JSONDiff assertions.
					if jsonv2.Unmarshal([]byte(s), &parsed, jsontext.AllowInvalidUTF8(true)) == nil {
						canon, err := jsonv2.Marshal(parsed, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
						if err == nil {
							v[k] = string(canon)
							continue
						}
					}
				}
			}
			canonicalizeMapArgumentsInPlace(child)
		}
	case []any:
		for _, elem := range v {
			canonicalizeMapArgumentsInPlace(elem)
		}
	}
}

// diffStage6QoderRequests compares ParseQoder*Payload against convert and
// PayloadRequestFromIR across all wire fixtures, recorded client corpora, and
// Qoder capability probes. Every valid request must satisfy Laws Q3, Q4, and Q5.
func diffStage6QoderRequests(t *testing.T, acc *qoderLedgerAccumulator) {
	t.Helper()

	for _, spec := range stage6QoderDiffRoutes {
		t.Run(spec.slug, func(t *testing.T) {
			wireReqs, err := testkit.WireFixtures(spec.route.Client, testkit.FixtureRequest)
			require.NoError(t, err)
			corpusReqs, err := testkit.CorpusRequests(spec.route.Client)
			require.NoError(t, err)
			allFixes := append(slices.Clone(wireReqs), corpusReqs...)

			for _, fix := range allFixes {
				t.Run(fix.Path, func(t *testing.T) {
					evalOneQoderRequestFixture(t, acc, spec, fix.Path, fix.Scenario, fix.Data, nil)
				})
			}
		})
	}

	t.Run("qoder_specific_probes_and_rejections", func(t *testing.T) {
		runStage6QoderRequestProbes(t, acc)
	})
}

// evalOneQoderRequestFixture compares legacy and new Qoder request conversion on
// a single fixture, verifying Laws Q3, Q4, and Q5 on every accepted payload.
// Observed differences against ParseQoder*Payload must match leaf-scoped D2, D4,
// D5, D7, or D8 exemptions with merged per-category summaries and zero residuals.
func evalOneQoderRequestFixture(
	t *testing.T,
	acc *qoderLedgerAccumulator,
	spec qoderDiffRouteSpec,
	fixPath, scenario string,
	body []byte,
	caps *modelrules.Resolution,
) {
	t.Helper()

	legReq, legErr := parseLegacyQoderRequest(spec.route.Client, body, caps)
	newReq, up1, losses1, newErr := parseNewQoderRequest(spec, body, caps)

	if newErr != nil {
		require.Error(t, legErr, "new rejected %s (%s) with %v while legacy succeeded", fixPath, spec.slug, newErr)
		var legQErr, newQErr *RequestError
		require.ErrorAs(t, legErr, &legQErr)
		require.ErrorAs(t, newErr, &newQErr)
		require.Equal(t, legQErr.Code, newQErr.Code, "RequestError code mismatch on %s (%s)", fixPath, spec.slug)
		return
	}

	// Law Q3: Converted protocol/qoder payload satisfies all structural and stateless invariants.
	statelessMode := spec.route.Client == protocol.ProtocolOpenAIResponses || scenario == "cursor_input"
	q3Violations := validateQoderPayloadBytes(up1, statelessMode)
	require.Empty(t, q3Violations, "Law Q3 violations on %s (%s): %v", fixPath, spec.slug, q3Violations)

	// Law Q4: Reported losses reconcile source client IR and decoded Qoder target IR completely.
	srcProto := spec.route.Client
	if scenario == "cursor_input" {
		srcProto = protocol.ProtocolOpenAIResponses
	}
	srcIR, err := convert.DecodeRequest(srcProto, body)
	require.NoError(t, err)
	dstIR, err := convert.DecodeUpstreamRequest(protocol.ProtocolQoderChat, up1)
	require.NoError(t, err)
	essDiffs, err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(dstIR), losses1)
	require.NoError(t, err, "Law Q4 VerifyEssence error on %s (%s), losses=%v", fixPath, spec.slug, losses1)
	require.Empty(t, essDiffs, "Law Q4 Essence diff on %s (%s):\n%s\nlosses=%v",
		fixPath, spec.slug, testkit.FormatJSONDiff(essDiffs), losses1)

	// Law Q5: Repeated conversion produces byte-identical protocol/qoder JSON and QoderPayloadRequest snapshot.
	newReq2, up2, losses2, err2 := parseNewQoderRequest(spec, body, caps)
	require.NoError(t, err2)
	require.True(t, bytes.Equal(up1, up2), "Law Q5 protocol/qoder JSON non-determinism on %s (%s)", fixPath, spec.slug)
	require.Equal(t, losses1, losses2)
	for _, l := range losses1 {
		require.True(t, l.Kind.IsValid(), "invalid LossKind %q on %s (%s)", l.Kind, fixPath, spec.slug)
	}

	newSnap := snapshotQoderPayloadRequest(t, newReq)
	newSnap2 := snapshotQoderPayloadRequest(t, newReq2)
	require.True(t, bytes.Equal(newSnap, newSnap2), "Law Q5 QoderPayloadRequest non-determinism on %s (%s)", fixPath, spec.slug)
	require.NotEmpty(t, newReq.Model)
	require.Positive(t, newReq.MaxTokens)

	if legErr != nil {
		entry := classifyLegacyRequestErrorFixture(t, spec, fixPath, scenario, legErr, newReq, losses1)
		acc.add(entry)
		return
	}

	legSnap := snapshotQoderPayloadRequest(t, legReq)
	diffs, diffErr := testkit.JSONDiff(legSnap, newSnap)
	require.NoError(t, diffErr)
	if len(diffs) == 0 {
		return
	}

	exemptions := buildQoderRequestDiffExemptions(t, spec, fixPath, scenario, body, legReq, newReq, losses1)
	require.NotEmpty(t, exemptions, "uncategorized Qoder request diffs on %s (%s):\n%s",
		fixPath, spec.slug, testkit.FormatJSONDiff(diffs))

	var residual []testkit.JSONDiffItem
	hits := make([]int, len(exemptions))
	for _, d := range diffs {
		matched := false
		for i, ex := range exemptions {
			if ex.allow(d) {
				hits[i]++
				matched = true
			}
		}
		if !matched {
			residual = append(residual, d)
		}
	}
	require.Empty(t, residual, "unexplained residual Qoder request diffs on %s (%s):\n%s",
		fixPath, spec.slug, testkit.FormatJSONDiff(residual))

	// Merge summaries across multiple active exemptions sharing the same category on
	// one fixture so every contributing cause is recorded in diff_ledger.json.
	var catOrder []testkit.DiffCategory
	summariesByCat := make(map[testkit.DiffCategory][]string)
	protoByCat := make(map[testkit.DiffCategory]testkit.DiffLedgerEntry)
	for i, ex := range exemptions {
		if hits[i] == 0 {
			continue
		}
		cat := ex.entry.Category
		if _, seen := protoByCat[cat]; !seen {
			catOrder = append(catOrder, cat)
			protoByCat[cat] = ex.entry
		}
		if !slices.Contains(summariesByCat[cat], ex.entry.Summary) {
			summariesByCat[cat] = append(summariesByCat[cat], ex.entry.Summary)
		}
	}
	for _, cat := range catOrder {
		merged := protoByCat[cat]
		merged.Summary = strings.Join(summariesByCat[cat], " ")
		acc.add(merged)
	}
}

// validateQoderPayloadBytes checks structural Qoder PayloadRequest invariants,
// <=64-byte function tool identifiers, JSON Schema/argument validity, stateless
// tool-result pairing, and IR round-trip decoding on upBytes. Any violation is
// returned as a human-readable diagnostic string.
func validateQoderPayloadBytes(upBytes []byte, statelessResponses bool) []string {
	payload, err := protocolqoder.DecodePayload(upBytes)
	if err != nil {
		return []string{"DecodePayload: " + err.Error()}
	}
	var violations []string
	if payload.Model == "" {
		violations = append(violations, "model must be non-empty")
	}
	if payload.MaxTokens <= 0 {
		violations = append(violations, "max_tokens must be positive")
	}
	if _, restrictErr := payload.RestrictAllowedTools(); restrictErr != nil {
		violations = append(violations, "RestrictAllowedTools: "+restrictErr.Error())
	}
	seenTools := make(map[string]bool, len(payload.Tools))
	for i, tool := range payload.Tools {
		fnName := tool.Function.Name
		if fnName == "" || len(fnName) > 64 || !isQoderToolIdentifier(fnName) {
			violations = append(violations, fmt.Sprintf("tools[%d]: invalid identifier %q", i, fnName))
		}
		if seenTools[fnName] {
			violations = append(violations, fmt.Sprintf("tools[%d]: duplicate identifier %q", i, fnName))
		}
		seenTools[fnName] = true
		var schema map[string]jsontext.Value
		if sErr := jsonv2.Unmarshal(tool.Function.Parameters, &schema, jsontext.AllowInvalidUTF8(true)); sErr != nil {
			violations = append(violations, fmt.Sprintf("tools[%d]: invalid schema: %v", i, sErr))
		}
	}
	seenCalls := make(map[string]bool)
	for i, msg := range payload.Messages {
		switch msg.Role {
		case "user":
		case "assistant":
			for j, tc := range msg.ToolCalls {
				if tc.ID == "" {
					violations = append(violations, fmt.Sprintf("messages[%d].tool_calls[%d]: empty id", i, j))
				} else {
					seenCalls[tc.ID] = true
				}
				var parsed any
				if aErr := jsonv2.Unmarshal([]byte(tc.Function.Arguments), &parsed, jsontext.AllowInvalidUTF8(true)); aErr != nil {
					violations = append(violations, fmt.Sprintf("messages[%d].tool_calls[%d]: invalid args: %v", i, j, aErr))
				}
			}
		case "tool":
			if msg.ToolCallID == "" {
				violations = append(violations, fmt.Sprintf("messages[%d]: empty tool_call_id", i))
			} else if statelessResponses && !seenCalls[msg.ToolCallID] {
				violations = append(violations, fmt.Sprintf("messages[%d]: unpaired tool_call_id %q", i, msg.ToolCallID))
			}
		default:
			violations = append(violations, fmt.Sprintf("messages[%d]: invalid role %q", i, msg.Role))
		}
	}
	if _, err := convert.DecodeUpstreamRequest(protocol.ProtocolQoderChat, upBytes); err != nil {
		violations = append(violations, "DecodeUpstreamRequest: "+err.Error())
	}
	return violations
}

// classifyLegacyRequestErrorFixture verifies D2 or D5 acceptance when legacy
// ParseQoder*Payload failed on valid multimodal blocks, hosted opaque items, or
// object-valued tool_search_call arguments. Unexpected legacy parser failures
// fail t immediately so unreviewed regressions cannot enter diff_ledger.json.
func classifyLegacyRequestErrorFixture(
	t *testing.T,
	spec qoderDiffRouteSpec,
	fixPath, scenario string,
	legErr error,
	newReq QoderPayloadRequest,
	losses []ir.Loss,
) testkit.DiffLedgerEntry {
	t.Helper()

	switch {
	case spec.route.Client == protocol.ProtocolAnthropicMessages &&
		(scenario == "image_input" || scenario == "document_input"):
		require.True(t, hasQoderLossKind(losses, ir.LossMediaUnsupported),
			"expected media_unsupported loss on %s (%s), got %v", fixPath, spec.slug, losses)
		require.NotEmpty(t, newReq.Messages, "expected preserved user text message on %s", fixPath)
		return testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD2,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirRequest,
			Fixture:   fixPath,
			Summary:   fmt.Sprintf("Preserves user text turns while dropping unsupported media blocks with media_unsupported instead of legacy ParseQoderAnthropicMessagesPayload failing (%s).", legErr.Error()),
		}

	case spec.route.Client == protocol.ProtocolAnthropicMessages && scenario == "tools_hosted_search":
		require.True(t, hasQoderLossKind(losses, ir.LossOpaqueItemDropped),
			"expected opaque_item_dropped loss on %s (%s), got %v", fixPath, spec.slug, losses)
		require.NotEmpty(t, newReq.Messages)
		for _, m := range newReq.Messages {
			require.NotContains(t, m.Text, "server_tool_use", "D5 must never leak raw opaque JSON into message text")
			require.NotContains(t, m.Text, "web_search_tool_result", "D5 must never leak raw opaque JSON into message text")
		}
		return testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD5,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirRequest,
			Fixture:   fixPath,
			Summary:   "Drops Anthropic server_tool_use and web_search_tool_result opaque items cleanly with opaque_item_dropped while preserving visible assistant text instead of legacy parser rejection.",
		}

	case spec.route.Client == protocol.ProtocolOpenAIResponses && scenario == "tools_search":
		require.True(t, hasQoderLossKind(losses, ir.LossToolLowered),
			"expected tool_lowered loss on %s (%s), got %v", fixPath, spec.slug, losses)
		require.NotEmpty(t, newReq.Tools)
		return testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD2,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirRequest,
			Fixture:   fixPath,
			Summary:   "Decodes object-valued Responses tool_search_call arguments and lowers tool_search plus discovered namespace tools into executable Qoder functions instead of legacy JSON string unmarshal failure.",
		}

	default:
		t.Fatalf("unexpected legacy parser failure on %s (%s): %v", fixPath, spec.slug, legErr)
		return testkit.DiffLedgerEntry{}
	}
}

// buildQoderRequestDiffExemptions constructs narrow leaf-path D2, D4, D5, D7,
// and D8 exemptions for verified semantic differences between ParseQoder*Payload
// and the IR conversion pipeline. Every exemption enforces category-specific
// loss or payload preconditions before matching individual JSONDiff leaf paths.
func buildQoderRequestDiffExemptions(
	t *testing.T,
	spec qoderDiffRouteSpec,
	fixPath, scenario string,
	body []byte,
	legReq, newReq QoderPayloadRequest,
	losses []ir.Loss,
) []qoderReqExemption {
	t.Helper()
	var out []qoderReqExemption

	// D2: Discrete multi-block user TextContent and cache_control preserved on Chat/Responses.
	if spec.route.Client != protocol.ProtocolAnthropicMessages && hasDiscreteUserTextBlocksDifference(legReq, newReq) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Preserves discrete user text_content blocks and cache_control breakpoints on Chat and Responses routes instead of flattening user content into a single unmarked string.",
			},
			allow: isUserTextContentDiffPath,
		})
	}

	// D2: Verbatim System newline join without TrimSpace or "\n\n" separator inflation.
	if legReq.System != newReq.System {
		require.NotEmpty(t, newReq.System)
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Preserves verbatim system/developer instruction whitespace and single-newline block joins instead of legacy TrimSpace and double-newline separator inflation.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return d.Path == "$.system" || d.Path == "$.system_fingerprint"
			},
		})
	}

	// D2: Historical assistant refusal text preserved inline instead of dropped.
	if hasQoderLossKind(losses, ir.LossRefusalInlined) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Preserves historical assistant refusal text inline on Qoder assistant turns with refusal_inlined instead of legacy parsers dropping refusal content.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return isMessageTextOrWireContentPath(d.Path, newReq.Messages, "assistant")
			},
		})
	}

	// D2: Responses client tools (custom, namespace, tool_search) lowered to executable Qoder functions.
	if spec.route.Client == protocol.ProtocolOpenAIResponses && hasQoderLossKind(losses, ir.LossToolLowered) {
		require.NotEmpty(t, newReq.Tools, "lowered Responses client tools must populate Qoder tools on %s", fixPath)
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Lowers Responses custom, namespaced, and tool_search declarations and history items into executable Qoder function tools instead of legacy ParseQoderResponsesPayload dropping them.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return strings.HasPrefix(d.Path, "$.tools[") ||
					d.Path == "$.tools" ||
					d.Path == "$.tools_fingerprint" ||
					d.Path == "$.tool_choice" ||
					isToolCallOrMessageShiftPath(d.Path, len(legReq.Messages) != len(newReq.Messages))
			},
		})
	}

	// D2: Responses assistant commentary message + subsequent function_call coalesced into a single assistant turn.
	if spec.route.Client == protocol.ProtocolOpenAIResponses &&
		len(legReq.Messages) > len(newReq.Messages) &&
		!hasQoderLossKind(losses, ir.LossReplayTokenDropped) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Coalesces adjacent Responses assistant commentary and function_call items into one Qoder assistant turn instead of emitting split consecutive assistant messages.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return isToolCallOrMessageShiftPath(d.Path, true)
			},
		})
	}

	// D2: Responses or Chat two-key {"error":...,"is_error":true} tool output unwrapping.
	if scenario == "tool_result_error" &&
		(spec.route.Client == protocol.ProtocolOpenAIResponses || spec.route.Client == protocol.ProtocolOpenAIChatCompletions) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Unwraps two-key error JSON envelope in tool output into clean error text while keeping paired tool correlation.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return isMessageTextOrWireContentPath(d.Path, newReq.Messages, "tool")
			},
		})
	}

	// D2: Multimodal tool output extracts text blocks and drops unsupported media instead of dumping raw JSON array text.
	if hasQoderLossKind(losses, ir.LossMediaUnsupported) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Extracts text content from multimodal tool outputs and drops unsupported media with media_unsupported instead of legacy dumping raw JSON array text.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return isMessageTextOrWireContentPath(d.Path, newReq.Messages, "tool")
			},
		})
	}

	// D2: Cursor top-level input[] Chat payload decoded instead of producing empty Messages.
	if spec.route.Client == protocol.ProtocolOpenAIChatCompletions && len(legReq.Messages) == 0 && len(newReq.Messages) > 0 {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD2,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Decodes Cursor input-shaped Chat Completions payloads through Responses-compatible IR normalization instead of legacy ParseQoderChatCompletionsPayload producing empty messages.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return d.Path == "$.messages" || strings.HasPrefix(d.Path, "$.messages[")
			},
		})
	}

	// D7: Foreign or redacted thinking-only assistant turn omitted with replay_token_dropped instead of emitting empty assistant shell.
	if hasQoderLossKind(losses, ir.LossReplayTokenDropped) && len(legReq.Messages) > len(newReq.Messages) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD7,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Omits redacted-thinking-only assistant shell turns with replay_token_dropped on stateless Qoder instead of legacy emitting an empty assistant message.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return isToolCallOrMessageShiftPath(d.Path, true)
			},
		})
	}

	// D4: Legacy Chat function_call / role="function" synthesized deterministic call_fn_<hex> IDs instead of raw function name.
	if spec.route.Client == protocol.ProtocolOpenAIChatCompletions &&
		(hasQoderLossKind(losses, ir.LossIDRewritten) || strings.Contains(string(body), `"function_call"`)) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD4,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Synthesizes deterministic call_fn_<hex> correlation IDs for legacy Chat function_call and function turns with id_rewritten instead of reusing bare function names.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return strings.HasSuffix(d.Path, ".tool_call_id") ||
					strings.HasSuffix(d.Path, ".tool_call_call_id") ||
					(strings.Contains(d.Path, ".wire.tool_calls[") && strings.HasSuffix(d.Path, ".id"))
			},
		})
	}

	// D5: Strictly requires opaque_item_dropped in losses (e.g., Responses web_search_call),
	// verifying identical non-opaque messages and zero raw JSON leakage into message text.
	if hasQoderLossKind(losses, ir.LossOpaqueItemDropped) {
		require.Equal(t, len(legReq.Messages), len(newReq.Messages),
			"D5 on %s must preserve all non-opaque message turns", fixPath)
		for i, m := range newReq.Messages {
			require.Equal(t, legReq.Messages[i].Text, m.Text,
				"D5 on %s must keep non-opaque message[%d] text identical", fixPath, i)
			require.NotContains(t, m.Text, "web_search_call", "D5 must never leak raw opaque JSON into message text")
		}
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD5,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Drops Responses web_search_call opaque items with opaque_item_dropped and clears orphaned hosted-only tool_choice while keeping all visible messages identical.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return d.Path == "$.tool_choice"
			},
		})
	}

	// D8: Overlong (>64-byte) or non-identifier tool names deterministically shortened/sanitized to <=64-byte Qoder identifiers.
	if hasToolIdentifierSanitizationDiff(legReq, newReq) {
		out = append(out, qoderReqExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD8,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixPath,
				Summary:   "Truncates and sanitizes overlong or non-identifier client tool names into deterministic <=64-byte Qoder function identifiers while restoring original client names on responses.",
			},
			allow: func(d testkit.JSONDiffItem) bool {
				return (strings.HasPrefix(d.Path, "$.tools[") && strings.HasSuffix(d.Path, ".function.name")) ||
					d.Path == "$.tools_fingerprint" ||
					(strings.Contains(d.Path, ".wire.tool_calls[") && strings.HasSuffix(d.Path, ".function.name")) ||
					(strings.HasPrefix(d.Path, "$.messages[") && strings.HasSuffix(d.Path, ".wire.name"))
			},
		})
	}

	return out
}

// isUserTextContentDiffPath reports whether path targets discrete user text_content
// or wire.content block fields inside $.messages[i].
func isUserTextContentDiffPath(d testkit.JSONDiffItem) bool {
	if !strings.HasPrefix(d.Path, "$.messages[") {
		return false
	}
	return strings.Contains(d.Path, ".text_content") || strings.Contains(d.Path, ".wire.content")
}

// isMessageTextOrWireContentPath reports whether path targets .text or
// .wire.content on a message in msgs whose Role equals wantRole. Non-indexed
// paths, out-of-range indices, or mismatched roles return false.
func isMessageTextOrWireContentPath(path string, msgs []QoderMessage, wantRole string) bool {
	idx, rest, ok := parseIndexedMessageSubpath(path)
	if !ok || idx < 0 || idx >= len(msgs) || msgs[idx].Role != wantRole {
		return false
	}
	return rest == ".text" || rest == ".wire.content" || strings.HasPrefix(rest, ".wire.content[")
}

// isToolCallOrMessageShiftPath reports whether path targets tool_calls or
// tool_result fields inside $.messages[i]. When turnCountChanged is true, any
// shifted $.messages[i] subpath is accepted because turn coalescing shifts indices.
func isToolCallOrMessageShiftPath(path string, turnCountChanged bool) bool {
	if !strings.HasPrefix(path, "$.messages[") {
		return false
	}
	if turnCountChanged {
		return true
	}
	return strings.Contains(path, ".wire.tool_calls") ||
		strings.HasSuffix(path, ".wire.name") ||
		strings.HasSuffix(path, ".text") ||
		strings.HasSuffix(path, ".wire.content")
}

// parseIndexedMessageSubpath splits an indexed message JSONPath such as
// "$.messages[12].text" into integer index 12 and trailing subpath ".text".
// Non-matching prefixes or non-digit brackets return (-1, "", false).
func parseIndexedMessageSubpath(path string) (int, string, bool) {
	rest, ok := strings.CutPrefix(path, "$.messages[")
	if !ok {
		return -1, "", false
	}
	end := strings.IndexByte(rest, ']')
	if end <= 0 {
		return -1, "", false
	}
	idx := 0
	for i := range end {
		ch := rest[i]
		if ch < '0' || ch > '9' {
			return -1, "", false
		}
		idx = idx*10 + int(ch-'0')
	}
	return idx, rest[end+1:], true
}

// hasDiscreteUserTextBlocksDifference reports whether newReq preserves
// multi-block or cache-marked user TextContent omitted by legReq. Unequal
// message slice lengths return false so turn-count changes classify separately.
func hasDiscreteUserTextBlocksDifference(legReq, newReq QoderPayloadRequest) bool {
	if len(legReq.Messages) != len(newReq.Messages) {
		return false
	}
	for i := range newReq.Messages {
		legDiscrete := len(legReq.Messages[i].TextContent) > 1 || hasMapBlockCacheControl(legReq.Messages[i].TextContent)
		newDiscrete := len(newReq.Messages[i].TextContent) > 1 || hasMapBlockCacheControl(newReq.Messages[i].TextContent)
		if newReq.Messages[i].Role == "user" && !legDiscrete && newDiscrete {
			return true
		}
	}
	return false
}

// hasMapBlockCacheControl reports whether any block map in blocks carries a non-nil cache_control entry.
func hasMapBlockCacheControl(blocks []map[string]any) bool {
	for _, b := range blocks {
		if b["cache_control"] != nil {
			return true
		}
	}
	return false
}

// hasToolIdentifierSanitizationDiff reports whether legReq and newReq declare
// the same positive number of tools with at least one name rewritten into a
// <=64-byte Qoder identifier. Empty or unequal tool slices return false.
func hasToolIdentifierSanitizationDiff(legReq, newReq QoderPayloadRequest) bool {
	legNames := extractQoderDeclaredToolNames(legReq.Tools)
	newNames := extractQoderDeclaredToolNames(newReq.Tools)
	if len(legNames) == 0 || len(legNames) != len(newNames) {
		return false
	}
	for i := range legNames {
		if legNames[i] != newNames[i] && len(newNames[i]) <= 64 {
			return true
		}
	}
	return false
}

// hasQoderLossKind reports whether losses contains at least one entry with Kind == want.
func hasQoderLossKind(losses []ir.Loss, want ir.LossKind) bool {
	for _, l := range losses {
		if l.Kind == want {
			return true
		}
	}
	return false
}

// runStage6QoderRequestProbes exercises Qoder-specific billing cch=<cch>;
// normalization, session/cache/user metadata, allowed_tools filtering and
// rejection, thinking directives and mandatory-reasoning 400 gates, ToolCall=false
// capability gating, stateless Responses rejections, Cursor Chat input, and
// overlong Messages tool names. Parity probes must produce zero JSONDiff items,
// and rejection probes must match legacy RequestError codes exactly.
func runStage6QoderRequestProbes(t *testing.T, acc *qoderLedgerAccumulator) {
	t.Helper()

	disableTools := false
	mandatoryThinkingModel := qodermodel.Model{
		Key:             "ultimate",
		Alias:           "ultimate",
		Enabled:         true,
		Reasoning:       new(true),
		CanDisable:      new(false),
		DefaultThinking: true,
		DefaultEffort:   "high",
		Efforts:         []string{"low", "medium", "high"},
	}
	catalog := qodermodel.NewCatalog("v1", []qodermodel.Model{mandatoryThinkingModel})
	mandatoryCaps := func(proto protocol.ProtocolID) *modelrules.Resolution {
		res := modelrules.View{}.Resolve(modelrules.Target{
			Model:          "ultimate",
			ClientProtocol: string(proto),
			ProviderModels: catalog,
		}, modelcatalog.Attributes{})
		return &res
	}
	disabledToolCaps := &modelrules.Resolution{
		Attributes: modelcatalog.Attributes{ToolCall: &disableTools},
	}

	parityProbes := []struct {
		name string
		spec qoderDiffRouteSpec
		body string
		caps *modelrules.Resolution
	}{
		{
			name: "messages_billing_header_cch_session_metadata_and_thinking",
			spec: stage6QoderDiffRoutes[0],
			body: `{
				"model":"ultimate",
				"max_tokens":1024,
				"session_id":"sess-msg-1",
				"prompt_cache_key":"cache-msg-1",
				"metadata":{"user_id":"{\"device_id\":\"dev1\",\"session_id\":\"s1\",\"user_id\":\"acct_99\"}"},
				"thinking":{"type":"enabled","budget_tokens":4096},
				"output_config":{"effort":"high"},
				"system":[
					{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.330; cc_entrypoint=cli; cch=1a2b3;"},
					{"type":"text","text":"Follow repository rules.","cache_control":{"type":"ephemeral"}}
				],
				"tools":[{"name":"bash","description":"Run command","input_schema":{"type":"object","properties":{"cmd":{"type":"string"}},"maximum":9007199254740993}}],
				"tool_choice":{"type":"any"},
				"messages":[
					{"role":"user","content":[{"type":"text","text":"first"},{"type":"text","text":"second","cache_control":{"type":"ephemeral"}}]},
					{"role":"assistant","content":[{"type":"text","text":"running"},{"type":"tool_use","id":"toolu_1","name":"bash","input":{"cmd":"pwd"}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"/workspace"}]}
				]
			}`,
			caps: mandatoryCaps(protocol.ProtocolAnthropicMessages),
		},
		{
			name: "responses_allowed_tools_required_session_and_thinking",
			spec: stage6QoderDiffRoutes[1],
			body: `{
				"model":"ultimate",
				"max_output_tokens":768,
				"session_id":"sess-resp-1",
				"prompt_cache_key":"cache-resp-1",
				"metadata":{"user_id":"resp-user-7"},
				"reasoning":{"effort":"medium","summary":"auto"},
				"instructions":"Keep answers concise.",
				"tools":[
					{"type":"function","name":"bash","description":"Run shell","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}},
					{"type":"function","name":"unused_fn","description":"Unused","parameters":{"type":"object","properties":{}}}
				],
				"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"bash"}]},
				"input":[
					{"type":"message","role":"user","content":"Run pwd"},
					{"type":"function_call","call_id":"call_r1","name":"bash","arguments":"{\"cmd\":\"pwd\"}"},
					{"type":"function_call_output","call_id":"call_r1","output":"/repo"}
				]
			}`,
			caps: mandatoryCaps(protocol.ProtocolOpenAIResponses),
		},
		{
			name: "chat_allowed_tools_and_disabled_tool_pruning",
			spec: stage6QoderDiffRoutes[2],
			body: `{
				"model":"auto",
				"max_completion_tokens":512,
				"conversation_id":"conv-chat-1",
				"prompt_cache_key":"cache-chat-1",
				"user":"chat-user-5",
				"reasoning_effort":"low",
				"tools":[{"type":"function","function":{"name":"bash","description":"Run shell","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}}],
				"tool_choice":"auto",
				"messages":[
					{"role":"system","content":"System instruction"},
					{"role":"user","content":"Check directory"},
					{"role":"assistant","content":"","tool_calls":[{"id":"call_chat_1","type":"function","function":{"name":"bash","arguments":"{\"cmd\":\"ls\"}"}}]},
					{"role":"tool","tool_call_id":"call_chat_1","content":"README.md"}
				]
			}`,
			caps: disabledToolCaps,
		},
	}

	for _, p := range parityProbes {
		t.Run(p.name, func(t *testing.T) {
			legReq, legErr := parseLegacyQoderRequest(p.spec.route.Client, []byte(p.body), p.caps)
			require.NoError(t, legErr)
			newReq, upBytes, _, newErr := parseNewQoderRequest(p.spec, []byte(p.body), p.caps)
			require.NoError(t, newErr)
			require.Empty(t, validateQoderPayloadBytes(upBytes, p.spec.route.Client == protocol.ProtocolOpenAIResponses))

			diffs, err := testkit.JSONDiff(snapshotQoderPayloadRequest(t, legReq), snapshotQoderPayloadRequest(t, newReq))
			require.NoError(t, err)
			require.Empty(t, diffs, "expected zero diff on Qoder parity probe %s:\n%s", p.name, testkit.FormatJSONDiff(diffs))
		})
	}

	// Verify cch=<cch>; stability across checksum churn on Messages.
	bodyA := []byte(`{"model":"auto","max_tokens":64,"system":"x-anthropic-billing-header: cc_version=2.1.330; cch=1a2b3;\nRule A","messages":[{"role":"user","content":"hi"}]}`)
	bodyB := []byte(`{"model":"auto","max_tokens":64,"system":"x-anthropic-billing-header: cc_version=2.1.330; cch=9f8e7;\nRule A","messages":[{"role":"user","content":"hi"}]}`)
	reqA, _, _, errA := parseNewQoderRequest(stage6QoderDiffRoutes[0], bodyA, nil)
	require.NoError(t, errA)
	reqB, _, _, errB := parseNewQoderRequest(stage6QoderDiffRoutes[0], bodyB, nil)
	require.NoError(t, errB)
	require.Equal(t, reqA.System, reqB.System)
	require.Contains(t, reqA.System, "cch=<cch>;")
	require.Equal(t, QoderSystemFingerprint(reqA.System), QoderSystemFingerprint(reqB.System))

	rejectionProbes := []struct {
		name     string
		spec     qoderDiffRouteSpec
		body     string
		caps     *modelrules.Resolution
		wantCode string
	}{
		{
			name:     "responses_store_true_rejected",
			spec:     stage6QoderDiffRoutes[1],
			body:     `{"model":"gpt-5","store":true,"input":"hi"}`,
			wantCode: "unsupported_response_state",
		},
		{
			name:     "responses_previous_response_id_rejected",
			spec:     stage6QoderDiffRoutes[1],
			body:     `{"model":"gpt-5","previous_response_id":"resp_1","input":"hi"}`,
			wantCode: "unsupported_response_state",
		},
		{
			name:     "responses_item_reference_rejected",
			spec:     stage6QoderDiffRoutes[1],
			body:     `{"model":"gpt-5","input":[{"type":"item_reference","id":"msg_1"}]}`,
			wantCode: "unsupported_response_state",
		},
		{
			name:     "responses_unpaired_function_call_output_rejected",
			spec:     stage6QoderDiffRoutes[1],
			body:     `{"model":"gpt-5","input":[{"type":"function_call_output","call_id":"call_missing","output":"ok"}]}`,
			wantCode: "missing_tool_call",
		},
		{
			name:     "responses_undeclared_allowed_tools_rejected",
			spec:     stage6QoderDiffRoutes[1],
			body:     `{"model":"gpt-5","tools":[{"type":"function","name":"bash","parameters":{"type":"object"}}],"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"undeclared"}]},"input":"hi"}`,
			wantCode: "unsupported_tool_choice",
		},
		{
			name:     "mandatory_reasoning_rejects_disabled_thinking_messages",
			spec:     stage6QoderDiffRoutes[0],
			body:     `{"model":"ultimate","max_tokens":128,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`,
			caps:     mandatoryCaps(protocol.ProtocolAnthropicMessages),
			wantCode: "invalid_reasoning_parameter",
		},
		{
			name:     "mandatory_reasoning_rejects_none_effort_responses",
			spec:     stage6QoderDiffRoutes[1],
			body:     `{"model":"ultimate","reasoning":{"effort":"none"},"input":"hi"}`,
			caps:     mandatoryCaps(protocol.ProtocolOpenAIResponses),
			wantCode: "invalid_reasoning_parameter",
		},
		{
			name:     "disabled_tools_rejects_required_tool_choice_chat",
			spec:     stage6QoderDiffRoutes[2],
			body:     `{"model":"auto","tools":[{"type":"function","function":{"name":"bash","parameters":{"type":"object"}}}],"tool_choice":"required","messages":[{"role":"user","content":"hi"}]}`,
			caps:     disabledToolCaps,
			wantCode: "unsupported_tool_choice",
		},
		{
			name:     "disabled_tools_rejects_named_tool_choice_messages",
			spec:     stage6QoderDiffRoutes[0],
			body:     `{"model":"auto","max_tokens":128,"tools":[{"name":"bash","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"bash"},"messages":[{"role":"user","content":"hi"}]}`,
			caps:     disabledToolCaps,
			wantCode: "unsupported_tool_choice",
		},
	}
	for _, rp := range rejectionProbes {
		t.Run(rp.name, func(t *testing.T) {
			_, legErr := parseLegacyQoderRequest(rp.spec.route.Client, []byte(rp.body), rp.caps)
			_, _, _, newErr := parseNewQoderRequest(rp.spec, []byte(rp.body), rp.caps)
			var legQErr, newQErr *RequestError
			require.ErrorAs(t, legErr, &legQErr)
			require.ErrorAs(t, newErr, &newQErr)
			require.Equal(t, rp.wantCode, legQErr.Code)
			require.Equal(t, rp.wantCode, newQErr.Code)
		})
	}

	legacyFunctionsProbePath := "synthetic/qoder/chat_legacy_functions_and_function_call.json"
	legacyFunctionsBody := []byte(`{
		"model":"auto",
		"max_completion_tokens":512,
		"functions":[{"name":"bash","description":"Run shell","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}],
		"function_call":"auto",
		"messages":[
			{"role":"system","content":"System instruction"},
			{"role":"user","content":"Check directory"},
			{"role":"assistant","content":"","function_call":{"name":"bash","arguments":"{\"cmd\":\"ls\"}"}},
			{"role":"function","name":"bash","content":"README.md"}
		]
	}`)
	evalOneQoderRequestFixture(t, acc, stage6QoderDiffRoutes[2], legacyFunctionsProbePath, "legacy_functions", legacyFunctionsBody, disabledToolCaps)

	cursorProbePath := "synthetic/qoder/chat_cursor_input_payload.json"
	cursorBody := []byte(`{
		"model":"auto",
		"stream":true,
		"input":[
			{"type":"message","role":"system","content":"Cursor system prompt"},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"Hello from Cursor"}]}
		]
	}`)
	evalOneQoderRequestFixture(t, acc, stage6QoderDiffRoutes[2], cursorProbePath, "cursor_input", cursorBody, nil)

	overlongProbePath := "synthetic/qoder/messages_overlong_tool_identifier.json"
	overlongBody := []byte(`{
		"model":"claude-sonnet-4-5",
		"max_tokens":256,
		"tools":[{
			"name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2",
			"description":"Overlong 71-byte Messages tool",
			"input_schema":{"type":"object","properties":{"service":{"type":"string"}}}
		}],
		"messages":[
			{"role":"user","content":"Run diagnostic."},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_ov_1","name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2","input":{"service":"checkout"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ov_1","content":"p99=14ms"}]}
		]
	}`)
	evalOneQoderRequestFixture(t, acc, stage6QoderDiffRoutes[0], overlongProbePath, "overlong_tool_name", overlongBody, nil)
}

// buildStage6QoderStreamScenarios constructs deterministic Qoder upstream SSE
// scenarios spanning plain text, UTF-8 splits, reasoning summaries,
// structured/XML/JSON/DSML/parallel/empty-arg/lowered/aliased tool calls,
// Anthropic-shaped envelopes, cache usage, length finish, wrapped APIError,
// and post-semantic truncated EOF. Repeated calls return freshly allocated byte
// slices so subtests never alias stream buffers.
func buildStage6QoderStreamScenarios() []qoderStreamScenario {
	wrap := func(inners []string, appendDone bool) []byte {
		var buf bytes.Buffer
		for _, inner := range inners {
			fmt.Fprintf(&buf, "data: {\"body\":%q}\n\n", inner)
		}
		if appendDone {
			_, _ = buf.WriteString("data: {\"body\":\"[DONE]\"}\n\n")
		}
		return buf.Bytes()
	}

	return []qoderStreamScenario{
		{
			name: "text_basic",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","content":"Hello, "}}]}`,
				`{"choices":[{"delta":{"content":"world!"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"usage":{"prompt_tokens":16,"completion_tokens":4}}`,
			}, true),
		},
		{
			name: "text_unicode_split",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","content":"こんにちは"}}]}`,
				`{"choices":[{"delta":{"content":"世界 🚀 "}}]}`,
				`{"choices":[{"delta":{"content":"café"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"usage":{"prompt_tokens":18,"completion_tokens":6}}`,
			}, true),
		},
		{
			name: "reasoning_summary",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","reasoning_content":"Analyzing stability properties; "}}]}`,
				`{"choices":[{"delta":{"reasoning_content":"merge sort preserves relative order."}}]}`,
				`{"choices":[{"delta":{"content":"Merge sort is stable while in-place quicksort is not."}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"usage":{"prompt_tokens":42,"completion_tokens":36,"completion_tokens_details":{"reasoning_tokens":14}}}`,
			}, true),
		},
		{
			name:     "reasoning_tool_replay",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","reasoning_content":"Need Osaka forecast first."}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_weather_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_weather_1","function":{"arguments":"\"Osaka\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":64,"completion_tokens":28,"completion_tokens_details":{"reasoning_tokens":9}}}`,
			}, true),
		},
		{
			name:     "tool_single_non_call_prefix_id",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"toolu_qoder_single_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":48,"completion_tokens":16}}`,
			}, true),
		},
		{
			name:     "tool_parallel",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_par_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_par_1","function":{"arguments":"\"Tokyo\"}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_par_2","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Kyoto\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":72,"completion_tokens":26}}`,
			}, true),
		},
		{
			name:       "tool_args_empty",
			hasTools:   true,
			reqVariant: "empty_args",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_empty_1","type":"function","function":{"name":"get_clock","arguments":""}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":30,"completion_tokens":10}}`,
			}, true),
		},
		{
			name:     "tool_xml_text",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"content":"Checking forecast: <tool_cal"}}]}`,
				`{"choices":[{"delta":{"content":"l>get_weather<arg_key>city</arg_key><arg_value>Tokyo</arg_value></tool_call>"}}]}`,
				`{"usage":{"prompt_tokens":36,"completion_tokens":14}}`,
			}, true),
		},
		{
			name:     "tool_json_text",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"content":"Lookup: <tool_call>{\"name\":\"get_weather\","}}]}`,
				`{"choices":[{"delta":{"content":"\"arguments\":{\"city\":\"Osaka\"}}</tool_call>"}}]}`,
				`{"usage":{"prompt_tokens":38,"completion_tokens":15}}`,
			}, true),
		},
		{
			name:     "tool_dsml_text",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"content":"DSML call: <｜｜DSML｜｜tool_calls><｜｜DSML｜｜invoke name=\"get_weather\">"}}]}`,
				`{"choices":[{"delta":{"content":"<｜｜DSML｜｜parameter name=\"city\">Kyoto</｜｜DSML｜｜parameter></｜｜DSML｜｜invoke></｜｜DSML｜｜tool_calls>"}}]}`,
				`{"usage":{"prompt_tokens":40,"completion_tokens":16}}`,
			}, true),
		},
		{
			name:       "tools_custom",
			hasTools:   true,
			reqVariant: "custom",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_patch_1","type":"function","function":{"name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\\n\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":84,"completion_tokens":24}}`,
			}, true),
		},
		{
			name:       "tools_namespace",
			hasTools:   true,
			reqVariant: "namespace",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_ns_1","type":"function","function":{"name":"git__status","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":88,"completion_tokens":18}}`,
			}, true),
		},
		{
			name:       "tools_search",
			hasTools:   true,
			reqVariant: "search",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_ts_1","type":"function","function":{"name":"tool_search","arguments":"{\"query\":\"pager\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":90,"completion_tokens":19}}`,
			}, true),
		},
		{
			name:       "tool_case_alias_restoration",
			hasTools:   true,
			reqVariant: "alias",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_alias_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Sapporo\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`{"usage":{"prompt_tokens":52,"completion_tokens":15}}`,
			}, true),
		},
		{
			name: "usage_cache",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","content":"Cached prefix reused."}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"usage":{"prompt_tokens":120,"completion_tokens":24,"prompt_tokens_details":{"cached_tokens":80,"cacheable_tokens":15}}}`,
			}, true),
		},
		{
			name: "max_tokens",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant","content":"Stopped at output token limit"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"length"}]}`,
				`{"usage":{"prompt_tokens":22,"completion_tokens":16}}`,
			}, true),
		},
		{
			name:     "anthropic_envelope",
			hasTools: true,
			sseBytes: wrap([]string{
				`{"event":"content_block_delta","data":{"type":"thinking_delta","text":"Checking Osaka weather."}}`,
				`{"event":"content_block_delta","data":{"type":"text_delta","text":"Calling weather API."}}`,
				`{"event":"tool_use_start","index":0,"data":{"id":"call_env_1","name":"get_weather","type":"tool_use"}}`,
				`{"event":"tool_use_delta","index":0,"data":{"id":"call_env_1","arguments":"{}"}}`,
				`{"event":"tool_use_delta","index":4,"data":{"id":"call_env_1","arguments":"{\"city\":\"Osaka\"}"}}`,
				`{"usage":{"input_tokens":50,"output_tokens":11,"prompt_tokens_details":{"cached_tokens":20}}}`,
				`{"event":"message_stop"}`,
			}, false),
		},
		{
			name: "empty_response",
			sseBytes: wrap([]string{
				`{"choices":[{"delta":{"role":"assistant"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"usage":{"prompt_tokens":12,"completion_tokens":0}}`,
			}, true),
		},
		{
			name:     "stream_error_event",
			abnormal: true,
			sseBytes: []byte(
				"data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"role\\\":\\\"assistant\\\",\\\"content\\\":\\\"Partial output before rate limit\\\"}}]}\"}\n\n" +
					"data: {\"statusCode\":\"TOO_MANY_REQUESTS\",\"statusCodeValue\":429,\"body\":\"{\\\"error\\\":{\\\"code\\\":\\\"rate_limit_exceeded\\\",\\\"message\\\":\\\"Too many requests\\\"}}\"}\n\n",
			),
		},
		{
			name:     "stream_truncated",
			abnormal: true,
			hasTools: true,
			sseBytes: []byte(
				"data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"role\\\":\\\"assistant\\\",\\\"content\\\":\\\"Partial output before socket drop\\\"}}]}\"}\n\n" +
					"data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"tool_calls\\\":[{\\\"index\\\":0,\\\"id\\\":\\\"call_trunc_1\\\",\\\"type\\\":\\\"function\\\",\\\"function\\\":{\\\"name\\\":\\\"get_weather\\\",\\\"arguments\\\":\\\"{\\\\\\\"city\\\\\\\":\\\"}}]}}]}\"}\n\n",
			),
		},
	}
}

// clientRequestForQoderStreamScenario builds the client request JSON body paired
// with sc on proto. Chat Completions requests always enable
// stream_options.include_usage so legacy and new streams both emit usage tail chunks.
func clientRequestForQoderStreamScenario(proto protocol.ProtocolID, sc qoderStreamScenario) []byte {
	if proto == protocol.ProtocolOpenAIResponses {
		switch sc.reqVariant {
		case "custom":
			return []byte(`{"model":"gpt-5","stream":true,"tools":[{"type":"custom","name":"apply_patch","description":"Apply patch"}],"input":"Patch file"}`)
		case "namespace":
			return []byte(`{"model":"gpt-5","stream":true,"tools":[{"type":"namespace","name":"git","tools":[{"type":"function","name":"status","parameters":{"type":"object","properties":{}}}]}],"input":"Status"}`)
		case "search":
			return []byte(`{"model":"gpt-5","stream":true,"tools":[{"type":"tool_search"}],"input":"Search pager"}`)
		}
	}

	toolName := "get_weather"
	switch sc.reqVariant {
	case "empty_args":
		toolName = "get_clock"
	case "alias":
		toolName = "Get_Weather"
	}

	switch proto {
	case protocol.ProtocolAnthropicMessages:
		if sc.hasTools {
			return fmt.Appendf(nil, `{"model":"claude-sonnet-4-5","max_tokens":256,"stream":true,"tools":[{"name":%q,"input_schema":{"type":"object","properties":{"city":{"type":"string"}}}}],"messages":[{"role":"user","content":"prompt"}]}`, toolName)
		}
		return []byte(`{"model":"claude-sonnet-4-5","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"prompt"}]}`)
	case protocol.ProtocolOpenAIResponses:
		if sc.hasTools {
			return fmt.Appendf(nil, `{"model":"gpt-5","stream":true,"tools":[{"type":"function","name":%q,"parameters":{"type":"object","properties":{"city":{"type":"string"}}}}],"input":"prompt"}`, toolName)
		}
		return []byte(`{"model":"gpt-5","stream":true,"input":"prompt"}`)
	default:
		if sc.hasTools {
			return fmt.Appendf(nil, `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"tools":[{"type":"function","function":{"name":%q,"parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}],"messages":[{"role":"user","content":"prompt"}]}`, toolName)
		}
		return []byte(`{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"prompt"}]}`)
	}
}

// diffStage6QoderStreamsBufferedFlagsAndUsage executes legacy and new Qoder
// streaming and buffered response conversion across all three routes and 20
// scenarios. It verifies seven-dimensional stream/buffer semantics, localized
// 1-to-1 stream_flags alignment, and strictly zero billing TokenUsage drift.
func diffStage6QoderStreamsBufferedFlagsAndUsage(t *testing.T, acc *qoderLedgerAccumulator) {
	t.Helper()
	scenarios := buildStage6QoderStreamScenarios()

	for _, spec := range stage6QoderDiffRoutes {
		t.Run(spec.slug, func(t *testing.T) {
			for _, sc := range scenarios {
				t.Run(sc.name, func(t *testing.T) {
					ev := executeOneQoderStreamAndBufferedPair(t, spec, sc)
					verifyQoderNewStreamFlagInvariants(t, ev)
					verifyQoderBillingUsageZeroDiff(t, ev)
					diffOneQoderStreamAndBuffered(t, acc, ev)
					diffOneQoderStreamFlags(t, acc, ev)
				})
			}
		})
	}

	t.Run("pre_semantic_faults_leave_downstream_uncommitted_and_billing_edge_cases_match", func(t *testing.T) {
		verifyQoderPreSemanticFaultsAndBillingEdges(t)
	})
}

// executeOneQoderStreamAndBufferedPair executes WriteQoder*StreamResponse and
// BuildQoder* alongside ReadConvertedStreaming and ReadConvertedBuffered on (spec, sc).
// Normal scenarios also assert Law S6 equivalence between ReadConvertedStreaming
// and ReadConvertedBuffered across ResponseEssence, Finish, and Usage.
func executeOneQoderStreamAndBufferedPair(
	t *testing.T,
	spec qoderDiffRouteSpec,
	sc qoderStreamScenario,
) qoderStreamEval {
	t.Helper()
	clientBody := clientRequestForQoderStreamScenario(spec.route.Client, sc)
	respID := ""
	if spec.route.Client == protocol.ProtocolOpenAIResponses {
		respID = fixedQoderDiffResponseID
	}

	var legMapper QoderToolNameMapper
	if legReq, err := parseLegacyQoderRequest(spec.route.Client, clientBody, nil); err == nil {
		legMapper = QoderDeclaredToolNameMapper(legReq.Tools)
	}

	legSink := &qoderRecordingSink{}
	legExecOut := &executionOutput{sink: legSink, skipCompatMeaning: false}
	legOutCtx := upstream.NewOutputContext(legExecOut)
	legHTTP := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(sc.sseBytes)),
	}
	var legRes *QoderStreamResult
	var legErr error
	switch spec.route.Client {
	case protocol.ProtocolAnthropicMessages:
		legRes, legErr = WriteQoderAnthropicStreamResponse(
			context.Background(),
			legOutCtx,
			spec.clientModel,
			legHTTP,
			QoderAnthropicStreamToolNameMapper(legMapper),
		)
	case protocol.ProtocolOpenAIResponses:
		legRes, legErr = WriteQoderResponsesStreamResponse(
			context.Background(),
			legOutCtx,
			spec.clientModel,
			legHTTP,
			QoderResponsesStreamToolNameMapper(legMapper),
			QoderResponsesStreamResponseID(respID),
		)
	case protocol.ProtocolOpenAIChatCompletions:
		legRes, legErr = WriteQoderOpenAIStreamResponse(
			context.Background(),
			legOutCtx,
			spec.clientModel,
			legHTTP,
			QoderOpenAIStreamToolNameMapper(legMapper),
			QoderOpenAIStreamIncludeUsage(true),
		)
	}

	var newMapper QoderToolNameMapper
	newExStream, err := convert.NewExchange(clientBody, convert.Options{
		Route:       spec.route,
		ClientModel: spec.clientModel,
		Runtime:     newDeterministicQoderExchangeRuntime(respID),
		MapUpstreamToolName: func(name string) string {
			if newMapper == nil {
				return name
			}
			return newMapper(name)
		},
	})
	require.NoError(t, err)
	upBytes, err := newExStream.UpstreamRequest()
	require.NoError(t, err)
	reqLossCount := len(newExStream.Losses())
	protoReq, err := protocolqoder.DecodePayload(upBytes)
	require.NoError(t, err)
	irPayReq, err := PayloadRequestFromIR(protoReq)
	require.NoError(t, err)
	newMapper = QoderDeclaredToolNameMapper(irPayReq.Tools)

	newSink := &qoderRecordingSink{}
	newExecOut := &executionOutput{sink: newSink, skipCompatMeaning: true}
	newOutCtx := upstream.NewDeferredOutputContext(newExecOut)
	newHTTP := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(sc.sseBytes)),
	}
	newRes, newErr := ReadConvertedStreaming(context.Background(), newOutCtx, newHTTP, ConvertedResponseOptions{
		Exchange:  newExStream,
		RequestID: respID,
	})

	ev := qoderStreamEval{
		spec:       spec,
		scenario:   sc,
		fixPath:    "synthetic/qoder_stream/" + sc.name + ".sse",
		clientBody: clientBody,
		toolMap:    newExStream.ToolMap(),
		newMapper:  newMapper,
		legFrames:  legSink.frames,
		newFrames:  newSink.frames,
		legErr:     legErr,
		newErr:     newErr,
		newLosses:  slices.Clone(newExStream.Losses()[reqLossCount:]),
	}
	if legRes != nil {
		ev.legUsage = legRes.Usage
		ev.legHasUse = legRes.HasUsage
	}
	if newRes != nil {
		ev.newUsage = newRes.Usage
		ev.newHasUse = newRes.HasUsage
	}

	violNew := testkit.ValidateStreamGrammar(spec.route.Client, ev.newFrames, testkit.GrammarOptions{
		AllowAbnormal: sc.abnormal,
	})
	require.Empty(t, violNew, "new Qoder stream failed grammar on %s (%s): %v", sc.name, spec.slug, violNew)

	if !sc.abnormal {
		require.NoError(t, legErr)
		require.NoError(t, newErr)

		ev.newResp = decodeClientStreamFrames(t, spec.route.Client, ev.newFrames)
		ev.legResp = tryDecodeClientStreamFrames(spec.route.Client, ev.legFrames)

		legEvents, readEvErr := ReadQoderSSEEventsContext(context.Background(), &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(sc.sseBytes)),
		})
		require.NoError(t, readEvErr)
		legBufUsage := QoderUsageFromEvents(legEvents)
		legEvents = QoderEventsWithUsage(legEvents, legBufUsage)
		switch spec.route.Client {
		case protocol.ProtocolAnthropicMessages:
			ev.legBufJSON, err = BuildQoderAnthropicMessage(spec.clientModel, legEvents, legMapper)
		case protocol.ProtocolOpenAIResponses:
			ev.legBufJSON, err = BuildQoderResponsesResponseWithID(spec.clientModel, respID, legEvents, legMapper)
		case protocol.ProtocolOpenAIChatCompletions:
			ev.legBufJSON, err = BuildQoderOpenAICompletion(spec.clientModel, legEvents, legMapper)
		}
		require.NoError(t, err)
		// Retain a nil legBufResp when legacy BuildQoder* emits invalid empty tool
		// arguments or blank IDs so D3 stream/buffer classification records the defect.
		ev.legBufResp, _ = convert.DecodeResponse(spec.route.Client, ev.legBufJSON)

		newExBuf, exBufErr := convert.NewExchange(clientBody, convert.Options{
			Route:       spec.route,
			ClientModel: spec.clientModel,
			Runtime:     newDeterministicQoderExchangeRuntime(respID),
			MapUpstreamToolName: func(name string) string {
				if newMapper == nil {
					return name
				}
				return newMapper(name)
			},
		})
		require.NoError(t, exBufErr)
		_, err = newExBuf.UpstreamRequest()
		require.NoError(t, err)
		bufSink := &qoderRecordingSink{}
		bufHTTP := &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(sc.sseBytes)),
		}
		bufRes, bufErr := ReadConvertedBuffered(context.Background(), bufSink, bufHTTP, ConvertedResponseOptions{
			Exchange:  newExBuf,
			RequestID: respID,
		})
		require.NoError(t, bufErr)
		require.NotNil(t, bufRes)
		require.Equal(t, ev.newUsage, bufRes.Usage, "streaming vs buffered billing TokenUsage mismatch on %s (%s)", sc.name, spec.slug)
		require.Equal(t, ev.newHasUse, bufRes.HasUsage)

		ev.newBufJSON = bufSink.body.Bytes()
		ev.newBufResp, err = convert.DecodeResponse(spec.route.Client, ev.newBufJSON)
		require.NoError(t, err)
		require.Equal(t, ir.ResponseEssence(ev.newResp), ir.ResponseEssence(ev.newBufResp),
			"ReadConvertedStreaming vs ReadConvertedBuffered Essence mismatch on %s (%s)", sc.name, spec.slug)
		require.Equal(t, ev.newResp.Finish, ev.newBufResp.Finish)
		require.Equal(t, ev.newResp.Usage, ev.newBufResp.Usage)
	} else {
		require.Error(t, ev.newErr, "expected abnormal Qoder stream %s to return error", sc.name)
	}

	return ev
}

// decodeClientStreamFrames decodes frames through proto's registered
// StreamDecoder into sequential IR events and folds them into an *ir.Response.
// Any frame decode error, sequential stream violation, or accumulation failure
// fails t immediately.
func decodeClientStreamFrames(t *testing.T, proto protocol.ProtocolID, frames []sse.Frame) *ir.Response {
	t.Helper()
	resp := tryDecodeClientStreamFrames(proto, frames)
	require.NotNil(t, resp, "failed to decode client SSE frames for %s", proto)
	return resp
}

// tryDecodeClientStreamFrames attempts to decode frames into a validated
// *ir.Response through proto's registered StreamDecoder. Legacy outputs carrying
// malformed tool arguments or missing lifecycle events return nil without failing t.
func tryDecodeClientStreamFrames(proto protocol.ProtocolID, frames []sse.Frame) *ir.Response {
	dec, err := convert.NewStreamDecoder(proto)
	if err != nil {
		return nil
	}
	var events []ir.Event
	for _, f := range frames {
		batch, decErr := dec.Decode(f)
		if decErr != nil {
			return nil
		}
		events = append(events, batch...)
	}
	events = append(events, dec.Close(nil)...)
	if ir.ValidateStream(events) != nil {
		return nil
	}
	resp, err := ir.Accumulate(events)
	if err != nil {
		return nil
	}
	return resp
}

// verifyQoderBillingUsageZeroDiff enforces section 6.2.4's zero-tolerance rule
// on billing TokenUsage across WriteQoder*StreamResponse, ReadConvertedStreaming,
// and convert.NewStreamDecoder(ProtocolQoderChat). Abnormal streams return
// immediately because pre-completion aborts are governed by failover rules.
func verifyQoderBillingUsageZeroDiff(t *testing.T, ev qoderStreamEval) {
	t.Helper()
	if ev.scenario.abnormal {
		return
	}
	require.Equal(t, ev.legHasUse, ev.newHasUse,
		"billing HasUsage divergence on %s (%s)", ev.scenario.name, ev.spec.slug)
	require.Equal(t, ev.legUsage, ev.newUsage,
		"ZERO-TOLERANCE billing TokenUsage divergence on %s (%s): legacy=%+v new=%+v",
		ev.scenario.name, ev.spec.slug, ev.legUsage, ev.newUsage)

	dec, err := convert.NewStreamDecoder(protocol.ProtocolQoderChat)
	require.NoError(t, err)
	rd := sse.NewReader(bytes.NewReader(ev.scenario.sseBytes))
	var irEvents []ir.Event
	for rd.Scan() {
		batch, decErr := dec.Decode(rd.Frame())
		require.NoError(t, decErr)
		irEvents = append(irEvents, batch...)
	}
	require.NoError(t, rd.Err())
	irEvents = append(irEvents, dec.Close(nil)...)
	irResp, err := ir.Accumulate(irEvents)
	require.NoError(t, err)
	if ev.newHasUse {
		require.NotNil(t, irResp.Usage)
		require.Equal(t, int64(ev.newUsage.InputTokens), irResp.Usage.Input)
		require.Equal(t, int64(ev.newUsage.CacheReadInputTokens), irResp.Usage.CacheRead)
		require.Equal(t, int64(ev.newUsage.CacheCreationInputTokens), irResp.Usage.CacheWrite)
		require.Equal(t, int64(ev.newUsage.OutputTokens), irResp.Usage.Output)
	}
}

// verifyQoderPreSemanticFaultsAndBillingEdges confirms that pre-semantic wrapped
// APIError and pre-semantic buffered tool truncation leave downstream HTTP
// uncommitted with Served=false for failover. It also verifies zero billing
// TokenUsage drift on string-encoded token counts and cached_tokens > prompt_tokens clamping.
func verifyQoderPreSemanticFaultsAndBillingEdges(t *testing.T) {
	t.Helper()
	spec := stage6QoderDiffRoutes[0]
	clientBody := clientRequestForQoderStreamScenario(spec.route.Client, qoderStreamScenario{hasTools: true})

	for _, fault := range []struct {
		name string
		raw  []byte
	}{
		{
			name: "pre_semantic_429_api_error",
			raw:  []byte("data: {\"statusCode\":\"TOO_MANY_REQUESTS\",\"statusCodeValue\":429,\"body\":\"{\\\"error\\\":{\\\"code\\\":\\\"115\\\",\\\"message\\\":\\\"quota\\\"}}\"}\n\n"),
		},
		{
			name: "pre_semantic_buffered_tool_truncation",
			raw:  []byte("data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"tool_calls\\\":[{\\\"index\\\":0,\\\"id\\\":\\\"c1\\\",\\\"function\\\":{\\\"name\\\":\\\"get_weather\\\",\\\"arguments\\\":\\\"{\\\\\\\"city\\\\\\\":\\\"}}]}}]}\"}\n\n"),
		},
	} {
		t.Run(fault.name, func(t *testing.T) {
			ex, err := convert.NewExchange(clientBody, convert.Options{
				Route:       spec.route,
				ClientModel: spec.clientModel,
				Runtime:     newDeterministicQoderExchangeRuntime(""),
			})
			require.NoError(t, err)
			_, err = ex.UpstreamRequest()
			require.NoError(t, err)

			sink := &qoderRecordingSink{}
			outCtx := upstream.NewDeferredOutputContext(&executionOutput{sink: sink, skipCompatMeaning: true})
			res, sErr := ReadConvertedStreaming(context.Background(), outCtx, &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(fault.raw)),
			}, ConvertedResponseOptions{Exchange: ex})
			require.Error(t, sErr)
			require.False(t, res.Served, "pre-semantic fault must leave Served=false")
			require.Empty(t, sink.frames, "pre-semantic fault must emit zero client SSE frames")
		})
	}

	usageStreams := [][]byte{
		[]byte("data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"content\\\":\\\"ok\\\"},\\\"finish_reason\\\":\\\"stop\\\"}],\\\"usage\\\":{\\\"prompt_tokens\\\":\\\"66637\\\",\\\"completion_tokens\\\":\\\"6\\\",\\\"prompt_tokens_details\\\":{\\\"cached_tokens\\\":66612,\\\"cacheable_tokens\\\":19}}}\"}\n\ndata: {\"body\":\"[DONE]\"}\n\n"),
		[]byte("data: {\"body\":\"{\\\"choices\\\":[{\\\"delta\\\":{\\\"content\\\":\\\"clamped\\\"},\\\"finish_reason\\\":\\\"stop\\\"}],\\\"usage\\\":{\\\"prompt_tokens\\\":10,\\\"completion_tokens\\\":5,\\\"prompt_tokens_details\\\":{\\\"cached_tokens\\\":25}}}\"}\n\ndata: {\"body\":\"[DONE]\"}\n\n"),
	}
	for idx, raw := range usageStreams {
		legEvents, err := ReadQoderSSEEventsContext(context.Background(), &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(raw)),
		})
		require.NoError(t, err)
		legUsage := QoderUsageFromEvents(legEvents)

		ex, err := convert.NewExchange(
			clientRequestForQoderStreamScenario(spec.route.Client, qoderStreamScenario{}),
			convert.Options{Route: spec.route, ClientModel: spec.clientModel, Runtime: newDeterministicQoderExchangeRuntime("")},
		)
		require.NoError(t, err)
		_, err = ex.UpstreamRequest()
		require.NoError(t, err)
		bufRes, err := ReadConvertedBuffered(context.Background(), &qoderRecordingSink{}, &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(raw)),
		}, ConvertedResponseOptions{Exchange: ex})
		require.NoError(t, err)
		require.Equal(t, legUsage, bufRes.Usage, "usage edge case %d mismatch", idx)
	}
}

// diffOneQoderStreamAndBuffered verifies BOTH streaming and buffered outputs
// independently across seven dimensions: continuity envelopes (D6), stream
// grammar (D3), visible text, visible reasoning text, tool calls, finish reason,
// and client-visible usage. Non-exempted dimensions must match legacy output
// identically on both Stream and Buffer, and every D2 entry verifies Law S4.
func diffOneQoderStreamAndBuffered(t *testing.T, acc *qoderLedgerAccumulator, ev qoderStreamEval) {
	t.Helper()
	clientProto := ev.spec.route.Client

	if ev.scenario.abnormal {
		legViol := testkit.ValidateStreamGrammar(clientProto, ev.legFrames, testkit.GrammarOptions{AllowAbnormal: true})
		hasLegErrFrame := qoderHasWireErrorFrame(clientProto, ev.legFrames)
		require.True(t, qoderHasWireErrorFrame(clientProto, ev.newFrames),
			"new stream must terminate with protocol error frame on %s (%s)", ev.scenario.name, ev.spec.slug)
		if len(legViol) > 0 || !hasLegErrFrame || ev.legErr == nil {
			acc.add(testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD3,
				Route:     ev.spec.slug,
				Client:    clientProto,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirStream,
				Fixture:   ev.fixPath,
				Reference: qoderSpecCitationForClient(clientProto),
				Summary:   "Closes open stream items and emits a terminal client error frame on mid-stream Qoder APIError or post-semantic EOF truncation instead of legacy unclosed items or false normal completion (bd39eb589).",
			})
		}
		return
	}

	legGrammarViol := testkit.ValidateStreamGrammar(clientProto, ev.legFrames, testkit.GrammarOptions{})
	hasPlainCarrier := qoderResponseHasPlainCarrier(ev.newFrames, ev.newBufJSON)

	legStreamComp := extractLegacyStreamComparable(t, clientProto, ev.legFrames)
	newStreamComp := extractIRResponseComparable(t, ev.newResp)
	legBufComp := extractLegacyBufferedComparable(t, clientProto, ev.legBufJSON)
	newBufComp := extractIRResponseComparable(t, ev.newBufResp)

	if len(legGrammarViol) == 0 &&
		!hasPlainCarrier &&
		ev.legResp != nil &&
		ev.legBufResp != nil &&
		reflect.DeepEqual(legStreamComp, newStreamComp) &&
		reflect.DeepEqual(legBufComp, newBufComp) {
		return
	}

	legRules := collectDistinctGrammarRules(legGrammarViol)
	var d2Reasons []string
	var d3Reasons []string
	var d3Refs []string
	addD3Cause := func(reason, ref string) {
		d3Reasons = appendUniqueString(d3Reasons, reason)
		for part := range strings.SplitSeq(ref, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				d3Refs = appendUniqueString(d3Refs, trimmed)
			}
		}
	}
	s4Checked := false
	ensureLawS4 := func() {
		if !s4Checked {
			verifyQoderStreamLawS4(t, ev)
			s4Checked = true
		}
	}

	// Dimension 1: Continuity envelope (D6).
	if hasPlainCarrier {
		require.Contains(t, []protocol.ProtocolID{
			protocol.ProtocolAnthropicMessages,
			protocol.ProtocolOpenAIResponses,
		}, clientProto, "unexpected trc1:plain carrier on %s", clientProto)
		verifyQoderD6PlainCarrierParity(t, ev, legStreamComp, newStreamComp, legBufComp, newBufComp)
		acc.add(testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD6,
			Route:     ev.spec.slug,
			Client:    clientProto,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirStream,
			Fixture:   ev.fixPath,
			Summary:   "Seals tokenless Qoder reasoning into a self-contained trc1:plain continuity envelope across streaming and buffered responses while keeping visible text, reasoning summary, tool calls, and primary token counts identical.",
		})
	}

	// Dimension 2: Client SSE stream grammar (D3).
	if len(legRules) > 0 {
		addD3Cause(
			fmt.Sprintf("Emits spec-compliant %s SSE lifecycle frames passing strict grammar validation (legacy violated [%s]).",
				clientProto, strings.Join(legRules, ", ")),
			strings.Join(legRules, ", "),
		)
	}

	// Dimension 3: Visible assistant text (never exempted; strictly zero diff on Stream and Buffer).
	require.Equal(t, legStreamComp.visibleTexts, newStreamComp.visibleTexts,
		"visible stream text mismatch on %s (%s)", ev.scenario.name, ev.spec.slug)
	require.Equal(t, legBufComp.visibleTexts, newBufComp.visibleTexts,
		"visible buffered text mismatch on %s (%s)", ev.scenario.name, ev.spec.slug)

	// Dimension 4: Visible reasoning text (exact match on Messages/Responses; D2 on Chat when Qoder emitted reasoning).
	if clientProto == protocol.ProtocolOpenAIChatCompletions && len(newStreamComp.reasoningTexts) > 0 {
		require.Empty(t, legStreamComp.reasoningTexts, "expected legacy Chat stream writer to omit reasoning_content")
		require.Empty(t, legBufComp.reasoningTexts, "expected legacy Chat buffered builder to omit reasoning_content")
		require.Equal(t, newStreamComp.reasoningTexts, newBufComp.reasoningTexts)
		ensureLawS4()
		d2Reasons = append(d2Reasons, "Preserves Qoder reasoning_content deltas and buffered message reasoning_content on Chat Completions instead of legacy OpenAI writers dropping reasoning text.")
	} else {
		require.Equal(t, legStreamComp.reasoningTexts, newStreamComp.reasoningTexts,
			"reasoning stream text mismatch on %s (%s)", ev.scenario.name, ev.spec.slug)
		require.Equal(t, legBufComp.reasoningTexts, newBufComp.reasoningTexts,
			"reasoning buffered text mismatch on %s (%s)", ev.scenario.name, ev.spec.slug)
	}

	// Dimension 5: Tool calls (verify both Stream and Buffer!).
	verifyQoderToolCallsDimension(t, ev, legStreamComp.toolCalls, newStreamComp.toolCalls, "stream", &d2Reasons, addD3Cause, ensureLawS4)
	verifyQoderToolCallsDimension(t, ev, legBufComp.toolCalls, newBufComp.toolCalls, "buffered", &d2Reasons, addD3Cause, ensureLawS4)
	require.Equal(t, len(newStreamComp.toolCalls), len(newBufComp.toolCalls))
	for i := range newStreamComp.toolCalls {
		require.Equal(t, newStreamComp.toolCalls[i], newBufComp.toolCalls[i],
			"new Stream vs Buffer tool[%d] mismatch on %s (%s)", i, ev.scenario.name, ev.spec.slug)
	}

	// Dimension 6: Finish reason (exact match except max_tokens where legacy hardcoded normal stop -> D3).
	if ev.scenario.name == "max_tokens" {
		require.Equal(t, ir.FinishStop, legStreamComp.finish)
		require.Equal(t, ir.FinishLength, newStreamComp.finish)
		require.Equal(t, ir.FinishStop, legBufComp.finish)
		require.Equal(t, ir.FinishLength, newBufComp.finish)
		addD3Cause(
			fmt.Sprintf("Maps Qoder finish_reason=length to %s truncation state (max_tokens / response.incomplete / length) instead of legacy hardcoded normal completion.", clientProto),
			qoderSpecCitationForClient(clientProto),
		)
	} else {
		require.Equal(t, legStreamComp.finish, newStreamComp.finish,
			"stream finish reason mismatch on %s (%s)", ev.scenario.name, ev.spec.slug)
		require.Equal(t, legBufComp.finish, newBufComp.finish,
			"buffered finish reason mismatch on %s (%s)", ev.scenario.name, ev.spec.slug)
	}

	// Dimension 7: Client-visible usage (primary buckets strictly equal across all routes; Responses mandatory output_tokens_details under D3).
	for _, pair := range []struct {
		surface string
		leg     qoderComparableResp
		new     qoderComparableResp
	}{
		{surface: "stream", leg: legStreamComp, new: newStreamComp},
		{surface: "buffered", leg: legBufComp, new: newBufComp},
	} {
		require.Equal(t, pair.leg.hasUsage, pair.new.hasUsage,
			"%s client HasUsage mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)
		require.Equal(t, pair.leg.usage.Input, pair.new.usage.Input,
			"%s client Input usage mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)
		require.Equal(t, pair.leg.usage.CacheRead, pair.new.usage.CacheRead,
			"%s client CacheRead usage mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)
		require.Equal(t, pair.leg.usage.CacheWrite, pair.new.usage.CacheWrite,
			"%s client CacheWrite usage mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)
		require.Equal(t, pair.leg.usage.Output, pair.new.usage.Output,
			"%s client Output usage mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)
		require.Equal(t, (&pair.leg.usage).ToTokenUsage(), (&pair.new.usage).ToTokenUsage(),
			"%s primary TokenUsage projection mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)

		if clientProto == protocol.ProtocolOpenAIResponses &&
			pair.new.usage.Reasoning > 0 && pair.leg.usage.Reasoning == 0 {
			require.Contains(t, legRules, "missing_output_tokens_details",
				"Responses output_tokens_details D3 requires missing_output_tokens_details grammar rule on %s", ev.scenario.name)
			addD3Cause(
				"Populates mandatory Responses usage.output_tokens_details (including reasoning_tokens) on terminal and buffered response envelopes.",
				"missing_output_tokens_details",
			)
		} else {
			require.Equal(t, pair.leg.usage.Reasoning, pair.new.usage.Reasoning,
				"%s client Reasoning usage mismatch on %s (%s)", pair.surface, ev.scenario.name, ev.spec.slug)
		}
	}

	if len(d2Reasons) > 0 {
		acc.add(testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD2,
			Route:     ev.spec.slug,
			Client:    clientProto,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirStream,
			Fixture:   ev.fixPath,
			Summary:   strings.Join(d2Reasons, " "),
		})
	}
	if len(d3Reasons) > 0 {
		if len(d3Refs) == 0 {
			d3Refs = append(d3Refs, qoderSpecCitationForClient(clientProto))
		}
		acc.add(testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD3,
			Route:     ev.spec.slug,
			Client:    clientProto,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirStream,
			Fixture:   ev.fixPath,
			Reference: strings.Join(d3Refs, ", "),
			Summary:   strings.Join(d3Reasons, " "),
		})
	}
}

// collectDistinctGrammarRules collects all distinct non-empty Rule codes from
// violations in first-seen order for D3 summary and Reference reporting. Empty
// violation slices or entries with blank Rule codes return nil.
func collectDistinctGrammarRules(violations []testkit.Violation) []string {
	var rules []string
	for _, v := range violations {
		if v.Rule != "" {
			rules = appendUniqueString(rules, v.Rule)
		}
	}
	return rules
}

// verifyQoderToolCallsDimension compares legacy and new client-visible tool calls
// on surface ("stream" or "buffered"). It authorizes only lowered Responses client
// tool restoration (D2) and legacy blank-ID / blank-arg / spurious-call_-prefix defects (D3),
// while checking non-empty SHA-256 synthesized IDs on ID-less text-encoded tool calls.
func verifyQoderToolCallsDimension(
	t *testing.T,
	ev qoderStreamEval,
	legCalls, newCalls []qoderComparableToolCall,
	surface string,
	d2Reasons *[]string,
	addD3Cause func(reason, ref string),
	ensureLawS4 func(),
) {
	t.Helper()
	clientProto := ev.spec.route.Client
	require.Len(t, newCalls, len(legCalls),
		"%s tool call count mismatch on %s (%s)", surface, ev.scenario.name, ev.spec.slug)

	for i := range newCalls {
		lc := legCalls[i]
		nc := newCalls[i]

		if clientProto == protocol.ProtocolOpenAIResponses &&
			(ev.scenario.reqVariant == "custom" || ev.scenario.reqVariant == "namespace" || ev.scenario.reqVariant == "search") {
			ensureLawS4()
			require.Equal(t, lc.ID, nc.ID, "%s lowered tool call ID mismatch on %s", surface, ev.scenario.name)
			switch ev.scenario.reqVariant {
			case "custom":
				require.Equal(t, ir.ToolFunction, lc.Kind)
				require.Equal(t, ir.ToolCustom, nc.Kind)
				require.Equal(t, lc.Name, nc.Name)
				var wrapped struct {
					Input string `json:"input"` // wrapped custom free-text input
				}
				require.NoError(t, jsonv2.Unmarshal([]byte(lc.RawArgs), &wrapped, jsontext.AllowInvalidUTF8(true)))
				require.Equal(t, wrapped.Input, nc.RawArgs)
			case "namespace":
				require.Equal(t, ir.ToolFunction, nc.Kind)
				require.Equal(t, lc.Name, nc.Namespace+"__"+nc.Name)
				require.Equal(t, lc.CanonicalArgs, nc.CanonicalArgs)
			case "search":
				require.Equal(t, "tool_search", lc.Name)
				require.Equal(t, ir.ToolClientSearch, nc.Kind)
				require.Equal(t, lc.CanonicalArgs, nc.CanonicalArgs)
			}
			*d2Reasons = appendUniqueString(*d2Reasons, "Restores lowered Qoder function tool calls back to client-visible Responses custom_tool_call, namespaced function_call, and tool_search_call items across Stream and Buffer.")
			continue
		}

		require.Equal(t, lc.Kind, nc.Kind, "%s tool[%d] kind mismatch on %s (%s)", surface, i, ev.scenario.name, ev.spec.slug)
		require.Equal(t, lc.Namespace, nc.Namespace, "%s tool[%d] namespace mismatch on %s (%s)", surface, i, ev.scenario.name, ev.spec.slug)
		require.Equal(t, lc.Name, nc.Name, "%s tool[%d] name mismatch on %s (%s)", surface, i, ev.scenario.name, ev.spec.slug)
		require.Equal(t, lc.CanonicalArgs, nc.CanonicalArgs, "%s tool[%d] canonical JSON args mismatch on %s (%s)", surface, i, ev.scenario.name, ev.spec.slug)

		if lc.RawArgs == "" && nc.RawArgs == "{}" {
			addD3Cause(
				"Normalizes parameterless Qoder tool arguments to valid \"{}\" JSON across Stream and Buffer instead of legacy emitting empty \"\" arguments.",
				qoderSpecCitationForClient(clientProto),
			)
		} else {
			require.Equal(t, canonicalizeSingleJSONOrText(lc.RawArgs), canonicalizeSingleJSONOrText(nc.RawArgs))
		}

		switch {
		case lc.ID == "" && nc.ID != "":
			addD3Cause(
				"Synthesizes deterministic non-empty tool call IDs on ID-less text-encoded Qoder XML/JSON/DSML tool invocations instead of legacy emitting empty tool call IDs.",
				qoderSpecCitationForClient(clientProto),
			)
		case (ev.scenario.name == "tool_xml_text" || ev.scenario.name == "tool_json_text" || ev.scenario.name == "tool_dsml_text") &&
			strings.HasPrefix(lc.ID, "call_") && strings.HasPrefix(nc.ID, "call_"):
			// Legacy QoderTextToolCallID used SHA-1 while qoderchat uses SHA-256 on ID-less text calls;
			// synthetic call IDs are non-semantic wire correlation tokens verified for Stream/Buffer equality above.
			require.Len(t, nc.ID, len("call_")+24)
		case clientProto == protocol.ProtocolOpenAIResponses && lc.ID == "call_"+nc.ID:
			addD3Cause(
				"Preserves upstream non-call_ tool call IDs verbatim on Responses instead of ToResponsesCallIDForQoder prepending a spurious call_ prefix.",
				qoderRefOpenAIResponsesSpec,
			)
		default:
			require.Equal(t, lc.ID, nc.ID, "%s tool[%d] ID mismatch on %s (%s)", surface, i, ev.scenario.name, ev.spec.slug)
		}
	}
}

// verifyQoderStreamLawS4 decodes ev.scenario.sseBytes through ProtocolQoderChat's
// StreamDecoder and applies upstream alias reversal plus ToolMap raising. It
// verifies Law S4 (testkit.VerifyEssence) against both ev.newResp and
// ev.newBufResp using ev.newLosses.
func verifyQoderStreamLawS4(t *testing.T, ev qoderStreamEval) {
	t.Helper()
	dec, err := convert.NewStreamDecoder(protocol.ProtocolQoderChat)
	require.NoError(t, err)
	rd := sse.NewReader(bytes.NewReader(ev.scenario.sseBytes))
	var events []ir.Event
	for rd.Scan() {
		batch, decErr := dec.Decode(rd.Frame())
		require.NoError(t, decErr)
		events = append(events, batch...)
	}
	require.NoError(t, rd.Err())
	events = append(events, dec.Close(nil)...)
	srcResp, err := ir.Accumulate(events)
	require.NoError(t, err)

	applyTestToolMappingToQoderResp(srcResp, ev.newMapper, ev.toolMap)

	streamDiffs, err := testkit.VerifyEssence(ir.ResponseEssence(srcResp), ir.ResponseEssence(ev.newResp), ev.newLosses)
	require.NoError(t, err, "Law S4 stream VerifyEssence error on %s (%s)", ev.scenario.name, ev.spec.slug)
	require.Empty(t, streamDiffs, "Law S4 stream Essence diff on %s (%s):\n%s",
		ev.scenario.name, ev.spec.slug, testkit.FormatJSONDiff(streamDiffs))

	bufDiffs, err := testkit.VerifyEssence(ir.ResponseEssence(srcResp), ir.ResponseEssence(ev.newBufResp), ev.newLosses)
	require.NoError(t, err, "Law S4 buffered VerifyEssence error on %s (%s)", ev.scenario.name, ev.spec.slug)
	require.Empty(t, bufDiffs, "Law S4 buffered Essence diff on %s (%s):\n%s",
		ev.scenario.name, ev.spec.slug, testkit.FormatJSONDiff(bufDiffs))
}

// applyTestToolMappingToQoderResp mirrors Exchange's MapUpstreamToolName and
// ToolMap raising in place on resp. Nil mappers or nil ToolMap values leave
// unmapped function tool identities unchanged so Law S4 compares raised tools.
func applyTestToolMappingToQoderResp(resp *ir.Response, mapper QoderToolNameMapper, tm *convert.ToolMap) {
	for i := range resp.Parts {
		p := &resp.Parts[i]
		if p.Kind != ir.PartToolCall || p.Call == nil {
			continue
		}
		name := p.Call.Tool.Name
		if mapper != nil {
			if mapped := mapper(name); mapped != "" {
				name = mapped
			}
		}
		p.Call.Tool.Name = name
		if tm == nil {
			continue
		}
		if tm.ToolSearch && name == "tool_search" {
			p.Call.Tool = ir.ToolRef{Kind: ir.ToolClientSearch}
			continue
		}
		if tm.CustomTools[name] {
			orig := convert.NamespacedName{Name: name}
			if mapped, ok := tm.CustomNames[name]; ok {
				orig = mapped
			}
			var wrapped struct {
				Input string `json:"input"` // wrapped custom free-text input
			}
			// Leave p.Call.Arguments unchanged when already unwrapped or non-JSON so
			// custom free-text inputs survive repeated mapping idempotently.
			if jsonv2.Unmarshal([]byte(p.Call.Arguments), &wrapped, jsontext.AllowInvalidUTF8(true)) == nil {
				p.Call.Arguments = wrapped.Input
			}
			p.Call.Tool = ir.ToolRef{Kind: ir.ToolCustom, Namespace: orig.Namespace, Name: orig.Name}
			continue
		}
		if nsTool, ok := tm.NamespaceTools[name]; ok {
			p.Call.Tool = ir.ToolRef{Kind: ir.ToolFunction, Namespace: nsTool.Namespace, Name: nsTool.Name}
		}
	}
}

// verifyQoderD6PlainCarrierParity asserts that sealing Qoder reasoning in
// trc1:plain writes valid self-contained carriers across both streaming SSE
// frames and buffered JSON responses. It also verifies identical visible text,
// visible reasoning text, tool call names and canonical arguments, and primary
// token counts against legacy outputs.
func verifyQoderD6PlainCarrierParity(
	t *testing.T,
	ev qoderStreamEval,
	legStream, newStream, legBuf, newBuf qoderComparableResp,
) {
	t.Helper()
	rawSSE := string(formatQoderSSEFrames(ev.newFrames))
	require.Contains(t, rawSSE, `"trc1:plain:`)
	require.Contains(t, string(ev.newBufJSON), `"trc1:plain:`)

	// Confirm the sealed trc1:plain carrier decodes back to the exact visible reasoning text.
	require.NotNil(t, ev.newResp)
	foundCarrier := false
	for _, p := range ev.newResp.Parts {
		if p.Kind == ir.PartReasoning && p.Reasoning != nil && p.Reasoning.Token != nil {
			carrier, ok := ir.ParseCarrier(p.Reasoning.Token.Data)
			require.True(t, ok, "expected valid trc1:plain carrier on %s (%s)", ev.scenario.name, ev.spec.slug)
			require.Equal(t, ir.SchemePlain, carrier.Scheme)
			require.Equal(t, strings.Join(p.Reasoning.Segments, ""), carrier.Text)
			foundCarrier = true
		}
	}
	require.True(t, foundCarrier, "expected PartReasoning carrying trc1:plain token on %s (%s)", ev.scenario.name, ev.spec.slug)

	require.Equal(t, legStream.visibleTexts, newStream.visibleTexts)
	require.Equal(t, legBuf.visibleTexts, newBuf.visibleTexts)
	require.Equal(t, legStream.reasoningTexts, newStream.reasoningTexts)
	require.Equal(t, legBuf.reasoningTexts, newBuf.reasoningTexts)
	require.Len(t, newStream.toolCalls, len(legStream.toolCalls))
	require.Len(t, newBuf.toolCalls, len(legBuf.toolCalls))
	for i := range newStream.toolCalls {
		require.Equal(t, legStream.toolCalls[i].Name, newStream.toolCalls[i].Name)
		require.Equal(t, legStream.toolCalls[i].CanonicalArgs, newStream.toolCalls[i].CanonicalArgs)
		require.Equal(t, legBuf.toolCalls[i].Name, newBuf.toolCalls[i].Name)
		require.Equal(t, legBuf.toolCalls[i].CanonicalArgs, newBuf.toolCalls[i].CanonicalArgs)
	}
	require.Equal(t, legStream.usage.Input, newStream.usage.Input)
	require.Equal(t, legStream.usage.CacheRead, newStream.usage.CacheRead)
	require.Equal(t, legStream.usage.CacheWrite, newStream.usage.CacheWrite)
	require.Equal(t, legStream.usage.Output, newStream.usage.Output)
	require.Equal(t, legBuf.usage.Input, newBuf.usage.Input)
	require.Equal(t, legBuf.usage.CacheRead, newBuf.usage.CacheRead)
	require.Equal(t, legBuf.usage.CacheWrite, newBuf.usage.CacheWrite)
	require.Equal(t, legBuf.usage.Output, newBuf.usage.Output)
}

// extractIRResponseComparable projects a validated *ir.Response into a
// qoderComparableResp with concatenated visible text and reasoning segments plus
// canonicalized JSON tool call arguments. Supplying a nil resp pointer fails t
// immediately so callers never compare empty zero-value projections by mistake.
func extractIRResponseComparable(t *testing.T, resp *ir.Response) qoderComparableResp {
	t.Helper()
	require.NotNil(t, resp)
	var comp qoderComparableResp
	for _, p := range resp.Parts {
		switch p.Kind {
		case ir.PartText:
			if p.Text != "" {
				comp.visibleTexts = append(comp.visibleTexts, p.Text)
			}
		case ir.PartReasoning:
			if p.Reasoning != nil {
				if joined := strings.Join(p.Reasoning.Segments, ""); joined != "" {
					comp.reasoningTexts = append(comp.reasoningTexts, joined)
				}
			}
		case ir.PartToolCall:
			if p.Call != nil {
				canon := p.Call.Arguments
				if p.Call.Tool.Kind != ir.ToolCustom {
					canon = canonicalizeSingleJSONOrText(p.Call.Arguments)
				}
				comp.toolCalls = append(comp.toolCalls, qoderComparableToolCall{
					Kind:          p.Call.Tool.Kind,
					Namespace:     p.Call.Tool.Namespace,
					Name:          p.Call.Tool.Name,
					ID:            p.Call.CallID,
					RawArgs:       p.Call.Arguments,
					CanonicalArgs: canon,
				})
			}
		}
	}
	if len(comp.visibleTexts) > 1 {
		comp.visibleTexts = []string{strings.Join(comp.visibleTexts, "")}
	}
	if len(comp.reasoningTexts) > 1 {
		comp.reasoningTexts = []string{strings.Join(comp.reasoningTexts, "")}
	}
	comp.finish = resp.Finish.Reason
	if resp.Usage != nil {
		comp.hasUsage = true
		comp.usage = *resp.Usage
	}
	return comp
}

// extractLegacyStreamComparable parses raw legacy client SSE frames directly
// into a qoderComparableResp across Messages, Responses, and Chat Completions.
// Direct frame inspection keeps all seven semantic dimensions checkable even
// when legacy streams omit Responses lifecycle wrappers or emit empty tool IDs.
func extractLegacyStreamComparable(t *testing.T, clientProto protocol.ProtocolID, frames []sse.Frame) qoderComparableResp {
	t.Helper()
	var comp qoderComparableResp
	var visBuf, reasBuf strings.Builder

	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		var activeTool *qoderComparableToolCall
		var activeInitInput string
		for _, f := range frames {
			var m map[string]any
			require.NoError(t, jsonv2.Unmarshal(f.Data, &m, jsontext.AllowInvalidUTF8(true)))
			evType := f.Event
			if evType == "" {
				evType, _ = m["type"].(string)
			}
			switch evType {
			case "message_start":
				msg, _ := m["message"].(map[string]any)
				if u, ok := msg["usage"].(map[string]any); ok {
					comp.hasUsage = true
					comp.usage.Input = int64FromMap(u, "input_tokens")
					comp.usage.CacheRead = int64FromMap(u, "cache_read_input_tokens")
					comp.usage.CacheWrite = int64FromMap(u, "cache_creation_input_tokens")
					comp.usage.Output = int64FromMap(u, "output_tokens")
				}
			case "content_block_start":
				cb, _ := m["content_block"].(map[string]any)
				if cbType, _ := cb["type"].(string); cbType == "tool_use" {
					id, _ := cb["id"].(string)
					name, _ := cb["name"].(string)
					initBytes, mErr := jsonv2.Marshal(cb["input"], jsonv2.Deterministic(true))
					require.NoError(t, mErr)
					activeInitInput = string(initBytes)
					if activeInitInput == "null" {
						activeInitInput = ""
					}
					activeTool = &qoderComparableToolCall{
						Kind: ir.ToolFunction,
						Name: name,
						ID:   id,
					}
				}
			case "content_block_delta":
				d, _ := m["delta"].(map[string]any)
				dType, _ := d["type"].(string)
				switch dType {
				case "text_delta":
					txt, _ := d["text"].(string)
					_, _ = visBuf.WriteString(txt)
				case "thinking_delta":
					th, _ := d["thinking"].(string)
					_, _ = reasBuf.WriteString(th)
				case "input_json_delta":
					if activeTool != nil {
						pj, _ := d["partial_json"].(string)
						activeTool.RawArgs += pj
					}
				}
			case "content_block_stop":
				if activeTool != nil {
					if activeTool.RawArgs == "" && activeInitInput != "" {
						activeTool.RawArgs = activeInitInput
					}
					activeTool.CanonicalArgs = canonicalizeSingleJSONOrText(activeTool.RawArgs)
					comp.toolCalls = append(comp.toolCalls, *activeTool)
					activeTool = nil
					activeInitInput = ""
				}
			case "message_delta":
				d, _ := m["delta"].(map[string]any)
				if sr, _ := d["stop_reason"].(string); sr != "" {
					comp.finish = normalizeWireFinishReason(sr)
				}
				if u, ok := m["usage"].(map[string]any); ok {
					comp.hasUsage = true
					if _, hasIn := u["input_tokens"]; hasIn {
						comp.usage.Input = int64FromMap(u, "input_tokens")
					}
					if _, hasCR := u["cache_read_input_tokens"]; hasCR {
						comp.usage.CacheRead = int64FromMap(u, "cache_read_input_tokens")
					}
					if _, hasCW := u["cache_creation_input_tokens"]; hasCW {
						comp.usage.CacheWrite = int64FromMap(u, "cache_creation_input_tokens")
					}
					if _, hasOut := u["output_tokens"]; hasOut {
						comp.usage.Output = int64FromMap(u, "output_tokens")
					}
				}
			}
		}

	case protocol.ProtocolOpenAIResponses:
		byItemID := make(map[string]int)
		for _, f := range frames {
			var m map[string]any
			require.NoError(t, jsonv2.Unmarshal(f.Data, &m, jsontext.AllowInvalidUTF8(true)))
			evType, _ := m["type"].(string)
			switch evType {
			case "response.output_text.delta":
				delta, _ := m["delta"].(string)
				_, _ = visBuf.WriteString(delta)
			case "response.reasoning_summary_text.delta":
				delta, _ := m["delta"].(string)
				_, _ = reasBuf.WriteString(delta)
			case "response.output_item.added":
				item, _ := m["item"].(map[string]any)
				if iType, _ := item["type"].(string); iType == "function_call" {
					itemID, _ := item["id"].(string)
					callID, _ := item["call_id"].(string)
					name, _ := item["name"].(string)
					ns, _ := item["namespace"].(string)
					byItemID[itemID] = len(comp.toolCalls)
					comp.toolCalls = append(comp.toolCalls, qoderComparableToolCall{
						Kind:      ir.ToolFunction,
						Namespace: ns,
						Name:      name,
						ID:        callID,
					})
				}
			case "response.function_call_arguments.delta":
				itemID, _ := m["item_id"].(string)
				delta, _ := m["delta"].(string)
				if idx, ok := byItemID[itemID]; ok {
					comp.toolCalls[idx].RawArgs += delta
				}
			case "response.output_item.done":
				item, _ := m["item"].(map[string]any)
				if iType, _ := item["type"].(string); iType == "function_call" {
					itemID, _ := item["id"].(string)
					args, _ := item["arguments"].(string)
					if idx, ok := byItemID[itemID]; ok {
						if comp.toolCalls[idx].RawArgs == "" {
							comp.toolCalls[idx].RawArgs = args
						}
						comp.toolCalls[idx].CanonicalArgs = canonicalizeSingleJSONOrText(comp.toolCalls[idx].RawArgs)
					}
				}
			case "response.completed", "response.incomplete":
				respObj, _ := m["response"].(map[string]any)
				status, _ := respObj["status"].(string)
				if status == "incomplete" {
					comp.finish = ir.FinishLength
				} else if len(comp.toolCalls) > 0 {
					comp.finish = ir.FinishToolCalls
				} else {
					comp.finish = ir.FinishStop
				}
				if u, ok := respObj["usage"].(map[string]any); ok {
					comp.hasUsage = true
					totalIn := int64FromMap(u, "input_tokens")
					var cached int64
					if det, okDet := u["input_tokens_details"].(map[string]any); okDet {
						cached = int64FromMap(det, "cached_tokens")
					}
					comp.usage.Input = max(totalIn-cached, 0)
					comp.usage.CacheRead = cached
					comp.usage.CacheWrite = int64FromMap(u, "cache_creation_input_tokens")
					comp.usage.Output = int64FromMap(u, "output_tokens")
					if outDet, okOut := u["output_tokens_details"].(map[string]any); okOut {
						comp.usage.Reasoning = int64FromMap(outDet, "reasoning_tokens")
					}
				}
			}
		}

	case protocol.ProtocolOpenAIChatCompletions:
		byIdx := make(map[int]*qoderComparableToolCall)
		var idxOrder []int
		for _, f := range frames {
			if bytes.Equal(bytes.TrimSpace(f.Data), []byte("[DONE]")) {
				continue
			}
			var m map[string]any
			require.NoError(t, jsonv2.Unmarshal(f.Data, &m, jsontext.AllowInvalidUTF8(true)))
			if u, ok := m["usage"].(map[string]any); ok {
				comp.hasUsage = true
				totalIn := int64FromMap(u, "prompt_tokens")
				var cached int64
				if det, okDet := u["prompt_tokens_details"].(map[string]any); okDet {
					cached = int64FromMap(det, "cached_tokens")
				}
				comp.usage.Input = max(totalIn-cached, 0)
				comp.usage.CacheRead = cached
				comp.usage.Output = int64FromMap(u, "completion_tokens")
				if cDet, okC := u["completion_tokens_details"].(map[string]any); okC {
					comp.usage.Reasoning = int64FromMap(cDet, "reasoning_tokens")
				}
			}
			choices, _ := m["choices"].([]any)
			if len(choices) == 0 {
				continue
			}
			c0, _ := choices[0].(map[string]any)
			if fr, _ := c0["finish_reason"].(string); fr != "" {
				comp.finish = normalizeWireFinishReason(fr)
			}
			delta, _ := c0["delta"].(map[string]any)
			if txt, _ := delta["content"].(string); txt != "" {
				_, _ = visBuf.WriteString(txt)
			}
			if rc, _ := delta["reasoning_content"].(string); rc != "" {
				_, _ = reasBuf.WriteString(rc)
			}
			for _, rawTC := range QoderAnySlice(delta["tool_calls"]) {
				tc, _ := rawTC.(map[string]any)
				idxF, _ := tc["index"].(float64)
				idx := int(idxF)
				slot, exists := byIdx[idx]
				if !exists {
					slot = &qoderComparableToolCall{Kind: ir.ToolFunction}
					byIdx[idx] = slot
					idxOrder = append(idxOrder, idx)
				}
				if id, _ := tc["id"].(string); id != "" {
					slot.ID = id
				}
				fn, _ := tc["function"].(map[string]any)
				if name, _ := fn["name"].(string); name != "" {
					slot.Name = name
				}
				if args, _ := fn["arguments"].(string); args != "" {
					slot.RawArgs += args
				}
			}
		}
		slices.Sort(idxOrder)
		for _, idx := range idxOrder {
			slot := byIdx[idx]
			if slot.Name == "" && slot.ID == "" && slot.RawArgs == "" {
				continue
			}
			slot.CanonicalArgs = canonicalizeSingleJSONOrText(slot.RawArgs)
			comp.toolCalls = append(comp.toolCalls, *slot)
		}
	}

	if visBuf.Len() > 0 {
		comp.visibleTexts = []string{visBuf.String()}
	}
	if reasBuf.Len() > 0 {
		comp.reasoningTexts = []string{reasBuf.String()}
	}
	return comp
}

// extractLegacyBufferedComparable parses raw legacy BuildQoder* JSON bytes into
// a qoderComparableResp across Messages, Responses, and Chat Completions.
// Parsing wire maps directly keeps tool, finish, and usage dimensions checkable
// even when legacy builders emit blank tool IDs or empty argument strings.
func extractLegacyBufferedComparable(t *testing.T, clientProto protocol.ProtocolID, rawJSON []byte) qoderComparableResp {
	t.Helper()
	var m map[string]any
	require.NoError(t, jsonv2.Unmarshal(rawJSON, &m, jsontext.AllowInvalidUTF8(true)))

	var comp qoderComparableResp
	var visBuf, reasBuf strings.Builder

	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		for _, rawBlock := range QoderAnySlice(m["content"]) {
			b, _ := rawBlock.(map[string]any)
			bType, _ := b["type"].(string)
			switch bType {
			case "text":
				txt, _ := b["text"].(string)
				_, _ = visBuf.WriteString(txt)
			case "thinking":
				th, _ := b["thinking"].(string)
				_, _ = reasBuf.WriteString(th)
			case "tool_use":
				id, _ := b["id"].(string)
				name, _ := b["name"].(string)
				inBytes, mErr := jsonv2.Marshal(b["input"], jsonv2.Deterministic(true))
				require.NoError(t, mErr)
				rawArgs := string(inBytes)
				comp.toolCalls = append(comp.toolCalls, qoderComparableToolCall{
					Kind:          ir.ToolFunction,
					Name:          name,
					ID:            id,
					RawArgs:       rawArgs,
					CanonicalArgs: canonicalizeSingleJSONOrText(rawArgs),
				})
			}
		}
		if sr, _ := m["stop_reason"].(string); sr != "" {
			comp.finish = normalizeWireFinishReason(sr)
		}
		if u, ok := m["usage"].(map[string]any); ok {
			comp.hasUsage = true
			comp.usage.Input = int64FromMap(u, "input_tokens")
			comp.usage.CacheRead = int64FromMap(u, "cache_read_input_tokens")
			comp.usage.CacheWrite = int64FromMap(u, "cache_creation_input_tokens")
			comp.usage.Output = int64FromMap(u, "output_tokens")
		}

	case protocol.ProtocolOpenAIResponses:
		for _, rawItem := range QoderAnySlice(m["output"]) {
			it, _ := rawItem.(map[string]any)
			iType, _ := it["type"].(string)
			switch iType {
			case "message":
				for _, rawPart := range QoderAnySlice(it["content"]) {
					pt, _ := rawPart.(map[string]any)
					if txt, _ := pt["text"].(string); txt != "" {
						_, _ = visBuf.WriteString(txt)
					}
				}
			case "reasoning":
				for _, rawSum := range QoderAnySlice(it["summary"]) {
					sm, _ := rawSum.(map[string]any)
					if txt, _ := sm["text"].(string); txt != "" {
						_, _ = reasBuf.WriteString(txt)
					}
				}
			case "function_call":
				callID, _ := it["call_id"].(string)
				name, _ := it["name"].(string)
				ns, _ := it["namespace"].(string)
				args, _ := it["arguments"].(string)
				comp.toolCalls = append(comp.toolCalls, qoderComparableToolCall{
					Kind:          ir.ToolFunction,
					Namespace:     ns,
					Name:          name,
					ID:            callID,
					RawArgs:       args,
					CanonicalArgs: canonicalizeSingleJSONOrText(args),
				})
			}
		}
		status, _ := m["status"].(string)
		if status == "incomplete" {
			comp.finish = ir.FinishLength
		} else if len(comp.toolCalls) > 0 {
			comp.finish = ir.FinishToolCalls
		} else {
			comp.finish = ir.FinishStop
		}
		if u, ok := m["usage"].(map[string]any); ok {
			comp.hasUsage = true
			totalIn := int64FromMap(u, "input_tokens")
			var cached int64
			if det, okDet := u["input_tokens_details"].(map[string]any); okDet {
				cached = int64FromMap(det, "cached_tokens")
			}
			comp.usage.Input = max(totalIn-cached, 0)
			comp.usage.CacheRead = cached
			comp.usage.CacheWrite = int64FromMap(u, "cache_creation_input_tokens")
			comp.usage.Output = int64FromMap(u, "output_tokens")
			if outDet, okOut := u["output_tokens_details"].(map[string]any); okOut {
				comp.usage.Reasoning = int64FromMap(outDet, "reasoning_tokens")
			}
		}

	case protocol.ProtocolOpenAIChatCompletions:
		choices := QoderAnySlice(m["choices"])
		if len(choices) > 0 {
			c0, _ := choices[0].(map[string]any)
			if fr, _ := c0["finish_reason"].(string); fr != "" {
				comp.finish = normalizeWireFinishReason(fr)
			}
			msg, _ := c0["message"].(map[string]any)
			if txt, _ := msg["content"].(string); txt != "" {
				_, _ = visBuf.WriteString(txt)
			}
			if rc, _ := msg["reasoning_content"].(string); rc != "" {
				_, _ = reasBuf.WriteString(rc)
			}
			for _, rawTC := range QoderAnySlice(msg["tool_calls"]) {
				tc, _ := rawTC.(map[string]any)
				id, _ := tc["id"].(string)
				fn, _ := tc["function"].(map[string]any)
				name, _ := fn["name"].(string)
				args, _ := fn["arguments"].(string)
				comp.toolCalls = append(comp.toolCalls, qoderComparableToolCall{
					Kind:          ir.ToolFunction,
					Name:          name,
					ID:            id,
					RawArgs:       args,
					CanonicalArgs: canonicalizeSingleJSONOrText(args),
				})
			}
		}
		if u, ok := m["usage"].(map[string]any); ok {
			comp.hasUsage = true
			totalIn := int64FromMap(u, "prompt_tokens")
			var cached int64
			if det, okDet := u["prompt_tokens_details"].(map[string]any); okDet {
				cached = int64FromMap(det, "cached_tokens")
			}
			comp.usage.Input = max(totalIn-cached, 0)
			comp.usage.CacheRead = cached
			comp.usage.Output = int64FromMap(u, "completion_tokens")
			if cDet, okC := u["completion_tokens_details"].(map[string]any); okC {
				comp.usage.Reasoning = int64FromMap(cDet, "reasoning_tokens")
			}
		}
	}

	if visBuf.Len() > 0 {
		comp.visibleTexts = []string{visBuf.String()}
	}
	if reasBuf.Len() > 0 {
		comp.reasoningTexts = []string{reasBuf.String()}
	}
	return comp
}

// canonicalizeSingleJSONOrText parses raw as a JSON value, normalizing blank
// strings to "{}" before compact deterministic re-serialization. Non-JSON inputs
// such as custom free-text patches return raw unchanged.
func canonicalizeSingleJSONOrText(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = "{}"
	}
	var parsed any
	// Return non-JSON free-text inputs (such as apply_patch diffs) unchanged when
	// JSON parsing fails so custom tool payloads are never rejected or mangled.
	if jsonv2.Unmarshal([]byte(trimmed), &parsed, jsontext.AllowInvalidUTF8(true)) == nil {
		canon, err := jsonv2.Marshal(parsed, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
		if err == nil {
			return string(canon)
		}
	}
	return raw
}

// normalizeWireFinishReason maps Anthropic and OpenAI wire stop_reason or
// finish_reason strings onto canonical ir.FinishReason values. Unrecognized or
// normal completion strings fall back to ir.FinishStop.
func normalizeWireFinishReason(raw string) ir.FinishReason {
	switch raw {
	case "tool_use", "tool_calls":
		return ir.FinishToolCalls
	case "max_tokens", "length":
		return ir.FinishLength
	default:
		return ir.FinishStop
	}
}

// int64FromMap reads a JSON number decoded as float64 under key from m and
// narrows it to int64. Missing keys or non-numeric JSON values return zero.
func int64FromMap(m map[string]any, key string) int64 {
	if v, ok := m[key].(float64); ok {
		return int64(v)
	}
	return 0
}

// appendUniqueString appends s onto list when s is not already present,
// preserving first-seen insertion order. Duplicate strings leave list unchanged.
func appendUniqueString(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// verifyQoderNewStreamFlagInvariants checks per-frame wire (Semantic, Terminal)
// compliance, mutual exclusion, single final Terminal=true ordering, and error
// termination on abnormal streams. Normal streams must also match
// convert.ResponseHasSemanticContent(ev.newResp) on Semantic frame presence.
func verifyQoderNewStreamFlagInvariants(t *testing.T, ev qoderStreamEval) {
	t.Helper()
	require.NotEmpty(t, ev.newFrames, "ReadConvertedStreaming emitted zero frames on %s (%s)", ev.scenario.name, ev.spec.slug)

	mismatches := findQoderClientFrameFlagMismatches(ev.spec.route.Client, ev.newFrames)
	require.Empty(t, mismatches,
		"ReadConvertedStreaming violated wire (Semantic, Terminal) contract on %s (%s): %v",
		ev.scenario.name, ev.spec.slug, mismatches)

	for i, f := range ev.newFrames {
		require.False(t, f.Semantic && f.Terminal,
			"frame[%d] cannot set both Semantic and Terminal on %s (%s)", i, ev.scenario.name, ev.spec.slug)
		if i < len(ev.newFrames)-1 {
			require.False(t, f.Terminal, "premature Terminal=true at frame[%d] on %s (%s)", i, ev.scenario.name, ev.spec.slug)
		} else {
			require.True(t, f.Terminal, "final frame[%d] must set Terminal=true on %s (%s)", i, ev.scenario.name, ev.spec.slug)
		}
	}

	if ev.scenario.abnormal {
		require.True(t, qoderHasWireErrorFrame(ev.spec.route.Client, ev.newFrames),
			"abnormal stream must end with wire error frame on %s (%s)", ev.scenario.name, ev.spec.slug)
		return
	}

	hasSem := false
	for _, f := range ev.newFrames {
		if f.Semantic {
			hasSem = true
			break
		}
	}
	require.Equal(t, convert.ResponseHasSemanticContent(ev.newResp), hasSem,
		"Semantic frame presence must match ResponseHasSemanticContent on %s (%s)", ev.scenario.name, ev.spec.slug)
}

// diffOneQoderStreamFlags compares legacy executionOutput (CompatOutputMeaning)
// and new ReadConvertedStreaming per-frame (Semantic, Terminal) flags across ev.
// Normal streams apply only plan-guarded D3 and D12 frame rules, assert zero
// unplanned hits, verify per-block canonical JSON tool arguments on all three
// protocols, and enforce 1-to-1 equality on all remaining shared frames.
func diffOneQoderStreamFlags(t *testing.T, acc *qoderLedgerAccumulator, ev qoderStreamEval) {
	t.Helper()
	clientProto := ev.spec.route.Client

	if ev.scenario.abnormal {
		legTokens := projectQoderFlagTokens(clientProto, ev.legFrames)
		newTokens := projectQoderFlagTokens(clientProto, ev.newFrames)
		if !slices.Equal(legTokens, newTokens) {
			acc.add(testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  testkit.DiffD3,
				Route:     ev.spec.slug,
				Client:    clientProto,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirStreamFlags,
				Fixture:   ev.fixPath,
				Reference: qoderSpecCitationForClient(clientProto),
				Summary:   "Marks abnormal Qoder stream closure with valid non-terminal block closers and a single final Terminal=true error frame instead of legacy missing or misflagged error/EOF frames.",
			})
		}
		return
	}

	rawLeg := projectQoderFlagTokens(clientProto, ev.legFrames)
	rawNew := projectQoderFlagTokens(clientProto, ev.newFrames)
	if slices.Equal(rawLeg, rawNew) {
		return
	}

	plan := buildQoderStreamFlagPlan(ev)
	alignedLeg, legHits := applyQoderStreamFlagPlan(clientProto, ev.legFrames, plan, true)
	alignedNew, newHits := applyQoderStreamFlagPlan(clientProto, ev.newFrames, plan, false)

	if legHits.d3 > 0 || newHits.d3 > 0 {
		require.True(t, plan.hasD3(), "unplanned D3 stream_flags hits on %s (%s)", ev.scenario.name, ev.spec.slug)
	}
	if legHits.d12 > 0 || newHits.d12 > 0 {
		require.True(t, plan.hasD12(), "unplanned D12 stream_flags hits on %s (%s)", ev.scenario.name, ev.spec.slug)
	}

	require.Equal(t, alignedLeg, alignedNew,
		"1-to-1 shared frame (Semantic, Terminal) alignment failed on %s (%s)\nrawLeg=%v\nrawNew=%v\nalignedLeg=%v\nalignedNew=%v",
		ev.scenario.name, ev.spec.slug, rawLeg, rawNew, alignedLeg, alignedNew)

	if plan.hasD3() && (legHits.d3 > 0 || newHits.d3 > 0) {
		acc.add(testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD3,
			Route:     ev.spec.slug,
			Client:    clientProto,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirStreamFlags,
			Fixture:   ev.fixPath,
			Reference: qoderSpecCitationForClient(clientProto),
			Summary:   "Fixes legacy Qoder stream frame lifecycle and CompatOutputMeaning (Semantic, Terminal) misclassifications while matching 1-to-1 on all remaining shared frames.",
		})
	}
	if plan.hasD12() && (legHits.d12 > 0 || newHits.d12 > 0) {
		if plan.d12ToolArgsBuffered || plan.d12MessagesEmptyInputDelta {
			verifyD12StreamToolArgsCanonicalJSON(t, ev)
		}
		acc.add(testkit.DiffLedgerEntry{
			Scope:     stage6QoderLedgerScope,
			Category:  testkit.DiffD12,
			Route:     ev.spec.slug,
			Client:    clientProto,
			Upstream:  protocol.ProtocolQoderChat,
			Direction: testkit.DiffDirStreamFlags,
			Fixture:   ev.fixPath,
			Summary:   "Accounts for localized D12 frame-count differences (trc1:plain signature_delta, preserved Chat reasoning deltas, buffered Qoder tool-arg chunks, empty shell omission, or restored Responses client tools) with 1-to-1 parity on all other frames.",
		})
	}
}

// verifyD12StreamToolArgsCanonicalJSON asserts per-block canonical JSON tool
// argument equivalence between ev.legFrames and ev.newFrames across Chat
// Completions, OpenAI Responses, and Anthropic Messages. Any mismatch between
// concatenated or initial-input tool arguments fails t immediately.
func verifyD12StreamToolArgsCanonicalJSON(t *testing.T, ev qoderStreamEval) {
	t.Helper()
	switch ev.spec.route.Client {
	case protocol.ProtocolOpenAIChatCompletions:
		require.Equal(t,
			extractCanonicalChatStreamToolArgs(t, ev.legFrames),
			extractCanonicalChatStreamToolArgs(t, ev.newFrames),
			"D12 Chat tool-arg coalescing must preserve canonical JSON arguments on %s", ev.scenario.name)
	case protocol.ProtocolOpenAIResponses:
		require.Equal(t,
			extractCanonicalResponsesStreamToolArgs(t, ev.legFrames),
			extractCanonicalResponsesStreamToolArgs(t, ev.newFrames),
			"D12 Responses tool-arg buffering must preserve canonical JSON arguments on %s", ev.scenario.name)
	case protocol.ProtocolAnthropicMessages:
		require.Equal(t,
			extractCanonicalMessagesStreamToolArgs(t, ev.legFrames),
			extractCanonicalMessagesStreamToolArgs(t, ev.newFrames),
			"D12 Messages tool-arg streaming must preserve canonical JSON arguments on %s", ev.scenario.name)
	}
}

// hasD3 reports whether p activates any D3 stream-flag alignment rule.
func (p qoderFlagPlan) hasD3() bool {
	return p.d3CompatMisflagged ||
		p.d3MissingRespLifecycle ||
		p.d3FinishReasonMismatch ||
		p.d3ChatUsageBeforeFinish ||
		p.d3EmptyToolArgsDelta
}

// hasD12 reports whether p activates any D12 stream-flag alignment rule.
func (p qoderFlagPlan) hasD12() bool {
	return p.d12PlainSignatureDelta ||
		p.d12EmptyTextBlockOmitted ||
		p.d12MessagesEmptyInputDelta ||
		p.d12ChatReasoningPreserved ||
		p.d12ChatEmptyToolPlaceholder ||
		p.d12ToolArgsBuffered ||
		p.d12RestoredCustomTool ||
		p.d12RestoredSearchTool
}

// buildQoderStreamFlagPlan inspects ev to determine which localized D3 and D12
// frame alignment rules apply on a normal stream. Unnecessary rules remain false
// so applyQoderStreamFlagPlan never mutates frames outside active causes.
func buildQoderStreamFlagPlan(ev qoderStreamEval) qoderFlagPlan {
	var p qoderFlagPlan
	clientProto := ev.spec.route.Client

	if len(findQoderClientFrameFlagMismatches(clientProto, ev.legFrames)) > 0 {
		p.d3CompatMisflagged = true
	}
	switch clientProto {
	case protocol.ProtocolOpenAIResponses:
		p.d3MissingRespLifecycle = true
		if ev.scenario.name == "max_tokens" {
			p.d3FinishReasonMismatch = true
		}
		if ev.scenario.name == "tool_args_empty" || ev.scenario.name == "tools_namespace" {
			p.d3EmptyToolArgsDelta = true
		}
		switch ev.scenario.reqVariant {
		case "custom":
			p.d12RestoredCustomTool = true
		case "search":
			p.d12RestoredSearchTool = true
		default:
			if ev.scenario.hasTools {
				p.d12ToolArgsBuffered = true
			}
		}

	case protocol.ProtocolAnthropicMessages:
		if qoderResponseHasPlainCarrier(ev.newFrames, ev.newBufJSON) {
			p.d12PlainSignatureDelta = true
		}
		if ev.scenario.name == "empty_response" {
			p.d12EmptyTextBlockOmitted = true
		}
		if ev.scenario.name == "tool_args_empty" {
			p.d12MessagesEmptyInputDelta = true
		}

	case protocol.ProtocolOpenAIChatCompletions:
		p.d3ChatUsageBeforeFinish = true
		if ev.scenario.name == "tool_args_empty" {
			p.d3EmptyToolArgsDelta = true
		}
		if qoderResponseHasReasoning(ev.newResp) {
			p.d12ChatReasoningPreserved = true
		}
		if hasClassifiedFrameKind(clientProto, ev.legFrames, "chat_tool_empty_delta") {
			p.d12ChatEmptyToolPlaceholder = true
		}
		if ev.scenario.hasTools {
			p.d12ToolArgsBuffered = true
		}
	}
	return p
}

// hasClassifiedFrameKind reports whether frames contains any frame classified as wantKind.
func hasClassifiedFrameKind(clientProto protocol.ProtocolID, frames []sse.Frame, wantKind string) bool {
	for _, f := range frames {
		kind, _, _, _ := classifyQoderClientFrame(clientProto, f)
		if kind == wantKind {
			return true
		}
	}
	return false
}

// applyQoderStreamFlagPlan projects frames into qoderFlagToken items while
// applying only the localized D3 and D12 frame normalizations enabled in plan.
// Shared preamble frames such as chat_role_only and shared tool added/done frames
// remain intact so 1-to-1 (Semantic, Terminal) assertions cover every shared frame.
func applyQoderStreamFlagPlan(
	clientProto protocol.ProtocolID,
	frames []sse.Frame,
	plan qoderFlagPlan,
	isLegacy bool,
) ([]qoderFlagToken, qoderFlagPlanHits) {
	var out []qoderFlagToken
	var hits qoderFlagPlanHits

	for _, f := range frames {
		kind, wantSem, wantTerm, _ := classifyQoderClientFrame(clientProto, f)
		sem, term := f.Semantic, f.Terminal

		if isLegacy && plan.d3CompatMisflagged && (sem != wantSem || term != wantTerm) {
			sem, term = wantSem, wantTerm
			hits.d3++
		}

		// D12: Legacy WriteQoderOpenAIStreamResponse emitted an empty function:{} tool_calls placeholder frame on tool_use_delta("{}").
		if isLegacy && plan.d12ChatEmptyToolPlaceholder && kind == "chat_tool_empty_delta" {
			hits.d12++
			continue
		}

		// D3: Legacy WriteQoderResponsesStreamResponse omitted response.in_progress and response.content_part.{added,done}.
		if !isLegacy && plan.d3MissingRespLifecycle &&
			(kind == "response.in_progress" || kind == "response.content_part.added" || kind == "response.content_part.done") {
			hits.d3++
			continue
		}

		// D3: Legacy WriteQoderResponsesStreamResponse emitted response.completed instead of response.incomplete.
		if plan.d3FinishReasonMismatch && (kind == "response.completed" || kind == "response.incomplete") {
			if isLegacy && kind == "response.completed" {
				hits.d3++
			}
			kind = "response.terminal"
		}

		// D3: Legacy Chat and Responses writers omitted "{}" delta on empty/zero-arg tool calls.
		if !isLegacy && plan.d3EmptyToolArgsDelta && (kind == "chat_tool_args_delta" || kind == "resp_tool_args_delta") {
			hits.d3++
			continue
		}

		// D12: Messages standard input_json_delta("{}") on parameterless tool_use.
		if !isLegacy && plan.d12MessagesEmptyInputDelta && kind == "content_block_delta:input_json_delta" {
			hits.d12++
			continue
		}

		// D12: Messages trc1:plain signature_delta frame.
		if !isLegacy && plan.d12PlainSignatureDelta && kind == "content_block_delta:signature_delta" {
			hits.d12++
			continue
		}

		// D12: Legacy WriteQoderAnthropicStreamResponse emitted empty text("") block on empty_response.
		if isLegacy && plan.d12EmptyTextBlockOmitted &&
			(kind == "content_block_start:text_empty" || kind == "content_block_stop") {
			hits.d12++
			continue
		}

		// D12: Chat reasoning_content deltas preserved by convert.
		if !isLegacy && plan.d12ChatReasoningPreserved && kind == "chat_reasoning_delta" {
			hits.d12++
			continue
		}

		// D12: Responses restored custom_tool_call keeps all 4 lifecycle frames aligned 1-to-1 by normalizing item/delta labels.
		if plan.d12RestoredCustomTool {
			switch kind {
			case "resp_tool_added:function_call", "resp_tool_added:custom_tool_call":
				if !isLegacy {
					hits.d12++
				}
				kind = "resp_tool_added"
			case "resp_tool_args_delta", "resp_tool_custom_delta":
				if !isLegacy {
					hits.d12++
				}
				kind = "resp_tool_delta"
			}
		}

		// D12: Responses restored tool_search_call keeps added and done aligned 1-to-1 while excising legacy's stringified args_delta and args_done.
		if plan.d12RestoredSearchTool {
			if isLegacy && (kind == "resp_tool_args_delta" || kind == "resp_tool_args_done") {
				hits.d12++
				continue
			}
			if kind == "resp_tool_added:function_call" || kind == "resp_tool_added:tool_search_call" {
				if !isLegacy {
					hits.d12++
				}
				kind = "resp_tool_added"
			}
		}

		tok := qoderFlagToken{kind: kind, semantic: sem, terminal: term}

		// D12: Coalesce adjacent Chat or Responses tool argument deltas emitted from buffered Qoder slots.
		if plan.d12ToolArgsBuffered {
			if kind == "chat_tool_args_delta" && len(out) > 0 &&
				(out[len(out)-1].kind == "chat_tool_start" || out[len(out)-1].kind == "chat_tool_args_delta") {
				hits.d12++
				continue
			}
			if kind == "resp_tool_args_delta" && len(out) > 0 && out[len(out)-1].kind == "resp_tool_args_delta" {
				hits.d12++
				continue
			}
		}

		out = append(out, tok)
	}

	if isLegacy && plan.d12ToolArgsBuffered && clientProto == protocol.ProtocolOpenAIResponses {
		reordered, changed := normalizeInterleavedResponsesToolTokens(out)
		if changed {
			out = reordered
			hits.d12++
		}
	}

	// D3: Legacy WriteQoderOpenAIStreamResponse emitted chat_usage BEFORE chat_finish;
	// swap that localized adjacent pair on legacy so shared frame positions align 1-to-1.
	if isLegacy && plan.d3ChatUsageBeforeFinish {
		for i := 0; i+1 < len(out); i++ {
			if out[i].kind == "chat_usage" && out[i+1].kind == "chat_finish" {
				out[i], out[i+1] = out[i+1], out[i]
				hits.d3++
				break
			}
		}
	}

	return out, hits
}

// normalizeInterleavedResponsesToolTokens regroups contiguous interleaved legacy
// Responses function_call frames into sequential [added, delta?, args_done, done]
// blocks matching ir.Sequencer's non-interleaved tool emission. Frame counts and
// per-frame (Semantic, Terminal) flags remain untouched; non-interleaved slices
// return (tokens, false).
func normalizeInterleavedResponsesToolTokens(tokens []qoderFlagToken) ([]qoderFlagToken, bool) {
	firstTool := -1
	lastTool := -1
	for i, tok := range tokens {
		if strings.HasPrefix(tok.kind, "resp_tool_") {
			if firstTool < 0 {
				firstTool = i
			}
			lastTool = i
		}
	}
	if firstTool < 0 || lastTool <= firstTool {
		return tokens, false
	}
	for i := firstTool; i <= lastTool; i++ {
		if !strings.HasPrefix(tokens[i].kind, "resp_tool_") {
			return tokens, false
		}
	}

	var addedAndDeltas [][]qoderFlagToken
	var argsDones []qoderFlagToken
	var itemDones []qoderFlagToken
	for _, tok := range tokens[firstTool : lastTool+1] {
		switch tok.kind {
		case "resp_tool_added:function_call":
			addedAndDeltas = append(addedAndDeltas, []qoderFlagToken{tok})
		case "resp_tool_args_delta":
			if len(addedAndDeltas) > 0 {
				last := len(addedAndDeltas) - 1
				if len(addedAndDeltas[last]) == 1 {
					addedAndDeltas[last] = append(addedAndDeltas[last], tok)
				}
			}
		case "resp_tool_args_done":
			argsDones = append(argsDones, tok)
		case "resp_tool_done":
			itemDones = append(itemDones, tok)
		}
	}
	if len(addedAndDeltas) <= 1 || len(argsDones) != len(addedAndDeltas) || len(itemDones) != len(addedAndDeltas) {
		return tokens, false
	}

	var rebuilt []qoderFlagToken
	rebuilt = append(rebuilt, tokens[:firstTool]...)
	for i := range addedAndDeltas {
		rebuilt = append(rebuilt, addedAndDeltas[i]...)
		rebuilt = append(rebuilt, argsDones[i], itemDones[i])
	}
	rebuilt = append(rebuilt, tokens[lastTool+1:]...)
	if slices.Equal(tokens, rebuilt) {
		return tokens, false
	}
	return rebuilt, true
}

// projectQoderFlagTokens maps each frame in frames onto its (kind, Semantic, Terminal) tuple.
func projectQoderFlagTokens(clientProto protocol.ProtocolID, frames []sse.Frame) []qoderFlagToken {
	out := make([]qoderFlagToken, 0, len(frames))
	for _, f := range frames {
		kind, _, _, _ := classifyQoderClientFrame(clientProto, f)
		out = append(out, qoderFlagToken{
			kind:     kind,
			semantic: f.Semantic,
			terminal: f.Terminal,
		})
	}
	return out
}

// findQoderClientFrameFlagMismatches checks every frame in frames against
// clientProto's independent wire (Semantic, Terminal) specification. Any invalid
// frame or mismatched (Semantic, Terminal) pair returns a formatted description.
func findQoderClientFrameFlagMismatches(clientProto protocol.ProtocolID, frames []sse.Frame) []string {
	var mismatches []string
	seenRespItem := make(map[string]bool)
	for i, f := range frames {
		kind, wantSem, wantTerm, valid := classifyQoderClientFrame(clientProto, f)
		if !valid {
			mismatches = append(mismatches, fmt.Sprintf("frame[%d](%s): invalid wire frame", i, kind))
			continue
		}
		if clientProto == protocol.ProtocolOpenAIResponses && kind == "resp_tool_done" {
			itemID := extractResponsesFrameItemID(f.Data)
			if itemID != "" && !seenRespItem[itemID] {
				wantSem = true
				seenRespItem[itemID] = true
			}
		} else if clientProto == protocol.ProtocolOpenAIResponses && wantSem {
			if id := extractResponsesFrameItemID(f.Data); id != "" {
				seenRespItem[id] = true
			}
		}
		if f.Semantic != wantSem || f.Terminal != wantTerm {
			mismatches = append(mismatches, fmt.Sprintf("frame[%d](%s): got (%v,%v), want (%v,%v)",
				i, kind, f.Semantic, f.Terminal, wantSem, wantTerm))
		}
	}
	return mismatches
}

// classifyQoderClientFrame parses one client SSE frame for clientProto and
// returns its logical kind label alongside expected (Semantic, Terminal, valid)
// flags. Empty Chat tool_calls placeholders without a function name or arguments
// return "chat_tool_empty_delta" so role-only preambles stay distinguishable.
func classifyQoderClientFrame(clientProto protocol.ProtocolID, f sse.Frame) (string, bool, bool, bool) {
	trimmed := bytes.TrimSpace(f.Data)
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		var m map[string]any
		if jsonv2.Unmarshal(trimmed, &m, jsontext.AllowInvalidUTF8(true)) != nil {
			return "invalid", false, false, false
		}
		evType := f.Event
		if evType == "" {
			evType, _ = m["type"].(string)
		}
		switch evType {
		case "message_start", "message_delta", "ping":
			return evType, false, false, true
		case "message_stop", "error":
			return evType, false, true, true
		case "content_block_stop":
			return evType, false, false, true
		case "content_block_start":
			cb, _ := m["content_block"].(map[string]any)
			cbType, _ := cb["type"].(string)
			switch cbType {
			case "tool_use", "server_tool_use", "redacted_thinking":
				return "content_block_start:" + cbType, true, false, true
			case "text":
				txt, _ := cb["text"].(string)
				if txt != "" {
					return "content_block_start:text", true, false, true
				}
				return "content_block_start:text_empty", false, false, true
			default:
				return "content_block_start:" + cbType, false, false, true
			}
		case "content_block_delta":
			d, _ := m["delta"].(map[string]any)
			dType, _ := d["type"].(string)
			switch dType {
			case "text_delta":
				txt, _ := d["text"].(string)
				return "content_block_delta:text_delta", txt != "", false, true
			case "thinking_delta":
				th, _ := d["thinking"].(string)
				return "content_block_delta:thinking_delta", th != "", false, true
			case "input_json_delta":
				pj, _ := d["partial_json"].(string)
				return "content_block_delta:input_json_delta", pj != "", false, true
			case "signature_delta":
				sig, _ := d["signature"].(string)
				return "content_block_delta:signature_delta", sig != "", false, true
			default:
				return "content_block_delta:" + dType, false, false, true
			}
		default:
			return evType, false, false, false
		}

	case protocol.ProtocolOpenAIResponses:
		var m map[string]any
		if jsonv2.Unmarshal(trimmed, &m, jsontext.AllowInvalidUTF8(true)) != nil {
			return "invalid", false, false, false
		}
		evType, _ := m["type"].(string)
		switch evType {
		case "response.created", "response.in_progress",
			"response.content_part.added", "response.content_part.done",
			"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
			"response.output_text.done", "response.reasoning_summary_text.done":
			return evType, false, false, true
		case "response.completed", "response.incomplete", "response.failed", "error":
			return evType, false, true, true
		case "response.output_text.delta", "response.reasoning_summary_text.delta", "response.refusal.delta":
			delta, _ := m["delta"].(string)
			return evType, delta != "", false, true
		case "response.function_call_arguments.delta":
			delta, _ := m["delta"].(string)
			return "resp_tool_args_delta", delta != "", false, true
		case "response.custom_tool_call_input.delta":
			delta, _ := m["delta"].(string)
			return "resp_tool_custom_delta", delta != "", false, true
		case "response.function_call_arguments.done", "response.custom_tool_call_input.done":
			return "resp_tool_args_done", false, false, true
		case "response.output_item.added":
			item, _ := m["item"].(map[string]any)
			iType, _ := item["type"].(string)
			switch iType {
			case "function_call":
				return "resp_tool_added:function_call", true, false, true
			case "custom_tool_call":
				return "resp_tool_added:custom_tool_call", true, false, true
			case "tool_search_call":
				return "resp_tool_added:tool_search_call", true, false, true
			case "reasoning":
				enc, _ := item["encrypted_content"].(string)
				return "response.output_item.added:reasoning", enc != "", false, true
			default:
				return "response.output_item.added:" + iType, false, false, true
			}
		case "response.output_item.done":
			item, _ := m["item"].(map[string]any)
			iType, _ := item["type"].(string)
			if iType == "function_call" || iType == "custom_tool_call" || iType == "tool_search_call" {
				return "resp_tool_done", false, false, true
			}
			return "response.output_item.done:" + iType, false, false, true
		default:
			return evType, false, false, false
		}

	case protocol.ProtocolOpenAIChatCompletions:
		if bytes.Equal(trimmed, []byte("[DONE]")) {
			return "[DONE]", false, true, true
		}
		var m map[string]any
		if jsonv2.Unmarshal(trimmed, &m, jsontext.AllowInvalidUTF8(true)) != nil {
			return "invalid", false, false, false
		}
		if errVal, hasErr := m["error"]; hasErr && errVal != nil {
			return "error", false, true, true
		}
		choices, _ := m["choices"].([]any)
		if len(choices) == 0 {
			if m["usage"] != nil {
				return "chat_usage", false, false, true
			}
			return "chat_empty", false, false, true
		}
		c0, _ := choices[0].(map[string]any)
		delta, _ := c0["delta"].(map[string]any)
		if txt, _ := delta["content"].(string); txt != "" {
			return "chat_text_delta", true, false, true
		}
		if rc, _ := delta["reasoning_content"].(string); rc != "" {
			return "chat_reasoning_delta", true, false, true
		}
		if tcs, _ := delta["tool_calls"].([]any); len(tcs) > 0 {
			tc0, _ := tcs[0].(map[string]any)
			fn, _ := tc0["function"].(map[string]any)
			name, _ := fn["name"].(string)
			args, _ := fn["arguments"].(string)
			if name != "" {
				return "chat_tool_start", true, false, true
			}
			if args != "" {
				return "chat_tool_args_delta", true, false, true
			}
			return "chat_tool_empty_delta", false, false, true
		}
		if fr, _ := c0["finish_reason"].(string); fr != "" {
			return "chat_finish", false, false, true
		}
		return "chat_role_only", false, false, true
	}
	return "unknown", false, false, false
}

// extractResponsesFrameItemID extracts the top-level item_id string or nested
// item.id string from a Responses SSE JSON payload. Malformed JSON payloads or
// events without an item identifier return an empty string.
func extractResponsesFrameItemID(raw []byte) string {
	var m map[string]any
	// Non-object SSE sentinels or malformed frames carry no item_id, so return an
	// empty string without failing frame-level flag classification.
	if jsonv2.Unmarshal(raw, &m, jsontext.AllowInvalidUTF8(true)) != nil {
		return ""
	}
	if id, _ := m["item_id"].(string); id != "" {
		return id
	}
	if item, _ := m["item"].(map[string]any); item != nil {
		id, _ := item["id"].(string)
		return id
	}
	return ""
}

// extractCanonicalChatStreamToolArgs concatenates streamed Chat
// tool_calls[].function.arguments per index and canonicalizes each JSON payload.
// Blank concatenated argument strings normalize to "{}" before JSON parsing so
// empty-argument tool calls compare against canonical empty objects.
func extractCanonicalChatStreamToolArgs(t *testing.T, frames []sse.Frame) []string {
	t.Helper()
	comp := extractLegacyStreamComparable(t, protocol.ProtocolOpenAIChatCompletions, frames)
	out := make([]string, 0, len(comp.toolCalls))
	for _, tc := range comp.toolCalls {
		out = append(out, tc.CanonicalArgs)
	}
	return out
}

// extractCanonicalResponsesStreamToolArgs extracts per-item concatenated
// Responses function_call arguments in output_item order, falling back to
// output_item.done arguments when no delta frame arrived. Blank argument strings
// normalize to "{}" before deterministic compact JSON serialization.
func extractCanonicalResponsesStreamToolArgs(t *testing.T, frames []sse.Frame) []string {
	t.Helper()
	comp := extractLegacyStreamComparable(t, protocol.ProtocolOpenAIResponses, frames)
	out := make([]string, 0, len(comp.toolCalls))
	for _, tc := range comp.toolCalls {
		out = append(out, tc.CanonicalArgs)
	}
	return out
}

// extractCanonicalMessagesStreamToolArgs extracts per-block concatenated
// Anthropic Messages input_json_delta payloads, falling back to initial
// content_block_start input objects when no delta frame arrived. Every extracted
// argument payload is returned as deterministic compact JSON.
func extractCanonicalMessagesStreamToolArgs(t *testing.T, frames []sse.Frame) []string {
	t.Helper()
	comp := extractLegacyStreamComparable(t, protocol.ProtocolAnthropicMessages, frames)
	out := make([]string, 0, len(comp.toolCalls))
	for _, tc := range comp.toolCalls {
		out = append(out, tc.CanonicalArgs)
	}
	return out
}

// qoderHasWireErrorFrame reports whether frames contains a protocol-specific error event.
func qoderHasWireErrorFrame(clientProto protocol.ProtocolID, frames []sse.Frame) bool {
	for _, f := range frames {
		kind, _, _, _ := classifyQoderClientFrame(clientProto, f)
		switch clientProto {
		case protocol.ProtocolAnthropicMessages:
			if kind == "error" {
				return true
			}
		case protocol.ProtocolOpenAIResponses:
			if kind == "response.failed" || kind == "error" {
				return true
			}
		case protocol.ProtocolOpenAIChatCompletions:
			if kind == "error" {
				return true
			}
		}
	}
	return false
}

// qoderResponseHasPlainCarrier reports whether client SSE frames or buffered JSON
// contain a sealed trc1:plain continuity envelope.
func qoderResponseHasPlainCarrier(frames []sse.Frame, bufJSON []byte) bool {
	return strings.Contains(string(formatQoderSSEFrames(frames)), `"trc1:plain:`) ||
		strings.Contains(string(bufJSON), `"trc1:plain:`)
}

// qoderResponseHasReasoning reports whether resp contains at least one
// PartReasoning block with non-empty text segments. Nil response pointers
// return false without panicking.
func qoderResponseHasReasoning(resp *ir.Response) bool {
	if resp == nil {
		return false
	}
	for _, p := range resp.Parts {
		if p.Kind == ir.PartReasoning && p.Reasoning != nil && len(p.Reasoning.Segments) > 0 {
			return true
		}
	}
	return false
}

// formatQoderSSEFrames serializes frames into raw wire SSE bytes via sse.Append.
func formatQoderSSEFrames(frames []sse.Frame) []byte {
	var out []byte
	for _, f := range frames {
		out = sse.Append(out, f)
	}
	return out
}

// qoderSpecCitationForClient returns the official API specification URL backing
// D3 entries for clientProto. Unrecognized protocol IDs fall back to the OpenAI
// Chat Completions specification URL.
func qoderSpecCitationForClient(clientProto protocol.ProtocolID) string {
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		return qoderRefAnthropicSpec
	case protocol.ProtocolOpenAIResponses:
		return qoderRefOpenAIResponsesSpec
	default:
		return qoderRefOpenAIChatSpec
	}
}

// diffStage6QoderToolNames compares declared outbound tool names, historical call
// names, section 3.11 naming invariants, and unconditional round-trip client tool
// restorations across all three Qoder routes. It writes the deterministic report
// to testdata/golden/stage6_tool_names.json and records D2 or D8 ledger entries.
func diffStage6QoderToolNames(t *testing.T, acc *qoderLedgerAccumulator) {
	t.Helper()

	// toolCase pairs a Qoder route specification with one tool-bearing request fixture.
	type toolCase struct {
		spec    qoderDiffRouteSpec // evaluated Qoder client-to-upstream route
		fixture string             // relative wire or synthetic fixture path
		body    []byte             // raw client request JSON payload
	}
	var cases []toolCase

	for _, spec := range stage6QoderDiffRoutes {
		wireReqs, err := testkit.WireFixtures(spec.route.Client, testkit.FixtureRequest)
		require.NoError(t, err)
		for _, fix := range wireReqs {
			if strings.HasPrefix(fix.Scenario, "tool") || fix.Scenario == "reasoning_tool_replay" {
				if fix.Scenario == "tools_hosted_search" || fix.Scenario == "tool_result_image" {
					continue
				}
				cases = append(cases, toolCase{spec: spec, fixture: fix.Path, body: fix.Data})
			}
		}
	}

	cases = append(cases,
		toolCase{
			spec:    stage6QoderDiffRoutes[1],
			fixture: "synthetic/qoder/responses_custom_punctuation_and_disappeared_ns.json",
			body: []byte(`{
				"model":"gpt-5",
				"tools":[
					{"type":"custom","name":"code.exec","description":"Run snippet"},
					{"type":"namespace","name":"enterprise_observability_telemetry_connector","tools":[
						{"type":"function","name":"query_distributed_trace_spans_by_service","parameters":{"type":"object","properties":{}}}
					]}
				],
				"input":[
					{"type":"message","role":"user","content":"Check repo."},
					{"id":"fc_old","type":"function_call","call_id":"call_old_ns","namespace":"retired_ns","name":"inspect","arguments":"{}"},
					{"type":"function_call_output","call_id":"call_old_ns","output":"ok"},
					{"id":"ctc_1","type":"custom_tool_call","call_id":"call_exec_1","name":"code.exec","input":"pwd"},
					{"type":"custom_tool_call_output","call_id":"call_exec_1","output":"/repo"}
				]
			}`),
		},
		toolCase{
			spec:    stage6QoderDiffRoutes[0],
			fixture: "synthetic/qoder/messages_overlong_tool_identifier.json",
			body: []byte(`{
				"model":"claude-sonnet-4-5",
				"max_tokens":256,
				"tools":[{
					"name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2",
					"description":"Overlong 71-byte Messages tool",
					"input_schema":{"type":"object","properties":{"service":{"type":"string"}}}
				}],
				"messages":[
					{"role":"user","content":"Run diagnostic."},
					{"role":"assistant","content":[{"type":"tool_use","id":"toolu_ov_1","name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2","input":{"service":"checkout"}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ov_1","content":"p99=14ms"}]}
				]
			}`),
		},
	)

	var reportCases []qoderToolNameCaseEntry
	for _, tc := range cases {
		entry, diffs, category := evalOneQoderToolNameCase(t, tc.spec, tc.fixture, tc.body)
		reportCases = append(reportCases, entry)
		if len(diffs) > 0 {
			var parts []string
			for _, d := range diffs {
				parts = append(parts, fmt.Sprintf("%s[%s]: %q -> %q", d.Surface, d.Slot, d.LegacyName, d.NewName))
			}
			summary := fmt.Sprintf("Lowers and sanitizes client tools into <=64-byte Qoder identifiers while restoring identical client tool identities (%s).", strings.Join(parts, "; "))
			if category == testkit.DiffD2 {
				summary = fmt.Sprintf("Lowers Responses client tools dropped by legacy ParseQoderResponsesPayload into executable Qoder functions while restoring identical client tool identities (%s).", strings.Join(parts, "; "))
			}
			acc.add(testkit.DiffLedgerEntry{
				Scope:     stage6QoderLedgerScope,
				Category:  category,
				Route:     tc.spec.slug,
				Client:    tc.spec.route.Client,
				Upstream:  protocol.ProtocolQoderChat,
				Direction: testkit.DiffDirToolNames,
				Fixture:   tc.fixture,
				Summary:   summary,
			})
		}
	}

	slices.SortFunc(reportCases, func(a, b qoderToolNameCaseEntry) int {
		if c := strings.Compare(a.Route, b.Route); c != 0 {
			return c
		}
		return strings.Compare(a.Fixture, b.Fixture)
	})
	diffCount := 0
	for _, c := range reportCases {
		if len(c.NameDiffs) > 0 {
			diffCount++
		}
	}
	testkit.GoldenJSON(t, stage6ToolNameGolden, qoderToolNameDiffReport{
		Scope:         stage6QoderLedgerScope,
		TotalCases:    len(reportCases),
		DiffCaseCount: diffCount,
		Cases:         reportCases,
	})
}

// evalOneQoderToolNameCase evaluates declared tools, historical tool calls,
// section 3.11 naming invariants, and unconditional streaming plus buffered
// client tool restoration on a single (route, fixture) pair. Cases where a
// non-empty legacy tool/call name changed or a client custom name required
// character sanitization classify as D8, while client tools omitted by legacy classify as D2.
func evalOneQoderToolNameCase(
	t *testing.T,
	spec qoderDiffRouteSpec,
	fixture string,
	body []byte,
) (qoderToolNameCaseEntry, []qoderToolNameDiffItem, testkit.DiffCategory) {
	t.Helper()

	legReq, legErr := parseLegacyQoderRequest(spec.route.Client, body, nil)
	if legErr != nil {
		// Legacy ParseQoderResponsesPayload fails on object-valued tool_search_call arguments;
		// treat legacy declared tools and history calls as empty so lowered tools are reported.
		legReq = QoderPayloadRequest{}
	}

	var newMapper QoderToolNameMapper
	ex1, err := convert.NewExchange(body, convert.Options{
		Route:       spec.route,
		ClientModel: spec.clientModel,
		Runtime:     newDeterministicQoderExchangeRuntime(fixedQoderDiffResponseID),
		MapUpstreamToolName: func(name string) string {
			if newMapper == nil {
				return name
			}
			return newMapper(name)
		},
	})
	require.NoError(t, err)
	up1, err := ex1.UpstreamRequest()
	require.NoError(t, err)

	ex2, err := convert.NewExchange(body, convert.Options{
		Route:       spec.route,
		ClientModel: spec.clientModel,
		Runtime:     newDeterministicQoderExchangeRuntime(fixedQoderDiffResponseID),
		MapUpstreamToolName: func(name string) string {
			if newMapper == nil {
				return name
			}
			return newMapper(name)
		},
	})
	require.NoError(t, err)
	up2, err := ex2.UpstreamRequest()
	require.NoError(t, err)
	require.True(t, bytes.Equal(up1, up2), "section 3.11 determinism violated on %s (%s)", fixture, spec.slug)

	protoReq, err := protocolqoder.DecodePayload(up1)
	require.NoError(t, err)
	newReq, err := PayloadRequestFromIR(protoReq)
	require.NoError(t, err)
	newReq, err = newReq.withEffectiveControls()
	require.NoError(t, err)
	newMapper = QoderDeclaredToolNameMapper(newReq.Tools)

	legTools := extractQoderDeclaredToolNames(legReq.Tools)
	newTools := extractQoderDeclaredToolNames(newReq.Tools)
	legCalls := extractQoderHistoryCalls(legReq.Messages)
	newCalls := extractQoderHistoryCalls(newReq.Messages)

	seen := make(map[string]bool, len(newTools))
	for _, name := range newTools {
		require.LessOrEqual(t, len(name), 64, "declared Qoder tool %q exceeds 64 bytes on %s", name, fixture)
		require.True(t, isQoderToolIdentifier(name), "invalid Qoder tool identifier %q on %s", name, fixture)
		require.False(t, seen[name], "duplicate Qoder tool identifier %q on %s", name, fixture)
		seen[name] = true
	}
	for _, c := range newCalls {
		require.LessOrEqual(t, len(c.Name), 64, "historical Qoder call %q exceeds 64 bytes on %s", c.Name, fixture)
		require.True(t, isQoderToolIdentifier(c.Name), "invalid historical Qoder call identifier %q on %s", c.Name, fixture)
	}

	restored, sameAsClient := verifyQoderClientToolRestorations(t, spec, body, ex1, ex2, legReq.Tools, newTools)
	require.True(t, sameAsClient, "D8 client tool restoration failed on %s (%s)", fixture, spec.slug)

	var diffs []qoderToolNameDiffItem
	maxTools := max(len(legTools), len(newTools))
	for i := range maxTools {
		var lt, nt string
		if i < len(legTools) {
			lt = legTools[i]
		}
		if i < len(newTools) {
			nt = newTools[i]
		}
		if lt != nt {
			diffs = append(diffs, qoderToolNameDiffItem{
				Surface:    "declared_tool",
				Slot:       fmt.Sprintf("%d", i),
				LegacyName: lt,
				NewName:    nt,
			})
		}
	}
	maxCalls := max(len(legCalls), len(newCalls))
	for i := range maxCalls {
		var lc, nc qoderToolCallRecord
		if i < len(legCalls) {
			lc = legCalls[i]
		}
		if i < len(newCalls) {
			nc = newCalls[i]
		}
		if lc.Name != nc.Name {
			slot := nc.CallID
			if slot == "" {
				slot = fmt.Sprintf("%d", i)
			}
			diffs = append(diffs, qoderToolNameDiffItem{
				Surface:    "history_call",
				Slot:       slot,
				LegacyName: lc.Name,
				NewName:    nc.Name,
			})
		}
	}

	category := testkit.DiffD2
	for _, d := range diffs {
		if d.LegacyName != "" && d.NewName != "" && d.LegacyName != d.NewName {
			category = testkit.DiffD8
			break
		}
	}
	if tm := ex1.ToolMap(); tm != nil && len(tm.CustomNames) > 0 {
		category = testkit.DiffD8
	}

	return qoderToolNameCaseEntry{
		Route:           spec.slug,
		Fixture:         fixture,
		LegacyTools:     legTools,
		NewTools:        newTools,
		LegacyCalls:     legCalls,
		NewCalls:        newCalls,
		RestoredTools:   restored,
		NameDiffs:       diffs,
		ClientNamesSame: sameAsClient,
	}, diffs, category
}

// verifyQoderClientToolRestorations simulates an upstream Qoder stream invoking
// every declared tool (using uppercase aliases to exercise QoderDeclaredToolNameMapper)
// through both ReadConvertedStreaming and ReadConvertedBuffered. Every restored
// call is asserted unconditionally against the original client tool identities
// decoded from body without skipping lowered or unequal-length tool slices.
func verifyQoderClientToolRestorations(
	t *testing.T,
	spec qoderDiffRouteSpec,
	body []byte,
	exStream, exBuf *convert.Exchange,
	legRawTools []any,
	newTools []string,
) ([]qoderRestoredToolRecord, bool) {
	t.Helper()
	expectedClientTools := expectedClientToolIdentitiesFromRequest(t, spec.route.Client, body)
	require.Len(t, newTools, len(expectedClientTools),
		"outbound Qoder tool count must match callable client tools")
	if len(newTools) == 0 {
		return nil, true
	}

	var deltaCalls []string
	for i, name := range newTools {
		alias := strings.ToUpper(name)
		arg := `{}`
		if tm := exStream.ToolMap(); tm != nil {
			if tm.CustomTools[name] {
				arg = `{"input":"sample"}`
			} else if tm.ToolSearch && name == "tool_search" {
				arg = `{"query":"q"}`
			}
		}
		deltaCalls = append(deltaCalls, fmt.Sprintf(`{"index":%d,"id":"call_rt_%d","type":"function","function":{"name":%q,"arguments":%q}}`, i, i, alias, arg))
	}
	inner := fmt.Sprintf(`{"choices":[{"delta":{"role":"assistant","tool_calls":[%s]}},{"delta":{},"finish_reason":"tool_calls"}]}`, strings.Join(deltaCalls, ","))
	rawSSE := fmt.Appendf(nil, "data: {\"body\":%q}\n\ndata: {\"body\":\"[DONE]\"}\n\n", inner)

	streamSink := &qoderRecordingSink{}
	outCtx := upstream.NewDeferredOutputContext(&executionOutput{sink: streamSink, skipCompatMeaning: true})
	_, err := ReadConvertedStreaming(context.Background(), outCtx, &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(rawSSE)),
	}, ConvertedResponseOptions{Exchange: exStream, RequestID: fixedQoderDiffResponseID})
	require.NoError(t, err)
	streamResp := decodeClientStreamFrames(t, spec.route.Client, streamSink.frames)

	bufSink := &qoderRecordingSink{}
	_, err = ReadConvertedBuffered(context.Background(), bufSink, &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(rawSSE)),
	}, ConvertedResponseOptions{Exchange: exBuf, RequestID: fixedQoderDiffResponseID})
	require.NoError(t, err)
	bufResp, err := convert.DecodeResponse(spec.route.Client, bufSink.body.Bytes())
	require.NoError(t, err)

	var streamCalls, bufCalls []ir.ToolRef
	for _, p := range streamResp.Parts {
		if p.Kind == ir.PartToolCall && p.Call != nil {
			streamCalls = append(streamCalls, p.Call.Tool)
		}
	}
	for _, p := range bufResp.Parts {
		if p.Kind == ir.PartToolCall && p.Call != nil {
			bufCalls = append(bufCalls, p.Call.Tool)
		}
	}
	require.Len(t, streamCalls, len(expectedClientTools))
	require.Equal(t, streamCalls, bufCalls, "streaming and buffered restored client tool identities must match")

	legMapper := QoderDeclaredToolNameMapper(legRawTools)
	legNames := extractQoderDeclaredToolNames(legRawTools)

	records := make([]qoderRestoredToolRecord, 0, len(newTools))
	allMatch := true
	for i, lowered := range newTools {
		got := streamCalls[i]
		want := expectedClientTools[i]
		if got != want {
			allMatch = false
		}
		require.Equal(t, want, got, "restored client tool[%d] must match original client tool identity", i)

		if len(legNames) == len(newTools) && want.Kind == ir.ToolFunction && want.Namespace == "" && len(legNames[i]) <= 64 {
			wantLeg := legNames[i]
			if legMapper != nil {
				wantLeg = legMapper(strings.ToUpper(legNames[i]))
			}
			if got.Name != wantLeg {
				allMatch = false
			}
		}

		records = append(records, qoderRestoredToolRecord{
			UpstreamAlias: strings.ToUpper(lowered),
			LoweredName:   lowered,
			ClientKind:    got.Kind,
			Namespace:     got.Namespace,
			ClientName:    got.Name,
		})
	}
	return records, allMatch
}

// expectedClientToolIdentitiesFromRequest decodes body under clientProto and
// returns the ordered slice of callable client ir.ToolRef values (including
// tools promoted from Responses tool_search_output items). Hosted server-side
// tools are skipped because Qoder never executes hosted server tools.
func expectedClientToolIdentitiesFromRequest(t *testing.T, clientProto protocol.ProtocolID, body []byte) []ir.ToolRef {
	t.Helper()
	req, err := convert.DecodeRequest(clientProto, body)
	require.NoError(t, err)

	var out []ir.ToolRef
	seen := make(map[ir.ToolRef]bool)
	appendTool := func(tool ir.Tool) {
		switch tool.Kind {
		case ir.ToolFunction:
			ns := tool.Namespace
			if clientProto != protocol.ProtocolOpenAIResponses || ns == "functions" {
				ns = ""
			}
			ref := ir.ToolRef{Kind: ir.ToolFunction, Namespace: ns, Name: tool.Name}
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		case ir.ToolCustom:
			ref := ir.ToolRef{Kind: ir.ToolCustom, Namespace: tool.Namespace, Name: tool.Name}
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		case ir.ToolClientSearch:
			ref := ir.ToolRef{Kind: ir.ToolClientSearch}
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}

	for _, tool := range req.Tools {
		appendTool(tool)
	}

	if clientProto == protocol.ProtocolOpenAIResponses {
		var rawDoc struct {
			Input jsontext.Value `json:"input"` // raw Responses input array or string
		}
		require.NoError(t, jsonv2.Unmarshal(body, &rawDoc, jsontext.AllowInvalidUTF8(true)))
		if len(bytes.TrimSpace(rawDoc.Input)) > 0 && bytes.TrimSpace(rawDoc.Input)[0] == '[' {
			var items []struct {
				Type  string         `json:"type"`  // input item type tag
				Tools jsontext.Value `json:"tools"` // discovered or additional tools array
			}
			require.NoError(t, jsonv2.Unmarshal(rawDoc.Input, &items, jsontext.AllowInvalidUTF8(true)))
			for _, it := range items {
				if (it.Type == "tool_search_output" || it.Type == "additional_tools") && len(bytes.TrimSpace(it.Tools)) > 0 {
					probe := fmt.Appendf(nil, `{"model":"gpt-5","tools":%s,"input":"x"}`, string(it.Tools))
					discReq, dErr := convert.DecodeRequest(protocol.ProtocolOpenAIResponses, probe)
					require.NoError(t, dErr)
					for _, dt := range discReq.Tools {
						appendTool(dt)
					}
				}
			}
		}
	}

	return out
}

// extractQoderDeclaredToolNames extracts non-empty function.name strings in
// declaration order from tools. Non-map elements or tool entries lacking a
// non-empty function name are skipped.
func extractQoderDeclaredToolNames(tools []any) []string {
	out := make([]string, 0, len(tools))
	for _, raw := range tools {
		m, _ := raw.(map[string]any)
		fn, _ := m["function"].(map[string]any)
		if name, _ := fn["name"].(string); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// extractQoderHistoryCalls extracts assistant tool_calls[].(id, function.name) pairs
// from each message's outgoing QoderPayloadMessageFromMessage wire representation.
func extractQoderHistoryCalls(msgs []QoderMessage) []qoderToolCallRecord {
	var out []qoderToolCallRecord
	for _, m := range msgs {
		if m.Role != "assistant" {
			continue
		}
		wire := QoderPayloadMessageFromMessage(m)
		for _, rawTC := range QoderAnySlice(wire["tool_calls"]) {
			tc, _ := rawTC.(map[string]any)
			id, _ := tc["id"].(string)
			fn, _ := tc["function"].(map[string]any)
			name, _ := fn["name"].(string)
			out = append(out, qoderToolCallRecord{CallID: id, Name: name})
		}
	}
	return out
}

// isQoderToolIdentifier reports whether name is a non-empty identifier containing
// only ASCII letters, digits, underscores, or hyphens.
func isQoderToolIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		ch := name[i]
		if (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z') && (ch < '0' || ch > '9') && ch != '_' && ch != '-' {
			return false
		}
	}
	return true
}
