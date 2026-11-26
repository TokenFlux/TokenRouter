package convert

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	protocolgemini "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// legacy_diff_scenario_test.go executes section 6.2.4, 6.4, 6.5, and 6.6 legacy
// differential verification across exchange.go, stream.go, buffer.go,
// registry.go, dialect.go, tools_lower.go, tools_raise.go, tools_map.go,
// tools_responses.go, carriers.go, native_replay.go, markers.go, and
// output_meaning.go against the legacy protocol/bridge conversion pipeline
// across Stage 1 text routes (stage1_text), Stage 3 Gemini routes
// (stage3_gemini), Stage 4 Antigravity routes (stage4_antigravity), and Stage 5
// same-protocol Responses client-tool adaptation (stage5_responses_tools) over
// all wire and recorded corpus fixtures.
//
// Request comparisons decode both converted upstream payloads into IR to diff
// EssenceDoc summaries alongside normalized wire JSON, stream and buffered
// comparisons diff accumulated ResponseEssence, Finish, client-visible Usage,
// and per-frame Semantic/Terminal flag sequences, billing usage comparisons
// enforce strictly zero TokenUsage divergence against legacy accumulators, and
// tool-name comparisons emit a deterministic golden report. Across Stage 1
// (stage1_text), Stage 3 (stage3_gemini), Stage 4 non-request surfaces
// (stage4_antigravity; request D14 lives in upstream/antigravity), and Stage 5
// (stage5_responses_tools; Stage 6 Qoder differential checks live in
// upstream/qoder), every observed difference must belong to categories D1
// through D13 in testkit/testdata/diff_ledger.json with verified programmatic
// acceptance conditions, zero uncategorized diffs, and zero
// pending-confirmation items.

const (
	// stage1LedgerScope, stage3LedgerScope, stage4LedgerScope, stage5LedgerScope,
	// and diffLedgerTestdataDir locate the Stage 1, Stage 3, Stage 4, and Stage 5
	// slices inside testkit/testdata/diff_ledger.json without importing filesystem path packages.
	stage1LedgerScope        = "stage1_text"                   // DiffLedger scope tag for Stage 1 text routes
	stage3LedgerScope        = "stage3_gemini"                 // DiffLedger scope tag for Stage 3 Gemini routes
	stage4LedgerScope        = "stage4_antigravity"            // DiffLedger scope tag for Stage 4 Antigravity routes
	stage5LedgerScope        = "stage5_responses_tools"        // DiffLedger scope tag for Stage 5 same-protocol Responses tool adaptation
	stage5ResponsesRouteSlug = "responses_same_protocol_tools" // route slug for Stage 5 same-protocol Responses tool adaptation
	diffLedgerTestdataDir    = "../testkit/testdata"           // relative directory holding diff_ledger.json
	toolNameDiffGolden       = "diff/tool_names.json"          // golden report path beneath testdata/golden/

	// Official API specification URLs cited by D3 ledger entries when legacy
	// stream or request converters violated protocol contracts.
	refOpenAIResponsesSpec = "https://platform.openai.com/docs/api-reference/responses" // OpenAI Responses API specification
	refOpenAIChatSpec      = "https://platform.openai.com/docs/api-reference/chat"      // OpenAI Chat Completions API specification
	refAnthropicSpec       = "https://docs.anthropic.com/en/api/messages"               // Anthropic Messages API specification
	refGeminiSpec          = "https://ai.google.dev/api/generate-content"               // Google Gemini GenerateContent API specification
)

// deterministicBridgeRuntime supplies repeatable timestamps and pseudo-random
// bytes to legacy bridge stream converters during differential runs.
type deterministicBridgeRuntime struct {
	seq uint64 // monotonic counter seeding deterministic SHA-256 random bytes
}

// requestEvalContext bundles inputs and outputs of one request comparison so
// category acceptance checks can re-verify strict validators, Q5, and losses.
type requestEvalContext struct {
	spec        routeSpec // evaluated cross-protocol route descriptor
	fixturePath string    // relative fixture path or synthetic case path
	clientBody  []byte    // input client wire JSON bytes
	legacyBytes []byte    // legacy bridge upstream JSON bytes
	newBytes    []byte    // convert.Exchange upstream JSON bytes
	newLosses   []ir.Loss // reported original-coordinate IR losses
}

// streamEvalContext bundles inputs and outputs of one stream comparison so
// category acceptance checks can verify grammar, visible content, losses, and carriers.
type streamEvalContext struct {
	spec               routeSpec               // evaluated cross-protocol route descriptor
	fixturePath        string                  // relative upstream stream fixture path
	scenario           string                  // scenario slug when derived from wire fixtures
	abnormal           bool                    // true for intentional stream_truncated / stream_error_event scenarios
	clientIncludeUsage bool                    // whether the client request enabled stream_options.include_usage
	legFrames          []sse.Frame             // legacy client SSE frames annotated by CompatOutputMeaning or Antigravity observedSink
	newFrames          []sse.Frame             // convert.Stream client SSE frames
	newLosses          []ir.Loss               // reported request and stream IR losses after Close
	legResp            *ir.Response            // decoded legacy client response when parseable
	newResp            *ir.Response            // decoded convert.Stream client response when normal
	flagPlan           streamFlagAlignmentPlan // authorized D3 and D12 frame-alignment plan for stream_flags checks
}

// requestDiffExemption pairs a categorized D1..D13 DiffLedgerEntry with exact
// JSONPath predicates consuming only the Essence and wire-JSON paths explained
// by that cause.
type requestDiffExemption struct {
	entry     testkit.DiffLedgerEntry         // categorized D1..D13 ledger entry
	allowEss  func(testkit.JSONDiffItem) bool // predicate matching explained Essence diff paths
	allowJSON func(testkit.JSONDiffItem) bool // predicate matching explained wire-JSON diff paths
}

// toolCallNameRecord captures one historical tool invocation's call_id and
// upstream function name for tool-name differential reporting.
type toolCallNameRecord struct {
	CallID string `json:"call_id"` // correlation identifier on the historical call
	Name   string `json:"name"`    // upstream executable tool name sent on the wire
}

// toolNameDiffItem records a single tool declaration or historical call whose
// lowered upstream name differs between legacy bridge and convert.
type toolNameDiffItem struct {
	Surface    string `json:"surface"`     // "declared_tool" or "history_call"
	Slot       string `json:"slot"`        // index or call_id locating the item
	LegacyName string `json:"legacy_name"` // upstream name emitted by legacy bridge
	NewName    string `json:"new_name"`    // upstream name emitted by convert
}

// restoredClientToolRecord records the client-visible tool kind, namespace, and
// bare name restored from a simulated upstream function call stream.
type restoredClientToolRecord struct {
	UpstreamName string      `json:"upstream_name"`        // lowered function name emitted by upstream
	ClientKind   ir.ToolKind `json:"client_kind"`          // restored client ToolKind
	Namespace    string      `json:"namespace,omitzero"`   // restored client namespace when scoped
	ClientName   string      `json:"client_name,omitzero"` // restored client tool name
}

// toolNameDiffCaseEntry summarizes one (route, fixture) evaluation in the
// golden tool-name differential report.
type toolNameDiffCaseEntry struct {
	Route           string                     `json:"route"`                   // evaluated route or adaptation mode
	Fixture         string                     `json:"fixture"`                 // source fixture or synthetic case path
	LegacyTools     []string                   `json:"legacy_tools"`            // declared upstream tool names in legacy output
	NewTools        []string                   `json:"new_tools"`               // declared upstream tool names in convert output
	LegacyCalls     []toolCallNameRecord       `json:"legacy_calls,omitzero"`   // historical call names in legacy output
	NewCalls        []toolCallNameRecord       `json:"new_calls,omitzero"`      // historical call names in convert output
	RestoredTools   []restoredClientToolRecord `json:"restored_tools,omitzero"` // verified round-trip client tool restorations
	NameDiffs       []toolNameDiffItem         `json:"name_diffs,omitzero"`     // per-slot upstream name differences (D8)
	ClientNamesSame bool                       `json:"client_names_same"`       // whether restored client-visible names match legacy
}

// toolNameDiffReport is the top-level structure serialized into
// testdata/golden/diff/tool_names.json.
type toolNameDiffReport struct {
	TotalCases    int                     `json:"total_cases"`     // number of evaluated tool-lowering cases
	DiffCaseCount int                     `json:"diff_case_count"` // number of cases with upstream name diffs (D8)
	Cases         []toolNameDiffCaseEntry `json:"cases"`           // ordered per-case tool-name comparison records
}

// ledgerAccumulator collects deduplicated DiffLedgerEntry records for one
// stage scope across differential subtests and merges distinct summaries on
// shared ledger keys.
type ledgerAccumulator struct {
	// scope identifies the target DiffLedger partition ("stage1_text",
	// "stage3_gemini", "stage4_antigravity", or "stage5_responses_tools"). In
	// add, a non-empty scope overrides entry.Scope, whereas an empty scope
	// falls back to stage1LedgerScope when entry.Scope is also empty.
	scope      string
	entries    []testkit.DiffLedgerEntry // collected ledger entries
	indexByKey map[string]int            // entry index keyed by category|route|dir|fixture
}

// toolDiffInput pairs a fixture identifier with its raw Responses JSON request bytes.
type toolDiffInput struct {
	fixture string // relative fixture or synthetic case path
	body    []byte // raw client Responses request JSON bytes
}

// nativeDialectCheck pairs one native target Dialect with its strict validator options.
type nativeDialectCheck struct {
	dialect  Dialect                          // native target endpoint capabilities
	validate testkit.RequestValidationOptions // strict request validator options for dialect
}

// nativeReplaySpec groups the native protocol route slug and dialect variants for D10 checks.
type nativeReplaySpec struct {
	slug     string               // native route label for diff_ledger.json
	proto    protocol.ProtocolID  // native client and upstream protocol identifier
	dialects []nativeDialectCheck // dialect variants exercised by PrepareNativeReplay
}

// streamFlagAlignmentPlan records the exact verified D3 and D12 causes
// authorized to align frame sequences on one stream evaluation.
type streamFlagAlignmentPlan struct {
	d3FlagBug                    bool // D3: legacy CompatOutputMeaning or Antigravity observedSink misflagged frames or emitted trailing [DONE]
	d3AbnormalLifecycle          bool // D3: legacy fault stream violated structural ValidateStreamGrammar rules
	d3AbnormalMissingError       bool // D3: legacy swallowed upstream fault into normal completion
	d3SummaryPartLifecycle       bool // D3: legacy omitted reasoning_summary_part.added/done wrappers
	d3UnannouncedServerToolDelta bool // D3: legacy emitted function_call_arguments.delta for unannounced server_tool_use
	d3CustomToolWrap             bool // D3: convert wraps raw custom_tool_call text chunks into one JSON delta
	d3QuirkOneShotItem           bool // D3: convert recovers missing message.id and unannounced output_item.done text
	d3IncludeUsage               bool // D3: legacy emitted unsolicited usage chunk when include_usage=false
	d3MissingInProgress          bool // D3: legacy omitted OpenAI Responses response.in_progress frame
	d3IncompleteLabel            bool // D3: legacy emitted response.completed instead of response.incomplete
	d3EmptyToolArgs              bool // D3: legacy left zero-argument function call as non-JSON "" instead of "{}"
	d12RefusalStream             bool // D12: single-hop refusal stream content frames preserved vs legacy omission
	d12StreamSearchTool          bool // D12: cross-protocol tool_search_call lowered vs legacy omission
	d12HostedSearchOpaque        bool // D12: foreign hosted web_search_call dropped as OpaqueItem
	d12ChatResponsesQuirks       bool // D12: one-shot response.output_item.done text recovered on chat_to_responses
	d12LiveToolInputDeltas       bool // D12: messages_to_chat streams input_json_delta chunks live vs legacy EOF join
	d12PlainSignatureDelta       bool // D12: messages_to_{chat,gemini} or antigravity_messages_{claude,gemini} emits trc1:plain signature_delta frame
	d12RedactedCarrierItem       bool // D12: responses_to_messages emits summary-less trc1:anthropic:r reasoning item
	d12SequentialItemClosure     bool // D12: responses_to_chat closes active output_index before opening next item
	d12GroundingSourcesFooter    bool // D12: Gemini groundingMetadata appends Markdown "Sources:" delta frame
	d12ScopedCustomRestore       bool // D12: Stage 5 expands restored scoped custom_tool_call input.delta/done frames vs legacy unmapped function_call
	d12OmittedArgsInputDelta     bool // D12: messages_to_gemini or antigravity_messages_{claude,gemini} flushes input_json_delta("{}") on omitted-args functionCall
	d12GeminiSignatureDelta      bool // D12: messages_to_gemini emits trc1:gemini signature_delta frame ahead of stop
	d12AntigravityReasoningItem  bool // D12: antigravity_responses_* emits reasoning output_item.added/done carrying trc1 carrier vs legacy dropped signature
	d12AntigravityGroundingMerge bool // D12: Antigravity grounding footer appends onto open text block instead of opening a second text block
	d3AntigravityEmptyThinkDelta bool // D3: legacy GeminiToAnthropicStreamProcessor emitted empty thinking_delta("") before signature_delta
	d3AntigravityQuirkDupReplay  bool // D3: legacy GeminiToAnthropicStreamProcessor re-emitted cumulative text and duplicate-ID functionCall batches
}

// stage5RequestCase describes one single-turn or WS-inherited same-protocol
// Responses request case evaluated by diffStage5ResponsesToolRequests.
type stage5RequestCase struct {
	fixture           string                            // relative fixture or synthetic case path
	body              []byte                            // client Responses request JSON bytes
	legInherited      bridge.ResponsesClientToolMapping // optional legacy inherited mapping for WS turns
	legLoweredTools   []any                             // optional legacy lowered declarations for WS turns
	newInherited      *ToolMap                          // optional convert inherited ToolMap for WS turns
	exemptions        []requestDiffExemption            // authorized categorized exemptions for this case
	allowToolNameDiff bool                              // true when D2/D3/D8 intentionally alters declared or history tool names
}

// stage5StreamCase describes one native or lowered function-only Responses SSE
// stream and buffered JSON pair evaluated by diffStage5ResponsesToolStreamsAndBuffered.
type stage5StreamCase struct {
	fixture              string                            // relative stream fixture or synthetic case path
	scenario             string                            // wire scenario slug when loaded from WireFixtures
	rawSSE               []byte                            // upstream Responses SSE bytes
	bufferedBody         []byte                            // optional paired buffered upstream JSON body
	legMapping           bridge.ResponsesClientToolMapping // legacy restoration mapping
	newTM                *ToolMap                          // convert restoration ToolMap
	abnormal             bool                              // true for fault or truncated streams
	expectD2Stream       bool                              // true when new stream/buffered output preserves >53-bit ints or unknown item fields lost by legacy
	expectScopedCustomD2 bool                              // true when new stream/buffered output restores custom tools declared inside namespace groups
}

// TestLegacyDiffScenarios runs full Stage 1 differential verification between
// protocol/bridge and protocol/convert across requests, streams, per-frame
// Semantic/Terminal flags, billing TokenUsage accumulators, lowered tool names,
// and native carrier replay. It enforces zero billing usage divergence,
// per-path residual diff consumption, zero uncategorized differences, and
// programmatic D1-through-D12 acceptance checks in diff_ledger.json.
func TestLegacyDiffScenarios(t *testing.T) {
	acc := &ledgerAccumulator{
		scope:      stage1LedgerScope,
		indexByKey: make(map[string]int),
	}

	t.Run("requests", func(t *testing.T) {
		diffStage1Requests(t, acc)
	})

	t.Run("streams_flags_and_usage", func(t *testing.T) {
		diffStage1StreamsAndUsage(t, acc)
	})

	t.Run("tool_names", func(t *testing.T) {
		diffStage1ToolNames(t, acc)
	})

	t.Run("native_replay", func(t *testing.T) {
		diffStage1NativeReplay(t, acc)
	})

	// Ensure every category present in Stage 1 entries is valid and persist or
	// assert the Stage 1 scope inside testkit/testdata/diff_ledger.json.
	require.NotEmpty(t, acc.entries, "Stage 1 diff ledger must contain categorized entries")
	testkit.AssertDiffLedgerScope(t, diffLedgerTestdataDir, stage1LedgerScope, acc.entries)
}

// TestLegacyDiffHelpersCatchReasoningAndFlagGaps reproduces tampered visible
// reasoning segments beneath valid trc1 carriers and unaccounted stream frame
// tokens. Carrier stripping must preserve visible reasoning diffs while drops
// of pure redacted shells and ledger-gated frame alignment remain exact.
func TestLegacyDiffHelpersCatchReasoningAndFlagGaps(t *testing.T) {
	plainCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemePlain,
		Text:   "Original reasoning text.",
	})
	require.NoError(t, err)
	redactedCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:   ir.SchemeAnthropic,
		Data:     "EmwRedactedPayload",
		Redacted: true,
	})
	require.NoError(t, err)

	legResp := &ir.Response{
		Parts: []ir.Part{
			{
				Kind:      ir.PartReasoning,
				Reasoning: &ir.Reasoning{Segments: []string{"Original reasoning text."}},
			},
			{Kind: ir.PartText, Text: "Answer."},
		},
	}
	matchingNewResp := &ir.Response{
		Parts: []ir.Part{
			{
				Kind: ir.PartReasoning,
				Reasoning: &ir.Reasoning{
					Segments: []string{"Original ", "reasoning text."},
					Token:    &ir.ReplayToken{Data: plainCarrier},
				},
			},
			{
				Kind: ir.PartReasoning,
				Reasoning: &ir.Reasoning{
					Redacted: true,
					Token:    &ir.ReplayToken{Data: redactedCarrier},
				},
			},
			{Kind: ir.PartText, Text: "Answer."},
		},
	}
	require.Equal(t, extractVisibleReasoningText(legResp), extractVisibleReasoningText(matchingNewResp))
	require.Empty(t, filterNonCarrierNonToolStreamEssDiffs(nil, legResp, matchingNewResp))

	tamperedNewResp := matchingNewResp.Clone()
	tamperedNewResp.Parts[0].Reasoning.Segments = []string{"Tampered reasoning text."}
	require.NotEqual(t, extractVisibleReasoningText(legResp), extractVisibleReasoningText(tamperedNewResp))
	require.NotEmpty(t, filterNonCarrierNonToolStreamEssDiffs(nil, legResp, tamperedNewResp),
		"carrier stripping must never mask tampered client-visible reasoning segments")

	// Verify distinct Chat chunk roles never coalesce and unaccounted frames survive projection.
	chatFrames := []sse.Frame{
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant"}}]}`), Semantic: false, Terminal: false},
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"fn1","arguments":""}}]}}]}`), Semantic: true, Terminal: false},
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`), Semantic: true, Terminal: false},
		{Data: []byte(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"fn2","arguments":""}}]}}]}`), Semantic: true, Terminal: false},
		{Data: []byte(`[DONE]`), Semantic: false, Terminal: true},
	}
	chatCtx := streamEvalContext{
		spec: routeSpec{route: Route{Client: protocol.ProtocolOpenAIChatCompletions}},
	}
	projectedChat := projectAlignedFrameTokens(t, chatCtx, chatFrames, streamFlagAlignmentPlan{}, false, false)
	require.Equal(t, []string{
		"chat_role(false,false)",
		"chat_tool_open(true,false)",
		"chat_tool_args_delta(true,false)",
		"chat_tool_open(true,false)",
		"[DONE](false,true)",
	}, projectedChat)

	respFrames := []sse.Frame{
		{Event: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"r1","object":"response","created_at":1,"status":"in_progress","model":"gpt-5","output":[]}}`), Semantic: false, Terminal: false},
		{Event: "response.in_progress", Data: []byte(`{"type":"response.in_progress","response":{"id":"r1","object":"response","created_at":1,"status":"in_progress","model":"gpt-5","output":[]}}`), Semantic: false, Terminal: false},
		{Event: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"r1","object":"response","created_at":1,"status":"completed","model":"gpt-5","output":[]}}`), Semantic: false, Terminal: true},
	}
	respCtx := streamEvalContext{
		spec: routeSpec{route: Route{Client: protocol.ProtocolOpenAIResponses}},
	}
	require.Contains(t, projectAlignedFrameTokens(t, respCtx, respFrames, streamFlagAlignmentPlan{}, false, false), "response.in_progress(false,false)",
		"response.in_progress must never be stripped unless d3MissingInProgress is authorized")

	// Verify d3SummaryPartLifecycle strips only reasoning_summary_part wrappers while keeping shared frames intact.
	summaryFrames := []sse.Frame{
		{Event: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"r2","object":"response","created_at":1,"status":"in_progress","model":"gpt-5","output":[]}}`), Semantic: false, Terminal: false},
		{Event: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`), Semantic: false, Terminal: false},
		{Event: "response.reasoning_summary_part.added", Data: []byte(`{"type":"response.reasoning_summary_part.added","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":""}}`), Semantic: false, Terminal: false},
		{Event: "response.reasoning_summary_text.delta", Data: []byte(`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"step"}`), Semantic: true, Terminal: false},
		{Event: "response.reasoning_summary_part.done", Data: []byte(`{"type":"response.reasoning_summary_part.done","output_index":0,"summary_index":0,"part":{"type":"summary_text","text":"step"}}`), Semantic: false, Terminal: false},
		{Event: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"step"}]}}`), Semantic: false, Terminal: false},
		{Event: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"r2","object":"response","created_at":1,"status":"completed","model":"gpt-5","output":[]}}`), Semantic: false, Terminal: true},
	}
	require.Equal(t, []string{
		"response.created(false,false)",
		"response.output_item.added(false,false)",
		"response.reasoning_summary_text.delta(true,false)",
		"response.output_item.done(false,false)",
		"response.completed(false,true)",
	}, projectAlignedFrameTokens(t, respCtx, summaryFrames, streamFlagAlignmentPlan{d3SummaryPartLifecycle: true}, false, false))
}

// add appends entry to a when its (Category, Route, Direction, Fixture) key
// has not yet been recorded and returns true. Duplicate keys return false after
// merging any new Summary sentence onto the existing recorded entry.
func (a *ledgerAccumulator) add(entry testkit.DiffLedgerEntry) bool {
	if a.scope != "" {
		entry.Scope = a.scope
	} else if entry.Scope == "" {
		entry.Scope = stage1LedgerScope
	}
	key := fmt.Sprintf("%s|%s|%s|%s", entry.Category, entry.Route, entry.Direction, entry.Fixture)
	if idx, exists := a.indexByKey[key]; exists {
		if entry.Summary != "" && !strings.Contains(a.entries[idx].Summary, entry.Summary) {
			a.entries[idx].Summary = strings.TrimSpace(a.entries[idx].Summary + " " + entry.Summary)
		}
		return false
	}
	a.indexByKey[key] = len(a.entries)
	a.entries = append(a.entries, entry)
	return true
}

// hasD12 reports whether p activates at least one D12 frame-sequence alignment rule.
func (p streamFlagAlignmentPlan) hasD12() bool {
	return p.d12RefusalStream ||
		p.d12StreamSearchTool ||
		p.d12HostedSearchOpaque ||
		p.d12ChatResponsesQuirks ||
		p.d12LiveToolInputDeltas ||
		p.d12PlainSignatureDelta ||
		p.d12RedactedCarrierItem ||
		p.d12SequentialItemClosure ||
		p.d12GroundingSourcesFooter ||
		p.d12ScopedCustomRestore ||
		p.d12OmittedArgsInputDelta ||
		p.d12GeminiSignatureDelta ||
		p.d12AntigravityReasoningItem ||
		p.d12AntigravityGroundingMerge
}

// bridgeRuntime constructs a deterministic bridge.Runtime backed by SHA-256
// counter blocks so legacy stream converters produce stable item identifiers.
// Its clock stays pinned to a fixed UTC Unix timestamp while ReadRandom fills
// arbitrary buffer lengths reproducibly across repeated runs.
func (d *deterministicBridgeRuntime) bridgeRuntime() bridge.Runtime {
	return bridge.Runtime{
		Now: func() time.Time { return time.Unix(1760000000, 0).UTC() },
		ReadRandom: func(p []byte) (int, error) {
			written := 0
			for written < len(p) {
				d.seq++
				var seed [8]byte
				binary.BigEndian.PutUint64(seed[:], d.seq)
				sum := sha256.Sum256(seed[:])
				written += copy(p[written:], sum[:])
			}
			return len(p), nil
		},
	}
}

// diffStage1Requests compares converted upstream requests across all six Stage 1
// cross-protocol routes over all wire and recorded client corpus fixtures. It
// also exercises section 3.10 cross-account carrier and passback D7 cases plus
// section 6.2.4 D11 disabled-thinking capability fallback profiles, recording
// validated entries into acc.
func diffStage1Requests(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	registeredRules := indexRegisteredRuleIDs()

	for _, spec := range stage1Routes {
		reqs := allProtocolRequestFixtures(t, spec.route.Client)
		for _, fix := range reqs {
			evalOneRequestFixture(t, acc, registeredRules, spec, fix.Path, fix.Scenario, fix.Data)
		}
	}

	// Exercise cross-account openai/xai carrier local drops and passback Messages
	// unsigned tool-turn thinking replay explicitly per section 6.2.4 D7.
	verifyCategoryD7CrossAccountAndPassback(t, acc, registeredRules)

	// Exercise disabled-thinking capability fallbacks across GPT-5.4, GPT-5, o3,
	// GPT-4o, and DeepSeek V4 Pro explicitly per section 6.2.4 D11.
	verifyCategoryD11DisabledThinkingCapabilities(t, acc, registeredRules)
}

// evalOneRequestFixture runs legacy and new request conversion on one fixture,
// verifying Laws Q3, Q4, and Q5 on the new output alongside D5 opaque-item
// losses on semantically identical wire outputs. When Essence or semantic JSON
// differs, every returned exemption must match at least one diff path, every
// diff path must be consumed, and all ledger acceptance checks must pass.
func evalOneRequestFixture(
	t *testing.T,
	acc *ledgerAccumulator,
	registeredRules map[string]bool,
	spec routeSpec,
	fixturePath string,
	scenario string,
	clientBody []byte,
) {
	t.Helper()

	srcIR, err := DecodeRequest(spec.route.Client, clientBody)
	require.NoError(t, err, "DecodeRequest(%s) on %s", spec.route.Client, fixturePath)

	ex1, err := NewExchange(clientBody, Options{
		Route:       spec.route,
		ClientModel: spec.clientMdl,
		Runtime:     newDeterministicRuntime(),
	})
	require.NoError(t, err)
	newBytes, err := ex1.UpstreamRequest()
	require.NoError(t, err, "Exchange.UpstreamRequest(%s) on %s", spec.slug, fixturePath)
	newLosses := ex1.Losses()

	// Law Q3: new output must always pass strict target request validation.
	newViol := testkit.ValidateRequestRules(spec.route.Upstream, newBytes, spec.validation)
	require.Empty(t, newViol, "new upstream request failed Q3 on %s (%s): %v", fixturePath, spec.slug, newViol)

	// Law Q4: new output decoded back to IR must match source Essence modulo reported Losses.
	newIR, err := DecodeRequest(spec.route.Upstream, newBytes)
	require.NoError(t, err, "DecodeRequest(%s) on new output for %s", spec.route.Upstream, fixturePath)
	q4Diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(newIR), newLosses)
	require.NoError(t, q4Err, "new upstream request failed Q4 on %s (%s)", fixturePath, spec.slug)
	require.Empty(t, q4Diffs, "new upstream request Q4 diffs on %s (%s): %s", fixturePath, spec.slug, testkit.FormatJSONDiff(q4Diffs))

	// Law Q5: repeated conversion of identical client bytes must be byte-identical.
	ex2, err := NewExchange(clientBody, Options{
		Route:       spec.route,
		ClientModel: spec.clientMdl,
		Runtime:     newDeterministicRuntime(),
	})
	require.NoError(t, err)
	newBytes2, err := ex2.UpstreamRequest()
	require.NoError(t, err)
	require.True(t, bytes.Equal(newBytes, newBytes2), "Law Q5 determinism failed on %s (%s)", fixturePath, spec.slug)

	legacyBytes, _, _, legErr := legacyConvertRequest(spec.slug, clientBody)
	require.NoError(t, legErr, "legacyConvertRequest(%s) on %s", spec.slug, fixturePath)

	legViol := testkit.ValidateRequestRules(spec.route.Upstream, legacyBytes, spec.validation)
	legIR, legDecErr := DecodeRequest(spec.route.Upstream, legacyBytes)

	var essDiffs []testkit.JSONDiffItem
	if legDecErr == nil {
		essDiffs, err = compareRequestEssence(ir.Essence(legIR), ir.Essence(newIR))
		require.NoError(t, err)
	}

	semJSONDiffs, err := compareSemanticRequestJSON(spec.route.Upstream, legacyBytes, newBytes)
	require.NoError(t, err, "compareSemanticRequestJSON(%s, %s)", spec.slug, fixturePath)

	ctx := requestEvalContext{
		spec:        spec,
		fixturePath: fixturePath,
		clientBody:  clientBody,
		legacyBytes: legacyBytes,
		newBytes:    newBytes,
		newLosses:   newLosses,
	}

	// Category D5: upstream output is semantically identical to legacy, while
	// origin-only blocks dropped as OpaqueItem produce ir.LossOpaqueItemDropped.
	if legDecErr == nil && len(legViol) == 0 && len(essDiffs) == 0 && len(semJSONDiffs) == 0 {
		if hasLossKind(newLosses, ir.LossOpaqueItemDropped) {
			d5Entry := testkit.DiffLedgerEntry{
				Scope:     acc.scope,
				Category:  testkit.DiffD5,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  spec.route.Upstream,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixturePath,
				Summary:   "Drops origin-only opaque history items with identical semantic upstream output to legacy while recording opaque_item_dropped.",
			}
			verifyRequestLedgerAcceptance(t, d5Entry, ctx, registeredRules)
			acc.add(d5Entry)
		}
		return
	}

	if spec.route.Upstream == protocol.ProtocolGeminiGenerateContent &&
		!isGeminiToolNameSanitizationCase(fixturePath) {
		assertGeminiUpstreamToolsAndCallsMatch(t, spec.slug, fixturePath, legacyBytes, newBytes)
	}

	var exemptions []requestDiffExemption
	if spec.route.Upstream == protocol.ProtocolGeminiGenerateContent {
		exemptions = matchStage3GeminiRequestDiffs(spec, fixturePath, scenario, legViol, legDecErr)
	} else {
		exemptions = matchRequestDiffs(spec, fixturePath, scenario, legViol, legDecErr)
	}
	var ledgerEntries []testkit.DiffLedgerEntry
	entryIdxByCat := make(map[testkit.DiffCategory]int, len(exemptions))
	for _, ex := range exemptions {
		if idx, exists := entryIdxByCat[ex.entry.Category]; exists {
			if ex.entry.Summary != "" && !strings.Contains(ledgerEntries[idx].Summary, ex.entry.Summary) {
				ledgerEntries[idx].Summary = strings.TrimSpace(ledgerEntries[idx].Summary + " " + ex.entry.Summary)
			}
			continue
		}
		entryIdxByCat[ex.entry.Category] = len(ledgerEntries)
		ledgerEntries = append(ledgerEntries, ex.entry)
	}

	require.NotEmpty(t, ledgerEntries,
		"uncategorized request diff on %s | %s:\nessDiffs=%s\njsonDiffs=%s",
		spec.slug, fixturePath, testkit.FormatJSONDiff(essDiffs), testkit.FormatJSONDiff(semJSONDiffs))

	for i, ex := range exemptions {
		hits := 0
		for _, item := range essDiffs {
			if ex.allowEss != nil && ex.allowEss(item) {
				hits++
			}
		}
		for _, item := range semJSONDiffs {
			if ex.allowJSON != nil && ex.allowJSON(item) {
				hits++
			}
		}
		require.Greater(t, hits, 0,
			"unused requestDiffExemption[%d] (%s) matched zero Essence or JSON diff paths on %s | %s:\nessDiffs=%s\njsonDiffs=%s",
			i, ex.entry.Category, spec.slug, fixturePath, testkit.FormatJSONDiff(essDiffs), testkit.FormatJSONDiff(semJSONDiffs))
	}

	var unexplainedEss []testkit.JSONDiffItem
	for _, item := range essDiffs {
		explained := false
		for _, ex := range exemptions {
			if ex.allowEss != nil && ex.allowEss(item) {
				explained = true
				break
			}
		}
		if !explained {
			unexplainedEss = append(unexplainedEss, item)
		}
	}
	require.Empty(t, unexplainedEss,
		"unexplained residual request Essence diff on %s | %s (matched ledger=%d):\n%s",
		spec.slug, fixturePath, len(ledgerEntries), testkit.FormatJSONDiff(unexplainedEss))

	var unexplainedJSON []testkit.JSONDiffItem
	for _, item := range semJSONDiffs {
		explained := false
		for _, ex := range exemptions {
			if ex.allowJSON != nil && ex.allowJSON(item) {
				explained = true
				break
			}
		}
		if !explained {
			unexplainedJSON = append(unexplainedJSON, item)
		}
	}
	require.Empty(t, unexplainedJSON,
		"unexplained residual request JSON diff on %s | %s (matched ledger=%d):\n%s",
		spec.slug, fixturePath, len(ledgerEntries), testkit.FormatJSONDiff(unexplainedJSON))

	for _, entry := range ledgerEntries {
		verifyRequestLedgerAcceptance(t, entry, ctx, registeredRules)
		acc.add(entry)
	}
}

// stripLegacyStringifiedOpaqueParts removes model text parts in legIR whose
// text payload is a JSON-stringified copy of an origin-only PartOpaque block in
// srcIR (such as legacy gemini_native.go marshaling Anthropic server_tool_use
// and web_search_tool_result blocks into Gemini model text). It returns the
// cloned request and the count of removed stringified opaque parts so D5
// acceptance checks can verify that all surviving non-opaque content matches.
func stripLegacyStringifiedOpaqueParts(srcIR, legIR *ir.Request) (*ir.Request, int) {
	var opaquePayloads [][]byte
	for _, m := range srcIR.Messages {
		for _, p := range m.Parts {
			if p.Kind == ir.PartOpaque && p.Opaque != nil && len(p.Opaque.Raw) > 0 {
				opaquePayloads = append(opaquePayloads, []byte(p.Opaque.Raw))
			}
		}
	}
	cloned := legIR.Clone()
	if len(opaquePayloads) == 0 {
		return cloned, 0
	}
	removed := 0
	for mi := range cloned.Messages {
		if cloned.Messages[mi].Role != ir.RoleAssistant {
			continue
		}
		kept := make([]ir.Part, 0, len(cloned.Messages[mi].Parts))
		for _, p := range cloned.Messages[mi].Parts {
			if p.Kind == ir.PartText && strings.HasPrefix(strings.TrimSpace(p.Text), "{") {
				matchedOpaque := false
				// Ignore JSONDiff parse errors when an ordinary assistant text part
				// happens to start with '{' so non-JSON prose remains in kept.
				for _, rawOpaque := range opaquePayloads {
					if diffs, err := testkit.JSONDiff([]byte(p.Text), rawOpaque); err == nil && len(diffs) == 0 {
						matchedOpaque = true
						break
					}
				}
				if matchedOpaque {
					removed++
					continue
				}
			}
			kept = append(kept, p)
		}
		cloned.Messages[mi].Parts = kept
	}
	return cloned, removed
}

// matchRequestDiffs returns exact per-path exemptions for every categorized
// D1..D11 request difference on (spec, fixturePath). Each returned exemption
// consumes only the specific Essence and JSON paths attributable to its cause.
func matchRequestDiffs(
	spec routeSpec,
	fixturePath string,
	scenario string,
	legViol []testkit.RuleViolation,
	legDecErr error,
) []requestDiffExemption {
	var out []requestDiffExemption
	addLedger := func(
		cat testkit.DiffCategory,
		summary, ref string,
		allowEss func(testkit.JSONDiffItem) bool,
		allowJSON func(testkit.JSONDiffItem) bool,
	) {
		out = append(out, requestDiffExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage1LedgerScope,
				Category:  cat,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  spec.route.Upstream,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixturePath,
				Summary:   summary,
				Reference: ref,
			},
			allowEss:  allowEss,
			allowJSON: allowJSON,
		})
	}

	legRules := collectViolationRuleIDs(legViol)

	// 1. Chained route Chat -> Responses -> Messages (D2) intermediate-hop losses.
	if spec.slug == "chat_to_messages" {
		switch scenario {
		case "document_input":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion preserves base64 PDF document blocks that legacy Chat-to-Responses-to-Messages chaining dropped.", "",
				pathStartsWith("$.messages[0].parts"), pathStartsWith("$.messages[0].content"))
		case "image_input":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion preserves URL-sourced image blocks that legacy Chat-to-Responses-to-Messages chaining dropped.", "",
				pathStartsWith("$.messages[0].parts"), pathStartsWith("$.messages[0].content"))
		case "max_tokens":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion preserves client max_completion_tokens=32 instead of inheriting the intermediate Responses 128-token floor.", "",
				pathEquals("$.max_output_tokens"), pathEquals("$.max_tokens"))
		case "stop_sequence":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion maps Chat stop sequences onto Messages stop_sequences instead of losing them across the stop-less Responses hop.", "",
				pathStartsWith("$.stop"), pathStartsWith("$.stop_sequences"))
		case "structured_output":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion maps Chat response_format.json_schema onto Messages output_config.format instead of losing it across legacy chaining.", "",
				pathStartsWith("$.output"), pathStartsWith("$.output_config"))
		case "refusal":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion preserves assistant refusal turns as Messages assistant text instead of losing them across legacy chaining.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.messages"))
		case "system_roles":
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Messages conversion relocates mid-turn developer instructions into Messages system blocks instead of downgrading them to user messages in the intermediate Responses hop.", "",
				pathStartsWith("$.system", "$.messages"), pathStartsWith("$.system", "$.messages"))
		}
	}

	// 2. Genuine legacy strict request validator violations (D3 — only when legViol is non-empty).
	if len(legRules) > 0 {
		ref := strings.Join(legRules, ", ")
		summary := fmt.Sprintf("New request satisfies strict %s validation whereas legacy output violated [%s].", spec.route.Upstream, ref)
		if legDecErr != nil {
			summary = fmt.Sprintf("New request encodes valid %s wire fields whereas legacy output violated [%s] (%v).", spec.route.Upstream, ref, legDecErr)
		}
		addLedger(testkit.DiffD3, summary, ref,
			allowD3RequestEssencePaths(legRules),
			allowD3RequestJSONPaths(spec.route.Upstream, legRules))
	}

	// 3. Continuity token selection and carrier unpacking (D7, D9).
	switch scenario {
	case "reasoning_carrier_native":
		switch spec.slug {
		case "messages_to_responses":
			addLedger(testkit.DiffD7,
				"Drops foreign trc1:anthropic carrier with replay_token_dropped and unpacks matching provider-101 trc1:openai carrier into raw encrypted_content.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.input"))
		case "messages_to_chat":
			addLedger(testkit.DiffD7,
				"Drops foreign trc1:anthropic carrier with replay_token_dropped and recalls trc1:openai tool-turn reasoning text under HistoryToolTurns.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.messages"))
		}

	case "reasoning_carrier_roundtrip":
		switch spec.slug {
		case "messages_to_responses":
			addLedger(testkit.DiffD7,
				"Unpacks matching provider-101 trc1:openai carrier into raw encrypted_content and drops non-issuer trc1:plain reasoning text under HistoryNone.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.input"))
		case "responses_to_messages":
			addLedger(testkit.DiffD7,
				"Unpacks matching trc1:anthropic carrier from encrypted_content into a signed Messages thinking block ahead of tool_use.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.messages"))
		case "responses_to_chat":
			addLedger(testkit.DiffD9,
				"Recalls exact tool-turn reasoning_content from the trc1:plain carrier envelope instead of shortened client summary or Redis.", "",
				pathContains(".reasoning"), pathContains(".reasoning_content"))
		}

	case "reasoning_encrypted_only":
		if spec.slug == "responses_to_chat" {
			addLedger(testkit.DiffD9,
				"Recovers tool-turn reasoning_content from trc1:plain encrypted_content without Redis lookup.", "",
				pathContains(".reasoning"), pathContains(".reasoning_content"))
		}

	case "reasoning_token_foreign":
		if spec.slug == "messages_to_responses" {
			addLedger(testkit.DiffD7,
				"Drops foreign trc1:xai carrier targeting OpenAI Responses and records replay_token_dropped.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.input"))
		}
		if spec.slug == "responses_to_messages" {
			addLedger(testkit.DiffD7,
				"Drops foreign trc1:openai carrier targeting Anthropic Messages with replay_token_dropped.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.messages", "$.thinking"))
		}

	case "reasoning_tool_replay":
		if spec.slug == "messages_to_responses" {
			addLedger(testkit.DiffD7,
				"Drops bare unknown-scheme Anthropic thinking signature with replay_token_dropped instead of copying non-gAAAA strings into Responses encrypted_content.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.input"))
		}

	case "lab_reasoning_tool":
		if spec.slug == "responses_to_chat" && bytes.Contains([]byte(fixturePath), []byte("/2.request.json")) {
			addLedger(testkit.DiffD9,
				"Recalls tool-turn reasoning_content from the trc1:plain carrier envelope and coalesces split commentary onto the tool-calling assistant turn.", "",
				pathStartsWith("$.messages"), pathStartsWith("$.messages"))
		}
	}

	// 4. Genuine part-order preservation where legacy reordered parts (D1).
	if spec.slug == "messages_to_responses" && scenario == "tool_result_image" {
		addLedger(testkit.DiffD1,
			"Retains tool_result image attachment inside function_call_output.output array in original order instead of relocating it to a trailing user message.", "",
			pathStartsWith("$.messages"), pathStartsWith("$.input"))
	}

	// 5. Single-hop feature-preservation (D2) and cross-protocol reasoning control (D11) rules.
	out = append(out, matchSingleHopRequestContractDiffs(spec, fixturePath, scenario)...)

	return out
}

// matchSingleHopRequestContractDiffs enumerates exact path-scoped D2 and D11
// ledger entries for single-hop Section 3 and 4 feature-preservation and
// reasoning-control contracts where legacy subset structs dropped or altered
// target-legal fields without violating target syntax validators.
func matchSingleHopRequestContractDiffs(
	spec routeSpec,
	fixturePath string,
	scenario string,
) []requestDiffExemption {
	var out []requestDiffExemption
	addLedger := func(
		cat testkit.DiffCategory,
		summary string,
		allowEss func(testkit.JSONDiffItem) bool,
		allowJSON func(testkit.JSONDiffItem) bool,
	) {
		out = append(out, requestDiffExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage1LedgerScope,
				Category:  cat,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  spec.route.Upstream,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixturePath,
				Summary:   summary,
			},
			allowEss:  allowEss,
			allowJSON: allowJSON,
		})
	}

	// D2: Single-hop document_input and image_input URL/detail preservation.
	if spec.slug != "chat_to_messages" {
		switch scenario {
		case "document_input":
			switch spec.slug {
			case "messages_to_responses":
				addLedger(testkit.DiffD2,
					"Preserves base64 PDF document attachments as Responses input_file parts instead of dropping them in legacy subset structs.",
					pathStartsWith("$.messages[0].parts"), pathStartsWith("$.input[0].content", "$.input[1].content"))
			case "messages_to_chat", "responses_to_messages", "responses_to_chat":
				addLedger(testkit.DiffD2,
					"Preserves base64 PDF document attachments in target-native document/file content blocks instead of dropping them in legacy subset structs.",
					pathStartsWith("$.messages[0].parts"), pathStartsWith("$.messages[0].content"))
			}
		case "image_input":
			switch spec.slug {
			case "messages_to_responses", "chat_to_responses":
				addLedger(testkit.DiffD2,
					"Preserves remote HTTPS image URLs and image detail metadata inside Responses input_image items instead of dropping them in legacy subset structs.",
					pathStartsWith("$.messages[0].parts"), pathStartsWith("$.input"))
			case "messages_to_chat", "responses_to_messages", "responses_to_chat":
				addLedger(testkit.DiffD2,
					"Preserves remote HTTPS image URLs and image detail metadata in target-native image content blocks instead of dropping them in legacy subset structs.",
					pathStartsWith("$.messages[0].parts"), pathStartsWith("$.messages[0].content"))
			}
		}
	}

	// D2: Single-hop structured_output and stop_sequence preservation.
	if scenario == "structured_output" {
		switch spec.slug {
		case "messages_to_responses":
			addLedger(testkit.DiffD2,
				"Maps Messages output_config.format JSON Schema onto Responses text.format instead of dropping structured output constraints.",
				pathStartsWith("$.output"), pathStartsWith("$.text"))
		case "messages_to_chat":
			addLedger(testkit.DiffD2,
				"Maps Messages output_config.format JSON Schema onto Chat response_format.json_schema instead of dropping structured output constraints.",
				pathStartsWith("$.output"), pathStartsWith("$.response_format"))
		case "responses_to_messages":
			addLedger(testkit.DiffD2,
				"Maps Responses text.format JSON Schema onto Messages output_config.format instead of dropping structured output constraints.",
				pathStartsWith("$.output"), pathStartsWith("$.output_config"))
		}
	}
	if scenario == "stop_sequence" && spec.slug == "messages_to_chat" {
		addLedger(testkit.DiffD2,
			"Maps Messages stop_sequences onto Chat stop array instead of dropping stop sequences in legacy AnthropicToChatCompletionsRequest.",
			pathStartsWith("$.stop"), pathStartsWith("$.stop"))
	}

	// D2: Structured tool_result_error JSON wrapper and tool_result_image attribution/text.
	if scenario == "tool_result_error" {
		switch spec.slug {
		case "messages_to_responses":
			addLedger(testkit.DiffD2,
				"Encodes tool_result.is_error=true inside a deterministic {\"error\":...,\"is_error\":true} JSON envelope on Responses function_call_output so round-trip conversion preserves error status.",
				pathContains(".result."), pathStartsWith("$.input[2].output"))
		case "messages_to_chat":
			addLedger(testkit.DiffD2,
				"Encodes tool_result.is_error=true inside a deterministic {\"error\":...,\"is_error\":true} JSON envelope on Chat tool messages so round-trip conversion preserves error status.",
				pathContains(".result."), pathStartsWith("$.messages[2].content"))
		case "responses_to_messages", "chat_to_messages":
			addLedger(testkit.DiffD2,
				"Restores tool_result.is_error=true and inner error text from structured {\"error\":...,\"is_error\":true} tool outputs onto Messages tool_result blocks.",
				pathContains(".result."), pathContains(".tool_result", ".content[0]"))
		}
	}
	if scenario == "tool_result_image" {
		switch spec.slug {
		case "messages_to_chat":
			addLedger(testkit.DiffD2,
				"Writes section 4.3 toolOutputMediaMarker call attribution onto relocated Chat tool and user image messages instead of omitting call attribution text.",
				pathStartsWith("$.messages[2].parts", "$.messages[3].parts"),
				pathStartsWith("$.messages[2].content", "$.messages[3].content"))
		case "responses_to_chat":
			addLedger(testkit.DiffD2,
				"Extracts plain text from array-shaped Responses function_call_output items into Chat tool message content instead of stringifying raw JSON part arrays.",
				pathContains(".result.content"),
				pathStartsWith("$.messages[2].content"))
		}
	}

	// D2: Developer role fidelity, discrete multi-block text arrays, and cache/store controls.
	if scenario == "system_roles" {
		switch spec.slug {
		case "messages_to_chat":
			addLedger(testkit.DiffD2,
				"Preserves discrete multi-block system text arrays on Chat messages instead of joining blocks with double newlines.",
				pathStartsWith("$.messages[0].parts"), pathStartsWith("$.messages[0].content"))
		case "responses_to_messages":
			addLedger(testkit.DiffD2,
				"Preserves discrete multi-block developer/system instructions as separate Messages system blocks instead of joining them with double newlines.",
				pathStartsWith("$.system"), pathStartsWith("$.system"))
		case "responses_to_chat":
			addLedger(testkit.DiffD2,
				"Preserves native developer role on Chat Completions messages instead of downgrading developer turns to system.",
				pathContains(".role"), pathContains(".role"))
		case "chat_to_responses":
			addLedger(testkit.DiffD2,
				"Preserves mid-conversation developer role on Responses message items instead of downgrading mid-turn developer messages to user.",
				pathContains(".role"), pathContains(".role"))
		}
	}
	if scenario == "usage_cache" {
		switch spec.slug {
		case "messages_to_chat":
			addLedger(testkit.DiffD2,
				"Maps Messages speed=fast onto Chat service_tier=priority and preserves discrete multi-block text arrays instead of dropping service_tier and joining blocks.",
				pathStartsWith("$.service_tier", "$.messages[0].parts", "$.messages[1].parts"),
				pathStartsWith("$.service_tier", "$.messages[0].content", "$.messages[1].content"))
		case "responses_to_chat", "chat_to_responses":
			addLedger(testkit.DiffD2,
				"Preserves prompt_cache_key across OpenAI Responses and Chat Completions conversions instead of dropping it in legacy subset structs.",
				nil, pathEquals("$.prompt_cache_key"))
		}
	}
	if spec.slug == "responses_to_chat" && (scenario == "legacy_history" || scenario == "reasoning_carrier_native" || scenario == "reasoning_encrypted_only") {
		addLedger(testkit.DiffD2,
			"Preserves explicit store=false on Responses-to-Chat conversions instead of dropping store in legacy subset structs.",
			nil, pathEquals("$.store"))
	}
	if spec.slug == "responses_to_messages" && strings.HasPrefix(fixturePath, "corpus/clients/codex/") {
		addLedger(testkit.DiffD2,
			"Preserves discrete multi-block developer and user text arrays on recorded Codex Responses-to-Messages requests instead of joining blocks with double newlines.",
			pathStartsWith("$.system", "$.messages"),
			pathStartsWith("$.system", "$.messages"))
	}
	if spec.slug == "responses_to_chat" && (strings.HasPrefix(fixturePath, "corpus/clients/codex/") || strings.HasPrefix(fixturePath, "corpus/clients/pi/")) {
		addLedger(testkit.DiffD2,
			"Preserves developer role, discrete multi-block text arrays, store, and prompt_cache_key on recorded Codex and pi Responses-to-Chat requests.",
			pathStartsWith("$.messages[0].role", "$.messages[1].role", "$.messages[1].parts"),
			pathStartsWith("$.store", "$.prompt_cache_key", "$.messages[0].role", "$.messages[1].role", "$.messages[1].content"))
	}
	if spec.slug == "messages_to_chat" && strings.HasPrefix(fixturePath, "corpus/clients/claude-code/") {
		addLedger(testkit.DiffD2,
			"Preserves discrete multi-block system and user text arrays on recorded Claude Code Messages-to-Chat requests instead of joining blocks with double newlines.",
			pathStartsWith("$.messages[0].parts", "$.messages[1].parts"),
			pathStartsWith("$.messages[0].content", "$.messages[1].content"))
	}

	// D11: Capability-guarded disabled thinking fallback and HistoryNone plaintext reasoning drop.
	if strings.HasPrefix(fixturePath, "corpus/clients/claude-code/") {
		switch spec.slug {
		case "messages_to_responses":
			addLedger(testkit.DiffD11,
				"Guards explicitly disabled Messages thinking via Dialect.Reasoning (omitting effort and summary when ControlsKnown=false instead of forcing effort=medium and summary=auto).",
				pathStartsWith("$.reasoning"),
				pathStartsWith("$.reasoning"))
		case "messages_to_chat":
			addLedger(testkit.DiffD11,
				"Guards explicitly disabled Messages thinking via Dialect.Reasoning (omitting reasoning_effort when ControlsKnown=false instead of forcing reasoning_effort=medium).",
				pathStartsWith("$.reasoning"),
				pathEquals("$.reasoning_effort"))
		}
	}
	if spec.slug == "chat_to_responses" && scenario == "reasoning_tool_replay" {
		addLedger(testkit.DiffD11,
			"Drops unsigned historical Chat reasoning_content under HistoryNone with reasoning_text_dropped instead of injecting <thinking>...</thinking> assistant text tags.",
			pathStartsWith("$.messages[1].parts"),
			pathStartsWith("$.input"))
	}
	if spec.slug == "responses_to_messages" && scenario == "lab_reasoning_tool" {
		addLedger(testkit.DiffD11,
			"Maps Responses reasoning.effort=medium onto Messages output_config.effort without fabricating a 4096-token thinking.budget_tokens floor when no token budget was requested.",
			nil,
			pathStartsWith("$.thinking"))
	}

	// D2: Single-hop historical refusal turn preservation.
	if scenario == "refusal" {
		switch spec.slug {
		case "responses_to_messages":
			addLedger(testkit.DiffD2,
				"Preserves historical assistant refusal parts as Messages text blocks with refusal_inlined loss instead of dropping refusal content.",
				pathStartsWith("$.messages"), pathStartsWith("$.messages"))
		case "chat_to_responses":
			addLedger(testkit.DiffD2,
				"Preserves historical Chat assistant refusal strings as Responses refusal content parts instead of dropping them.",
				pathStartsWith("$.messages"), pathStartsWith("$.input"))
		}
	}

	return out
}

// allowD3RequestEssencePaths returns an Essence JSONPath predicate scoped to the
// exact fields repaired when legacy violated rules in legRules.
func allowD3RequestEssencePaths(legRules []string) func(testkit.JSONDiffItem) bool {
	return func(it testkit.JSONDiffItem) bool {
		for _, rule := range legRules {
			switch rule {
			case "MSG-MAX-TOKENS":
				if strings.HasPrefix(it.Path, "$.max_output_tokens") || strings.HasPrefix(it.Path, "$.reasoning") {
					return true
				}
			case "MSG-THINKING":
				if strings.HasPrefix(it.Path, "$.reasoning") || strings.Contains(it.Path, ".reasoning") || strings.Contains(it.Path, ".parts") {
					return true
				}
			case "RSP-REASONING-FOLLOWER":
				if strings.HasPrefix(it.Path, "$.messages") {
					return true
				}
			case "CHAT-ASSISTANT-BODY":
				if strings.HasPrefix(it.Path, "$.messages") {
					return true
				}
			case "CHAT-DEEPSEEK-THINKING":
				if strings.Contains(it.Path, ".reasoning") || strings.Contains(it.Path, ".parts") || strings.HasPrefix(it.Path, "$.messages") {
					return true
				}
			}
		}
		return false
	}
}

// allowD3RequestJSONPaths returns a wire-JSON path predicate scoped to the exact
// wire fields repaired when legacy violated rules in legRules.
func allowD3RequestJSONPaths(upProto protocol.ProtocolID, legRules []string) func(testkit.JSONDiffItem) bool {
	return func(it testkit.JSONDiffItem) bool {
		for _, rule := range legRules {
			switch rule {
			case "MSG-MAX-TOKENS":
				if it.Path == "$.max_tokens" || strings.HasPrefix(it.Path, "$.thinking") {
					return true
				}
			case "MSG-THINKING":
				if strings.HasPrefix(it.Path, "$.thinking") || strings.HasPrefix(it.Path, "$.output_config") ||
					(upProto == protocol.ProtocolAnthropicMessages && strings.Contains(it.Path, ".content")) {
					return true
				}
			case "RSP-REASONING-FOLLOWER":
				if strings.HasPrefix(it.Path, "$.input") {
					return true
				}
			case "CHAT-ASSISTANT-BODY":
				if strings.HasPrefix(it.Path, "$.messages") {
					return true
				}
			case "CHAT-DEEPSEEK-THINKING":
				if strings.HasSuffix(it.Path, ".reasoning_content") || strings.HasPrefix(it.Path, "$.messages") {
					return true
				}
			}
		}
		return false
	}
}

// verifyCategoryD7CrossAccountAndPassback exercises the two section 6.2.4 D7
// cross-protocol cases not covered by default provider-101/strict-Claude routes:
// local dropping of cross-account openai/xai trc1 carriers, and unsigned
// tool-turn thinking replay on passback Messages upstreams.
func verifyCategoryD7CrossAccountAndPassback(
	t *testing.T,
	acc *ledgerAccumulator,
	registeredRules map[string]bool,
) {
	t.Helper()

	// 1. Cross-account openai and xai trc1 carriers must drop locally with replay_token_dropped.
	for _, tc := range []struct {
		routeSlug  string
		fixture    string
		scheme     string
		carrierPID int64
		targetPID  int64
		dialect    Dialect
		summary    string
	}{
		{
			routeSlug:  "messages_to_responses_cross_account",
			fixture:    "synthetic/messages/cross_account_openai_carrier.json",
			scheme:     ir.SchemeOpenAI,
			carrierPID: 101,
			targetPID:  999,
			dialect: Dialect{
				Name:             "openai_other_account",
				Tools:            ToolSupportAllResponses,
				ReplayScheme:     "openai",
				ProviderID:       999,
				ReasoningHistory: HistoryNone,
				ToolNameMaxBytes: defaultOpenAIToolNameMaxBytes,
			},
			summary: "Drops cross-account trc1:openai carrier (p=101 targeting ProviderID=999) locally with replay_token_dropped instead of forwarding foreign account ciphertext.",
		},
		{
			routeSlug:  "messages_to_responses_xai_cross_account",
			fixture:    "synthetic/messages/cross_account_xai_carrier.json",
			scheme:     ir.SchemeXAI,
			carrierPID: 202,
			targetPID:  999,
			dialect: Dialect{
				Name:                "xai_other_account",
				Tools:               ToolSupportFunction | ToolSupportHostedWebSearch,
				ReplayScheme:        "xai",
				ProviderID:          999,
				ReasoningHistory:    HistoryNone,
				OmitStoreAndInclude: true,
				ToolNameMaxBytes:    defaultOpenAIToolNameMaxBytes,
			},
			summary: "Drops cross-account trc1:xai carrier (p=202 targeting ProviderID=999) locally with replay_token_dropped.",
		},
	} {
		carrierStr, err := ir.FormatCarrier(ir.Carrier{
			Scheme:     tc.scheme,
			ProviderID: tc.carrierPID,
			Data:       "gAAAAABnCrossAccountCiphertextPayload",
		})
		require.NoError(t, err)
		body := []byte(fmt.Sprintf(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":512,
			"tools":[{"name":"check_status","input_schema":{"type":"object","properties":{"node":{"type":"string"}}}}],
			"messages":[
				{"role":"user","content":"Check node-1."},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"Inspect node-1 health.","signature":%q},
					{"type":"tool_use","id":"toolu_ca_1","name":"check_status","input":{"node":"node-1"}}
				]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_ca_1","content":"healthy"}]}
			]
		}`, carrierStr))

		legBytes, _, _, legErr := legacyConvertRequest("messages_to_responses", body)
		require.NoError(t, legErr)
		// Legacy AnthropicToResponses only checked gAAAA... prefix, dropping trc1:... without loss reporting.
		spec := routeSpec{
			slug:      tc.routeSlug,
			clientMdl: "claude-sonnet-4-5",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIResponses,
				Dialect:  tc.dialect,
			},
			validation: testkit.RequestValidationOptions{},
		}
		ex, err := NewExchange(body, Options{
			Route:       spec.route,
			ClientModel: spec.clientMdl,
			Runtime:     newDeterministicRuntime(),
		})
		require.NoError(t, err)
		newBytes, err := ex.UpstreamRequest()
		require.NoError(t, err)
		require.NotContains(t, string(newBytes), `"encrypted_content":"`)
		require.True(t, hasLossKind(ex.Losses(), ir.LossReplayTokenDropped))

		entry := testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
			Category:  testkit.DiffD7,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  spec.route.Upstream,
			Direction: testkit.DiffDirRequest,
			Fixture:   tc.fixture,
			Summary:   tc.summary,
		}
		verifyRequestLedgerAcceptance(t, entry, requestEvalContext{
			spec:        spec,
			fixturePath: tc.fixture,
			clientBody:  body,
			legacyBytes: legBytes,
			newBytes:    newBytes,
			newLosses:   ex.Losses(),
		}, registeredRules)
		acc.add(entry)
	}

	// 2. passback Messages upstream replays unsigned thinking blocks on tool turns.
	for _, pb := range []struct {
		routeSlug  string
		legacySlug string
		client     protocol.ProtocolID
		clientMdl  string
		fixture    string
		summary    string
	}{
		{
			routeSlug:  "responses_to_messages_passback",
			legacySlug: "responses_to_messages",
			client:     protocol.ProtocolOpenAIResponses,
			clientMdl:  "gpt-5",
			fixture:    "wire/openai_responses/request/reasoning_tool_replay.json",
			summary:    "Replays unsigned thinking blocks ahead of tool_use on passback Messages upstreams instead of dropping historical reasoning items.",
		},
		{
			routeSlug:  "chat_to_messages_passback",
			legacySlug: "chat_to_messages",
			client:     protocol.ProtocolOpenAIChatCompletions,
			clientMdl:  "gpt-4o",
			fixture:    "wire/openai_chat_completions/request/reasoning_tool_replay.json",
			summary:    "Replays Chat tool-turn reasoning_content as an unsigned thinking block ahead of tool_use on passback Messages upstreams instead of <thinking> text tags.",
		},
	} {
		reqFix := findRequestFixtureByPath(t, pb.client, pb.fixture)
		legBytes, _, _, legErr := legacyConvertRequest(pb.legacySlug, reqFix)
		require.NoError(t, legErr)

		spec := routeSpec{
			slug:      pb.routeSlug,
			clientMdl: pb.clientMdl,
			route: Route{
				Client:   pb.client,
				Upstream: protocol.ProtocolAnthropicMessages,
				Dialect: Dialect{
					Name:             "passback_kimi",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ReplayScheme:     "",
					ReasoningHistory: HistoryToolTurns,
					ToolNameMaxBytes: defaultMessagesToolNameMaxBytes,
				},
			},
			validation: testkit.RequestValidationOptions{
				StrictTopLevel: true,
				DialectRules:   []string{"passback"},
			},
		}
		ex, err := NewExchange(reqFix, Options{
			Route:       spec.route,
			ClientModel: spec.clientMdl,
			Runtime:     newDeterministicRuntime(),
		})
		require.NoError(t, err)
		newBytes, err := ex.UpstreamRequest()
		require.NoError(t, err)
		require.Contains(t, string(newBytes), `"type":"thinking"`)
		require.NotContains(t, string(newBytes), `"signature":`)
		require.NotEqual(t, string(legBytes), string(newBytes))

		entry := testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
			Category:  testkit.DiffD7,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  spec.route.Upstream,
			Direction: testkit.DiffDirRequest,
			Fixture:   pb.fixture,
			Summary:   pb.summary,
		}
		verifyRequestLedgerAcceptance(t, entry, requestEvalContext{
			spec:        spec,
			fixturePath: pb.fixture,
			clientBody:  reqFix,
			legacyBytes: legBytes,
			newBytes:    newBytes,
			newLosses:   ex.Losses(),
		}, registeredRules)
		acc.add(entry)
	}
}

// verifyCategoryD11DisabledThinkingCapabilities exercises section 6.2.4 D11
// capability-guarded disabled-thinking fallbacks on a recorded Claude Code
// request across target model profiles supporting "none" (GPT-5.4), "minimal"
// (GPT-5), active-only pure reasoning (o3), non-reasoning Chat (GPT-4o), and
// toggleable dual-protocol reasoning (DeepSeek V4 Pro). Verified D11 entries
// are appended onto acc after passing strict request and Q4 checks.
func verifyCategoryD11DisabledThinkingCapabilities(
	t *testing.T,
	acc *ledgerAccumulator,
	registeredRules map[string]bool,
) {
	t.Helper()

	const claudeFixture = "corpus/clients/claude-code/2.1.330/lab_text_bare/1.request.json"
	corpusReqs, err := testkit.CorpusRequests(protocol.ProtocolAnthropicMessages)
	require.NoError(t, err)
	var body []byte
	for _, fx := range corpusReqs {
		if fx.Path == claudeFixture {
			body = fx.Data
			break
		}
	}
	require.NotEmpty(t, body, "missing recorded fixture %s", claudeFixture)

	boolPtr := func(v bool) *bool { return &v }
	for _, tc := range []struct {
		routeSlug  string
		legacySlug string
		upstream   protocol.ProtocolID
		dialect    Dialect
		wantEffort string
		summary    string
	}{
		{
			routeSlug:  "messages_to_responses_gpt_5_4",
			legacySlug: "messages_to_responses",
			upstream:   protocol.ProtocolOpenAIResponses,
			dialect: Dialect{
				Name:         "openai_gpt_5_4",
				Tools:        ToolSupportAllResponses,
				ReplayScheme: ir.SchemeOpenAI,
				ProviderID:   101,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Efforts:       []string{"none", "low", "medium", "high", "xhigh"},
				},
			},
			wantEffort: "none",
			summary:    "Emits effort=none without summary on GPT-5.4 Responses when Messages thinking is explicitly disabled instead of legacy forced effort=medium and summary=auto.",
		},
		{
			routeSlug:  "messages_to_responses_gpt_5",
			legacySlug: "messages_to_responses",
			upstream:   protocol.ProtocolOpenAIResponses,
			dialect: Dialect{
				Name:            "openai_gpt_5",
				Tools:           ToolSupportAllResponses,
				ReplayScheme:    ir.SchemeOpenAI,
				ProviderID:      101,
				DropTemperature: true,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Efforts:       []string{"minimal", "low", "medium", "high"},
				},
			},
			wantEffort: "minimal",
			summary:    "Falls back to effort=minimal without summary on GPT-5 Responses when Messages thinking is disabled because GPT-5 omits none.",
		},
		{
			routeSlug:  "messages_to_responses_o3",
			legacySlug: "messages_to_responses",
			upstream:   protocol.ProtocolOpenAIResponses,
			dialect: Dialect{
				Name:            "openai_o3",
				Tools:           ToolSupportAllResponses,
				ReplayScheme:    ir.SchemeOpenAI,
				ProviderID:      101,
				DropTemperature: true,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Toggle:        false,
					Efforts:       []string{"low", "medium", "high"},
				},
			},
			wantEffort: "low",
			summary:    "Falls back to lowest supported tier effort=low without summary on pure-reasoning o3 Responses when Messages thinking is disabled.",
		},
		{
			routeSlug:  "messages_to_chat_gpt_5_4",
			legacySlug: "messages_to_chat",
			upstream:   protocol.ProtocolOpenAIChatCompletions,
			dialect: Dialect{
				Name:             "openai_gpt_5_4_chat",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Efforts:       []string{"none", "low", "medium", "high", "xhigh"},
				},
			},
			wantEffort: "none",
			summary:    "Emits reasoning_effort=none on GPT-5.4 Chat Completions when Messages thinking is explicitly disabled instead of legacy forced medium.",
		},
		{
			routeSlug:  "messages_to_chat_gpt_5",
			legacySlug: "messages_to_chat",
			upstream:   protocol.ProtocolOpenAIChatCompletions,
			dialect: Dialect{
				Name:             "openai_gpt_5_chat",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
				DropTemperature:  true,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Efforts:       []string{"minimal", "low", "medium", "high"},
				},
			},
			wantEffort: "minimal",
			summary:    "Falls back to reasoning_effort=minimal on GPT-5 Chat Completions when Messages thinking is disabled because GPT-5 omits none.",
		},
		{
			routeSlug:  "messages_to_chat_o3",
			legacySlug: "messages_to_chat",
			upstream:   protocol.ProtocolOpenAIChatCompletions,
			dialect: Dialect{
				Name:             "openai_o3_chat",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
				DropTemperature:  true,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Toggle:        false,
					Efforts:       []string{"low", "medium", "high"},
				},
			},
			wantEffort: "low",
			summary:    "Falls back to lowest supported tier reasoning_effort=low on pure-reasoning o3 Chat Completions when Messages thinking is disabled.",
		},
		{
			routeSlug:  "messages_to_chat_gpt_4o",
			legacySlug: "messages_to_chat",
			upstream:   protocol.ProtocolOpenAIChatCompletions,
			dialect: Dialect{
				Name:             "openai_gpt_4o_chat",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(false),
				},
			},
			wantEffort: "",
			summary:    "Omits reasoning_effort on non-reasoning GPT-4o Chat Completions when Messages thinking is disabled instead of legacy forced medium.",
		},
		{
			routeSlug:  "messages_to_chat_deepseek_v4_pro",
			legacySlug: "messages_to_chat",
			upstream:   protocol.ProtocolOpenAIChatCompletions,
			dialect: Dialect{
				Name:             "deepseek_v4_pro_chat",
				Tools:            ToolSupportFunction,
				ReasoningHistory: HistoryToolTurns,
				Reasoning: ReasoningCapabilities{
					ControlsKnown: true,
					Supported:     boolPtr(true),
					Toggle:        true,
					Efforts:       []string{"low", "high", "max"},
				},
			},
			wantEffort: "",
			summary:    "Omits reasoning_effort on toggleable DeepSeek V4 Pro Chat Completions lacking none/minimal when Messages thinking is disabled instead of legacy forced medium.",
		},
	} {
		legBytes, _, _, legErr := legacyConvertRequest(tc.legacySlug, body)
		require.NoError(t, legErr)

		spec := routeSpec{
			slug:      tc.routeSlug,
			clientMdl: "claude-sonnet-4-5",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: tc.upstream,
				Dialect:  tc.dialect,
			},
			validation: testkit.RequestValidationOptions{},
		}
		ex, exErr := NewExchange(body, Options{
			Route:       spec.route,
			ClientModel: spec.clientMdl,
			Runtime:     newDeterministicRuntime(),
		})
		require.NoError(t, exErr)
		newBytes, upErr := ex.UpstreamRequest()
		require.NoError(t, upErr)
		require.NotEqual(t, string(legBytes), string(newBytes))

		newIR, decErr := DecodeRequest(tc.upstream, newBytes)
		require.NoError(t, decErr)
		gotEffort := ""
		if newIR.Reasoning != nil {
			gotEffort = newIR.Reasoning.Effort
		}
		require.Equal(t, tc.wantEffort, gotEffort, "route=%s", tc.routeSlug)

		entry := testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
			Category:  testkit.DiffD11,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  spec.route.Upstream,
			Direction: testkit.DiffDirRequest,
			Fixture:   claudeFixture,
			Summary:   tc.summary,
		}
		verifyRequestLedgerAcceptance(t, entry, requestEvalContext{
			spec:        spec,
			fixturePath: claudeFixture,
			clientBody:  body,
			legacyBytes: legBytes,
			newBytes:    newBytes,
			newLosses:   ex.Losses(),
		}, registeredRules)
		acc.add(entry)
	}
}

// verifyRequestLedgerAcceptance executes the programmatic section 6.2.4
// acceptance check for a request-direction DiffLedgerEntry across categories
// D1, D2, D3, D4, D5, D7, D8, D9, D11, and D13. Unsupported request categories
// fail the test immediately so no unverified category enters diff_ledger.json.
func verifyRequestLedgerAcceptance(
	t *testing.T,
	entry testkit.DiffLedgerEntry,
	ctx requestEvalContext,
	registeredRules map[string]bool,
) {
	t.Helper()
	switch entry.Category {
	case testkit.DiffD1:
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D1 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)

	case testkit.DiffD2:
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D2 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)
		srcIR, err := DecodeRequest(ctx.spec.route.Client, ctx.clientBody)
		require.NoError(t, err)
		newIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.newBytes)
		require.NoError(t, err)
		if entry.Route == stage5ResponsesRouteSlug {
			// AdaptResponsesTools emits wire-level input[i] paths rather than IR message
			// coordinates; verify Law Q4 via NewExchange and exact Essence parity with newIR.
			ex, exErr := NewExchange(ctx.clientBody, Options{Route: ctx.spec.route, ClientModel: ctx.spec.clientMdl, Runtime: newDeterministicRuntime()})
			require.NoError(t, exErr)
			exBytes, exErr := ex.UpstreamRequest()
			require.NoError(t, exErr)
			exIR, exErr := DecodeRequest(ctx.spec.route.Upstream, exBytes)
			require.NoError(t, exErr)
			q4Diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(exIR), ex.Losses())
			require.NoError(t, q4Err)
			require.Empty(t, q4Diffs, "D2 acceptance failed Law Q4 on %s (%s): %s", entry.Fixture, entry.Route, testkit.FormatJSONDiff(q4Diffs))
			parDiffs, parErr := compareRequestEssence(ir.Essence(exIR), ir.Essence(newIR))
			require.NoError(t, parErr)
			require.Empty(t, parDiffs, "D2 Stage 5 AdaptResponsesTools Essence must match Exchange on %s: %s", entry.Fixture, testkit.FormatJSONDiff(parDiffs))
		} else {
			q4Diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(newIR), ctx.newLosses)
			require.NoError(t, q4Err)
			require.Empty(t, q4Diffs, "D2 acceptance failed Law Q4 on %s (%s): %s", entry.Fixture, entry.Route, testkit.FormatJSONDiff(q4Diffs))
		}

	case testkit.DiffD3:
		require.NotEmpty(t, strings.TrimSpace(entry.Reference), "D3 entry requires rule or spec reference on %s", entry.Fixture)
		requireValidD3Reference(t, entry.Reference, registeredRules)
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D3 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)

	case testkit.DiffD4:
		exA, err := NewExchange(ctx.clientBody, Options{Route: ctx.spec.route, ClientModel: ctx.spec.clientMdl, Runtime: DefaultRuntime()})
		require.NoError(t, err)
		bA, err := exA.UpstreamRequest()
		require.NoError(t, err)
		exB, err := NewExchange(ctx.clientBody, Options{Route: ctx.spec.route, ClientModel: ctx.spec.clientMdl, Runtime: DefaultRuntime()})
		require.NoError(t, err)
		bB, err := exB.UpstreamRequest()
		require.NoError(t, err)
		require.True(t, bytes.Equal(bA, bB), "D4 acceptance failed Law Q5 determinism on %s (%s)", entry.Fixture, entry.Route)

	case testkit.DiffD5:
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D5 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)
		require.True(t, hasLossKind(ctx.newLosses, ir.LossOpaqueItemDropped),
			"D5 acceptance requires opaque_item_dropped in Losses on %s", entry.Fixture)
		srcIR, err := DecodeRequest(ctx.spec.route.Client, ctx.clientBody)
		require.NoError(t, err)
		legIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.legacyBytes)
		require.NoError(t, err)
		newIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.newBytes)
		require.NoError(t, err)
		q4Diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(newIR), ctx.newLosses)
		require.NoError(t, q4Err)
		require.Empty(t, q4Diffs, "D5 acceptance failed Law Q4 on %s (%s): %s", entry.Fixture, entry.Route, testkit.FormatJSONDiff(q4Diffs))

		if ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent {
			strippedLegIR, removedOpaque := stripLegacyStringifiedOpaqueParts(srcIR, legIR)
			if removedOpaque > 0 {
				require.NotContains(t, string(ctx.newBytes), `"server_tool_use"`,
					"D5 forbids leaking raw Anthropic server_tool_use JSON into Gemini model text on %s", entry.Fixture)
				require.NotContains(t, string(ctx.newBytes), `"web_search_tool_result"`,
					"D5 forbids leaking raw Anthropic web_search_tool_result JSON into Gemini model text on %s", entry.Fixture)
				essDiffs, cmpErr := compareRequestEssence(ir.Essence(strippedLegIR), ir.Essence(newIR))
				require.NoError(t, cmpErr)
				require.Empty(t, essDiffs, "D5 acceptance requires identical non-OpaqueItem upstream Essence on %s: %s", entry.Fixture, testkit.FormatJSONDiff(essDiffs))
				break
			}
		}
		essDiffs, err := compareRequestEssence(ir.Essence(legIR), ir.Essence(newIR))
		require.NoError(t, err)
		require.Empty(t, essDiffs, "D5 acceptance requires identical upstream Essence on %s: %s", entry.Fixture, testkit.FormatJSONDiff(essDiffs))
		jsonDiffs, err := compareSemanticRequestJSON(ctx.spec.route.Upstream, ctx.legacyBytes, ctx.newBytes)
		require.NoError(t, err)
		require.Empty(t, jsonDiffs, "D5 acceptance requires identical semantic upstream JSON on %s: %s", entry.Fixture, testkit.FormatJSONDiff(jsonDiffs))

	case testkit.DiffD7:
		isPassbackUnsignedReplay := ctx.spec.route.Upstream == protocol.ProtocolAnthropicMessages &&
			ctx.spec.route.Dialect.ReasoningHistory == HistoryToolTurns &&
			ctx.spec.route.Dialect.ReplayScheme == ""
		isSameSchemeUnpackOnly := (entry.Route == "messages_to_responses" || entry.Route == "responses_to_messages") &&
			strings.HasSuffix(entry.Fixture, "reasoning_carrier_roundtrip.json")
		if isPassbackUnsignedReplay {
			require.Contains(t, string(ctx.newBytes), `"type":"thinking"`,
				"D7 passback acceptance requires unsigned thinking block on %s", entry.Fixture)
			require.NotContains(t, string(ctx.newBytes), `"signature":`,
				"D7 passback acceptance forbids signature on unsigned thinking block on %s", entry.Fixture)
			v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
			require.Empty(t, v, "D7 passback acceptance failed passback Messages validation on %s: %v", entry.Fixture, v)
		} else if isSameSchemeUnpackOnly {
			require.NotContains(t, string(ctx.newBytes), `"trc1:`,
				"D7 same-scheme carrier unpack must not leak trc1 envelope on %s", entry.Fixture)
			if entry.Route == "messages_to_responses" {
				require.Contains(t, string(ctx.newBytes), `"encrypted_content":"`,
					"D7 messages_to_responses carrier roundtrip must unpack raw encrypted_content on %s", entry.Fixture)
			} else {
				require.Contains(t, string(ctx.newBytes), `"signature":"`,
					"D7 responses_to_messages carrier roundtrip must unpack raw thinking signature on %s", entry.Fixture)
			}
		} else {
			require.NotContains(t, string(ctx.newBytes), `"trc1:`,
				"D7 request output must never leak sealed trc1 envelopes on %s (%s)", entry.Fixture, entry.Route)
			if entry.Route == "responses_to_gemini" && strings.HasSuffix(entry.Fixture, "reasoning_carrier_roundtrip.json") {
				require.Contains(t, string(ctx.newBytes), `"thought":true`,
					"D7 responses_to_gemini carrier roundtrip must unpack matching trc1:gemini thought block on %s", entry.Fixture)
				require.Contains(t, string(ctx.newBytes), `"thoughtSignature":"CpEBCocB_gem_roundtrip_sig_02"`,
					"D7 responses_to_gemini carrier roundtrip must restore raw Gemini thoughtSignature on %s", entry.Fixture)
			}
			require.True(t, hasLossKind(ctx.newLosses, ir.LossReplayTokenDropped),
				"D7 acceptance strictly requires ir.LossReplayTokenDropped whenever a continuity token is dropped on %s (%s): %v",
				entry.Fixture, entry.Route, ctx.newLosses)
		}
		// Verify legacy_history on the same client-to-upstream route passes strict target request validation.
		legHistFixtures, err := testkit.WireFixtures(ctx.spec.route.Client, testkit.FixtureRequest)
		require.NoError(t, err)
		for _, lf := range legHistFixtures {
			if lf.Scenario == "legacy_history" {
				lhEx, lhErr := NewExchange(lf.Data, Options{Route: ctx.spec.route, ClientModel: ctx.spec.clientMdl, Runtime: newDeterministicRuntime()})
				require.NoError(t, lhErr)
				lhBytes, lhErr := lhEx.UpstreamRequest()
				require.NoError(t, lhErr)
				lhViol := testkit.ValidateRequestRules(ctx.spec.route.Upstream, lhBytes, ctx.spec.validation)
				require.Empty(t, lhViol, "D7 acceptance requires legacy_history to pass strict validation on %s: %v", entry.Route, lhViol)
			}
		}

	case testkit.DiffD8:
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D8 request acceptance failed strict validation on %s (%s): %v", entry.Fixture, entry.Route, v)
		newTools, newCalls := extractUpstreamToolsAndCalls(t, ctx.spec.route.Upstream, ctx.newBytes)
		require.NotEmpty(t, newTools, "D8 request entry requires declared upstream tools on %s", entry.Fixture)
		for _, n := range newTools {
			require.True(t, isValidUpstreamToolIdentifier(ctx.spec.route.Upstream, n),
				"D8 declared tool %q violates %s identifier rules on %s", n, ctx.spec.route.Upstream, entry.Fixture)
		}
		for _, c := range newCalls {
			require.True(t, isValidUpstreamToolIdentifier(ctx.spec.route.Upstream, c.Name),
				"D8 historical call %q violates %s identifier rules on %s", c.Name, ctx.spec.route.Upstream, entry.Fixture)
		}

	case testkit.DiffD9:
		require.Equal(t, "responses_to_chat", entry.Route, "D9 applies only to responses_to_chat")
		dsViol := testkit.ValidateChatRequest(ctx.newBytes, testkit.RequestValidationOptions{
			DialectRules: []string{"deepseek-thinking"},
		})
		require.Empty(t, dsViol, "D9 acceptance failed deepseek-thinking rule on %s: %v", entry.Fixture, dsViol)
		require.Contains(t, string(ctx.newBytes), `"reasoning_content":"`, "D9 acceptance requires non-empty recalled reasoning_content on %s", entry.Fixture)

	case testkit.DiffD11:
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D11 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)
		srcIR, err := DecodeRequest(ctx.spec.route.Client, ctx.clientBody)
		require.NoError(t, err)
		newIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.newBytes)
		require.NoError(t, err)
		q4Diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(newIR), ctx.newLosses)
		require.NoError(t, q4Err)
		require.Empty(t, q4Diffs, "D11 acceptance failed Law Q4 on %s (%s): %s", entry.Fixture, entry.Route, testkit.FormatJSONDiff(q4Diffs))

		switch {
		case ctx.spec.route.Client == protocol.ProtocolAnthropicMessages &&
			(ctx.spec.route.Upstream == protocol.ProtocolOpenAIResponses ||
				ctx.spec.route.Upstream == protocol.ProtocolOpenAIChatCompletions):
			require.True(t, isMessagesThinkingDisabled(srcIR.Reasoning),
				"D11 Messages entry requires explicitly disabled thinking on %s (%s)", entry.Fixture, entry.Route)
			wantEffort := ""
			if !ctx.spec.route.Dialect.StripEffort {
				wantEffort = resolveDisabledThinkingEffort(ctx.spec.route.Dialect.Reasoning)
			}
			gotEffort := ""
			if newIR.Reasoning != nil {
				gotEffort = newIR.Reasoning.Effort
				require.Empty(t, newIR.Reasoning.Summary,
					"D11 disabled thinking must never request reasoning.summary on %s (%s)", entry.Fixture, entry.Route)
			}
			require.Equal(t, wantEffort, gotEffort,
				"D11 disabled thinking effort must match Dialect.Reasoning capability guard on %s (%s)", entry.Fixture, entry.Route)

		case ctx.spec.route.Client == protocol.ProtocolOpenAIChatCompletions &&
			(ctx.spec.route.Upstream == protocol.ProtocolOpenAIResponses ||
				ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent):
			require.NotContains(t, string(ctx.newBytes), "<thinking>",
				"D11 HistoryNone conversion must not inject <thinking> tags on %s", entry.Fixture)
			require.True(t, hasLossKind(ctx.newLosses, ir.LossReasoningTextDropped),
				"D11 HistoryNone conversion must record reasoning_text_dropped on %s", entry.Fixture)

		case ctx.spec.route.Client == protocol.ProtocolOpenAIResponses &&
			ctx.spec.route.Upstream == protocol.ProtocolAnthropicMessages:
			require.NotNil(t, srcIR.Reasoning, "D11 Responses-to-Messages entry requires source Reasoning on %s", entry.Fixture)
			require.NotEmpty(t, srcIR.Reasoning.Effort, "D11 Responses-to-Messages entry requires effort on %s", entry.Fixture)
			require.Nil(t, srcIR.Reasoning.BudgetTokens, "D11 Responses-to-Messages entry applies when source omits explicit BudgetTokens on %s", entry.Fixture)
			require.NotNil(t, newIR.Reasoning, "D11 Responses-to-Messages output must preserve Reasoning effort on %s", entry.Fixture)
			require.Equal(t, srcIR.Reasoning.Effort, newIR.Reasoning.Effort, "D11 Responses-to-Messages output must preserve effort on %s", entry.Fixture)
			require.Nil(t, newIR.Reasoning.BudgetTokens, "D11 Responses-to-Messages output must not fabricate BudgetTokens when unrequested on %s", entry.Fixture)

		default:
			t.Fatalf("unexpected D11 route combination %s -> %s on %s", ctx.spec.route.Client, ctx.spec.route.Upstream, entry.Fixture)
		}

	case testkit.DiffD13:
		require.Equal(t, testkit.DiffDirRequest, entry.Direction,
			"D13 applies exclusively to request entries (%s | %s)", entry.Route, entry.Fixture)
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D13 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)
		require.True(t, hasLossKind(ctx.newLosses, ir.LossClientMarkerDropped),
			"D13 acceptance requires client_marker_dropped in Losses on %s (%s)", entry.Fixture, entry.Route)
		require.Contains(t, string(ctx.legacyBytes), "x-anthropic-billing-header:",
			"D13 expects legacy conversion to have leaked x-anthropic-billing-header on %s (%s)", entry.Fixture, entry.Route)
		require.NotContains(t, string(ctx.newBytes), "x-anthropic-billing-header:",
			"D13 forbids x-anthropic-billing-header in outbound request on %s (%s)", entry.Fixture, entry.Route)
		srcIR, err := DecodeRequest(ctx.spec.route.Client, ctx.clientBody)
		require.NoError(t, err)
		newIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.newBytes)
		require.NoError(t, err)
		q4Diffs, q4Err := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(newIR), ctx.newLosses)
		require.NoError(t, q4Err)
		require.Empty(t, q4Diffs, "D13 acceptance failed Law Q4 on %s (%s): %s", entry.Fixture, entry.Route, testkit.FormatJSONDiff(q4Diffs))

		var wantSysTexts []string
		for _, p := range srcIR.System {
			if p.Kind == ir.PartText && !strings.HasPrefix(strings.TrimSpace(p.Text), "x-anthropic-billing-header:") {
				wantSysTexts = append(wantSysTexts, p.Text)
			}
		}
		var gotSysTexts []string
		for _, p := range newIR.System {
			if p.Kind == ir.PartText {
				gotSysTexts = append(gotSysTexts, p.Text)
			}
		}
		require.Equal(t, wantSysTexts, gotSysTexts,
			"D13 acceptance must preserve all non-marker system prompt blocks verbatim on %s (%s)", entry.Fixture, entry.Route)

	default:
		t.Fatalf("unsupported request diff category %q on %s (%s)", entry.Category, entry.Fixture, entry.Route)
	}
}

// diffStage1StreamsAndUsage runs stream differential verification, independent
// per-frame Semantic/Terminal flag validation plus aligned legacy flag
// comparison, and zero-tolerance TokenUsage parity across all six Stage 1 routes
// and all wire and recorded upstream stream fixtures.
func diffStage1StreamsAndUsage(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()

	for _, spec := range stage1Routes {
		wireStreams, err := testkit.WireFixtures(spec.route.Upstream, testkit.FixtureStream)
		require.NoError(t, err)
		corpusStreams, err := testkit.CorpusStreams(spec.route.Upstream)
		require.NoError(t, err)
		streams := append(slices.Clone(wireStreams), corpusStreams...)
		require.NotEmpty(t, streams)

		clientWireReqs, err := testkit.WireFixtures(spec.route.Client, testkit.FixtureRequest)
		require.NoError(t, err)
		reqByScenario := make(map[string][]byte, len(clientWireReqs))
		for _, cf := range clientWireReqs {
			reqByScenario[cf.Scenario] = cf.Data
		}

		for _, sFix := range streams {
			reqBytes, ok := reqByScenario[sFix.Scenario]
			if !ok {
				reqBytes = minimalClientRequest(spec.route.Client, true)
			}

			_, mapping, incUsage, legReqErr := legacyConvertRequest(spec.slug, reqBytes)
			require.NoError(t, legReqErr, "legacyConvertRequest(%s) for stream %s", spec.slug, sFix.Path)

			rawFrames, err := sFix.Frames()
			require.NoError(t, err)

			legFrames, err := legacyRunStream(spec.slug, spec.clientMdl, mapping, incUsage, rawFrames)
			require.NoError(t, err)

			ex, err := NewExchange(reqBytes, Options{
				Route:       spec.route,
				ClientModel: spec.clientMdl,
				Runtime:     newDeterministicRuntime(),
			})
			require.NoError(t, err)
			_, err = ex.UpstreamRequest()
			require.NoError(t, err)

			st := ex.Stream()
			var newFrames []sse.Frame
			for _, f := range rawFrames {
				batch, wErr := st.Write(f)
				require.NoError(t, wErr)
				newFrames = append(newFrames, batch...)
			}
			tail, cErr := st.Close(nil)
			require.NoError(t, cErr)
			newFrames = append(newFrames, tail...)

			// 1. Billing usage parity: strictly zero difference allowed across all streams.
			legUsage := legacyAccumulateUpstreamUsage(spec.route.Upstream, rawFrames)
			var newStreamUsage protocol.TokenUsage
			if st.Summary().Usage != nil {
				newStreamUsage = st.Summary().Usage.ToTokenUsage()
			}
			require.Equal(t, legUsage, newStreamUsage,
				"billing TokenUsage mismatch on Exchange.Stream (%s | %s)", spec.slug, sFix.Path)

			decUsage := decodeStandaloneUpstreamUsage(t, spec.route.Upstream, rawFrames)
			require.Equal(t, legUsage, decUsage,
				"billing TokenUsage mismatch on standalone StreamDecoder (%s | %s)", spec.route.Upstream, sFix.Path)

			// 2. New client stream must satisfy both strict client stream grammar AND
			// independent per-frame wire (Semantic, Terminal) flag rules on every frame.
			abnormal := sFix.Scenario == "stream_truncated" || sFix.Scenario == "stream_error_event"
			newViol := testkit.ValidateStreamGrammar(spec.route.Client, newFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})
			require.Empty(t, newViol, "new client stream failed grammar on %s (%s): %v", sFix.Path, spec.slug, newViol)
			verifyClientFrameOutputMeaning(t, spec.route.Client, newFrames, sFix.Path, spec.slug)

			legViol := testkit.ValidateStreamGrammar(spec.route.Client, legFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})

			ctx := streamEvalContext{
				spec:               spec,
				fixturePath:        sFix.Path,
				scenario:           sFix.Scenario,
				abnormal:           abnormal,
				clientIncludeUsage: ex.Info().IncludeUsage,
				legFrames:          legFrames,
				newFrames:          newFrames,
				newLosses:          ex.Losses(),
			}

			// 3. Compare accumulated client streams dimension-by-dimension on normal scenarios,
			// and verify strict Semantic/Terminal invariants across every output stream.
			if !abnormal {
				legResp, legDecErr := tryDecodeClientStream(spec.route.Client, legFrames)
				_, newResp := decodeRawStreamToResponse(t, spec.route.Client, formatSSEFrames(newFrames))
				ctx.legResp = legResp
				ctx.newResp = newResp
				verifyNewStreamFlagInvariants(t, ctx)

				evalStreamContentDiffs(t, acc, ctx, legViol, legDecErr)
			} else {
				verifyNewStreamFlagInvariants(t, ctx)
			}

			// 4. Compare per-frame (Semantic, Terminal) flag sequences and require explicit
			// ledger accounting on every frame or flag divergence.
			evalStreamFlagDiffs(t, acc, ctx, legViol)
		}
	}
}

// evalStreamContentDiffs compares accumulated Legacy and New client stream
// responses across independent dimensions: decode validity, stream grammar,
// continuity carriers, visible text and refusal, client-visible reasoning text,
// tool calls, Finish, and client-visible Usage. D6 carrier or usage-only D3
// entries never bypass zero-diff assertions on visible text, visible reasoning
// text, tool names, tool arguments, or finish reasons.
func evalStreamContentDiffs(
	t *testing.T,
	acc *ledgerAccumulator,
	ctx streamEvalContext,
	legViol []testkit.Violation,
	legDecErr error,
) {
	t.Helper()

	newRawSSE := string(formatSSEFrames(ctx.newFrames))
	legRawSSE := string(formatSSEFrames(ctx.legFrames))
	hasNewCarrier := strings.Contains(newRawSSE, `"trc1:`) && !strings.Contains(legRawSSE, `"trc1:`)

	var essDiffs []testkit.JSONDiffItem
	var nonCarrierNonToolEssDiffs []testkit.JSONDiffItem
	textEq := false
	reasoningEq := false
	toolsEq := false
	finEq := false
	usageEq := false
	if legDecErr == nil && ctx.legResp != nil {
		geminiUp := ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent
		normLeg := normalizeStreamResponseEssenceForRoute(ir.ResponseEssence(ctx.legResp), ctx.scenario == "tool_ids_missing", geminiUp)
		normNew := normalizeStreamResponseEssenceForRoute(ir.ResponseEssence(ctx.newResp), ctx.scenario == "tool_ids_missing", geminiUp)
		lBytes, err := testkit.MarshalDeterministicIndent(normLeg)
		require.NoError(t, err)
		nBytes, err := testkit.MarshalDeterministicIndent(normNew)
		require.NoError(t, err)
		essDiffs, err = testkit.JSONDiff(lBytes, nBytes)
		require.NoError(t, err)

		nonCarrierNonToolEssDiffs = filterNonCarrierNonToolStreamEssDiffs(essDiffs, ctx.legResp, ctx.newResp)
		textEq = extractVisibleText(ctx.legResp) == extractVisibleText(ctx.newResp) && len(nonCarrierNonToolEssDiffs) == 0
		reasoningEq = extractVisibleReasoningText(ctx.legResp) == extractVisibleReasoningText(ctx.newResp)
		toolsEq = equalVisibleToolCalls(
			extractVisibleToolCallsForRoute(ctx.legResp, ctx.scenario == "tool_ids_missing", geminiUp),
			extractVisibleToolCallsForRoute(ctx.newResp, ctx.scenario == "tool_ids_missing", geminiUp),
		)
		finEq = ctx.legResp.Finish == ctx.newResp.Finish
		usageEq = equalIRUsage(ctx.legResp.Usage, ctx.newResp.Usage)
	}

	if legDecErr == nil && len(legViol) == 0 && len(essDiffs) == 0 &&
		textEq && reasoningEq && toolsEq && finEq && usageEq && !hasNewCarrier {
		return
	}

	var matched []testkit.DiffLedgerEntry
	emit := func(cat testkit.DiffCategory, summary, ref string) {
		matched = append(matched, testkit.DiffLedgerEntry{
			Scope:     acc.scope,
			Category:  cat,
			Route:     ctx.spec.slug,
			Client:    ctx.spec.route.Client,
			Upstream:  ctx.spec.route.Upstream,
			Direction: testkit.DiffDirStream,
			Fixture:   ctx.fixturePath,
			Summary:   summary,
			Reference: ref,
		})
	}

	explainedDecErr := legDecErr == nil
	explainedGrammar := len(legViol) == 0
	explainedCarrier := !hasNewCarrier
	explainedText := textEq
	explainedReasoning := reasoningEq
	explainedTools := toolsEq
	explainedFinish := finEq
	explainedUsage := usageEq

	// 1. D6: cross-protocol trc1 carrier envelopes written to Messages or Responses clients.
	if hasNewCarrier {
		switch ctx.spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD6, "Seals Responses encrypted_content with provider_id=101 into a trc1:openai carrier inside Messages thinking.signature.", "")
			explainedCarrier = true
		case "messages_to_chat":
			emit(testkit.DiffD6, "Seals tokenless Chat reasoning_content into a trc1:plain carrier inside Messages thinking.signature instead of leaving signature empty.", "")
			explainedCarrier = true
		case "responses_to_messages":
			emit(testkit.DiffD6, "Seals Anthropic thinking.signature and redacted_thinking.data into trc1:anthropic carriers on Responses reasoning.encrypted_content.", "")
			explainedCarrier = true
		case "responses_to_chat":
			emit(testkit.DiffD6, "Seals tokenless Chat reasoning_content into a trc1:plain carrier on Responses reasoning.encrypted_content.", "")
			explainedCarrier = true
		case "messages_to_gemini":
			emit(testkit.DiffD6, "Seals Gemini thoughtSignature or tokenless thought summary into a trc1:gemini/trc1:plain carrier inside Messages thinking.signature instead of leaving signature empty.", "")
			explainedCarrier = true
		case "responses_to_gemini":
			emit(testkit.DiffD6, "Seals Gemini thoughtSignature or tokenless thought summary into a trc1:gemini/trc1:plain carrier on Responses reasoning.encrypted_content.", "")
			explainedCarrier = true
		case "antigravity_messages_claude":
			emit(testkit.DiffD6, "Seals Antigravity Claude thoughtSignature or tokenless thought summary into a trc1:antigravity_claude/trc1:plain carrier inside Messages thinking.signature instead of emitting bare signatures.", "")
			explainedCarrier = true
		case "antigravity_messages_gemini":
			emit(testkit.DiffD6, "Seals Antigravity Gemini thoughtSignature or tokenless thought summary into a trc1:gemini/trc1:plain carrier inside Messages thinking.signature instead of emitting bare signatures.", "")
			explainedCarrier = true
		case "antigravity_responses_claude":
			emit(testkit.DiffD6, "Seals Antigravity Claude thoughtSignature or tokenless thought summary into a trc1:antigravity_claude/trc1:plain carrier on Responses reasoning.encrypted_content.", "")
			explainedCarrier = true
		case "antigravity_responses_gemini":
			emit(testkit.DiffD6, "Seals Antigravity Gemini thoughtSignature or tokenless thought summary into a trc1:gemini/trc1:plain carrier on Responses reasoning.encrypted_content.", "")
			explainedCarrier = true
		}
	}

	legRules := collectGrammarRules(legViol)
	var d3Summaries []string
	var d3Refs []string
	addD3Cause := func(summary, ref string) {
		if summary != "" && !slices.Contains(d3Summaries, summary) {
			d3Summaries = append(d3Summaries, summary)
		}
		for part := range strings.SplitSeq(ref, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" && !slices.Contains(d3Refs, trimmed) {
				d3Refs = append(d3Refs, trimmed)
			}
		}
	}

	// 2. Independent usage-envelope, finish-status, and client stream grammar D3 checks
	// (exempt ONLY grammar/usage/finish unless a specific D3 defect corrupted tools/text).
	if ctx.spec.slug == "chat_to_responses" && !usageEq && legDecErr == nil {
		addD3Cause("Honors client stream_options.include_usage=false on Chat Completions streams instead of emitting an unsolicited trailing usage chunk.", refOpenAIChatSpec)
		explainedUsage = true
	}
	if (ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_chat" || ctx.spec.slug == "responses_to_gemini" ||
		ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini") && !usageEq && legDecErr == nil {
		usageRules := filterUsageGrammarRules(legRules)
		require.NotEmpty(t, usageRules, "Responses terminal usage detail D3 requires grammar violation rule on %s (%s)", ctx.fixturePath, ctx.spec.slug)
		addD3Cause("Populates mandatory Responses usage.input_tokens_details and usage.output_tokens_details (including reasoning_tokens) on terminal response envelopes.", strings.Join(usageRules, ", "))
		explainedUsage = true
	}
	if ctx.scenario == "refusal" && (ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_gemini" ||
		ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini") && !finEq && legDecErr == nil {
		refusalSummary := "Maps Anthropic stop_reason=refusal onto OpenAI Responses status=incomplete (incomplete_details.reason=content_filter) instead of status=completed."
		if ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent {
			refusalSummary = "Maps Gemini finishReason=SAFETY onto OpenAI Responses status=incomplete (incomplete_details.reason=content_filter) instead of status=completed."
		}
		addD3Cause(refusalSummary, refOpenAIResponsesSpec)
		explainedFinish = true
	}
	if ctx.scenario == "upstream_sse_quirks" && isStage4AntigravityRoute(ctx.spec.slug) {
		addD3Cause("Deduplicates cumulative repeated candidate text prefixes and replayed explicit-ID functionCall batches instead of duplicating prose and emitting duplicate tool call IDs.", refGeminiSpec)
		explainedText = true
		explainedTools = true
	}
	if (ctx.spec.slug == "antigravity_messages_claude" || ctx.spec.slug == "antigravity_messages_gemini") &&
		hasLegacyNonStandardMessagesToolSignature(ctx.legFrames) {
		addD3Cause("Omits non-standard signature field from Anthropic Messages tool_use content_block_start while retaining call-bound thoughtSignature in CallMemory.", refAnthropicSpec)
	}
	if legDecErr != nil {
		require.NotEmpty(t, legRules, "unparseable legacy stream must trigger grammar rules on %s (%s)", ctx.fixturePath, ctx.spec.slug)
		addD3Cause(fmt.Sprintf("Emits valid %s SSE stream whereas legacy stream failed grammar [%s] and decoding (%v).", ctx.spec.route.Client, strings.Join(legRules, ", "), legDecErr), strings.Join(legRules, ", "))
		explainedDecErr = true
		explainedGrammar = true
	} else if len(legRules) > 0 {
		if ctx.scenario == "tools_custom" && (ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses") {
			addD3Cause("Wraps free-form custom_tool_call input inside valid {\"input\":...} JSON arguments instead of raw non-JSON text.", strings.Join(legRules, ", "))
			explainedTools = true
			explainedText = true
			explainedFinish = true
			explainedGrammar = true
		} else if ctx.scenario == "upstream_sse_quirks" && ctx.spec.slug == "messages_to_responses" {
			require.Contains(t, legRules, "missing_message_id")
			addD3Cause("Normalizes bare Response SSE payloads and legacy response.done terminal events so message.id and streamed text survive.", strings.Join(legRules, ", "))
			explainedText = true
			explainedGrammar = true
		} else {
			addD3Cause(fmt.Sprintf("Emits spec-compliant %s SSE stream whereas legacy stream violated [%s].", ctx.spec.route.Client, strings.Join(legRules, ", ")), strings.Join(legRules, ", "))
			explainedGrammar = true
		}
	}
	if len(d3Summaries) > 0 {
		emit(testkit.DiffD3, strings.Join(d3Summaries, " "), strings.Join(d3Refs, ", "))
	}

	// 3. Chained and single-hop D2 preservation plus D5 foreign OpaqueItem stream drop.
	if ctx.scenario == "refusal" && ctx.spec.slug == "chat_to_messages" {
		emit(testkit.DiffD2, "Direct Chat-to-Messages stream conversion preserves finish_reason=content_filter for Anthropic refusal stops instead of losing it across the intermediate Responses hop.", "")
		explainedFinish = true
	}
	if ctx.scenario == "refusal" && (ctx.spec.slug == "messages_to_gemini" || ctx.spec.slug == "chat_to_gemini" ||
		ctx.spec.slug == "antigravity_messages_claude" || ctx.spec.slug == "antigravity_messages_gemini" ||
		ctx.spec.slug == "antigravity_chat_claude" || ctx.spec.slug == "antigravity_chat_gemini") {
		emit(testkit.DiffD2, "Preserves Gemini SAFETY content-filter stop reason as client refusal/content_filter instead of collapsing safety blocks into normal end_turn/stop.", "")
		explainedFinish = true
	}
	if ctx.scenario == "refusal" && ctx.spec.route.Upstream != protocol.ProtocolGeminiGenerateContent &&
		ctx.spec.slug != "chat_to_messages" && ctx.spec.slug != "responses_to_messages" {
		emit(testkit.DiffD2, "Preserves streamed assistant refusal content and content_filter/refusal finish reason instead of dropping refusal blocks into an empty stop turn.", "")
		explainedText = true
		explainedFinish = true
	}
	if (ctx.spec.slug == "chat_to_gemini" || ctx.spec.slug == "antigravity_chat_claude" || ctx.spec.slug == "antigravity_chat_gemini" ||
		ctx.spec.slug == "antigravity_messages_claude" || ctx.spec.slug == "antigravity_messages_gemini") && !usageEq && legDecErr == nil &&
		ctx.legResp != nil && ctx.newResp != nil && ctx.legResp.Usage != nil && ctx.newResp.Usage != nil &&
		ctx.legResp.Usage.ToTokenUsage() == ctx.newResp.Usage.ToTokenUsage() {
		if ctx.spec.route.Client == protocol.ProtocolOpenAIChatCompletions && ctx.legResp.Usage.Reasoning == 0 && ctx.newResp.Usage.Reasoning > 0 {
			emit(testkit.DiffD2, "Direct Chat stream conversion preserves Gemini thoughtsTokenCount inside completion_tokens_details.reasoning_tokens instead of losing it across intermediate Messages/Responses chaining.", "")
			explainedUsage = true
		}
	}
	if ctx.scenario == "tools_hosted_search" && ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent {
		if isStage4AntigravityRoute(ctx.spec.slug) {
			if !textEq {
				emit(testkit.DiffD2, "Coalesces Gemini groundingMetadata footer onto the active assistant text part and populates structured url_citation annotations instead of splitting grounding into an unannotated trailing block.", "")
				explainedText = true
			}
		} else {
			emit(testkit.DiffD2, "Preserves Gemini groundingMetadata web search queries, Markdown Sources footer, and url_citation annotations instead of dropping grounded citations in legacy NativeGemini streams.", "")
			explainedText = true
		}
	}
	if (ctx.scenario == "tools_namespace" || ctx.scenario == "tools_search") &&
		(ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses") {
		emit(testkit.DiffD2, "Flattens cross-protocol Responses tool namespaces and lowers tool_search_call into callable tool_search invocations instead of stripping namespaces or dropping tool_search_call.", "")
		explainedTools = true
		explainedText = true
		explainedFinish = true
	}
	if ctx.scenario == "tools_hosted_search" && ctx.spec.slug == "messages_to_responses" {
		emit(testkit.DiffD5, "Drops foreign OpenAI web_search_call stream item as OpaqueItem with opaque_item_dropped instead of synthesizing empty server_tool_use and web_search_tool_result blocks.", "")
		explainedText = true
	}
	if ctx.scenario == "upstream_sse_quirks" && ctx.spec.slug == "chat_to_responses" {
		emit(testkit.DiffD2, "Recovers assistant text from unannounced response.output_item.done and legacy response.done events instead of emitting an empty Chat stream.", "")
		explainedText = true
	}

	require.NotEmpty(t, matched,
		"uncategorized stream diff on %s | %s:\nessDiffs=%s\nfinEq=%v usageEq=%v",
		ctx.spec.slug, ctx.fixturePath, testkit.FormatJSONDiff(essDiffs), finEq, usageEq)

	// Enforce section 6.2.4 zero-diff invariants on every dimension not explicitly exempted above!
	require.True(t, explainedDecErr, "unexplained legacy stream decode error on %s (%s): %v", ctx.fixturePath, ctx.spec.slug, legDecErr)
	require.True(t, explainedGrammar, "unexplained legacy stream grammar violation on %s (%s): %v", ctx.fixturePath, ctx.spec.slug, legViol)
	require.True(t, explainedCarrier, "unexplained continuity carrier diff on %s (%s)", ctx.fixturePath, ctx.spec.slug)
	if legDecErr == nil && ctx.legResp != nil {
		geminiUp := ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent
		if !reasoningEq {
			require.True(t, explainedReasoning,
				"client-visible reasoning text differed outside D1..D3 on %s (%s):\nlegReasoning=%q\nnewReasoning=%q",
				ctx.fixturePath, ctx.spec.slug, extractVisibleReasoningText(ctx.legResp), extractVisibleReasoningText(ctx.newResp))
		}
		if !textEq {
			require.True(t, explainedText,
				"client-visible text/reasoning part Essence differed without exemption on %s (%s):\nlegText=%q\nnewText=%q\nlegReasoning=%q\nnewReasoning=%q\nessDiffs=%s",
				ctx.fixturePath, ctx.spec.slug,
				extractVisibleText(ctx.legResp), extractVisibleText(ctx.newResp),
				extractVisibleReasoningText(ctx.legResp), extractVisibleReasoningText(ctx.newResp),
				testkit.FormatJSONDiff(nonCarrierNonToolEssDiffs))
		}
		if !toolsEq {
			require.True(t, explainedTools,
				"client-visible tool calls differed without exemption on %s (%s):\nleg=%+v\nnew=%+v",
				ctx.fixturePath, ctx.spec.slug,
				extractVisibleToolCallsForRoute(ctx.legResp, ctx.scenario == "tool_ids_missing", geminiUp),
				extractVisibleToolCallsForRoute(ctx.newResp, ctx.scenario == "tool_ids_missing", geminiUp))
		}
		if !finEq {
			require.True(t, explainedFinish,
				"client-visible Finish differed without exemption on %s (%s): leg=%+v new=%+v",
				ctx.fixturePath, ctx.spec.slug, ctx.legResp.Finish, ctx.newResp.Finish)
		}
		if !usageEq {
			require.True(t, explainedUsage,
				"client-visible Usage differed without exemption on %s (%s): leg=%+v new=%+v",
				ctx.fixturePath, ctx.spec.slug, ctx.legResp.Usage, ctx.newResp.Usage)
		}
	}

	for _, entry := range matched {
		verifyStreamLedgerAcceptance(t, entry, ctx)
		acc.add(entry)
	}
}

// evalStreamFlagDiffs compares per-frame role and (Semantic, Terminal) flag
// sequences between legacy CompatOutputMeaning or Antigravity observedSink
// classifiers and convert/output_meaning.go. Per section 6.2.4, stream_flags
// ledger entries must belong exclusively to D3 or D12, and shared frame flags
// must match 1-to-1 after authorized alignment.
func evalStreamFlagDiffs(
	t *testing.T,
	acc *ledgerAccumulator,
	ctx streamEvalContext,
	legViol []testkit.Violation,
) {
	t.Helper()

	legSeq := formatFrameFlagSequence(ctx.legFrames)
	newSeq := formatFrameFlagSequence(ctx.newFrames)
	legDetailed := formatDetailedFrameFlagSequence(ctx.spec.route.Client, ctx.legFrames)
	newDetailed := formatDetailedFrameFlagSequence(ctx.spec.route.Client, ctx.newFrames)
	if legSeq == newSeq && legDetailed == newDetailed {
		return
	}

	var matched []testkit.DiffLedgerEntry
	emitFlagEntry := func(cat testkit.DiffCategory, summary, ref string) {
		matched = append(matched, testkit.DiffLedgerEntry{
			Scope:     acc.scope,
			Category:  cat,
			Route:     ctx.spec.slug,
			Client:    ctx.spec.route.Client,
			Upstream:  ctx.spec.route.Upstream,
			Direction: testkit.DiffDirStreamFlags,
			Fixture:   ctx.fixturePath,
			Summary:   summary,
			Reference: ref,
		})
	}

	legFlagBugs := findWireFrameFlagMismatches(ctx.spec.route.Client, ctx.legFrames)
	structuralGrammarRules := filterStructuralStreamGrammarRules(collectGrammarRules(legViol))

	plan := streamFlagAlignmentPlan{
		d3FlagBug:           len(legFlagBugs) > 0,
		d3AbnormalLifecycle: ctx.abnormal && len(structuralGrammarRules) > 0,
		d3AbnormalMissingError: ctx.abnormal &&
			!hasWireErrorFrame(ctx.spec.route.Client, ctx.legFrames) &&
			hasWireErrorFrame(ctx.spec.route.Client, ctx.newFrames),
		d3SummaryPartLifecycle: !ctx.abnormal &&
			(ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_gemini" ||
				ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini") &&
			slices.Contains(structuralGrammarRules, "summary_index_mismatch"),
		d3UnannouncedServerToolDelta: !ctx.abnormal && ctx.spec.slug == "responses_to_messages" &&
			slices.Contains(structuralGrammarRules, "invalid_output_index"),
		d3CustomToolWrap: !ctx.abnormal && ctx.scenario == "tools_custom" &&
			(ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses") &&
			(slices.Contains(structuralGrammarRules, "invalid_tool_input_json") ||
				slices.Contains(structuralGrammarRules, "invalid_tool_arguments_json")),
		d3QuirkOneShotItem: !ctx.abnormal && ctx.scenario == "upstream_sse_quirks" &&
			ctx.spec.slug == "messages_to_responses" &&
			slices.Contains(structuralGrammarRules, "missing_message_id"),
		d3IncludeUsage: ctx.spec.slug == "chat_to_responses" && !ctx.abnormal &&
			!ctx.clientIncludeUsage && hasLegacyChatUsageOnlyFrame(ctx.legFrames),
		d3MissingInProgress: !ctx.abnormal &&
			(ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_chat" || ctx.spec.slug == "responses_to_gemini" ||
				ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini") &&
			!hasWireEvent(ctx.legFrames, "response.in_progress") &&
			hasWireEvent(ctx.newFrames, "response.in_progress"),
		d3IncompleteLabel: !ctx.abnormal &&
			(ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_chat" || ctx.spec.slug == "responses_to_gemini" ||
				ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini") &&
			hasWireEvent(ctx.legFrames, "response.completed") &&
			hasWireEvent(ctx.newFrames, "response.incomplete"),
		d3EmptyToolArgs: !ctx.abnormal && ctx.scenario == "tool_args_empty" &&
			(ctx.spec.slug == "chat_to_messages" || ctx.spec.slug == "chat_to_responses" ||
				ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_chat" ||
				ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini" ||
				ctx.spec.slug == "antigravity_chat_claude" || ctx.spec.slug == "antigravity_chat_gemini"),
		d3AntigravityEmptyThinkDelta: !ctx.abnormal && isStage4AntigravityRoute(ctx.spec.slug) &&
			hasEmptyMessagesThinkingDeltaFrame(ctx.legFrames),
		d3AntigravityQuirkDupReplay: !ctx.abnormal && isStage4AntigravityRoute(ctx.spec.slug) &&
			ctx.scenario == "upstream_sse_quirks",
		d12RefusalStream: !ctx.abnormal && ctx.scenario == "refusal" &&
			ctx.spec.route.Upstream != protocol.ProtocolGeminiGenerateContent &&
			ctx.spec.slug != "chat_to_messages" && ctx.spec.slug != "responses_to_messages",
		d12StreamSearchTool: !ctx.abnormal && ctx.scenario == "tools_search" &&
			(ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses"),
		d12HostedSearchOpaque: !ctx.abnormal && ctx.scenario == "tools_hosted_search" &&
			ctx.spec.slug == "messages_to_responses",
		d12ChatResponsesQuirks: !ctx.abnormal && ctx.scenario == "upstream_sse_quirks" &&
			ctx.spec.slug == "chat_to_responses",
		d12LiveToolInputDeltas: !ctx.abnormal &&
			ctx.spec.slug == "messages_to_chat" &&
			hasMessagesToolUseDeltaCountDiff(ctx.legFrames, ctx.newFrames),
		d12PlainSignatureDelta: !ctx.abnormal &&
			(ctx.spec.slug == "messages_to_chat" || ctx.spec.slug == "messages_to_gemini" ||
				ctx.spec.slug == "antigravity_messages_claude" || ctx.spec.slug == "antigravity_messages_gemini") &&
			countWireFrameRole(ctx.spec.route.Client, ctx.legFrames, "content_block_delta:signature_delta") == 0 &&
			countCarrierSignatureDeltas(ctx.newFrames, ir.SchemePlain) > 0,
		d12RedactedCarrierItem: !ctx.abnormal && ctx.spec.slug == "responses_to_messages" &&
			countRedactedAnthropicCarrierItems(ctx.legFrames) == 0 &&
			countRedactedAnthropicCarrierItems(ctx.newFrames) > 0,
		d12SequentialItemClosure: !ctx.abnormal && ctx.spec.slug == "responses_to_chat" &&
			hasInterleavedResponsesOutputIndices(ctx.legFrames),
		d12GroundingSourcesFooter: !ctx.abnormal && ctx.scenario == "tools_hosted_search" &&
			ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent &&
			!isStage4AntigravityRoute(ctx.spec.slug) &&
			countGroundingSourcesDeltas(ctx.spec.route.Client, ctx.newFrames) > 0,
		d12AntigravityGroundingMerge: !ctx.abnormal && ctx.scenario == "tools_hosted_search" &&
			isStage4AntigravityRoute(ctx.spec.slug),
		d12OmittedArgsInputDelta: !ctx.abnormal &&
			(ctx.spec.slug == "messages_to_gemini" ||
				ctx.spec.slug == "antigravity_messages_claude" ||
				ctx.spec.slug == "antigravity_messages_gemini") &&
			ctx.scenario == "tool_args_empty" &&
			hasMessagesToolUseDeltaCountDiff(ctx.legFrames, ctx.newFrames),
		d12GeminiSignatureDelta: !ctx.abnormal &&
			ctx.spec.slug == "messages_to_gemini" &&
			countWireFrameRole(ctx.spec.route.Client, ctx.legFrames, "content_block_delta:signature_delta") == 0 &&
			countCarrierSignatureDeltas(ctx.newFrames, ir.SchemeGemini) > 0,
		d12AntigravityReasoningItem: !ctx.abnormal &&
			(ctx.spec.slug == "antigravity_responses_claude" || ctx.spec.slug == "antigravity_responses_gemini") &&
			hasCarrierOnlyResponsesReasoningItem(ctx.newFrames) &&
			!hasCarrierOnlyResponsesReasoningItem(ctx.legFrames),
	}

	if !ctx.abnormal && len(structuralGrammarRules) > 0 {
		require.True(t,
			plan.d3SummaryPartLifecycle || plan.d3UnannouncedServerToolDelta ||
				plan.d3CustomToolWrap || plan.d3QuirkOneShotItem ||
				plan.d3AntigravityEmptyThinkDelta || plan.d3AntigravityQuirkDupReplay,
			"unhandled normal-stream structural grammar rule %v on %s (%s)",
			structuralGrammarRules, ctx.fixturePath, ctx.spec.slug)
	}

	var d3Summaries []string
	var d3Refs []string
	addD3 := func(summary, ref string) {
		if summary != "" && !slices.Contains(d3Summaries, summary) {
			d3Summaries = append(d3Summaries, summary)
		}
		for part := range strings.SplitSeq(ref, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" && !slices.Contains(d3Refs, trimmed) {
				d3Refs = append(d3Refs, trimmed)
			}
		}
	}

	if plan.d3FlagBug {
		addD3(
			fmt.Sprintf("Computes exact client Semantic/Terminal frame flags whereas legacy CompatOutputMeaning misflagged [%s].", strings.Join(legFlagBugs, "; ")),
			selectProtocolSpecRef(ctx.spec.route.Client),
		)
	}
	if plan.d3AbnormalLifecycle {
		addD3(
			fmt.Sprintf("Emits spec-compliant %s stream lifecycle frames on fault termination whereas legacy stream violated [%s].", ctx.spec.route.Client, strings.Join(structuralGrammarRules, ", ")),
			strings.Join(structuralGrammarRules, ", "),
		)
	}
	if plan.d3AbnormalMissingError {
		addD3(
			fmt.Sprintf("Emits a terminal %s error frame on upstream stream fault whereas legacy stream closed with a normal completion frame.", ctx.spec.route.Client),
			selectProtocolSpecRef(ctx.spec.route.Client),
		)
	}
	if plan.d3SummaryPartLifecycle {
		addD3(
			"Wraps OpenAI Responses reasoning summary deltas inside reasoning_summary_part.added and reasoning_summary_part.done lifecycle frames whereas legacy stream violated [summary_index_mismatch].",
			"summary_index_mismatch",
		)
	}
	if plan.d3UnannouncedServerToolDelta {
		addD3(
			"Drops foreign Anthropic server_tool_use blocks cleanly instead of emitting unannounced function_call_arguments.delta frames that violated [invalid_output_index].",
			"invalid_output_index",
		)
	}
	if plan.d3CustomToolWrap {
		addD3(
			fmt.Sprintf("Wraps free-form custom_tool_call input into a single valid {\"input\":...} JSON delta frame instead of streaming raw non-JSON text chunks that violated [%s].", strings.Join(structuralGrammarRules, ", ")),
			strings.Join(structuralGrammarRules, ", "),
		)
	}
	if plan.d3QuirkOneShotItem {
		addD3(
			"Normalizes bare response.created IDs and recovers unannounced response.output_item.done text blocks whereas legacy stream violated [missing_message_id].",
			"missing_message_id",
		)
	}
	if plan.d3IncludeUsage {
		addD3(
			"Omits unsolicited trailing usage chunk frame when client stream_options.include_usage=false.",
			refOpenAIChatSpec,
		)
	}
	if plan.d3MissingInProgress {
		addD3(
			"Emits mandatory OpenAI Responses response.in_progress(Semantic=false,Terminal=false) lifecycle frame after response.created whereas legacy stream omitted response.in_progress.",
			refOpenAIResponsesSpec,
		)
	}
	if plan.d3IncompleteLabel {
		addD3(
			"Emits terminal response.incomplete(Semantic=false,Terminal=true) event on length or content_filter stops instead of response.completed.",
			refOpenAIResponsesSpec,
		)
	}
	if plan.d3EmptyToolArgs {
		ruleRef := "CHAT-TOOL-ARGS-JSON"
		if ctx.spec.route.Client == protocol.ProtocolOpenAIResponses {
			ruleRef = "RSP-TOOL-NAME"
		}
		addD3(
			"Flushes valid \"{}\" JSON argument delta on completed parameterless function calls instead of leaving streamed arguments as empty non-JSON \"\".",
			ruleRef,
		)
	}
	if plan.d3AntigravityEmptyThinkDelta {
		addD3(
			"Omits empty thinking_delta(\"\") frames before signature_delta on signature-only thinking blocks.",
			refAnthropicSpec,
		)
	}
	if plan.d3AntigravityQuirkDupReplay {
		addD3(
			"Deduplicates cumulative candidate text prefixes and replayed explicit-ID functionCall batches instead of emitting duplicate text and tool-call frames.",
			refGeminiSpec,
		)
	}
	if len(d3Summaries) > 0 {
		emitFlagEntry(testkit.DiffD3, strings.Join(d3Summaries, " "), strings.Join(d3Refs, ", "))
	}

	var d12Summaries []string
	addD12 := func(summary string) {
		if summary != "" && !slices.Contains(d12Summaries, summary) {
			d12Summaries = append(d12Summaries, summary)
		}
	}
	if plan.d12RefusalStream {
		addD12("Emits semantic refusal content frames instead of dropping streamed refusal blocks.")
	}
	if plan.d12StreamSearchTool {
		addD12("Emits lowered tool_search call frames instead of dropping cross-protocol tool_search_call items.")
	}
	if plan.d12HostedSearchOpaque {
		addD12("Omits foreign hosted web_search_call frames dropped as OpaqueItem instead of synthesizing empty server_tool_use and web_search_tool_result blocks.")
	}
	if plan.d12ChatResponsesQuirks {
		addD12("Emits Chat content frames recovered from unannounced response.output_item.done text items.")
	}
	if plan.d12LiveToolInputDeltas {
		addD12("Streams input_json_delta(Semantic=true,Terminal=false) frames live as upstream Chat tool_calls arrive instead of buffering until EOF.")
	}
	if plan.d12PlainSignatureDelta {
		addD12("Emits a trc1:plain continuity signature_delta(Semantic=true,Terminal=false) frame before closing tokenless thinking blocks.")
	}
	if plan.d12RedactedCarrierItem {
		addD12("Emits summary-less reasoning output_item.added/done frames carrying a redacted trc1:anthropic continuity carrier.")
	}
	if plan.d12SequentialItemClosure {
		addD12("Closes the active output_index item sequentially via ir.Sequencer before opening the next output_index item.")
	}
	if plan.d12GroundingSourcesFooter {
		addD12("Appends a semantic text delta frame carrying the Markdown Sources footer rendered from Gemini groundingMetadata.")
	}
	if plan.d12OmittedArgsInputDelta {
		addD12("Flushes a canonical input_json_delta(\"{}\")(Semantic=true,Terminal=false) frame before closing Gemini functionCall blocks that omitted args.")
	}
	if plan.d12GeminiSignatureDelta {
		addD12("Emits a trc1:gemini continuity signature_delta(Semantic=true,Terminal=false) frame before closing signed Gemini thinking blocks.")
	}
	if plan.d12AntigravityReasoningItem {
		addD12("Emits summary-less reasoning output_item.added/done frames carrying a trc1 continuity carrier on Responses streams whereas legacy AnthropicEventToResponsesEvents dropped signature-only thinking blocks.")
	}
	if plan.d12AntigravityGroundingMerge {
		addD12("Appends Gemini groundingMetadata footer onto the open assistant text block instead of closing and opening a second text block.")
	}
	if len(d12Summaries) > 0 {
		emitFlagEntry(testkit.DiffD12, strings.Join(d12Summaries, " "), "")
	}

	require.NotEmpty(t, matched,
		"unaccounted stream_flags divergence on %s | %s:\nleg=%s\nnew=%s",
		ctx.spec.slug, ctx.fixturePath, legDetailed, newDetailed)

	ctx.flagPlan = plan
	verifyNewStreamFlagInvariants(t, ctx)
	// Align corresponding frames using ONLY the exact D3 and D12 flags above,
	// verifying zero residual mismatch across all remaining shared frames!
	assertAlignedFrameFlagsMatch(t, ctx, plan)

	for _, entry := range matched {
		verifyStreamLedgerAcceptance(t, entry, ctx)
		acc.add(entry)
	}
}

// verifyStreamLedgerAcceptance executes programmatic section 6.2.4 acceptance
// checks for stream and stream_flags DiffLedgerEntry records across D1, D2, D3,
// D5, D6, and D12. Any client stream grammar failure, flag invariant violation,
// or unsupported category fails the test immediately.
func verifyStreamLedgerAcceptance(t *testing.T, entry testkit.DiffLedgerEntry, ctx streamEvalContext) {
	t.Helper()
	// Same-protocol pass-through preserves upstream_sse_quirks.sse wire bytes
	// verbatim rather than re-encoding through IR; all other streams must pass
	// strict client stream grammar validation.
	if ctx.spec.slug != stage5ResponsesRouteSlug || ctx.scenario != "upstream_sse_quirks" {
		viol := testkit.ValidateStreamGrammar(ctx.spec.route.Client, ctx.newFrames, testkit.GrammarOptions{AllowAbnormal: ctx.abnormal})
		require.Empty(t, viol, "%s acceptance failed client stream grammar on %s (%s): %v",
			entry.Category, entry.Fixture, entry.Route, viol)
	}
	verifyNewStreamFlagInvariants(t, ctx)
	if entry.Direction == testkit.DiffDirStreamFlags {
		require.Contains(t, []testkit.DiffCategory{testkit.DiffD3, testkit.DiffD12}, entry.Category,
			"stream_flags entries must belong to D3 or D12 per section 6.2.4 (%s | %s)", entry.Route, entry.Fixture)
	}

	switch entry.Category {
	case testkit.DiffD1:
		require.NotEmpty(t, ctx.newFrames)

	case testkit.DiffD2:
		require.NotEmpty(t, ctx.newFrames)
		if ctx.legResp != nil && ctx.newResp != nil {
			require.Equal(t, extractVisibleReasoningText(ctx.legResp), extractVisibleReasoningText(ctx.newResp),
				"D2 stream entry must preserve client-visible reasoning text on %s (%s)", entry.Fixture, entry.Route)
			if ctx.spec.slug != "chat_to_responses" || ctx.clientIncludeUsage {
				var legTokUsage, newTokUsage protocol.TokenUsage
				if ctx.legResp.Usage != nil {
					legTokUsage = ctx.legResp.Usage.ToTokenUsage()
				}
				if ctx.newResp.Usage != nil {
					newTokUsage = ctx.newResp.Usage.ToTokenUsage()
				}
				require.Equal(t, legTokUsage, newTokUsage,
					"D2 stream entry must preserve client-visible token usage on %s (%s)", entry.Fixture, entry.Route)
			}
		}

	case testkit.DiffD3:
		require.NotEmpty(t, strings.TrimSpace(entry.Reference), "D3 stream entry requires rule or spec reference on %s", entry.Fixture)
		requireValidD3StreamReference(t, entry.Reference)

	case testkit.DiffD5:
		geminiUp := ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent
		require.True(t, hasLossKind(ctx.newLosses, ir.LossOpaqueItemDropped),
			"D5 stream acceptance requires opaque_item_dropped in Losses on %s (%s)", entry.Fixture, entry.Route)
		if ctx.legResp != nil && ctx.newResp != nil {
			require.Equal(t, extractVisibleText(ctx.legResp), extractVisibleText(ctx.newResp),
				"D5 stream acceptance must preserve client-visible text on %s (%s)", entry.Fixture, entry.Route)
			require.Equal(t, extractVisibleReasoningText(ctx.legResp), extractVisibleReasoningText(ctx.newResp),
				"D5 stream acceptance must preserve client-visible reasoning text on %s (%s)", entry.Fixture, entry.Route)
			require.Empty(t, filterNonCarrierNonToolStreamEssDiffs(nil, stripOpaqueStreamParts(ctx.legResp), stripOpaqueStreamParts(ctx.newResp)),
				"D5 stream acceptance must preserve all non-opaque response parts on %s (%s)", entry.Fixture, entry.Route)
			require.Equal(t, extractVisibleToolCallsForRoute(ctx.legResp, ctx.scenario == "tool_ids_missing", geminiUp),
				extractVisibleToolCallsForRoute(ctx.newResp, ctx.scenario == "tool_ids_missing", geminiUp),
				"D5 stream acceptance must preserve client-visible tool calls on %s (%s)", entry.Fixture, entry.Route)
			require.Equal(t, ctx.legResp.Finish, ctx.newResp.Finish,
				"D5 stream acceptance must preserve Finish on %s (%s)", entry.Fixture, entry.Route)
			require.True(t, equalIRUsage(ctx.legResp.Usage, ctx.newResp.Usage),
				"D5 stream acceptance must preserve client-visible Usage on %s (%s)", entry.Fixture, entry.Route)
		}

	case testkit.DiffD6:
		geminiUp := ctx.spec.route.Upstream == protocol.ProtocolGeminiGenerateContent
		raw := string(formatSSEFrames(ctx.newFrames))
		require.Contains(t, raw, `"trc1:`, "D6 stream entry must carry a trc1 carrier envelope on %s", entry.Fixture)
		// Client-visible text, client-visible reasoning text, tool calls, and usage must match legacy.
		if ctx.legResp != nil && ctx.newResp != nil {
			require.Equal(t, extractVisibleText(ctx.legResp), extractVisibleText(ctx.newResp),
				"D6 must preserve client-visible text on %s (%s)", entry.Fixture, entry.Route)
			require.Equal(t, extractVisibleReasoningText(ctx.legResp), extractVisibleReasoningText(ctx.newResp),
				"D6 must preserve client-visible reasoning text on %s (%s)", entry.Fixture, entry.Route)
			require.Empty(t, filterNonCarrierNonToolStreamEssDiffs(nil, ctx.legResp, ctx.newResp),
				"D6 must preserve client-visible text and reasoning part sequence on %s (%s)", entry.Fixture, entry.Route)
			require.Equal(t, extractVisibleToolCallsForRoute(ctx.legResp, ctx.scenario == "tool_ids_missing", geminiUp),
				extractVisibleToolCallsForRoute(ctx.newResp, ctx.scenario == "tool_ids_missing", geminiUp),
				"D6 must preserve client-visible tool calls on %s (%s)", entry.Fixture, entry.Route)
			var legTokUsage, newTokUsage protocol.TokenUsage
			if ctx.legResp.Usage != nil {
				legTokUsage = ctx.legResp.Usage.ToTokenUsage()
			}
			if ctx.newResp.Usage != nil {
				newTokUsage = ctx.newResp.Usage.ToTokenUsage()
			}
			require.Equal(t, legTokUsage, newTokUsage,
				"D6 must preserve client-visible primary token usage buckets on %s (%s)", entry.Fixture, entry.Route)
		}
		if ctx.spec.slug == "messages_to_responses" && ctx.newResp != nil {
			for _, p := range ctx.newResp.Parts {
				if p.Kind == ir.PartReasoning && p.Reasoning != nil && p.Reasoning.Token != nil {
					c, ok := ir.ParseCarrier(p.Reasoning.Token.Data)
					require.True(t, ok, "D6 carrier must parse via ir.ParseCarrier")
					require.Equal(t, ir.SchemeOpenAI, c.Scheme)
					require.Equal(t, int64(101), c.ProviderID, "D6 openai carrier must record issuing provider_id")
				}
			}
		}
		if geminiUp && ctx.newResp != nil {
			wantScheme := ctx.spec.route.Dialect.ReplayScheme
			if wantScheme == "" {
				wantScheme = ir.SchemeGemini
			}
			sawCarrier := false
			for _, p := range ctx.newResp.Parts {
				if p.Kind == ir.PartReasoning && p.Reasoning != nil && p.Reasoning.Token != nil {
					c, ok := ir.ParseCarrier(p.Reasoning.Token.Data)
					require.True(t, ok, "D6 Gemini/Antigravity carrier must parse via ir.ParseCarrier")
					require.Contains(t, []string{wantScheme, ir.SchemePlain}, c.Scheme)
					sawCarrier = true
				}
			}
			require.True(t, sawCarrier, "D6 Gemini/Antigravity stream must decode at least one sealed reasoning carrier")
		}

	case testkit.DiffD12:
		require.Equal(t, testkit.DiffDirStreamFlags, entry.Direction,
			"D12 applies exclusively to stream_flags entries (%s | %s)", entry.Route, entry.Fixture)
		require.True(t, ctx.flagPlan.hasD12(),
			"D12 entry requires an active D12 alignment cause on %s (%s)", entry.Fixture, entry.Route)
		if ctx.flagPlan.d12OmittedArgsInputDelta {
			require.True(t, hasMessagesToolUseDeltaCountDiff(ctx.legFrames, ctx.newFrames),
				"D12 omitted-args input_json_delta requires a tool_use delta count difference on %s (%s)", entry.Fixture, entry.Route)
		}
		if ctx.flagPlan.d12GeminiSignatureDelta {
			require.Greater(t, countCarrierSignatureDeltas(ctx.newFrames, ir.SchemeGemini), 0,
				"D12 trc1:gemini signature_delta requires at least one sealed Gemini signature_delta frame on %s (%s)", entry.Fixture, entry.Route)
		}
		assertAlignedFrameFlagsMatch(t, ctx, ctx.flagPlan)

	default:
		t.Fatalf("unsupported stream diff category %q on %s (%s)", entry.Category, entry.Fixture, entry.Route)
	}
}

// diffStage1ToolNames evaluates the full cross-stage tool-name differential
// suite against testdata/golden/diff/tool_names.json and records Stage 1 D8
// ledger entries into acc. Stage 3, Stage 4, and Stage 5 D8 entries returned by
// the shared suite remain isolated for their own stage assertions.
func diffStage1ToolNames(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	stage1D8, _, _, _ := runFullToolNameDiffSuite(t)
	for _, entry := range stage1D8 {
		acc.add(entry)
	}
}

// runFullToolNameDiffSuite compares declared upstream tool names, historical
// call names, section 3.11 naming invariants, and round-trip client tool
// restorations across Stage 1, Stage 3 Gemini, Stage 4 Antigravity, and Stage 5
// same-protocol Responses tool routes. It asserts the shared golden report in
// testdata/golden/diff/tool_names.json and returns disjoint Stage 1, Stage 3,
// Stage 4, and Stage 5 D8 DiffLedgerEntry slices.
func runFullToolNameDiffSuite(t *testing.T) ([]testkit.DiffLedgerEntry, []testkit.DiffLedgerEntry, []testkit.DiffLedgerEntry, []testkit.DiffLedgerEntry) {
	t.Helper()

	var respInputs []toolDiffInput
	respReqs := allProtocolRequestFixtures(t, protocol.ProtocolOpenAIResponses)
	for _, fix := range respReqs {
		if requestHasLowerableClientTools(fix.Data) {
			respInputs = append(respInputs, toolDiffInput{fixture: fix.Path, body: fix.Data})
		}
	}
	// Include a multi-turn undeclared historical replay + non-identifier custom
	// tool case so allocateIRHistoryNames and sanitizeExecutableToolName are
	// both covered in the golden tool-name report and D8 checks.
	respInputs = append(respInputs, toolDiffInput{
		fixture: "synthetic/responses/custom_punctuation_and_disappeared_history.json",
		body: []byte(`{
			"model":"gpt-5",
			"tools":[
				{"type":"custom","name":"code.exec","description":"Execute snippet","format":{"type":"text"}},
				{"type":"namespace","name":"git","tools":[
					{"type":"function","name":"status","parameters":{"type":"object","properties":{}}}
				]}
			],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Check repo."}]},
				{"id":"fc_hist_1","type":"function_call","call_id":"call_old_ns","namespace":"legacy_ns","name":"inspect","arguments":"{}"},
				{"type":"function_call_output","call_id":"call_old_ns","output":"ok"},
				{"id":"ctc_hist_2","type":"custom_tool_call","call_id":"call_exec_1","name":"code.exec","input":"ls -la"},
				{"type":"custom_tool_call_output","call_id":"call_exec_1","output":"total 0"},
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Continue."}]}
			]
		}`),
	})

	stage5Inputs := slices.Clone(respInputs)
	stage5Inputs = append(stage5Inputs,
		toolDiffInput{
			fixture: "synthetic/responses/stage5_additional_tools_and_discovered_js.json",
			body: []byte(`{
				"model":"gpt-5.3-codex",
				"tools":[{"type":"tool_search"}],
				"input":[
					{"type":"additional_tools","tools":[{"type":"namespace","name":"browser","tools":[{"type":"function","name":"open","parameters":{"type":"object"}}]}]},
					{"id":"tsc_1","type":"tool_search_call","call_id":"s1","execution":"client","arguments":{"query":"js"}},
					{"type":"tool_search_output","call_id":"s1","execution":"client","status":"completed","tools":[{"type":"function","name":"js","parameters":{"type":"object"}}]},
					{"id":"fc_1","type":"function_call","call_id":"c1","namespace":"js","name":"js","arguments":"{}"},
					{"type":"function_call_output","call_id":"c1","output":"ok"}
				]
			}`),
		},
		toolDiffInput{
			fixture: "synthetic/responses/stage5_custom_punctuation_and_disappeared_ns.json",
			body: []byte(`{
				"model":"gpt-5.3-codex",
				"tools":[
					{"type":"custom","name":"shell.exec","description":"Run shell"},
					{"type":"namespace","name":"enterprise_observability_telemetry_connector","tools":[
						{"type":"function","name":"query_distributed_trace_spans_by_service","parameters":{"type":"object"}}
					]}
				],
				"input":[
					{"id":"fc_old","type":"function_call","call_id":"c_old","namespace":"retired_connector","name":"ping","arguments":"{}"},
					{"type":"function_call_output","call_id":"c_old","output":"pong"},
					{"id":"ctc_1","type":"custom_tool_call","call_id":"c_sh","name":"shell.exec","input":"ls"},
					{"type":"custom_tool_call_output","call_id":"c_sh","output":"ok"}
				]
			}`),
		},
	)

	routes := []struct {
		slug     string
		spec     *routeSpec
		adaptRaw bool
		scope    string
		inputs   []toolDiffInput
	}{
		{slug: "responses_to_messages", spec: &stage1Routes[2], scope: stage1LedgerScope, inputs: respInputs},
		{slug: "responses_to_chat", spec: &stage1Routes[3], scope: stage1LedgerScope, inputs: respInputs},
		{slug: "responses_function_only_adapt", adaptRaw: true, scope: stage1LedgerScope, inputs: respInputs},
		{slug: "responses_to_gemini", spec: &stage3GeminiRoutes[1], scope: stage3LedgerScope, inputs: respInputs},
		{slug: stage5ResponsesRouteSlug, adaptRaw: true, scope: stage5LedgerScope, inputs: stage5Inputs},
		{
			slug:  "messages_to_gemini",
			spec:  &stage3GeminiRoutes[0],
			scope: stage3LedgerScope,
			inputs: []toolDiffInput{{
				fixture: "synthetic/messages/gemini_digit_prefix_and_overlong_tool_names.json",
				body: []byte(`{
					"model":"claude-sonnet-4-5",
					"max_tokens":256,
					"tools":[
						{"name":"0_rank_candidates","description":"Rank items","input_schema":{"type":"object","properties":{"limit":{"type":"integer"}}}},
						{"name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2","description":"Overlong 71-byte Messages tool","input_schema":{"type":"object","properties":{}}}
					],
					"messages":[
						{"role":"user","content":"Rank now."},
						{"role":"assistant","content":[{"type":"tool_use","id":"toolu_rank_1","name":"0_rank_candidates","input":{"limit":3}}]},
						{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_rank_1","content":"ok"}]}
					]
				}`),
			}},
		},
		{
			slug:  "chat_to_gemini",
			spec:  &stage3GeminiRoutes[2],
			scope: stage3LedgerScope,
			inputs: []toolDiffInput{{
				fixture: "synthetic/chat/gemini_digit_and_hyphen_prefix_tool_names.json",
				body: []byte(`{
					"model":"gpt-4o",
					"tools":[
						{"type":"function","function":{"name":"9_fetch_metrics","description":"Fetch metrics","parameters":{"type":"object","properties":{}}}},
						{"type":"function","function":{"name":"-flag_status","description":"Check flag","parameters":{"type":"object","properties":{}}}}
					],
					"messages":[
						{"role":"user","content":"Check metrics."},
						{"role":"assistant","tool_calls":[{"id":"call_m1","type":"function","function":{"name":"9_fetch_metrics","arguments":"{}"}}]},
						{"role":"tool","tool_call_id":"call_m1","content":"green"}
					]
				}`),
			}},
		},
		{slug: "antigravity_responses_claude", spec: &stage4AntigravityRoutes[2], scope: stage4LedgerScope, inputs: respInputs},
		{slug: "antigravity_responses_gemini", spec: &stage4AntigravityRoutes[3], scope: stage4LedgerScope, inputs: respInputs},
		{
			slug:  "antigravity_messages_claude",
			spec:  &stage4AntigravityRoutes[0],
			scope: stage4LedgerScope,
			inputs: []toolDiffInput{{
				fixture: "synthetic/messages/gemini_digit_prefix_and_overlong_tool_names.json",
				body: []byte(`{
					"model":"claude-sonnet-4-5",
					"max_tokens":256,
					"tools":[
						{"name":"0_rank_candidates","description":"Rank items","input_schema":{"type":"object","properties":{"limit":{"type":"integer"}}}},
						{"name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2","description":"Overlong 71-byte Messages tool","input_schema":{"type":"object","properties":{}}}
					],
					"messages":[
						{"role":"user","content":"Rank now."},
						{"role":"assistant","content":[{"type":"tool_use","id":"toolu_rank_1","name":"0_rank_candidates","input":{"limit":3}}]},
						{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_rank_1","content":"ok"}]}
					]
				}`),
			}},
		},
		{
			slug:  "antigravity_messages_gemini",
			spec:  &stage4AntigravityRoutes[1],
			scope: stage4LedgerScope,
			inputs: []toolDiffInput{{
				fixture: "synthetic/messages/gemini_digit_prefix_and_overlong_tool_names.json",
				body: []byte(`{
					"model":"claude-sonnet-4-5",
					"max_tokens":256,
					"tools":[
						{"name":"0_rank_candidates","description":"Rank items","input_schema":{"type":"object","properties":{"limit":{"type":"integer"}}}},
						{"name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2","description":"Overlong 71-byte Messages tool","input_schema":{"type":"object","properties":{}}}
					],
					"messages":[
						{"role":"user","content":"Rank now."},
						{"role":"assistant","content":[{"type":"tool_use","id":"toolu_rank_1","name":"0_rank_candidates","input":{"limit":3}}]},
						{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_rank_1","content":"ok"}]}
					]
				}`),
			}},
		},
		{
			slug:  "antigravity_chat_claude",
			spec:  &stage4AntigravityRoutes[4],
			scope: stage4LedgerScope,
			inputs: []toolDiffInput{{
				fixture: "synthetic/chat/gemini_digit_and_hyphen_prefix_tool_names.json",
				body: []byte(`{
					"model":"gpt-4o",
					"tools":[
						{"type":"function","function":{"name":"9_fetch_metrics","description":"Fetch metrics","parameters":{"type":"object","properties":{}}}},
						{"type":"function","function":{"name":"-flag_status","description":"Check flag","parameters":{"type":"object","properties":{}}}}
					],
					"messages":[
						{"role":"user","content":"Check metrics."},
						{"role":"assistant","tool_calls":[{"id":"call_m1","type":"function","function":{"name":"9_fetch_metrics","arguments":"{}"}}]},
						{"role":"tool","tool_call_id":"call_m1","content":"green"}
					]
				}`),
			}},
		},
		{
			slug:  "antigravity_chat_gemini",
			spec:  &stage4AntigravityRoutes[5],
			scope: stage4LedgerScope,
			inputs: []toolDiffInput{{
				fixture: "synthetic/chat/gemini_digit_and_hyphen_prefix_tool_names.json",
				body: []byte(`{
					"model":"gpt-4o",
					"tools":[
						{"type":"function","function":{"name":"9_fetch_metrics","description":"Fetch metrics","parameters":{"type":"object","properties":{}}}},
						{"type":"function","function":{"name":"-flag_status","description":"Check flag","parameters":{"type":"object","properties":{}}}}
					],
					"messages":[
						{"role":"user","content":"Check metrics."},
						{"role":"assistant","tool_calls":[{"id":"call_m1","type":"function","function":{"name":"9_fetch_metrics","arguments":"{}"}}]},
						{"role":"tool","tool_call_id":"call_m1","content":"green"}
					]
				}`),
			}},
		},
	}

	var reportCases []toolNameDiffCaseEntry
	var stage1D8 []testkit.DiffLedgerEntry
	var stage3D8 []testkit.DiffLedgerEntry
	var stage4D8 []testkit.DiffLedgerEntry
	var stage5D8 []testkit.DiffLedgerEntry
	for _, rt := range routes {
		for _, in := range rt.inputs {
			entry, d8Items := evalOneToolNameCase(t, rt.slug, rt.spec, rt.adaptRaw, in.fixture, in.body)
			reportCases = append(reportCases, entry)
			if len(d8Items) > 0 {
				var clientProto, upProto protocol.ProtocolID
				if rt.adaptRaw {
					clientProto = protocol.ProtocolOpenAIResponses
					upProto = protocol.ProtocolOpenAIResponses
				} else {
					clientProto = rt.spec.route.Client
					upProto = rt.spec.route.Upstream
				}
				var summaryParts []string
				for _, d := range d8Items {
					summaryParts = append(summaryParts, fmt.Sprintf("%s[%s]: %q -> %q", d.Surface, d.Slot, d.LegacyName, d.NewName))
				}
				ledgerEntry := testkit.DiffLedgerEntry{
					Scope:     rt.scope,
					Category:  testkit.DiffD8,
					Route:     rt.slug,
					Client:    clientProto,
					Upstream:  upProto,
					Direction: testkit.DiffDirToolNames,
					Fixture:   in.fixture,
					Summary:   "Sanitizes lowered tool identifier to target-legal characters and length while restoring identical client tool names (" + strings.Join(summaryParts, "; ") + ").",
				}
				if rt.scope == stage1LedgerScope || rt.scope == stage5LedgerScope {
					ledgerEntry.Summary = "Sanitizes lowered custom tool identifier to target-legal [a-zA-Z0-9_-] characters while restoring identical client tool names (" + strings.Join(summaryParts, "; ") + ")."
				}
				require.True(t, entry.ClientNamesSame, "D8 acceptance requires client-visible tool names to match legacy on %s (%s)", in.fixture, rt.slug)
				switch rt.scope {
				case stage3LedgerScope:
					stage3D8 = append(stage3D8, ledgerEntry)
				case stage4LedgerScope:
					stage4D8 = append(stage4D8, ledgerEntry)
				case stage5LedgerScope:
					stage5D8 = append(stage5D8, ledgerEntry)
				default:
					stage1D8 = append(stage1D8, ledgerEntry)
				}
			}
		}
	}

	slices.SortFunc(reportCases, func(a, b toolNameDiffCaseEntry) int {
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
	report := toolNameDiffReport{
		TotalCases:    len(reportCases),
		DiffCaseCount: diffCount,
		Cases:         reportCases,
	}
	testkit.GoldenJSON(t, toolNameDiffGolden, report)
	return stage1D8, stage3D8, stage4D8, stage5D8
}

// evalOneToolNameCase compares Legacy and New upstream declared tool names,
// historical call names, section 3.11 naming invariants, and round-trip client
// tool restoration on a single (route, fixture) pair. When adaptRaw is true, it
// exercises same-protocol AdaptResponsesTools and NewResponsesToolStream instead
// of cross-protocol NewExchange.
func evalOneToolNameCase(
	t *testing.T,
	routeSlug string,
	specPtr *routeSpec,
	adaptRaw bool,
	fixture string,
	body []byte,
) (toolNameDiffCaseEntry, []toolNameDiffItem) {
	t.Helper()

	var legBytes, newBytes, newBytes2 []byte
	var legMapping bridge.ResponsesClientToolMapping
	var newTM *ToolMap
	var upProto protocol.ProtocolID
	maxBytes := defaultOpenAIToolNameMaxBytes

	if adaptRaw {
		upProto = protocol.ProtocolOpenAIResponses
		var err error
		legBytes, legMapping, err = legacyAdaptResponsesBody(body)
		require.NoError(t, err)

		fnOnly := Dialect{Tools: ToolSupportFunction, ToolNameMaxBytes: defaultOpenAIToolNameMaxBytes}
		newBytes, newTM, _, err = AdaptResponsesTools(body, fnOnly, nil)
		require.NoError(t, err)
		newBytes2, _, _, err = AdaptResponsesTools(body, fnOnly, nil)
		require.NoError(t, err)
	} else {
		spec := *specPtr
		upProto = spec.route.Upstream
		eff := resolveEffectiveDialect(spec.route)
		maxBytes = eff.ToolNameMaxBytes

		var err error
		legBytes, legMapping, _, err = legacyConvertRequest(spec.slug, body)
		require.NoError(t, err)

		ex1, err := NewExchange(body, Options{Route: spec.route, ClientModel: spec.clientMdl, Runtime: newDeterministicRuntime()})
		require.NoError(t, err)
		newBytes, err = ex1.UpstreamRequest()
		require.NoError(t, err)
		newTM = ex1.ToolMap()

		ex2, err := NewExchange(body, Options{Route: spec.route, ClientModel: spec.clientMdl, Runtime: newDeterministicRuntime()})
		require.NoError(t, err)
		newBytes2, err = ex2.UpstreamRequest()
		require.NoError(t, err)
	}

	// Section 3.11 requirement 1: deterministic across invocations.
	require.True(t, bytes.Equal(newBytes, newBytes2), "tool lowering must be byte-deterministic on %s (%s)", fixture, routeSlug)

	legTools, legCalls := extractUpstreamToolsAndCalls(t, upProto, legBytes)
	newTools, newCalls := extractUpstreamToolsAndCalls(t, upProto, newBytes)

	// Section 3.11 requirements 2 & 3: valid identifier charset, within maxBytes, and collision-free.
	seenNames := make(map[string]bool, len(newTools))
	for _, name := range newTools {
		require.LessOrEqual(t, len(name), maxBytes, "declared tool %q exceeds maxBytes %d on %s", name, maxBytes, routeSlug)
		require.True(t, isValidUpstreamToolIdentifier(upProto, name), "declared tool %q contains invalid characters for %s on %s", name, upProto, routeSlug)
		require.False(t, seenNames[name], "duplicate declared upstream tool %q on %s (%s)", name, fixture, routeSlug)
		seenNames[name] = true
	}
	for _, c := range newCalls {
		require.LessOrEqual(t, len(c.Name), maxBytes, "historical call %q exceeds maxBytes %d on %s", c.Name, maxBytes, routeSlug)
		require.True(t, isValidUpstreamToolIdentifier(upProto, c.Name), "historical call %q contains invalid characters for %s on %s", c.Name, upProto, routeSlug)
	}

	var diffs []toolNameDiffItem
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
			diffs = append(diffs, toolNameDiffItem{
				Surface:    "declared_tool",
				Slot:       fmt.Sprintf("%d", i),
				LegacyName: lt,
				NewName:    nt,
			})
		}
	}
	maxCalls := max(len(legCalls), len(newCalls))
	for i := range maxCalls {
		var lc, nc toolCallNameRecord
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
			diffs = append(diffs, toolNameDiffItem{
				Surface:    "history_call",
				Slot:       slot,
				LegacyName: lc.Name,
				NewName:    nc.Name,
			})
		}
	}

	// Section 3.11 requirement 4 & D8 condition: verify raiseTools / stream restorer
	// reverses every declared lowered tool back to the exact client-visible identity.
	restored, sameAsLegacy := verifyRestoredClientToolIdentities(t, legMapping, newTM, legTools, newTools)
	require.True(t, sameAsLegacy, "restored client-visible tool identities must match legacy on %s (%s)", fixture, routeSlug)

	return toolNameDiffCaseEntry{
		Route:           routeSlug,
		Fixture:         fixture,
		LegacyTools:     legTools,
		NewTools:        newTools,
		LegacyCalls:     legCalls,
		NewCalls:        newCalls,
		RestoredTools:   restored,
		NameDiffs:       diffs,
		ClientNamesSame: sameAsLegacy,
	}, diffs
}

// diffStage1NativeReplay verifies D10 across all wire and recorded corpus
// Messages and Responses requests: fixtures without token-path trc1 carriers
// stay byte-for-byte identical (including literal "trc1:" in text, invalid
// UTF-8 bytes, and WS session.update frames), while carrier-bearing requests
// unpack or strip tokens cleanly and pass strict request validation.
func diffStage1NativeReplay(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()

	specs := []nativeReplaySpec{
		{
			slug:  "messages_native",
			proto: protocol.ProtocolAnthropicMessages,
			dialects: []nativeDialectCheck{
				{
					dialect:  Dialect{Name: "anthropic", ReplayScheme: ir.SchemeAnthropic},
					validate: testkit.RequestValidationOptions{StrictTopLevel: true},
				},
				{
					dialect:  Dialect{Name: "gemini_foreign", ReplayScheme: ir.SchemeGemini},
					validate: testkit.RequestValidationOptions{StrictTopLevel: true},
				},
				{
					dialect:  Dialect{Name: "passback_kimi", ReplayScheme: "", ReasoningHistory: HistoryToolTurns},
					validate: testkit.RequestValidationOptions{StrictTopLevel: true, DialectRules: []string{"passback"}},
				},
			},
		},
		{
			slug:  "responses_native",
			proto: protocol.ProtocolOpenAIResponses,
			dialects: []nativeDialectCheck{
				{dialect: Dialect{Name: "openai_p101", ReplayScheme: ir.SchemeOpenAI, ProviderID: 101}},
				{dialect: Dialect{Name: "openai_p999_foreign_account", ReplayScheme: ir.SchemeOpenAI, ProviderID: 999}},
				{dialect: Dialect{Name: "xai_foreign", ReplayScheme: ir.SchemeXAI, ProviderID: 202}},
			},
		},
	}

	for _, ns := range specs {
		reqs := allProtocolRequestFixtures(t, ns.proto)
		for _, fix := range reqs {
			isCarrierFixture := fix.Scenario == "reasoning_carrier_native" ||
				fix.Scenario == "reasoning_carrier_roundtrip" ||
				fix.Scenario == "reasoning_token_foreign" ||
				(ns.proto == protocol.ProtocolOpenAIResponses && fix.Scenario == "reasoning_encrypted_only") ||
				(fix.Scenario == "lab_reasoning_tool" && bytes.Contains(fix.Data, []byte(ir.CarrierPrefix)))
			for _, dc := range ns.dialects {
				route := Route{Client: ns.proto, Upstream: ns.proto, Dialect: dc.dialect}
				got, losses, err := PrepareNativeReplay(route, fix.Data)
				require.NoError(t, err, "PrepareNativeReplay(%s/%s) on %s", ns.slug, dc.dialect.Name, fix.Path)

				if !isCarrierFixture {
					require.True(t, bytes.Equal(fix.Data, got),
						"D10 violated: non-carrier fixture %s mutated on %s/%s", fix.Path, ns.slug, dc.dialect.Name)
					require.Empty(t, losses, "non-carrier fixture %s must record zero losses", fix.Path)
					continue
				}

				viol := testkit.ValidateRequestRules(ns.proto, got, dc.validate)
				require.Empty(t, viol, "D10 native replay output failed strict validation on %s (%s/%s): %v",
					fix.Path, ns.slug, dc.dialect.Name, viol)
				require.NotContains(t, string(got), `"trc1:`,
					"D10 native replay must unpack or strip all token-path trc1 carriers on %s (%s/%s)",
					fix.Path, ns.slug, dc.dialect.Name)
			}

			if isCarrierFixture {
				entry := testkit.DiffLedgerEntry{
					Scope:     stage1LedgerScope,
					Category:  testkit.DiffD10,
					Route:     ns.slug,
					Client:    ns.proto,
					Upstream:  ns.proto,
					Direction: testkit.DiffDirNativeReplay,
					Fixture:   fix.Path,
					Summary:   fmt.Sprintf("PrepareNativeReplay unpacks matching trc1 carriers and strips or downgrades foreign/cross-account tokens on native %s while leaving non-carrier requests byte-identical.", ns.proto),
				}
				verifyNativeReplayD10Acceptance(t, entry, ns.proto, ns.dialects[0].dialect, ns.dialects[0].validate)
				acc.add(entry)
			}
		}
	}
}

// verifyNativeReplayD10Acceptance executes the programmatic section 6.2.4 D10
// acceptance check: literal "trc1:" user text and invalid UTF-8 requests stay
// byte-for-byte unchanged, and reasoning_carrier_native passes strict validation.
func verifyNativeReplayD10Acceptance(
	t *testing.T,
	entry testkit.DiffLedgerEntry,
	proto protocol.ProtocolID,
	dialect Dialect,
	valOpts testkit.RequestValidationOptions,
) {
	t.Helper()
	route := Route{Client: proto, Upstream: proto, Dialect: dialect}
	litCarrier, err := ir.FormatCarrier(ir.Carrier{Scheme: ir.SchemePlain, Text: "literal body text"})
	require.NoError(t, err)

	var literalWithInvalidUTF8 []byte
	if proto == protocol.ProtocolAnthropicMessages {
		literalWithInvalidUTF8 = append(
			[]byte("{\n  \"model\": \"claude-sonnet-4-5\",\n  \"max_tokens\": 64,\n  \"messages\": [{\"role\": \"user\", \"content\": \"Keep "+litCarrier+" "),
			0xff,
		)
		literalWithInvalidUTF8 = append(literalWithInvalidUTF8, []byte("\"}]\n}")...)
	} else {
		literalWithInvalidUTF8 = append(
			[]byte("{\n  \"model\": \"gpt-5\",\n  \"instructions\": \"Keep "+litCarrier+"\",\n  \"input\": [{\"type\": \"message\", \"role\": \"user\", \"content\": [{\"type\": \"input_text\", \"text\": \""),
			0xfe,
		)
		literalWithInvalidUTF8 = append(literalWithInvalidUTF8, []byte("\"}]}]\n}")...)
	}

	gotLit, lossesLit, err := PrepareNativeReplay(route, literalWithInvalidUTF8)
	require.NoError(t, err)
	require.Empty(t, lossesLit)
	require.True(t, bytes.Equal(literalWithInvalidUTF8, gotLit), "D10 literal trc1 + invalid UTF-8 check failed on %s", entry.Route)

	wireReqs, err := testkit.WireFixtures(proto, testkit.FixtureRequest)
	require.NoError(t, err)
	sawNativeScenario := false
	for _, wf := range wireReqs {
		if wf.Scenario == "reasoning_carrier_native" {
			sawNativeScenario = true
			replayed, _, rErr := PrepareNativeReplay(route, wf.Data)
			require.NoError(t, rErr)
			require.Empty(t, testkit.ValidateRequestRules(proto, replayed, valOpts),
				"D10 reasoning_carrier_native failed strict validation on %s", entry.Route)
		}
	}
	require.True(t, sawNativeScenario, "reasoning_carrier_native fixture must exist for %s", proto)
}

// legacyConvertRequest drives the legacy protocol/bridge request converters
// matching production gateway defaults across all Stage 1 text, Stage 3 Gemini,
// and Stage 4 Antigravity route slugs. It returns the encoded upstream JSON
// body, any Responses client-tool mapping, whether Chat
// stream_options.include_usage was enabled, and any conversion error.
func legacyConvertRequest(slug string, clientBody []byte) ([]byte, bridge.ResponsesClientToolMapping, bool, error) {
	switch slug {
	case "messages_to_responses":
		var req bridge.AnthropicRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out, err := bridge.AnthropicToResponses(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out.Stream = true
		b, err := json.Marshal(out)
		return b, bridge.ResponsesClientToolMapping{}, false, err

	case "messages_to_chat":
		var req bridge.AnthropicRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out, err := bridge.AnthropicToChatCompletionsRequest(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		if req.Stream {
			out.StreamOptions = &protocolopenai.ChatStreamOptions{IncludeUsage: true}
		}
		b, err := json.Marshal(out)
		return b, bridge.ResponsesClientToolMapping{}, false, err

	case "responses_to_messages":
		adapted, mapping, err := legacyAdaptResponsesBody(clientBody)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		var req bridge.ResponsesRequest
		if err := json.Unmarshal(adapted, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out, err := bridge.ResponsesToAnthropicRequest(&req)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out.Stream = true
		b, err := json.Marshal(out)
		return b, mapping, false, err

	case "responses_to_chat":
		var req bridge.ResponsesRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		byID := legacyIndexPlaintextReasoning(req.Input)
		out, mapping, err := bridge.ResponsesToChatCompletionsRequestWithMapping(&req, &bridge.ResponsesToChatOptions{
			ReasoningContentByID: func(id string) string { return byID[id] },
		})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		if req.Stream {
			out.StreamOptions = &protocolopenai.ChatStreamOptions{IncludeUsage: true}
		}
		b, err := json.Marshal(out)
		return b, mapping, false, err

	case "chat_to_responses":
		var req bridge.ChatCompletionsRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		inc := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
		out, err := bridge.ChatCompletionsToResponses(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		b, err := json.Marshal(out)
		return b, bridge.ResponsesClientToolMapping{}, inc, err

	case "chat_to_messages":
		var req bridge.ChatCompletionsRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		inc := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
		rReq, err := bridge.ChatCompletionsToResponses(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out, err := bridge.ResponsesToAnthropicRequest(rReq)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		out.Stream = true
		b, err := json.Marshal(out)
		return b, bridge.ResponsesClientToolMapping{}, inc, err

	case "messages_to_gemini":
		thinking, err := bridge.ResolveGeminiThinking(bridge.ParseGeminiThinkingInput(clientBody), bridge.GeminiThinkingOptions{})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		b, err := bridge.NativeConvertClaudeMessagesToGeminiGenerateContent(bridge.NativeGeminiOptions{
			DummyThoughtSignature: bridge.DummyThoughtSignature,
			Thinking:              thinking,
		}, clientBody)
		return b, bridge.ResponsesClientToolMapping{}, false, err

	case "responses_to_gemini":
		adapted, mapping, err := legacyAdaptResponsesBody(clientBody)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		var req bridge.ResponsesRequest
		if err := json.Unmarshal(adapted, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq, err := bridge.ResponsesToAnthropicRequest(&req)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq.Stream = req.Stream
		claudeBody, err := json.Marshal(anthReq)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		thinking, err := bridge.ResolveGeminiThinking(bridge.ParseGeminiThinkingInput(clientBody), bridge.GeminiThinkingOptions{})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		b, err := bridge.NativeConvertClaudeMessagesToGeminiGenerateContent(bridge.NativeGeminiOptions{
			DummyThoughtSignature: bridge.DummyThoughtSignature,
			Thinking:              thinking,
		}, claudeBody)
		return b, mapping, false, err

	case "chat_to_gemini":
		var req bridge.ChatCompletionsRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		inc := req.StreamOptions != nil && req.StreamOptions.IncludeUsage
		rReq, err := bridge.ChatCompletionsToResponses(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq, err := bridge.ResponsesToAnthropicRequest(rReq)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq.Stream = req.Stream
		claudeBody, err := json.Marshal(anthReq)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		thinking, err := bridge.ResolveGeminiThinking(bridge.ParseGeminiThinkingInput(clientBody), bridge.GeminiThinkingOptions{})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		b, err := bridge.NativeConvertClaudeMessagesToGeminiGenerateContent(bridge.NativeGeminiOptions{
			DummyThoughtSignature: bridge.DummyThoughtSignature,
			Thinking:              thinking,
		}, claudeBody)
		return b, bridge.ResponsesClientToolMapping{}, inc, err

	case "antigravity_messages_claude", "antigravity_messages_gemini",
		"antigravity_responses_claude", "antigravity_responses_gemini",
		"antigravity_chat_claude", "antigravity_chat_gemini":
		return legacyConvertAntigravityRequest(slug, clientBody)
	}
	return nil, bridge.ResponsesClientToolMapping{}, false, fmt.Errorf("unknown route %q", slug)
}

// legacyAdaptResponsesBody runs legacy additional_tools lifting and
// bridge.AdaptResponsesClientTools over a Responses JSON body. When neither
// pass modifies reqMap, it returns clientBody unchanged alongside the computed
// client-tool mapping.
func legacyAdaptResponsesBody(clientBody []byte) ([]byte, bridge.ResponsesClientToolMapping, error) {
	dec := json.NewDecoder(bytes.NewReader(clientBody))
	dec.UseNumber()
	var reqMap map[string]any
	if err := dec.Decode(&reqMap); err != nil {
		return nil, bridge.ResponsesClientToolMapping{}, err
	}
	addChanged, err := legacyLiftAdditionalTools(reqMap)
	if err != nil {
		return nil, bridge.ResponsesClientToolMapping{}, err
	}
	mapping, changed, err := bridge.AdaptResponsesClientTools(reqMap)
	if err != nil {
		return nil, bridge.ResponsesClientToolMapping{}, err
	}
	if !changed && !addChanged {
		return clientBody, mapping, nil
	}
	adapted, err := json.Marshal(reqMap)
	return adapted, mapping, err
}

// legacyLiftAdditionalTools lifts input[] items of type "additional_tools" into
// top-level tools[] in place, matching gateway/provider/openai_responses_ingress_compat.go.
// Non-array input values return (false, nil), whereas malformed additional_tools
// entries without a tools array return an error.
func legacyLiftAdditionalTools(requestBody map[string]any) (bool, error) {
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

// legacyIndexPlaintextReasoning indexes visible summary and reasoning_text items
// by item ID to simulate legacy ReasoningContentByID Redis recall on inline
// summaries. Non-array rawInput values or reasoning items without text return nil.
func legacyIndexPlaintextReasoning(rawInput json.RawMessage) map[string]string {
	var items []json.RawMessage
	if err := json.Unmarshal(rawInput, &items); err != nil {
		return nil
	}
	var out map[string]string
	for _, raw := range items {
		id, text, ok := bridge.ExtractResponsesReasoningItem(raw)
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

// legacyRunStream drives the legacy protocol/bridge streaming state machines
// across Stage 1 text, Stage 3 Gemini, and Stage 4 Antigravity route slugs,
// stamping Stage 1 and Stage 3 frames with bridge.CompatOutputMeaning and
// Stage 4 frames with annotateLegacyAntigravityObservedSink. Unrecognized route
// slugs return an error without emitting frames.
func legacyRunStream(
	slug string,
	clientMdl string,
	mapping bridge.ResponsesClientToolMapping,
	includeUsage bool,
	rawFrames []sse.Frame,
) ([]sse.Frame, error) {
	rtSrc := &deterministicBridgeRuntime{}
	rt := rtSrc.bridgeRuntime()

	annotate := func(frames []sse.Frame) []sse.Frame {
		for i := range frames {
			wire := sse.Append(nil, frames[i])
			sem, term := bridge.CompatOutputMeaning(wire)
			frames[i].Semantic = sem
			frames[i].Terminal = term
		}
		return frames
	}

	switch slug {
	case "messages_to_responses":
		st := bridge.NewResponsesEventToAnthropicState(rt)
		st.Model = clientMdl
		var acc protocolopenai.UsageAccumulator
		sawTerm := false
		terminated := false
		errSent := false
		var out []sse.Frame
		for _, f := range rawFrames {
			trimmed := strings.TrimSpace(string(f.Data))
			if trimmed == "" || terminated {
				continue
			}
			if trimmed == "[DONE]" {
				if !sawTerm {
					terminated = true
				}
				continue
			}
			payload := protocolopenai.OpenAICompatPayloadWithEventType(string(f.Data), f.Event)
			var evt bridge.ResponsesStreamEvent
			if err := json.Unmarshal([]byte(payload), &evt); err != nil {
				continue
			}
			_ = acc.ObserveResponsesEvent([]byte(payload), &evt)
			evType := strings.TrimSpace(evt.Type)
			if evType == "response.failed" || evType == "error" {
				terminated = true
				errSent = true
				raw, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": "failed"}})
				out = append(out, sse.Frame{Event: "error", Data: raw})
				continue
			}
			switch evType {
			case "response.completed", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
				sawTerm = true
				terminated = true
			}
			for _, e := range bridge.ResponsesEventToAnthropicEvents(&evt, st) {
				raw, _ := json.Marshal(e)
				out = append(out, sse.Frame{Event: e.Type, Data: raw})
			}
		}
		if !errSent && !st.MessageStopSent {
			if !sawTerm {
				raw, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": "Upstream request failed"}})
				out = append(out, sse.Frame{Event: "error", Data: raw})
			} else {
				for _, e := range bridge.FinalizeResponsesAnthropicStream(st) {
					raw, _ := json.Marshal(e)
					out = append(out, sse.Frame{Event: e.Type, Data: raw})
				}
			}
		}
		return annotate(out), nil

	case "messages_to_chat":
		st := bridge.NewChatCompletionsToAnthropicStreamState(rt, clientMdl)
		var acc protocolopenai.UsageAccumulator
		var out []sse.Frame
		for _, f := range rawFrames {
			trimmed := strings.TrimSpace(string(f.Data))
			if trimmed == "" || trimmed == "[DONE]" {
				continue
			}
			var probe struct {
				Usage json.RawMessage `json:"usage"`
			}
			_ = json.Unmarshal([]byte(trimmed), &probe)
			var snap *protocolopenai.ResponsesUsage
			if len(bytes.TrimSpace(probe.Usage)) > 0 && probe.Usage[0] == '{' {
				snap = acc.Observe(probe.Usage)
			}
			var chunk bridge.ChatCompletionsChunk
			if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
				continue
			}
			if snap != nil {
				chunk.Usage = protocolopenai.ChatUsageFromResponses(snap)
			}
			for _, e := range bridge.ChatCompletionsChunkToAnthropicEvents(rt, &chunk, st) {
				raw, _ := json.Marshal(e)
				out = append(out, sse.Frame{Event: e.Type, Data: raw})
			}
		}
		if !st.MessageStopSent {
			for _, e := range bridge.FinalizeChatCompletionsAnthropicStream(rt, st) {
				raw, _ := json.Marshal(e)
				out = append(out, sse.Frame{Event: e.Type, Data: raw})
			}
		}
		return annotate(out), nil

	case "responses_to_messages":
		st := bridge.NewAnthropicEventToResponsesState(rt)
		st.Model = clientMdl
		restorer := bridge.NewResponsesClientToolStreamRestorer(mapping)
		var usage protocol.TokenUsage
		var out []sse.Frame
		emitEvts := func(evts []bridge.ResponsesStreamEvent) {
			for _, evt := range evts {
				raw, _ := json.Marshal(evt)
				restored, _, _ := restorer.RestoreEvent(raw)
				for _, r := range restored {
					var hdr struct {
						Type string `json:"type"`
					}
					_ = json.Unmarshal(r, &hdr)
					out = append(out, sse.Frame{Event: hdr.Type, Data: r})
				}
			}
		}
		for _, f := range rawFrames {
			trimmed := bytes.TrimSpace(f.Data)
			if len(trimmed) == 0 {
				continue
			}
			var evt bridge.AnthropicStreamEvent
			if err := json.Unmarshal(trimmed, &evt); err != nil {
				continue
			}
			if evt.Type == "" {
				evt.Type = f.Event
			}
			protocolanthropic.NormalizeStreamUsage(trimmed, &evt, &usage)
			emitEvts(bridge.AnthropicEventToResponsesEvents(rt, &evt, st))
		}
		emitEvts(bridge.FinalizeAnthropicResponsesStream(st))
		return annotate(out), nil

	case "responses_to_chat":
		st := bridge.NewChatCompletionsToResponsesStreamState(rt, clientMdl)
		st.CustomTools = mapping.CustomTools
		st.FunctionTools = mapping.FunctionTools
		st.ToolSearchDeclared = mapping.ToolSearch
		st.NamespaceTools = mapping.NamespaceTools
		var acc protocolopenai.UsageAccumulator
		var out []sse.Frame
		for _, f := range rawFrames {
			trimmed := strings.TrimSpace(string(f.Data))
			if trimmed == "" || trimmed == "[DONE]" {
				continue
			}
			var probe struct {
				Usage json.RawMessage `json:"usage"`
			}
			_ = json.Unmarshal([]byte(trimmed), &probe)
			var snap *protocolopenai.ResponsesUsage
			if len(bytes.TrimSpace(probe.Usage)) > 0 && probe.Usage[0] == '{' {
				snap = acc.Observe(probe.Usage)
			}
			var chunk bridge.ChatCompletionsChunk
			if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
				continue
			}
			if snap != nil {
				chunk.Usage = protocolopenai.ChatUsageFromResponses(snap)
			}
			for _, e := range bridge.ChatCompletionsChunkToResponsesEvents(rt, &chunk, st) {
				raw, _ := json.Marshal(e)
				out = append(out, sse.Frame{Event: e.Type, Data: raw})
			}
		}
		if !st.CompletedSent {
			if err := st.ValidateToolCallArguments(); err != nil {
				raw, _ := json.Marshal(map[string]any{
					"type": "response.failed",
					"response": map[string]any{
						"id": "resp_legacy_fallback", "object": "response", "created_at": st.Created,
						"model": clientMdl, "status": "failed", "output": []any{},
						"error": map[string]any{"code": "server_error", "message": "Upstream request failed"},
					},
				})
				out = append(out, sse.Frame{Event: "response.failed", Data: raw})
			} else {
				for _, e := range bridge.FinalizeChatCompletionsResponsesStream(rt, st) {
					raw, _ := json.Marshal(e)
					out = append(out, sse.Frame{Event: e.Type, Data: raw})
				}
				out = append(out, sse.Frame{Data: []byte("[DONE]")})
			}
		}
		return annotate(out), nil

	case "chat_to_responses":
		st := bridge.NewResponsesEventToChatState(rt)
		st.Model = clientMdl
		// Production ReadChatStreaming unconditionally set IncludeUsage = true.
		st.IncludeUsage = true
		var acc protocolopenai.UsageAccumulator
		sawTerm := false
		terminated := false
		errSent := false
		var out []sse.Frame
		for _, f := range rawFrames {
			trimmed := strings.TrimSpace(string(f.Data))
			if trimmed == "" || terminated {
				continue
			}
			if trimmed == "[DONE]" {
				if !sawTerm {
					terminated = true
				}
				continue
			}
			payload := protocolopenai.OpenAICompatPayloadWithEventType(string(f.Data), f.Event)
			var evt bridge.ResponsesStreamEvent
			if err := json.Unmarshal([]byte(payload), &evt); err != nil {
				continue
			}
			_ = acc.ObserveResponsesEvent([]byte(payload), &evt)
			evType := strings.TrimSpace(evt.Type)
			if evType == "response.failed" || evType == "error" {
				terminated = true
				errSent = true
				raw, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "upstream_error", "message": "failed"}})
				out = append(out, sse.Frame{Data: raw})
				continue
			}
			switch evType {
			case "response.completed", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
				sawTerm = true
				terminated = true
			}
			for _, ch := range bridge.ResponsesEventToChatChunks(&evt, st) {
				raw, _ := json.Marshal(ch)
				out = append(out, sse.Frame{Data: raw})
			}
		}
		if !errSent {
			if !sawTerm {
				raw, _ := json.Marshal(map[string]any{"error": map[string]any{"type": "upstream_error", "message": "Upstream request failed"}})
				out = append(out, sse.Frame{Data: raw})
			} else {
				for _, ch := range bridge.FinalizeResponsesChatStream(st) {
					raw, _ := json.Marshal(ch)
					out = append(out, sse.Frame{Data: raw})
				}
				out = append(out, sse.Frame{Data: []byte("[DONE]")})
			}
		}
		return annotate(out), nil

	case "chat_to_messages":
		anthSt := bridge.NewAnthropicEventToResponsesState(rt)
		anthSt.Model = clientMdl
		ccSt := bridge.NewResponsesEventToChatState(rt)
		ccSt.Model = clientMdl
		ccSt.IncludeUsage = includeUsage
		var usage protocol.TokenUsage
		var out []sse.Frame
		for _, f := range rawFrames {
			trimmed := bytes.TrimSpace(f.Data)
			if len(trimmed) == 0 {
				continue
			}
			var evt bridge.AnthropicStreamEvent
			if err := json.Unmarshal(trimmed, &evt); err != nil {
				continue
			}
			if evt.Type == "" {
				evt.Type = f.Event
			}
			protocolanthropic.NormalizeStreamUsage(trimmed, &evt, &usage)
			for _, re := range bridge.AnthropicEventToResponsesEvents(rt, &evt, anthSt) {
				for _, ch := range bridge.ResponsesEventToChatChunks(&re, ccSt) {
					raw, _ := json.Marshal(ch)
					out = append(out, sse.Frame{Data: raw})
				}
			}
		}
		for _, re := range bridge.FinalizeAnthropicResponsesStream(anthSt) {
			for _, ch := range bridge.ResponsesEventToChatChunks(&re, ccSt) {
				raw, _ := json.Marshal(ch)
				out = append(out, sse.Frame{Data: raw})
			}
		}
		for _, ch := range bridge.FinalizeResponsesChatStream(ccSt) {
			raw, _ := json.Marshal(ch)
			out = append(out, sse.Frame{Data: raw})
		}
		out = append(out, sse.Frame{Data: []byte("[DONE]")})
		return annotate(out), nil

	case "messages_to_gemini", "responses_to_gemini", "chat_to_gemini":
		return legacyRunGeminiStream(slug, clientMdl, mapping, includeUsage, rtSrc, rt, rawFrames, annotate)

	case "antigravity_messages_claude", "antigravity_messages_gemini",
		"antigravity_responses_claude", "antigravity_responses_gemini",
		"antigravity_chat_claude", "antigravity_chat_gemini":
		return legacyRunAntigravityStream(slug, clientMdl, mapping, includeUsage, rt, rawFrames)
	}
	return nil, fmt.Errorf("unknown route %q", slug)
}

// legacyAccumulateUpstreamUsage runs the exact production reading-loop usage
// accumulators across Messages (NormalizeStreamUsage), Responses
// (ParseSSEUsageBytesWithType plus UsageAccumulator), Chat
// (UsageAccumulator.Observe), and Gemini (NativeExtractGeminiUsage plus
// NativeUsageProjection). It projects the accumulated counts into disjoint
// protocol.TokenUsage buckets and returns zero counts when upstream omits usage.
func legacyAccumulateUpstreamUsage(upstream protocol.ProtocolID, rawFrames []sse.Frame) protocol.TokenUsage {
	switch upstream {
	case protocol.ProtocolAnthropicMessages:
		var u protocol.TokenUsage
		for _, f := range rawFrames {
			trimmed := bytes.TrimSpace(f.Data)
			if len(trimmed) == 0 {
				continue
			}
			var evt bridge.AnthropicStreamEvent
			if err := json.Unmarshal(trimmed, &evt); err != nil {
				continue
			}
			if evt.Type == "" {
				evt.Type = f.Event
			}
			protocolanthropic.NormalizeStreamUsage(trimmed, &evt, &u)
		}
		return u

	case protocol.ProtocolOpenAIResponses:
		var fwd protocolopenai.ForwardUsage
		var acc protocolopenai.UsageAccumulator
		for _, f := range rawFrames {
			trimmed := strings.TrimSpace(string(f.Data))
			if trimmed == "" || trimmed == "[DONE]" {
				continue
			}
			payload := protocolopenai.OpenAICompatPayloadWithEventType(string(f.Data), f.Event)
			var evt bridge.ResponsesStreamEvent
			if err := json.Unmarshal([]byte(payload), &evt); err != nil {
				continue
			}
			protocolopenai.ParseSSEUsageBytesWithType([]byte(payload), evt.Type, &fwd)
			if acc.ObserveResponsesEvent([]byte(payload), &evt) != nil {
				fwd = acc.ForwardUsage()
			}
		}
		effWrite := protocolopenai.EffectiveCacheWriteTokens(fwd.CacheCreationInputTokens, fwd.CacheWriteDetails)
		return protocol.TokenUsage{
			InputTokens:              max(fwd.InputTokens-fwd.CacheReadInputTokens-effWrite, 0),
			OutputTokens:             fwd.OutputTokens,
			CacheCreationInputTokens: effWrite,
			CacheReadInputTokens:     fwd.CacheReadInputTokens,
			ImageOutputTokens:        fwd.ImageOutputTokens,
		}

	case protocol.ProtocolOpenAIChatCompletions:
		var fwd protocolopenai.ForwardUsage
		var acc protocolopenai.UsageAccumulator
		for _, f := range rawFrames {
			trimmed := strings.TrimSpace(string(f.Data))
			if trimmed == "" || trimmed == "[DONE]" {
				continue
			}
			var probe struct {
				Usage json.RawMessage `json:"usage"`
			}
			_ = json.Unmarshal([]byte(trimmed), &probe)
			if len(bytes.TrimSpace(probe.Usage)) > 0 && probe.Usage[0] == '{' {
				if acc.Observe(probe.Usage) != nil {
					fwd = acc.ForwardUsage()
				}
			}
		}
		effWrite := protocolopenai.EffectiveCacheWriteTokens(fwd.CacheCreationInputTokens, fwd.CacheWriteDetails)
		return protocol.TokenUsage{
			InputTokens:              max(fwd.InputTokens-fwd.CacheReadInputTokens-effWrite, 0),
			OutputTokens:             fwd.OutputTokens,
			CacheCreationInputTokens: effWrite,
			CacheReadInputTokens:     fwd.CacheReadInputTokens,
			ImageOutputTokens:        fwd.ImageOutputTokens,
		}

	case protocol.ProtocolGeminiGenerateContent:
		return legacyAccumulateGeminiStreamUsage(rawFrames)
	}
	return protocol.TokenUsage{}
}

// decodeStandaloneUpstreamUsage feeds rawFrames directly into NewStreamDecoder
// for upstream and converts the accumulated ir.Usage into protocol.TokenUsage.
// Streams that complete without any usage event return a zero TokenUsage value.
func decodeStandaloneUpstreamUsage(t *testing.T, upstream protocol.ProtocolID, rawFrames []sse.Frame) protocol.TokenUsage {
	t.Helper()
	dec, err := NewStreamDecoder(upstream)
	require.NoError(t, err)
	var events []ir.Event
	for _, f := range rawFrames {
		batch, dErr := dec.Decode(f)
		require.NoError(t, dErr)
		events = append(events, batch...)
	}
	events = append(events, dec.Close(nil)...)
	resp, err := ir.Accumulate(events)
	require.NoError(t, err)
	if resp.Usage == nil {
		return protocol.TokenUsage{}
	}
	return resp.Usage.ToTokenUsage()
}

// compareRequestEssence diffs two request EssenceDoc summaries after
// canonicalizing JSON-array strings inside tool_result content blocks. Plain
// text tool outputs remain untouched while map-reordered tool_search_output
// payloads compare semantically.
func compareRequestEssence(legDoc, newDoc ir.EssenceDoc) ([]testkit.JSONDiffItem, error) {
	legNorm := normalizeEssenceToolResultJSONStrings(legDoc)
	newNorm := normalizeEssenceToolResultJSONStrings(newDoc)
	lBytes, err := testkit.MarshalDeterministicIndent(legNorm)
	if err != nil {
		return nil, err
	}
	nBytes, err := testkit.MarshalDeterministicIndent(newNorm)
	if err != nil {
		return nil, err
	}
	return testkit.JSONDiff(lBytes, nBytes)
}

// normalizeEssenceToolResultJSONStrings canonicalizes JSON array text inside
// EssenceToolResult.Content without altering plain text tool outputs.
func normalizeEssenceToolResultJSONStrings(doc ir.EssenceDoc) ir.EssenceDoc {
	if len(doc.Messages) == 0 {
		return doc
	}
	out := doc
	out.Messages = slices.Clone(doc.Messages)
	for m := range out.Messages {
		if len(out.Messages[m].Parts) == 0 {
			continue
		}
		out.Messages[m].Parts = slices.Clone(out.Messages[m].Parts)
		for p := range out.Messages[m].Parts {
			res := out.Messages[m].Parts[p].Result
			if res == nil || len(res.Content) == 0 {
				continue
			}
			cpRes := *res
			cpRes.Content = slices.Clone(res.Content)
			for c := range cpRes.Content {
				txt := strings.TrimSpace(cpRes.Content[c].Text)
				if cpRes.Content[c].Kind == ir.PartText && strings.HasPrefix(txt, "[") {
					if canon, err := testkit.CanonicalJSON([]byte(txt)); err == nil {
						cpRes.Content[c].Text = string(canon)
					}
				}
			}
			out.Messages[m].Parts[p].Result = &cpRes
		}
	}
	return out
}

// compareSemanticRequestJSON diffs legacyBytes and newBytes after normalizing
// documented protocol wire-shorthand aliases for upstream. Invalid UTF-8 bytes
// inside JSON strings are allowed so raw binary fixtures compare without error.
func compareSemanticRequestJSON(upstream protocol.ProtocolID, legacyBytes, newBytes []byte) ([]testkit.JSONDiffItem, error) {
	legNorm, err := normalizeWireAliasesJSON(upstream, legacyBytes)
	if err != nil {
		return nil, err
	}
	newNorm, err := normalizeWireAliasesJSON(upstream, newBytes)
	if err != nil {
		return nil, err
	}
	return testkit.JSONDiff(legNorm, newNorm, testkit.WithAllowInvalidUTF8(true))
}

// normalizeWireAliasesJSON canonicalizes protocol-defined shorthand forms on raw
// without altering any semantic field, role, parameter, or attachment. Inputs
// that do not unmarshal as a top-level JSON object return raw unchanged.
func normalizeWireAliasesJSON(upstream protocol.ProtocolID, raw []byte) ([]byte, error) {
	var root map[string]jsontext.Value
	if err := jsonv2.Unmarshal(raw, &root, jsontext.AllowInvalidUTF8(true)); err != nil {
		return raw, nil
	}

	switch upstream {
	case protocol.ProtocolOpenAIResponses:
		if rawInput, ok := root["input"]; ok {
			var items []map[string]jsontext.Value
			if jsonv2.Unmarshal(rawInput, &items, jsontext.AllowInvalidUTF8(true)) == nil {
				for i := range items {
					normalizeResponsesInputItemAlias(items[i])
				}
				if enc, err := jsonv2.Marshal(items, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
					root["input"] = enc
				}
			}
		}

	case protocol.ProtocolAnthropicMessages:
		if rawSys, ok := root["system"]; ok {
			if normSys, changed := normalizeMessagesStringToBlockArray(rawSys); changed {
				root["system"] = normSys
			}
		}
		if rawMsgs, ok := root["messages"]; ok {
			var msgs []map[string]jsontext.Value
			if jsonv2.Unmarshal(rawMsgs, &msgs, jsontext.AllowInvalidUTF8(true)) == nil {
				for i := range msgs {
					if rawCnt, hasCnt := msgs[i]["content"]; hasCnt {
						if normCnt, changed := normalizeMessagesStringToBlockArray(rawCnt); changed {
							msgs[i]["content"] = normCnt
						} else {
							msgs[i]["content"] = normalizeMessagesToolSearchBlocks(rawCnt)
						}
					}
				}
				if enc, err := jsonv2.Marshal(msgs, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
					root["messages"] = enc
				}
			}
		}

	case protocol.ProtocolOpenAIChatCompletions:
		if rawMsgs, ok := root["messages"]; ok {
			var msgs []map[string]jsontext.Value
			if jsonv2.Unmarshal(rawMsgs, &msgs, jsontext.AllowInvalidUTF8(true)) == nil {
				for i := range msgs {
					normalizeChatMessageAlias(msgs[i])
				}
				if enc, err := jsonv2.Marshal(msgs, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
					root["messages"] = enc
				}
			}
		}
	}

	return jsonv2.Marshal(root, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
}

// normalizeResponsesInputItemAlias expands Responses message string shorthand
// into canonical {"type":"message","content":[{"type":"input_text",...}]} form
// and canonicalizes JSON whitespace inside function_call.arguments strings.
func normalizeResponsesInputItemAlias(item map[string]jsontext.Value) {
	var typ, role string
	if rawT, ok := item["type"]; ok {
		_ = jsonv2.Unmarshal(rawT, &typ, jsontext.AllowInvalidUTF8(true))
	}
	if rawR, ok := item["role"]; ok {
		_ = jsonv2.Unmarshal(rawR, &role, jsontext.AllowInvalidUTF8(true))
	}
	if typ == "" && role != "" {
		item["type"] = jsontext.Value(`"message"`)
		typ = "message"
	}
	if typ == "message" {
		if rawCnt, ok := item["content"]; ok {
			var s string
			if jsonv2.Unmarshal(rawCnt, &s, jsontext.AllowInvalidUTF8(true)) == nil {
				partType := "input_text"
				if role == "assistant" {
					partType = "output_text"
				}
				arr, err := jsonv2.Marshal([]map[string]string{{"type": partType, "text": s}}, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
				if err == nil {
					item["content"] = arr
				}
			}
		}
	}
	if typ == "function_call" {
		if rawArgs, ok := item["arguments"]; ok {
			item["arguments"] = canonicalizeJSONStringValue(rawArgs)
		}
	}
	if typ == "function_call_output" {
		if rawOut, ok := item["output"]; ok {
			var s string
			if jsonv2.Unmarshal(rawOut, &s, jsontext.AllowInvalidUTF8(true)) == nil && strings.HasPrefix(strings.TrimSpace(s), "[") {
				item["output"] = canonicalizeJSONStringValue(rawOut)
			}
		}
	}
}

// normalizeMessagesStringToBlockArray converts a non-empty scalar string into
// Anthropic's equivalent [{"type":"text","text":...}] block array.
func normalizeMessagesStringToBlockArray(raw jsontext.Value) (jsontext.Value, bool) {
	var s string
	if jsonv2.Unmarshal(raw, &s, jsontext.AllowInvalidUTF8(true)) != nil || s == "" {
		return raw, false
	}
	enc, err := jsonv2.Marshal([]map[string]string{{"type": "text", "text": s}}, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return raw, false
	}
	return enc, true
}

// normalizeMessagesToolSearchBlocks canonicalizes JSON key order inside
// tool_result string payloads carrying JSON tool_search_output arrays.
func normalizeMessagesToolSearchBlocks(raw jsontext.Value) jsontext.Value {
	var blocks []map[string]jsontext.Value
	if jsonv2.Unmarshal(raw, &blocks, jsontext.AllowInvalidUTF8(true)) != nil {
		return raw
	}
	changed := false
	for i := range blocks {
		var typ string
		if rawT, ok := blocks[i]["type"]; ok {
			_ = jsonv2.Unmarshal(rawT, &typ, jsontext.AllowInvalidUTF8(true))
		}
		if typ == "tool_result" {
			if rawCnt, ok := blocks[i]["content"]; ok {
				norm := canonicalizeJSONStringValue(rawCnt)
				if !bytes.Equal(norm, rawCnt) {
					blocks[i]["content"] = norm
					changed = true
				}
			}
		}
	}
	if !changed {
		return raw
	}
	enc, err := jsonv2.Marshal(blocks, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return raw
	}
	return enc
}

// normalizeChatMessageAlias fills implicit content:null on assistant tool_calls
// turns and canonicalizes JSON whitespace inside function.arguments and JSON tool outputs.
func normalizeChatMessageAlias(msg map[string]jsontext.Value) {
	var role string
	if rawR, ok := msg["role"]; ok {
		_ = jsonv2.Unmarshal(rawR, &role, jsontext.AllowInvalidUTF8(true))
	}
	if role == "assistant" {
		_, hasContent := msg["content"]
		_, hasCalls := msg["tool_calls"]
		_, hasRefusal := msg["refusal"]
		if !hasContent && (hasCalls || hasRefusal) {
			msg["content"] = jsontext.Value("null")
		}
		if rawCalls, ok := msg["tool_calls"]; ok {
			var calls []map[string]jsontext.Value
			if jsonv2.Unmarshal(rawCalls, &calls, jsontext.AllowInvalidUTF8(true)) == nil {
				for i := range calls {
					if rawFn, hasFn := calls[i]["function"]; hasFn {
						var fn map[string]jsontext.Value
						if jsonv2.Unmarshal(rawFn, &fn, jsontext.AllowInvalidUTF8(true)) == nil {
							if rawArgs, hasArgs := fn["arguments"]; hasArgs {
								fn["arguments"] = canonicalizeJSONStringValue(rawArgs)
								if encFn, err := jsonv2.Marshal(fn, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
									calls[i]["function"] = encFn
								}
							}
						}
					}
				}
				if encCalls, err := jsonv2.Marshal(calls, jsonv2.Deterministic(true), jsontext.AllowInvalidUTF8(true)); err == nil {
					msg["tool_calls"] = encCalls
				}
			}
		}
	}
	if role == "tool" {
		if rawCnt, ok := msg["content"]; ok {
			var s string
			if jsonv2.Unmarshal(rawCnt, &s, jsontext.AllowInvalidUTF8(true)) == nil && strings.HasPrefix(strings.TrimSpace(s), "[") {
				msg["content"] = canonicalizeJSONStringValue(rawCnt)
			}
		}
	}
}

// canonicalizeJSONStringValue parses a JSON string containing valid JSON and
// re-serializes the inner JSON deterministically without whitespace differences.
func canonicalizeJSONStringValue(rawStr jsontext.Value) jsontext.Value {
	var inner string
	if jsonv2.Unmarshal(rawStr, &inner, jsontext.AllowInvalidUTF8(true)) != nil {
		return rawStr
	}
	canon, err := testkit.CanonicalJSON([]byte(inner))
	if err != nil {
		return rawStr
	}
	reStr, err := jsonv2.Marshal(string(canon), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return rawStr
	}
	return reStr
}

// tryDecodeClientStream decodes client SSE frames for proto into an accumulated
// ir.Response. Malformed legacy SSE payloads or structural decoder errors return
// a non-nil error so evalStreamContentDiffs classifies them under D3.
func tryDecodeClientStream(proto protocol.ProtocolID, frames []sse.Frame) (*ir.Response, error) {
	dec, err := NewStreamDecoder(proto)
	if err != nil {
		return nil, err
	}
	var events []ir.Event
	rd := sse.NewReader(bytes.NewReader(formatSSEFrames(frames)))
	for rd.Scan() {
		batch, dErr := dec.Decode(rd.Frame())
		if dErr != nil {
			return nil, dErr
		}
		events = append(events, batch...)
	}
	if err := rd.Err(); err != nil {
		return nil, err
	}
	events = append(events, dec.Close(nil)...)
	return ir.Accumulate(events)
}

// normalizeStreamResponseEssence clears per-response synthetic runtime item IDs
// and legacy outputTextPartWire's empty logprobs Extra artifact while keeping
// all text, citations, reasoning, carrier tokens, and tool calls intact. When
// allowSyntheticCallID is true, generated second-call IDs normalize to a fixed placeholder.
func normalizeStreamResponseEssence(doc ir.EssenceDoc, allowSyntheticCallID bool) ir.EssenceDoc {
	out := doc
	if len(doc.Parts) > 0 {
		out.Parts = make([]ir.EssencePart, len(doc.Parts))
		for i, p := range doc.Parts {
			p.ID = ""
			if p.Kind == ir.PartText {
				p.HasExtra = false
			}
			if allowSyntheticCallID && p.Call != nil && p.Call.CallID != "" &&
				(strings.HasPrefix(p.Call.CallID, "item_") || strings.HasPrefix(p.Call.CallID, "toolu_") || strings.HasPrefix(p.Call.CallID, "call_")) &&
				i == 1 {
				cp := *p.Call
				cp.CallID = "<synthesized_call_id>"
				p.Call = &cp
			}
			out.Parts[i] = p
		}
	}
	return out
}

// extractVisibleText concatenates all PartText and PartRefusal segments in resp.
func extractVisibleText(resp *ir.Response) string {
	if resp == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range resp.Parts {
		if p.Kind == ir.PartText || p.Kind == ir.PartRefusal {
			_, _ = b.WriteString(p.Text)
		}
	}
	return b.String()
}

// extractVisibleReasoningText concatenates all client-visible PartReasoning.Segments
// decoded directly from resp before any trc1 carrier envelope unpacking.
func extractVisibleReasoningText(resp *ir.Response) string {
	if resp == nil {
		return ""
	}
	var b strings.Builder
	for _, p := range resp.Parts {
		if p.Kind == ir.PartReasoning && p.Reasoning != nil {
			for _, seg := range p.Reasoning.Segments {
				_, _ = b.WriteString(seg)
			}
		}
	}
	return b.String()
}

// equalIRUsage compares two *ir.Usage values by value equality.
func equalIRUsage(a, b *ir.Usage) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b)
}

// formatFrameFlagSequence renders each SSE frame's label and (Semantic, Terminal)
// flags into a deterministic comma-joined diagnostic string.
func formatFrameFlagSequence(frames []sse.Frame) string {
	parts := make([]string, len(frames))
	for i, f := range frames {
		lbl := f.Event
		if lbl == "" {
			if bytes.Equal(bytes.TrimSpace(f.Data), []byte("[DONE]")) {
				lbl = "[DONE]"
			} else {
				lbl = "data"
			}
		}
		sem := "0"
		if f.Semantic {
			sem = "S"
		}
		term := "0"
		if f.Terminal {
			term = "T"
		}
		parts[i] = fmt.Sprintf("%s(%s%s)", lbl, sem, term)
	}
	return strings.Join(parts, ",")
}

// requestHasLowerableClientTools reports whether a Responses JSON body declares
// or replays custom, namespace, or tool_search tools.
func requestHasLowerableClientTools(raw []byte) bool {
	dec, err := DecodeRequest(protocol.ProtocolOpenAIResponses, raw)
	if err != nil {
		return false
	}
	if len(dec.Namespaces) > 0 {
		return true
	}
	for _, t := range dec.Tools {
		if t.Kind == ir.ToolCustom || t.Kind == ir.ToolClientSearch || t.Namespace != "" {
			return true
		}
	}
	for _, m := range dec.Messages {
		for _, p := range m.Parts {
			if p.Call != nil && (p.Call.Tool.Kind == ir.ToolCustom || p.Call.Tool.Kind == ir.ToolClientSearch || p.Call.Tool.Namespace != "") {
				return true
			}
		}
	}
	return false
}

// extractUpstreamToolsAndCalls decodes encodedBytes for upProto and returns
// declared callable function or tool names in order alongside historical call
// records. Provider-hosted server tools such as web_search or googleSearch are
// skipped so comparisons cover callable declarations and history invocations.
func extractUpstreamToolsAndCalls(t *testing.T, upProto protocol.ProtocolID, encodedBytes []byte) ([]string, []toolCallNameRecord) {
	t.Helper()

	var root map[string]jsontext.Value
	require.NoError(t, jsonv2.Unmarshal(encodedBytes, &root, jsontext.AllowInvalidUTF8(true)))

	var declared []string
	if rawTools, ok := root["tools"]; ok {
		var list []map[string]jsontext.Value
		require.NoError(t, jsonv2.Unmarshal(rawTools, &list, jsontext.AllowInvalidUTF8(true)))
		for _, item := range list {
			if upProto == protocol.ProtocolGeminiGenerateContent {
				if rawDecls, hasDecls := item["functionDeclarations"]; hasDecls {
					var decls []struct {
						Name string `json:"name"`
					}
					require.NoError(t, jsonv2.Unmarshal(rawDecls, &decls, jsontext.AllowInvalidUTF8(true)))
					for _, d := range decls {
						if d.Name != "" {
							declared = append(declared, d.Name)
						}
					}
				}
				continue
			}
			var typ, name string
			if rawT, hasT := item["type"]; hasT {
				_ = jsonv2.Unmarshal(rawT, &typ, jsontext.AllowInvalidUTF8(true))
			}
			if rawN, hasN := item["name"]; hasN {
				_ = jsonv2.Unmarshal(rawN, &name, jsontext.AllowInvalidUTF8(true))
			}
			if typ == "function" && name == "" {
				if rawFn, hasFn := item["function"]; hasFn {
					var fn struct {
						Name string `json:"name"`
					}
					_ = jsonv2.Unmarshal(rawFn, &fn, jsontext.AllowInvalidUTF8(true))
					name = fn.Name
				}
			}
			// Skip provider-hosted server tools such as web_search_20250305 or web_search.
			if strings.HasPrefix(typ, "web_search") || typ == "x_search" {
				continue
			}
			if name != "" {
				declared = append(declared, name)
			}
		}
	}

	var calls []toolCallNameRecord
	switch upProto {
	case protocol.ProtocolAnthropicMessages:
		var msgs []struct {
			Role    string           `json:"role"`
			Content []jsontext.Value `json:"content"`
		}
		if rawM, ok := root["messages"]; ok {
			_ = jsonv2.Unmarshal(rawM, &msgs, jsontext.AllowInvalidUTF8(true))
		}
		for _, m := range msgs {
			if m.Role != "assistant" {
				continue
			}
			for _, blk := range m.Content {
				var tu struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				}
				if jsonv2.Unmarshal(blk, &tu, jsontext.AllowInvalidUTF8(true)) == nil && tu.Type == "tool_use" {
					calls = append(calls, toolCallNameRecord{CallID: tu.ID, Name: tu.Name})
				}
			}
		}

	case protocol.ProtocolOpenAIChatCompletions:
		var msgs []struct {
			Role      string `json:"role"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		if rawM, ok := root["messages"]; ok {
			_ = jsonv2.Unmarshal(rawM, &msgs, jsontext.AllowInvalidUTF8(true))
		}
		for _, m := range msgs {
			for _, tc := range m.ToolCalls {
				calls = append(calls, toolCallNameRecord{CallID: tc.ID, Name: tc.Function.Name})
			}
		}

	case protocol.ProtocolOpenAIResponses:
		var items []struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Name   string `json:"name"`
		}
		if rawIn, ok := root["input"]; ok {
			_ = jsonv2.Unmarshal(rawIn, &items, jsontext.AllowInvalidUTF8(true))
		}
		for _, it := range items {
			if it.Type == "function_call" || it.Type == "custom_tool_call" {
				calls = append(calls, toolCallNameRecord{CallID: it.CallID, Name: it.Name})
			}
		}

	case protocol.ProtocolGeminiGenerateContent:
		var contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				FunctionCall *struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"functionCall"`
			} `json:"parts"`
		}
		if rawC, ok := root["contents"]; ok {
			_ = jsonv2.Unmarshal(rawC, &contents, jsontext.AllowInvalidUTF8(true))
		}
		for _, c := range contents {
			if c.Role != "model" {
				continue
			}
			for _, p := range c.Parts {
				if p.FunctionCall != nil {
					calls = append(calls, toolCallNameRecord{CallID: p.FunctionCall.ID, Name: p.FunctionCall.Name})
				}
			}
		}
	}

	return declared, calls
}

// verifyRestoredClientToolIdentities simulates upstream function calls for each
// declared lowered tool name and verifies that raiseResponseTools restores the
// same client-visible (Kind, Namespace, Name) identity as legacy restoration.
// Mismatched declared tool counts return (nil, false) immediately.
func verifyRestoredClientToolIdentities(
	t *testing.T,
	legMapping bridge.ResponsesClientToolMapping,
	newTM *ToolMap,
	legTools []string,
	newTools []string,
) ([]restoredClientToolRecord, bool) {
	t.Helper()
	if len(legTools) != len(newTools) {
		return nil, false
	}

	records := make([]restoredClientToolRecord, 0, len(newTools))
	allMatch := true

	for i, upName := range newTools {
		legUpName := legTools[i]

		// Restore via convert's raiseResponseTools.
		simArgs := `{"query":"k","input":"raw patch"}`
		resp := &ir.Response{
			ID: "resp_sim",
			Parts: []ir.Part{{
				Kind: ir.PartToolCall,
				ID:   "fc_sim_1",
				Call: &ir.ToolCall{
					CallID:    "call_sim_1",
					Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: upName},
					Arguments: simArgs,
				},
			}},
		}
		raiseResponseTools(resp, newTM)
		gotRef := resp.Parts[0].Call.Tool

		// Restore via legacy bridge.RestoreResponsesClientToolPayload.
		legSimRaw, err := json.Marshal(map[string]any{
			"id":         "resp_sim",
			"object":     "response",
			"created_at": 1760000000,
			"model":      "gpt-5",
			"status":     "completed",
			"output": []any{map[string]any{
				"id":        "fc_sim_1",
				"type":      "function_call",
				"call_id":   "call_sim_1",
				"name":      legUpName,
				"arguments": simArgs,
			}},
		})
		require.NoError(t, err)
		legRestoredRaw, _, err := bridge.RestoreResponsesClientToolPayload(legSimRaw, legMapping)
		require.NoError(t, err)
		legDecoded, err := DecodeResponse(protocol.ProtocolOpenAIResponses, legRestoredRaw)
		require.NoError(t, err)
		require.Len(t, legDecoded.Parts, 1)
		wantRef := legDecoded.Parts[0].Call.Tool

		if gotRef != wantRef {
			allMatch = false
		}
		records = append(records, restoredClientToolRecord{
			UpstreamName: upName,
			ClientKind:   gotRef.Kind,
			Namespace:    gotRef.Namespace,
			ClientName:   gotRef.Name,
		})
	}
	return records, allMatch
}

// isValidToolIdentifierChars reports whether name is non-empty and consists
// solely of ASCII letters, digits, underscores, and hyphens.
func isValidToolIdentifierChars(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		ch := name[i]
		valid := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_' || ch == '-'
		if !valid {
			return false
		}
	}
	return true
}

// indexRegisteredRuleIDs collects all registered strict request validator RuleIDs.
func indexRegisteredRuleIDs() map[string]bool {
	rules := testkit.RegisteredRequestRules()
	out := make(map[string]bool, len(rules))
	for _, r := range rules {
		out[r.RuleID] = true
	}
	return out
}

// requireValidD3Reference verifies that ref names at least one registered
// validator RuleID in registeredRules or starts with a documented https://
// specification URL. Unrecognized citation strings fail t immediately.
func requireValidD3Reference(t *testing.T, ref string, registeredRules map[string]bool) {
	t.Helper()
	if strings.HasPrefix(ref, "https://") {
		return
	}
	for part := range strings.SplitSeq(ref, ",") {
		token := strings.TrimSpace(part)
		if registeredRules[token] {
			return
		}
	}
	t.Fatalf("D3 reference %q is neither a registered RuleID nor an https:// specification URL", ref)
}

// requireValidD3StreamReference verifies that every comma-separated citation in
// ref is a registered request RuleID, a known stream grammar rule, or an
// https:// spec URL. Empty or unrecognized tokens fail t immediately.
func requireValidD3StreamReference(t *testing.T, ref string) {
	t.Helper()
	reqRules := indexRegisteredRuleIDs()
	knownGrammar := map[string]bool{
		"missing_input_tokens_details":       true,
		"missing_output_tokens_details":      true,
		"unexpected_name_on_arguments_delta": true,
		"summary_index_mismatch":             true,
		"invalid_output_index":               true,
		"invalid_tool_input_json":            true,
		"invalid_tool_arguments_json":        true,
		"missing_message_id":                 true,
		"dangling_block_before_error":        true,
		"dangling_item_before_failed":        true,
		"missing_sequence_number":            true,
		"empty_stream":                       true,
		"missing_event_type":                 true,
		"missing_error_object":               true,
		"unclosed_content_block":             true,
		"missing_terminal_event":             true,
		"bare_error_after_response_created":  true,
		"missing_terminal_or_error":          true,
	}
	for part := range strings.SplitSeq(ref, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			t.Fatalf("empty citation token in D3 stream reference %q", ref)
		}
		if strings.HasPrefix(tok, "https://") || reqRules[tok] || knownGrammar[tok] {
			continue
		}
		t.Fatalf("unrecognized D3 stream reference token %q in %q", tok, ref)
	}
}

// collectViolationRuleIDs extracts deduplicated RuleIDs from violations in order.
func collectViolationRuleIDs(violations []testkit.RuleViolation) []string {
	var out []string
	for _, v := range violations {
		if v.RuleID != "" && !slices.Contains(out, v.RuleID) {
			out = append(out, v.RuleID)
		}
	}
	return out
}

// collectGrammarRules extracts deduplicated grammar rule names from violations.
func collectGrammarRules(violations []testkit.Violation) []string {
	var out []string
	for _, v := range violations {
		if v.Rule != "" && !slices.Contains(out, v.Rule) {
			out = append(out, v.Rule)
		}
	}
	return out
}

// selectProtocolSpecRef returns the official specification URL for proto.
func selectProtocolSpecRef(proto protocol.ProtocolID) string {
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		return refAnthropicSpec
	case protocol.ProtocolOpenAIResponses:
		return refOpenAIResponsesSpec
	case protocol.ProtocolGeminiGenerateContent:
		return refGeminiSpec
	default:
		return refOpenAIChatSpec
	}
}

// hasLossKind reports whether losses contains at least one entry with Kind == kind.
func hasLossKind(losses []ir.Loss, kind ir.LossKind) bool {
	for _, l := range losses {
		if l.Kind == kind {
			return true
		}
	}
	return false
}

// pathEquals returns a JSONDiffItem predicate matching any of the exact paths.
func pathEquals(paths ...string) func(testkit.JSONDiffItem) bool {
	return func(it testkit.JSONDiffItem) bool {
		return slices.Contains(paths, it.Path)
	}
}

// pathStartsWith returns a JSONDiffItem predicate matching any path prefixed by prefixes.
func pathStartsWith(prefixes ...string) func(testkit.JSONDiffItem) bool {
	return func(it testkit.JSONDiffItem) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(it.Path, p) {
				return true
			}
		}
		return false
	}
}

// pathContains returns a JSONDiffItem predicate matching any path containing substrs.
func pathContains(substrs ...string) func(testkit.JSONDiffItem) bool {
	return func(it testkit.JSONDiffItem) bool {
		for _, sub := range substrs {
			if strings.Contains(it.Path, sub) {
				return true
			}
		}
		return false
	}
}

// findRequestFixtureByPath loads raw bytes for an exact wire request fixture
// relPath belonging to proto. Missing fixture paths fail t immediately so
// acceptance checks never silently skip target wire scenarios.
func findRequestFixtureByPath(t *testing.T, proto protocol.ProtocolID, relPath string) []byte {
	t.Helper()
	fixtures, err := testkit.WireFixtures(proto, testkit.FixtureRequest)
	require.NoError(t, err)
	for _, f := range fixtures {
		if f.Path == relPath {
			return f.Data
		}
	}
	t.Fatalf("request fixture %s not found for protocol %s", relPath, proto)
	return nil
}

// equalVisibleToolCalls reports whether two visible tool-call slices match identically.
func equalVisibleToolCalls(a, b []ir.EssenceToolCall) bool {
	return slices.Equal(a, b)
}

// stripStreamCarrierAndToolParts clears continuity ReplayTokens from
// PartReasoning while retaining all client-visible PartReasoning.Segments. Pure
// token-only or redacted reasoning shells with zero visible segments are
// dropped alongside PartToolCall items verified separately by toolsEq, and nil
// responses return an empty EssenceDoc.
func stripStreamCarrierAndToolParts(resp *ir.Response, maskSecondCallID bool) ir.EssenceDoc {
	if resp == nil {
		return ir.EssenceDoc{}
	}
	cloned := resp.Clone()
	var kept []ir.Part
	for _, p := range cloned.Parts {
		if p.Kind == ir.PartToolCall {
			continue
		}
		if p.Kind == ir.PartReasoning {
			if p.Reasoning == nil || strings.Join(p.Reasoning.Segments, "") == "" {
				continue
			}
			p.Reasoning.Token = nil
			p.Reasoning.Redacted = false
		}
		kept = append(kept, p)
	}
	cloned.Parts = kept
	return normalizeStreamResponseEssence(ir.ResponseEssence(cloned), maskSecondCallID)
}

// filterNonCarrierNonToolStreamEssDiffs computes Essence diffs on visible
// text, refusal, reasoning segments, and opaque response parts between legResp and newResp.
func filterNonCarrierNonToolStreamEssDiffs(
	_ []testkit.JSONDiffItem,
	legResp, newResp *ir.Response,
) []testkit.JSONDiffItem {
	lDoc := stripStreamCarrierAndToolParts(legResp, false)
	nDoc := stripStreamCarrierAndToolParts(newResp, false)
	lBytes, err := testkit.MarshalDeterministicIndent(lDoc)
	if err != nil {
		return nil
	}
	nBytes, err := testkit.MarshalDeterministicIndent(nDoc)
	if err != nil {
		return nil
	}
	diffs, _ := testkit.JSONDiff(lBytes, nBytes)
	return diffs
}

// filterUsageGrammarRules returns terminal usage grammar rules from legRules.
func filterUsageGrammarRules(legRules []string) []string {
	var out []string
	for _, r := range legRules {
		if r == "missing_input_tokens_details" || r == "missing_output_tokens_details" {
			out = append(out, r)
		}
	}
	return out
}

// filterStructuralStreamGrammarRules removes payload-field rules (usage detail
// sub-objects and unexpected_name_on_arguments_delta) that do not alter SSE
// frame sequences or (Semantic, Terminal) delivery flags.
func filterStructuralStreamGrammarRules(legRules []string) []string {
	var out []string
	for _, r := range legRules {
		switch r {
		case "missing_input_tokens_details", "missing_output_tokens_details", "unexpected_name_on_arguments_delta":
			continue
		default:
			out = append(out, r)
		}
	}
	return out
}

// hasLegacyChatUsageOnlyFrame reports whether frames includes a Chat Completions
// usage-only chunk (empty choices array with non-null usage object).
func hasLegacyChatUsageOnlyFrame(frames []sse.Frame) bool {
	for _, f := range frames {
		trimmed := bytes.TrimSpace(f.Data)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[DONE]")) {
			continue
		}
		var chunk struct {
			Choices []jsontext.Value `json:"choices"`
			Usage   jsontext.Value   `json:"usage"`
		}
		if jsonv2.Unmarshal(trimmed, &chunk, jsontext.AllowInvalidUTF8(true)) == nil &&
			len(chunk.Choices) == 0 && len(chunk.Usage) > 0 && !bytes.Equal(bytes.TrimSpace(chunk.Usage), []byte("null")) {
			return true
		}
	}
	return false
}

// verifyNewStreamFlagInvariants asserts per-frame wire (Semantic, Terminal)
// compliance, single-final-Terminal ordering, and mutual exclusion of Semantic
// and Terminal on ctx.newFrames. Abnormal scenarios must end with a protocol
// error frame, while normal streams require Semantic frame presence to match
// ResponseHasSemanticContent(ctx.newResp).
func verifyNewStreamFlagInvariants(t *testing.T, ctx streamEvalContext) {
	t.Helper()
	verifyClientFrameOutputMeaning(t, ctx.spec.route.Client, ctx.newFrames, ctx.fixturePath, ctx.spec.slug)
	require.NotEmpty(t, ctx.newFrames, "new client stream emitted zero frames on %s (%s)", ctx.fixturePath, ctx.spec.slug)
	for i, f := range ctx.newFrames {
		require.False(t, f.Semantic && f.Terminal,
			"frame[%d] cannot set both Semantic=true and Terminal=true on %s (%s)", i, ctx.fixturePath, ctx.spec.slug)
		if i < len(ctx.newFrames)-1 {
			require.False(t, f.Terminal,
				"premature Terminal=true at frame[%d] of %d on %s (%s)", i, len(ctx.newFrames), ctx.fixturePath, ctx.spec.slug)
		} else {
			require.True(t, f.Terminal,
				"final frame[%d] must set Terminal=true on %s (%s)", i, ctx.fixturePath, ctx.spec.slug)
		}
	}
	if ctx.abnormal {
		require.True(t, hasWireErrorFrame(ctx.spec.route.Client, ctx.newFrames),
			"abnormal stream must terminate with a protocol error frame on %s (%s)", ctx.fixturePath, ctx.spec.slug)
		return
	}
	if ctx.newResp != nil {
		require.Equal(t, ResponseHasSemanticContent(ctx.newResp), hasAnySemanticFrame(ctx.newFrames),
			"Semantic=true frame presence must match ResponseHasSemanticContent on %s (%s)", ctx.fixturePath, ctx.spec.slug)
	}
}

// verifyClientFrameOutputMeaning independently parses every frame in frames for
// clientProto and asserts wire-protocol (Semantic, Terminal) compliance. Any
// misflagged event or non-final Terminal=true frame fails t immediately.
func verifyClientFrameOutputMeaning(
	t *testing.T,
	clientProto protocol.ProtocolID,
	frames []sse.Frame,
	fixturePath, routeSlug string,
) {
	t.Helper()
	mismatches := findWireFrameFlagMismatches(clientProto, frames)
	require.Empty(t, mismatches,
		"new client stream violated per-frame Semantic/Terminal wire contract on %s (%s): %v",
		fixturePath, routeSlug, mismatches)
}

// findWireFrameFlagMismatches inspects every frame in frames against the client
// wire protocol's independent (Semantic, Terminal) contract. It returns a slice
// of human-readable mismatch descriptions when any frame is invalid, misflagged,
// or followed by additional frames after Terminal=true.
func findWireFrameFlagMismatches(clientProto protocol.ProtocolID, frames []sse.Frame) []string {
	var mismatches []string
	terminalCount := 0
	seenRespSemOut := make(map[int]bool)
	seenRespSemID := make(map[string]bool)
	for i, f := range frames {
		label, wantSem, wantTerm, validFrame := expectedWireFrameOutputMeaning(clientProto, f)
		if !validFrame {
			mismatches = append(mismatches, fmt.Sprintf("frame[%d](%s): invalid event for %s", i, label, clientProto))
			continue
		}
		if clientProto == protocol.ProtocolOpenAIResponses {
			if wantSem {
				outIdx, hasOutIdx, itemID, _ := inspectResponsesStreamFrameItem(f.Data)
				if hasOutIdx {
					seenRespSemOut[outIdx] = true
				}
				if itemID != "" {
					seenRespSemID[itemID] = true
				}
			} else if label == "response.output_item.done" {
				outIdx, hasOutIdx, itemID, itemHasSem := inspectResponsesStreamFrameItem(f.Data)
				alreadySaw := (hasOutIdx && seenRespSemOut[outIdx]) || (itemID != "" && seenRespSemID[itemID])
				if !alreadySaw && itemHasSem {
					wantSem = true
					if hasOutIdx {
						seenRespSemOut[outIdx] = true
					}
					if itemID != "" {
						seenRespSemID[itemID] = true
					}
				}
			}
		}
		if f.Semantic != wantSem || f.Terminal != wantTerm {
			mismatches = append(mismatches, fmt.Sprintf(
				"frame[%d](%s): got (Semantic=%v,Terminal=%v), want (Semantic=%v,Terminal=%v)",
				i, label, f.Semantic, f.Terminal, wantSem, wantTerm))
		}
		if f.Terminal {
			terminalCount++
			if i != len(frames)-1 {
				mismatches = append(mismatches, fmt.Sprintf("frame[%d](%s): premature Terminal=true before final frame", i, label))
			}
		}
	}
	if terminalCount > 1 {
		mismatches = append(mismatches, fmt.Sprintf("multiple Terminal=true frames (%d)", terminalCount))
	}
	return mismatches
}

// expectedWireFrameOutputMeaning independently computes the canonical role label
// and expected (Semantic, Terminal, validForProtocol) flags for one wire SSE
// frame. Events unrecognized or malformed under clientProto return validForProtocol=false.
func expectedWireFrameOutputMeaning(clientProto protocol.ProtocolID, f sse.Frame) (string, bool, bool, bool) {
	trimmed := bytes.TrimSpace(f.Data)
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		ev := strings.TrimSpace(f.Event)
		switch ev {
		case "message_start", "content_block_stop", "message_delta", "ping":
			return ev, false, false, true
		case "message_stop", "error":
			return ev, false, true, true
		case "content_block_start":
			var payload struct {
				ContentBlock struct {
					Type string `json:"type"`
					Data string `json:"data"`
				} `json:"content_block"`
			}
			_ = jsonv2.Unmarshal(trimmed, &payload, jsontext.AllowInvalidUTF8(true))
			bt := payload.ContentBlock.Type
			sem := bt == "tool_use" || (bt == "redacted_thinking" && payload.ContentBlock.Data != "")
			return "content_block_start:" + bt, sem, false, true
		case "content_block_delta":
			var payload struct {
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					Signature   string `json:"signature"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			_ = jsonv2.Unmarshal(trimmed, &payload, jsontext.AllowInvalidUTF8(true))
			dt := payload.Delta.Type
			sem := false
			switch dt {
			case "text_delta":
				sem = payload.Delta.Text != ""
			case "thinking_delta":
				sem = payload.Delta.Thinking != ""
			case "signature_delta":
				sem = payload.Delta.Signature != ""
			case "input_json_delta":
				sem = payload.Delta.PartialJSON != ""
			}
			return "content_block_delta:" + dt, sem, false, true
		default:
			return ev, false, false, false
		}

	case protocol.ProtocolOpenAIResponses:
		if bytes.Equal(trimmed, []byte("[DONE]")) {
			// OpenAI Responses SSE does not include a Chat-style [DONE] frame.
			return "[DONE]", false, true, false
		}
		evType, sem, term := classifyResponsesWireFrameWithEvent(trimmed, f.Event)
		if evType == "" {
			return "data", false, term, term
		}
		return evType, sem, term, true

	case protocol.ProtocolOpenAIChatCompletions:
		if bytes.Equal(trimmed, []byte("[DONE]")) {
			return "[DONE]", false, true, true
		}
		var probe struct {
			Error   jsontext.Value `json:"error"`
			Usage   jsontext.Value `json:"usage"`
			Choices []struct {
				FinishReason jsontext.Value `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					Refusal          string `json:"refusal"`
					ToolCalls        []struct {
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if jsonv2.Unmarshal(trimmed, &probe, jsontext.AllowInvalidUTF8(true)) != nil {
			return "invalid_json", false, false, false
		}
		if len(probe.Error) > 0 && !bytes.Equal(bytes.TrimSpace(probe.Error), []byte("null")) {
			return "chat_error", false, true, true
		}
		if len(probe.Choices) == 0 && len(probe.Usage) > 0 && !bytes.Equal(bytes.TrimSpace(probe.Usage), []byte("null")) {
			return "chat_usage", false, false, true
		}
		hasToolOpen := false
		hasToolArgs := false
		hasReasoning := false
		hasRefusal := false
		hasText := false
		hasFinish := false
		for _, ch := range probe.Choices {
			if len(ch.FinishReason) > 0 && !bytes.Equal(bytes.TrimSpace(ch.FinishReason), []byte("null")) {
				hasFinish = true
			}
			for _, tc := range ch.Delta.ToolCalls {
				if tc.ID != "" || tc.Function.Name != "" {
					hasToolOpen = true
				} else {
					hasToolArgs = true
				}
			}
			if ch.Delta.ReasoningContent != "" || ch.Delta.Reasoning != "" {
				hasReasoning = true
			}
			if ch.Delta.Refusal != "" {
				hasRefusal = true
			}
			if ch.Delta.Content != "" {
				hasText = true
			}
		}
		switch {
		case hasToolOpen:
			return "chat_tool_open", true, false, true
		case hasToolArgs:
			return "chat_tool_args_delta", true, false, true
		case hasReasoning:
			return "chat_reasoning_delta", true, false, true
		case hasRefusal:
			return "chat_refusal_delta", true, false, true
		case hasText:
			return "chat_text_delta", true, false, true
		case hasFinish:
			return "chat_finish", false, false, true
		default:
			return "chat_role", false, false, true
		}

	default:
		return f.Event, false, false, false
	}
}

// formatDetailedFrameFlagSequence renders each SSE frame's decoded wire role and
// actual (Semantic, Terminal) flags into a comma-joined diagnostic string.
func formatDetailedFrameFlagSequence(clientProto protocol.ProtocolID, frames []sse.Frame) string {
	parts := make([]string, len(frames))
	for i, f := range frames {
		lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
		sem := "0"
		if f.Semantic {
			sem = "S"
		}
		term := "0"
		if f.Terminal {
			term = "T"
		}
		parts[i] = fmt.Sprintf("%s(%s%s)", lbl, sem, term)
	}
	return strings.Join(parts, ",")
}

// hasAnySemanticFrame reports whether at least one frame in frames carries Semantic=true.
func hasAnySemanticFrame(frames []sse.Frame) bool {
	for _, f := range frames {
		if f.Semantic {
			return true
		}
	}
	return false
}

// hasWireEvent reports whether frames contains an SSE event or JSON payload type matching evType.
func hasWireEvent(frames []sse.Frame, evType string) bool {
	for _, f := range frames {
		if strings.TrimSpace(f.Event) == evType {
			return true
		}
		var probe struct {
			Type string `json:"type"`
		}
		if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true)) == nil &&
			strings.TrimSpace(probe.Type) == evType {
			return true
		}
	}
	return false
}

// hasWireErrorFrame reports whether frames includes a client-protocol error frame.
func hasWireErrorFrame(clientProto protocol.ProtocolID, frames []sse.Frame) bool {
	for _, f := range frames {
		lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
		switch clientProto {
		case protocol.ProtocolAnthropicMessages:
			if lbl == "error" {
				return true
			}
		case protocol.ProtocolOpenAIResponses:
			if lbl == "response.failed" || lbl == "error" {
				return true
			}
		case protocol.ProtocolOpenAIChatCompletions:
			if lbl == "chat_error" {
				return true
			}
		}
	}
	return false
}

// countWireFrameRole counts frames whose expectedWireFrameOutputMeaning role equals role.
func countWireFrameRole(clientProto protocol.ProtocolID, frames []sse.Frame, role string) int {
	n := 0
	for _, f := range frames {
		lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
		if lbl == role {
			n++
		}
	}
	return n
}

// isCarrierSignatureDeltaFrame reports whether f is a Messages signature_delta
// frame whose signature payload parses as a valid trc1 continuity carrier with
// Scheme in allowedSchemes. Malformed JSON payloads, non-delta events, or
// bare non-carrier signatures return false.
func isCarrierSignatureDeltaFrame(f sse.Frame, allowedSchemes ...string) bool {
	if strings.TrimSpace(f.Event) != "content_block_delta" {
		return false
	}
	var payload struct {
		Delta struct {
			Type      string `json:"type"`
			Signature string `json:"signature"`
		} `json:"delta"`
	}
	if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &payload, jsontext.AllowInvalidUTF8(true)) != nil {
		return false
	}
	if payload.Delta.Type != "signature_delta" {
		return false
	}
	c, ok := ir.ParseCarrier(payload.Delta.Signature)
	return ok && slices.Contains(allowedSchemes, c.Scheme)
}

// countCarrierSignatureDeltas counts Messages signature_delta frames carrying
// trc1 continuity carriers matching any scheme in allowedSchemes.
func countCarrierSignatureDeltas(frames []sse.Frame, allowedSchemes ...string) int {
	n := 0
	for _, f := range frames {
		if isCarrierSignatureDeltaFrame(f, allowedSchemes...) {
			n++
		}
	}
	return n
}

// hasMessagesToolUseDeltaCountDiff reports whether legFrames and newFrames open
// the same number of tool_use blocks while differing in input_json_delta frame counts.
func hasMessagesToolUseDeltaCountDiff(legFrames, newFrames []sse.Frame) bool {
	if countWireFrameRole(protocol.ProtocolAnthropicMessages, legFrames, "content_block_start:tool_use") == 0 {
		return false
	}
	if countWireFrameRole(protocol.ProtocolAnthropicMessages, legFrames, "content_block_start:tool_use") !=
		countWireFrameRole(protocol.ProtocolAnthropicMessages, newFrames, "content_block_start:tool_use") {
		return false
	}
	return countWireFrameRole(protocol.ProtocolAnthropicMessages, legFrames, "content_block_delta:input_json_delta") !=
		countWireFrameRole(protocol.ProtocolAnthropicMessages, newFrames, "content_block_delta:input_json_delta")
}

// hasInterleavedResponsesOutputIndices reports whether frames switches to a new
// output_index and later emits events for a previously visited output_index.
func hasInterleavedResponsesOutputIndices(frames []sse.Frame) bool {
	closedPrev := make(map[int]bool)
	prevIdx := -1
	for _, f := range frames {
		var probe struct {
			OutputIndex *int `json:"output_index"`
		}
		if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true)) != nil || probe.OutputIndex == nil {
			continue
		}
		idx := *probe.OutputIndex
		if prevIdx >= 0 && idx != prevIdx {
			if closedPrev[idx] {
				return true
			}
			closedPrev[prevIdx] = true
		}
		prevIdx = idx
	}
	return false
}

// extractCanonicalMessagesToolInputs reconstructs the canonicalized JSON object
// for every tool_use block in frames so D12 streaming-granularity alignment
// proves identical accumulated tool arguments per block. Blocks that emit zero
// input_json_delta chunks fall back to content_block_start.input.
func extractCanonicalMessagesToolInputs(t *testing.T, frames []sse.Frame, fixturePath string) []string {
	t.Helper()
	var results []string
	inTool := false
	var initRaw string
	var buf strings.Builder
	for _, f := range frames {
		ev := strings.TrimSpace(f.Event)
		switch ev {
		case "content_block_start":
			var p struct {
				ContentBlock struct {
					Type  string         `json:"type"`
					Input jsontext.Value `json:"input"`
				} `json:"content_block"`
			}
			_ = jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true))
			if p.ContentBlock.Type == "tool_use" {
				inTool = true
				initRaw = strings.TrimSpace(string(p.ContentBlock.Input))
				buf.Reset()
			}
		case "content_block_delta":
			if !inTool {
				continue
			}
			var p struct {
				Delta struct {
					Type        string `json:"type"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			_ = jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true))
			if p.Delta.Type == "input_json_delta" {
				_, _ = buf.WriteString(p.Delta.PartialJSON)
			}
		case "content_block_stop":
			if !inTool {
				continue
			}
			inTool = false
			raw := strings.TrimSpace(buf.String())
			if raw == "" {
				raw = initRaw
			}
			canon, err := testkit.CanonicalJSON([]byte(raw))
			require.NoError(t, err, "invalid tool_use JSON on %s", fixturePath)
			results = append(results, string(canon))
		}
	}
	return results
}

// isRedactedAnthropicCarrierDoneFrame reports whether f is a summary-less
// OpenAI Responses reasoning output_item.done frame carrying a redacted
// trc1:anthropic continuity carrier, returning its output_index when matched.
// Frames with summary or content parts or non-redacted carriers return (0, false).
func isRedactedAnthropicCarrierDoneFrame(f sse.Frame) (int, bool) {
	var p struct {
		Type        string `json:"type"`
		OutputIndex *int   `json:"output_index"`
		Item        struct {
			Type             string           `json:"type"`
			Summary          []jsontext.Value `json:"summary"`
			Content          []jsontext.Value `json:"content"`
			EncryptedContent string           `json:"encrypted_content"`
		} `json:"item"`
	}
	if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) != nil || p.OutputIndex == nil {
		return 0, false
	}
	if p.Type != "response.output_item.done" || p.Item.Type != "reasoning" ||
		len(p.Item.Summary) > 0 || len(p.Item.Content) > 0 {
		return 0, false
	}
	c, ok := ir.ParseCarrier(p.Item.EncryptedContent)
	if !ok || c.Scheme != ir.SchemeAnthropic || !c.Redacted {
		return 0, false
	}
	return *p.OutputIndex, true
}

// countRedactedAnthropicCarrierItems counts summary-less OpenAI Responses
// reasoning output_item.done frames carrying redacted trc1:anthropic carriers.
func countRedactedAnthropicCarrierItems(frames []sse.Frame) int {
	n := 0
	for _, f := range frames {
		if _, ok := isRedactedAnthropicCarrierDoneFrame(f); ok {
			n++
		}
	}
	return n
}

// stripOpaqueStreamParts returns a cloned copy of resp with PartOpaque entries
// removed so D5 stream checks verify exact equality across all non-opaque parts.
// Nil responses return nil.
func stripOpaqueStreamParts(resp *ir.Response) *ir.Response {
	if resp == nil {
		return nil
	}
	cloned := resp.Clone()
	var kept []ir.Part
	for _, p := range cloned.Parts {
		if p.Kind == ir.PartOpaque {
			continue
		}
		kept = append(kept, p)
	}
	cloned.Parts = kept
	return cloned
}

// assertAlignedFrameFlagsMatch verifies that every frame-sequence divergence
// between ctx.legFrames and ctx.newFrames on normal streams is accounted for by
// an explicit D3 or D12 cause in plan. Intentional fault scenarios return
// after verifyNewStreamFlagInvariants, while all remaining shared frames on
// normal streams must carry zero (Semantic, Terminal) mismatch.
func assertAlignedFrameFlagsMatch(
	t *testing.T,
	ctx streamEvalContext,
	plan streamFlagAlignmentPlan,
) {
	t.Helper()

	// Intentional fault scenarios (stream_truncated / stream_error_event) abort
	// mid-stream; newFrames was verified frame-by-frame and end-to-end via
	// verifyNewStreamFlagInvariants.
	if ctx.abnormal {
		return
	}

	if plan.d12LiveToolInputDeltas || plan.d12OmittedArgsInputDelta {
		legInputs := extractCanonicalMessagesToolInputs(t, ctx.legFrames, ctx.fixturePath)
		newInputs := extractCanonicalMessagesToolInputs(t, ctx.newFrames, ctx.fixturePath)
		require.Equal(t, legInputs, newInputs,
			"input_json_delta alignment requires identical canonical tool_use JSON per block on %s", ctx.fixturePath)
	}

	omitChatRoleOnQuirk := plan.d12ChatResponsesQuirks &&
		countWireFrameRole(protocol.ProtocolOpenAIChatCompletions, ctx.legFrames, "chat_role") == 0

	legCanon := projectAlignedFrameTokens(t, ctx, ctx.legFrames, plan, true, false)
	newCanon := projectAlignedFrameTokens(t, ctx, ctx.newFrames, plan, false, omitChatRoleOnQuirk)

	require.Equal(t, legCanon, newCanon,
		"unexplained frame/flag divergence after ledger-gated alignment on %s | %s:\nlegCanon=%v\nnewCanon=%v\nrawLeg=%s\nrawNew=%s",
		ctx.spec.slug, ctx.fixturePath, legCanon, newCanon,
		formatDetailedFrameFlagSequence(ctx.spec.route.Client, ctx.legFrames),
		formatDetailedFrameFlagSequence(ctx.spec.route.Client, ctx.newFrames))
}

// projectAlignedFrameTokens projects frames into "role(Sem,Term)" tokens,
// applying ONLY the exact frame transforms authorized by plan. Individual
// (Semantic, Terminal) flags are repaired ONLY on legacy frames when
// plan.d3FlagBug is true so new-stream flags remain under direct comparison.
func projectAlignedFrameTokens(
	t *testing.T,
	ctx streamEvalContext,
	frames []sse.Frame,
	plan streamFlagAlignmentPlan,
	isLegacy bool,
	omitChatRoleOnQuirk bool,
) []string {
	t.Helper()
	if isLegacy && plan.d12SequentialItemClosure {
		frames = groupResponsesFramesByOutputIndex(frames)
	}

	filtered := exciseAuthorizedSegmentFrames(t, ctx.spec.route.Client, frames, plan, isLegacy)

	var out []string
	inD12MessagesToolBlock := false
	emittedD12ToolPlaceholder := false
	for _, f := range filtered {
		lbl, wantSem, wantTerm, valid := expectedWireFrameOutputMeaning(ctx.spec.route.Client, f)
		sem := f.Semantic
		term := f.Terminal
		if isLegacy && plan.d3FlagBug {
			if !valid && lbl == "[DONE]" && ctx.spec.route.Client == protocol.ProtocolOpenAIResponses {
				continue
			}
			sem = wantSem
			term = wantTerm
		}

		if isLegacy && plan.d3IncompleteLabel && lbl == "response.completed" {
			lbl = "response.incomplete"
		}
		if !isLegacy && plan.d3MissingInProgress && lbl == "response.in_progress" {
			require.False(t, sem || term, "response.in_progress must carry (Semantic=false,Terminal=false)")
			continue
		}
		if !isLegacy && plan.d3SummaryPartLifecycle &&
			(lbl == "response.reasoning_summary_part.added" || lbl == "response.reasoning_summary_part.done") {
			require.False(t, sem || term, "%s must carry (Semantic=false,Terminal=false)", lbl)
			continue
		}
		if isLegacy && plan.d3IncludeUsage && lbl == "chat_usage" {
			continue
		}
		if isLegacy && plan.d3AntigravityEmptyThinkDelta && isEmptyMessagesThinkingDeltaFrame(f) {
			continue
		}
		if isLegacy && plan.d12AntigravityGroundingMerge && isSecondGroundingTextBlockToken(ctx.spec.route.Client, f, lbl) {
			continue
		}
		if !isLegacy && plan.d12PlainSignatureDelta && isCarrierSignatureDeltaFrame(f, ir.SchemePlain) {
			require.True(t, sem && !term, "trc1:plain continuity signature_delta must carry (Semantic=true,Terminal=false)")
			continue
		}
		if !isLegacy && plan.d12GeminiSignatureDelta && isCarrierSignatureDeltaFrame(f, ir.SchemeGemini) {
			require.True(t, sem && !term, "trc1:gemini continuity signature_delta must carry (Semantic=true,Terminal=false)")
			continue
		}
		if !isLegacy && plan.d12GroundingSourcesFooter && isGroundingSourcesDeltaFrame(ctx.spec.route.Client, f) {
			require.True(t, sem && !term, "Gemini grounding Sources delta frame must carry (Semantic=true,Terminal=false)")
			continue
		}
		if !isLegacy && plan.d3EmptyToolArgs && isEmptyZeroSlotToolArgsDelta(ctx.spec.route.Client, f, lbl) {
			continue
		}
		if !isLegacy && plan.d12ChatResponsesQuirks {
			if lbl == "chat_text_delta" || (omitChatRoleOnQuirk && lbl == "chat_role") {
				continue
			}
		}

		if (plan.d12LiveToolInputDeltas || plan.d12OmittedArgsInputDelta) && ctx.spec.route.Client == protocol.ProtocolAnthropicMessages {
			switch lbl {
			case "content_block_start:tool_use":
				inD12MessagesToolBlock = true
				emittedD12ToolPlaceholder = false
			case "content_block_delta:input_json_delta":
				if inD12MessagesToolBlock {
					require.True(t, sem && !term, "D12 input_json_delta must carry (Semantic=true,Terminal=false)")
					if !emittedD12ToolPlaceholder {
						out = append(out, "content_block_delta:input_json_delta(true,false)")
						emittedD12ToolPlaceholder = true
					}
					continue
				}
			case "content_block_stop":
				if inD12MessagesToolBlock {
					if !emittedD12ToolPlaceholder {
						out = append(out, "content_block_delta:input_json_delta(true,false)")
					}
					inD12MessagesToolBlock = false
					emittedD12ToolPlaceholder = false
				}
			}
		}

		tok := fmt.Sprintf("%s(%v,%v)", lbl, sem, term)
		if isLegacy && plan.d3CustomToolWrap && sem && !term &&
			(lbl == "chat_tool_args_delta" || lbl == "content_block_delta:input_json_delta") &&
			len(out) > 0 && out[len(out)-1] == tok {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// isEmptyZeroSlotToolArgsDelta reports whether f is the "{}" argument delta
// flushed for the first zero-argument function call (index 0) in tool_args_empty.
func isEmptyZeroSlotToolArgsDelta(clientProto protocol.ProtocolID, f sse.Frame, lbl string) bool {
	trimmed := bytes.TrimSpace(f.Data)
	switch clientProto {
	case protocol.ProtocolOpenAIResponses:
		if lbl != "response.function_call_arguments.delta" {
			return false
		}
		var p struct {
			OutputIndex int    `json:"output_index"`
			Delta       string `json:"delta"`
		}
		return jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) == nil &&
			p.OutputIndex == 0 && p.Delta == "{}"

	case protocol.ProtocolOpenAIChatCompletions:
		if lbl != "chat_tool_args_delta" {
			return false
		}
		var p struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Index    int `json:"index"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		return jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) == nil &&
			len(p.Choices) == 1 && len(p.Choices[0].Delta.ToolCalls) == 1 &&
			p.Choices[0].Delta.ToolCalls[0].Index == 0 &&
			p.Choices[0].Delta.ToolCalls[0].Function.Name == "" &&
			p.Choices[0].Delta.ToolCalls[0].Function.Arguments == "{}"
	}
	return false
}

// exciseAuthorizedSegmentFrames removes ONLY the specific multi-frame block
// segment attributable to an authorized D3 structural repair or D12 streaming
// difference. All remaining leading, sibling-item, and trailing frames remain
// intact so projectAlignedFrameTokens compares them 1-to-1.
func exciseAuthorizedSegmentFrames(
	t *testing.T,
	clientProto protocol.ProtocolID,
	frames []sse.Frame,
	plan streamFlagAlignmentPlan,
	isLegacy bool,
) []sse.Frame {
	t.Helper()
	if isLegacy && plan.d3AntigravityQuirkDupReplay {
		frames = exciseDuplicateLegacyToolBlocks(clientProto, frames)
	}
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		if isLegacy && plan.d12HostedSearchOpaque {
			return filterMessagesBlocks(frames, func(blockType, _ string) bool {
				return blockType == "server_tool_use" || blockType == "web_search_tool_result"
			})
		}
		if !isLegacy && (plan.d12RefusalStream || plan.d3QuirkOneShotItem) {
			return filterMessagesBlocks(frames, func(blockType, _ string) bool {
				return blockType == "text"
			})
		}
		if !isLegacy && plan.d12StreamSearchTool {
			return filterMessagesBlocks(frames, func(blockType, name string) bool {
				return blockType == "tool_use" && name == "tool_search"
			})
		}

	case protocol.ProtocolOpenAIResponses:
		if isLegacy && plan.d3UnannouncedServerToolDelta {
			announced := make(map[int]bool)
			var out []sse.Frame
			for _, f := range frames {
				lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
				var probe struct {
					OutputIndex *int `json:"output_index"`
				}
				_ = jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true))
				if lbl == "response.output_item.added" && probe.OutputIndex != nil {
					announced[*probe.OutputIndex] = true
				}
				if lbl == "response.function_call_arguments.delta" && probe.OutputIndex != nil && !announced[*probe.OutputIndex] {
					continue
				}
				out = append(out, f)
			}
			frames = out
		}
		if !isLegacy && plan.d12RedactedCarrierItem {
			redactedIdx := make(map[int]bool)
			for _, f := range frames {
				if outIdx, ok := isRedactedAnthropicCarrierDoneFrame(f); ok {
					require.True(t, f.Semantic && !f.Terminal,
						"redacted trc1:anthropic output_item.done must carry (Semantic=true,Terminal=false)")
					redactedIdx[outIdx] = true
				}
			}
			var out []sse.Frame
			for _, f := range frames {
				var probe struct {
					OutputIndex *int `json:"output_index"`
				}
				if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true)) == nil &&
					probe.OutputIndex != nil && redactedIdx[*probe.OutputIndex] {
					lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
					if lbl == "response.output_item.added" {
						require.False(t, f.Semantic || f.Terminal,
							"redacted reasoning output_item.added must carry (Semantic=false,Terminal=false)")
					}
					continue
				}
				out = append(out, f)
			}
			frames = out
		}
		if plan.d12AntigravityReasoningItem {
			carrierIdx := make(map[int]bool)
			for _, f := range frames {
				if isLegacy {
					if outIdx, ok := isEmptyLegacyResponsesReasoningDoneFrame(f); ok {
						carrierIdx[outIdx] = true
					}
				} else if outIdx, ok := isCarrierOnlyResponsesReasoningDoneFrame(f); ok {
					require.True(t, f.Semantic && !f.Terminal,
						"carrier-only reasoning output_item.done must carry (Semantic=true,Terminal=false)")
					carrierIdx[outIdx] = true
				}
			}
			var out []sse.Frame
			for _, f := range frames {
				var probe struct {
					OutputIndex *int `json:"output_index"`
				}
				if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true)) == nil &&
					probe.OutputIndex != nil && carrierIdx[*probe.OutputIndex] {
					if !isLegacy {
						lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
						if lbl == "response.output_item.added" {
							require.False(t, f.Semantic || f.Terminal,
								"carrier-only reasoning output_item.added must carry (Semantic=false,Terminal=false)")
						}
					}
					continue
				}
				out = append(out, f)
			}
			frames = out
		}
		if plan.d12ScopedCustomRestore {
			skipIdx := make(map[int]bool)
			for _, f := range frames {
				lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
				if lbl != "response.output_item.added" {
					continue
				}
				var p struct {
					OutputIndex *int `json:"output_index"`
					Item        struct {
						Type      string `json:"type"`
						Name      string `json:"name"`
						Namespace string `json:"namespace"`
					} `json:"item"`
				}
				if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) != nil || p.OutputIndex == nil {
					continue
				}
				if isLegacy {
					if p.Item.Type == "function_call" && p.Item.Namespace == "" && strings.Contains(p.Item.Name, "__") {
						skipIdx[*p.OutputIndex] = true
					}
				} else if p.Item.Type == "custom_tool_call" && p.Item.Namespace != "" {
					require.True(t, f.Semantic && !f.Terminal,
						"restored scoped custom_tool_call output_item.added must carry (Semantic=true,Terminal=false)")
					skipIdx[*p.OutputIndex] = true
				}
			}
			var out []sse.Frame
			for _, f := range frames {
				var probe struct {
					OutputIndex *int `json:"output_index"`
				}
				if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true)) == nil &&
					probe.OutputIndex != nil && skipIdx[*probe.OutputIndex] {
					if !isLegacy {
						lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
						switch lbl {
						case "response.output_item.added", "response.custom_tool_call_input.delta":
							require.True(t, f.Semantic && !f.Terminal)
						case "response.custom_tool_call_input.done", "response.output_item.done":
							require.False(t, f.Semantic || f.Terminal)
						}
					}
					continue
				}
				out = append(out, f)
			}
			frames = out
		}
		if !isLegacy && plan.d12RefusalStream {
			var out []sse.Frame
			skipOutputZero := false
			for _, f := range frames {
				lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
				if lbl == "response.output_item.added" {
					var p struct {
						OutputIndex int `json:"output_index"`
						Item        struct {
							Type string `json:"type"`
						} `json:"item"`
					}
					if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) == nil &&
						p.OutputIndex == 0 && p.Item.Type == "message" {
						skipOutputZero = true
						continue
					}
				}
				if skipOutputZero {
					if lbl == "response.output_item.done" {
						skipOutputZero = false
					}
					continue
				}
				out = append(out, f)
			}
			return out
		}
		return frames

	case protocol.ProtocolOpenAIChatCompletions:
		if !isLegacy && plan.d12RefusalStream {
			var out []sse.Frame
			for _, f := range frames {
				lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
				if lbl == "chat_refusal_delta" {
					require.True(t, f.Semantic && !f.Terminal, "chat_refusal_delta must carry (Semantic=true,Terminal=false)")
					continue
				}
				out = append(out, f)
			}
			return out
		}
		if !isLegacy && plan.d12StreamSearchTool {
			var out []sse.Frame
			searchIdx := -1
			for _, f := range frames {
				var p struct {
					Choices []struct {
						Delta struct {
							ToolCalls []struct {
								Index    int `json:"index"`
								Function struct {
									Name string `json:"name"`
								} `json:"function"`
							} `json:"tool_calls"`
						} `json:"delta"`
					} `json:"choices"`
				}
				if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) == nil &&
					len(p.Choices) == 1 && len(p.Choices[0].Delta.ToolCalls) == 1 {
					tc := p.Choices[0].Delta.ToolCalls[0]
					if tc.Function.Name == "tool_search" {
						searchIdx = tc.Index
						continue
					}
					if searchIdx >= 0 && tc.Index == searchIdx && tc.Function.Name == "" {
						continue
					}
				}
				out = append(out, f)
			}
			return out
		}
	}
	return frames
}

// filterMessagesBlocks drops content_block_start..content_block_stop spans on
// Anthropic Messages SSE streams whose opening content_block matches dropPred.
func filterMessagesBlocks(frames []sse.Frame, dropPred func(blockType, name string) bool) []sse.Frame {
	var out []sse.Frame
	dropping := false
	for _, f := range frames {
		ev := strings.TrimSpace(f.Event)
		if ev == "content_block_start" {
			var p struct {
				ContentBlock struct {
					Type string `json:"type"`
					Name string `json:"name"`
				} `json:"content_block"`
			}
			_ = jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true))
			if dropPred(p.ContentBlock.Type, p.ContentBlock.Name) {
				dropping = true
				continue
			}
		}
		if dropping {
			if ev == "content_block_stop" {
				dropping = false
			}
			continue
		}
		out = append(out, f)
	}
	return out
}

// exciseDuplicateLegacyToolBlocks drops only replayed duplicate-ID tool-call
// block segments from legacy Antigravity SSE streams when upstream Gemini
// re-sent an already-emitted explicit functionCall ID. First-seen tool blocks,
// assistant text deltas, and envelope lifecycle frames remain untouched so
// shared frames align 1-to-1 against ir.Sequencer output.
func exciseDuplicateLegacyToolBlocks(clientProto protocol.ProtocolID, frames []sse.Frame) []sse.Frame {
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		seenIDs := make(map[string]bool)
		var out []sse.Frame
		dropping := false
		for _, f := range frames {
			ev := strings.TrimSpace(f.Event)
			if ev == "content_block_start" {
				var p struct {
					ContentBlock struct {
						Type string `json:"type"`
						ID   string `json:"id"`
					} `json:"content_block"`
				}
				_ = jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true))
				if p.ContentBlock.Type == "tool_use" && p.ContentBlock.ID != "" {
					if seenIDs[p.ContentBlock.ID] {
						dropping = true
						continue
					}
					seenIDs[p.ContentBlock.ID] = true
				}
			}
			if dropping {
				if ev == "content_block_stop" {
					dropping = false
				}
				continue
			}
			out = append(out, f)
		}
		return out

	case protocol.ProtocolOpenAIResponses:
		seenCallIDs := make(map[string]bool)
		dupOutputIdx := make(map[int]bool)
		for _, f := range frames {
			lbl, _, _, _ := expectedWireFrameOutputMeaning(clientProto, f)
			if lbl != "response.output_item.added" {
				continue
			}
			var p struct {
				OutputIndex *int `json:"output_index"`
				Item        struct {
					Type   string `json:"type"`
					CallID string `json:"call_id"`
				} `json:"item"`
			}
			if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) == nil &&
				p.OutputIndex != nil && p.Item.Type == "function_call" && p.Item.CallID != "" {
				if seenCallIDs[p.Item.CallID] {
					dupOutputIdx[*p.OutputIndex] = true
				} else {
					seenCallIDs[p.Item.CallID] = true
				}
			}
		}
		var out []sse.Frame
		for _, f := range frames {
			var probe struct {
				OutputIndex *int `json:"output_index"`
			}
			if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &probe, jsontext.AllowInvalidUTF8(true)) == nil &&
				probe.OutputIndex != nil && dupOutputIdx[*probe.OutputIndex] {
				continue
			}
			out = append(out, f)
		}
		return out

	case protocol.ProtocolOpenAIChatCompletions:
		seenIDs := make(map[string]bool)
		dupToolIdx := make(map[int]bool)
		var out []sse.Frame
		for _, f := range frames {
			var p struct {
				Choices []struct {
					Delta struct {
						ToolCalls []struct {
							Index int    `json:"index"`
							ID    string `json:"id"`
						} `json:"tool_calls"`
					} `json:"delta"`
				} `json:"choices"`
			}
			if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) == nil &&
				len(p.Choices) == 1 && len(p.Choices[0].Delta.ToolCalls) == 1 {
				tc := p.Choices[0].Delta.ToolCalls[0]
				if tc.ID != "" {
					if seenIDs[tc.ID] {
						dupToolIdx[tc.Index] = true
						continue
					}
					seenIDs[tc.ID] = true
				} else if dupToolIdx[tc.Index] {
					continue
				}
			}
			out = append(out, f)
		}
		return out
	}
	return frames
}

// groupResponsesFramesByOutputIndex groups interleaved legacy Responses item
// events by output_index in first-seen order. Stream-level lifecycle events
// (response.created, response.completed, [DONE]) remain at the boundaries so
// per-item (Semantic, Terminal) sequences align against ir.Sequencer output.
func groupResponsesFramesByOutputIndex(frames []sse.Frame) []sse.Frame {
	var leading []sse.Frame
	var trailing []sse.Frame
	var order []int
	buckets := make(map[int][]sse.Frame)

	seenItem := false
	for _, f := range frames {
		trimmed := bytes.TrimSpace(f.Data)
		if bytes.Equal(trimmed, []byte("[DONE]")) {
			trailing = append(trailing, f)
			continue
		}
		var probe struct {
			Type        string `json:"type"`
			OutputIndex *int   `json:"output_index"`
		}
		if jsonv2.Unmarshal(trimmed, &probe, jsontext.AllowInvalidUTF8(true)) == nil && probe.OutputIndex != nil {
			seenItem = true
			idx := *probe.OutputIndex
			if _, ok := buckets[idx]; !ok {
				order = append(order, idx)
			}
			buckets[idx] = append(buckets[idx], f)
			continue
		}
		if !seenItem {
			leading = append(leading, f)
		} else {
			trailing = append(trailing, f)
		}
	}

	rebuilt := make([]sse.Frame, 0, len(frames))
	rebuilt = append(rebuilt, leading...)
	for _, idx := range order {
		rebuilt = append(rebuilt, buckets[idx]...)
	}
	rebuilt = append(rebuilt, trailing...)
	return rebuilt
}

// normalizeStreamResponseEssenceForRoute applies normalizeStreamResponseEssence
// and masks per-call runtime identifiers when geminiUpstream is true. Legacy
// Gemini stream converters overwrite every upstream functionCall.id with a
// generated "toolu_" string, so masking CallID keeps tool Kind, Namespace,
// Name, Arguments, count, and order under strict comparison.
func normalizeStreamResponseEssenceForRoute(doc ir.EssenceDoc, allowSyntheticSecondCallID, geminiUpstream bool) ir.EssenceDoc {
	out := normalizeStreamResponseEssence(doc, allowSyntheticSecondCallID)
	if !geminiUpstream || len(out.Parts) == 0 {
		return out
	}
	out.Parts = slices.Clone(out.Parts)
	for i, p := range out.Parts {
		if p.Call != nil && p.Call.CallID != "" {
			cp := *p.Call
			cp.CallID = "<gemini_runtime_call_id>"
			p.Call = &cp
			out.Parts[i] = p
		}
	}
	return out
}

// extractVisibleToolCallsForRoute summarizes client-visible tool calls in resp,
// applying second-call synthetic ID masking when maskSecondCallID is true and
// Gemini runtime CallID normalization when geminiUpstream is true. Nil
// responses return nil without allocating, and continuity tokens on each call
// are cleared so comparison covers client-visible call identity and arguments.
func extractVisibleToolCallsForRoute(resp *ir.Response, maskSecondCallID, geminiUpstream bool) []ir.EssenceToolCall {
	if resp == nil {
		return nil
	}
	ess := normalizeStreamResponseEssenceForRoute(ir.ResponseEssence(resp), maskSecondCallID, geminiUpstream)
	var out []ir.EssenceToolCall
	for _, p := range ess.Parts {
		if p.Call != nil {
			c := *p.Call
			c.Token = nil
			out = append(out, c)
		}
	}
	return out
}

// legacyGeminiFrameStep parses one Gemini SSE frame matching upstream.ReadGeminiStream
// and upstream/gemini.UnwrapGeminiResponse without importing tidwall/gjson.
// Blank lines and empty-candidate heartbeats set skip=true, [DONE] sentinels set
// done=true, and malformed JSON or upstream error payloads return hasErr=true.
func legacyGeminiFrameStep(
	f sse.Frame,
	mergedUsage *map[string]json.RawMessage,
) (payload map[string]any, rawData []byte, skip bool, done bool, completed bool, errMsg string, hasErr bool) {
	trimmed := bytes.TrimSpace(f.Data)
	if len(trimmed) == 0 {
		return nil, nil, true, false, false, "", false
	}
	if bytes.Equal(trimmed, []byte("[DONE]")) {
		return nil, nil, false, true, true, "", false
	}

	var outer map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &outer); err != nil {
		return nil, nil, false, false, false, "Upstream stream contained invalid JSON", true
	}

	// Unwrap optional Code Assist / OAuth {"response": {...}} envelopes when no
	// outer "error" field is present.
	data := trimmed
	if rawErr, hasOuterErr := outer["error"]; !hasOuterErr || bytes.Equal(bytes.TrimSpace(rawErr), []byte("null")) {
		if rawInner, hasResp := outer["response"]; hasResp {
			innerTrimmed := bytes.TrimSpace(rawInner)
			if len(innerTrimmed) > 0 && innerTrimmed[0] == '{' {
				data = innerTrimmed
				outer = nil
				if err := json.Unmarshal(data, &outer); err != nil {
					return nil, nil, false, false, false, "Invalid wrapped upstream response", true
				}
			}
		}
	}

	if f.Event == "error" {
		hasErr = true
	}
	if rawErr, exists := outer["error"]; exists && !bytes.Equal(bytes.TrimSpace(rawErr), []byte("null")) {
		hasErr = true
		var errObj struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(rawErr, &errObj)
		errMsg = strings.TrimSpace(errObj.Message)
	}
	if hasErr {
		if errMsg == "" {
			errMsg = "Upstream stream failed"
		}
		return nil, nil, false, false, false, errMsg, true
	}

	// Empty object or placeholder {"candidates":[]} heartbeats are skipped.
	if len(outer) == 0 {
		return nil, nil, true, false, false, "", false
	}
	if len(outer) == 1 {
		if rawCands, hasCands := outer["candidates"]; hasCands {
			var arr []json.RawMessage
			if bytes.Equal(bytes.TrimSpace(rawCands), []byte("null")) ||
				(json.Unmarshal(rawCands, &arr) == nil && len(arr) == 0) {
				return nil, nil, true, false, false, "", false
			}
		}
	}

	if rawUsage, hasUsage := outer["usageMetadata"]; hasUsage {
		var uFields map[string]json.RawMessage
		if json.Unmarshal(rawUsage, &uFields) == nil {
			if *mergedUsage == nil {
				*mergedUsage = make(map[string]json.RawMessage, len(uFields))
			}
			for k, v := range uFields {
				if !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
					(*mergedUsage)[k] = v
				}
			}
		}
	}

	if rawCands, hasCands := outer["candidates"]; hasCands && !bytes.Equal(bytes.TrimSpace(rawCands), []byte("null")) {
		var cands []struct {
			FinishReason string `json:"finishReason"`
		}
		if err := json.Unmarshal(rawCands, &cands); err != nil {
			return nil, nil, false, false, false, "Invalid upstream candidate list", true
		}
		for _, c := range cands {
			fr := strings.TrimSpace(c.FinishReason)
			if fr != "" && fr != "FINISH_REASON_UNSPECIFIED" {
				completed = true
			}
		}
	}
	if rawPF, hasPF := outer["promptFeedback"]; hasPF {
		var pf struct {
			BlockReason string `json:"blockReason"`
		}
		if json.Unmarshal(rawPF, &pf) == nil {
			br := strings.TrimSpace(pf.BlockReason)
			if br != "" && br != "BLOCK_REASON_UNSPECIFIED" {
				completed = true
			}
		}
	}

	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, nil, false, false, false, "Upstream stream contained invalid JSON", true
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return nil, nil, false, false, false, "Invalid upstream response", true
	}
	return payload, compact.Bytes(), false, false, completed, "", false
}

// legacyAccumulateGeminiStreamUsage merges non-null Gemini usageMetadata fields
// across rawFrames matching upstream.ReadGeminiStream and projects disjoint
// protocol.TokenUsage buckets via bridge.NativeUsageProjection. Streams that
// contain no usageMetadata before [DONE] or an error frame return zero counts.
func legacyAccumulateGeminiStreamUsage(rawFrames []sse.Frame) protocol.TokenUsage {
	var merged map[string]json.RawMessage
	for _, f := range rawFrames {
		_, _, _, done, _, _, hasErr := legacyGeminiFrameStep(f, &merged)
		if done || hasErr {
			break
		}
	}
	if len(merged) == 0 {
		return protocol.TokenUsage{}
	}
	usageBytes, err := json.Marshal(map[string]any{"usageMetadata": merged})
	if err != nil {
		return protocol.TokenUsage{}
	}
	projected := bridge.NativeUsageProjection(bridge.NativeExtractGeminiUsage(usageBytes))
	if projected == nil {
		return protocol.TokenUsage{}
	}
	return *projected
}

// legacyRunGeminiStream drives NativeGeminiMessagesStream or NativeGeminiCompatStream
// (chained through AnthropicEventToResponsesEvents and ResponsesEventToChatChunks
// for OpenAI-compatible clients) matching production upstream/gemini handlers.
// Every emitted client SSE frame is stamped with bridge.CompatOutputMeaning.
func legacyRunGeminiStream(
	slug string,
	clientMdl string,
	mapping bridge.ResponsesClientToolMapping,
	includeUsage bool,
	rtSrc *deterministicBridgeRuntime,
	rt bridge.Runtime,
	rawFrames []sse.Frame,
	annotate func([]sse.Frame) []sse.Frame,
) ([]sse.Frame, error) {
	gemRT := bridge.NativeGeminiRuntime{
		MessageID: func() string { return "msg_legacy_gemini" },
		RandomHex: func(n int) string {
			buf := make([]byte, max(n, 1))
			_, _ = rt.ReadRandom(buf)
			return fmt.Sprintf("%x", buf)
		},
	}

	if slug == "messages_to_gemini" {
		st := bridge.NewNativeGeminiMessagesStream(gemRT)
		var out []sse.Frame
		for ev := range st.Begin("msg_legacy_gemini", clientMdl) {
			if ev.Name == "" {
				continue
			}
			raw, err := json.Marshal(ev.Data)
			if err != nil {
				return nil, err
			}
			out = append(out, sse.Frame{Event: ev.Name, Data: raw})
		}

		var mergedUsage map[string]json.RawMessage
		completed := false
		for _, f := range rawFrames {
			payload, rawData, skip, done, stepComp, errMsg, hasErr := legacyGeminiFrameStep(f, &mergedUsage)
			if skip {
				continue
			}
			if hasErr {
				errRaw, _ := json.Marshal(map[string]any{
					"type":  "error",
					"error": map[string]any{"type": "upstream_error", "message": errMsg},
				})
				out = append(out, sse.Frame{Event: "error", Data: errRaw})
				return annotate(out), nil
			}
			if done {
				completed = true
				break
			}
			if stepComp {
				completed = true
			}
			for ev := range st.Process(payload, rawData) {
				if ev.Name == "" {
					continue
				}
				raw, err := json.Marshal(ev.Data)
				if err != nil {
					return nil, err
				}
				out = append(out, sse.Frame{Event: ev.Name, Data: raw})
			}
		}

		if len(mergedUsage) > 0 {
			usageBytes, _ := json.Marshal(map[string]any{"usageMetadata": mergedUsage})
			var usagePayload map[string]any
			_ = json.Unmarshal(usageBytes, &usagePayload)
			for range st.Process(usagePayload, usageBytes) {
			}
		}

		if !completed {
			errRaw, _ := json.Marshal(map[string]any{
				"type":  "error",
				"error": map[string]any{"type": "upstream_error", "message": "Upstream stream ended before completion"},
			})
			out = append(out, sse.Frame{Event: "error", Data: errRaw})
			return annotate(out), nil
		}

		for ev := range st.Finish() {
			if ev.Name == "" {
				continue
			}
			raw, err := json.Marshal(ev.Data)
			if err != nil {
				return nil, err
			}
			out = append(out, sse.Frame{Event: ev.Name, Data: raw})
		}
		return annotate(out), nil
	}

	// OpenAI-compatible Gemini streams: NativeGeminiCompatStream -> AnthropicEventToResponsesEvents
	// -> ResponsesClientToolStreamRestorer (Responses) or ResponsesEventToChatChunks (Chat).
	st := bridge.NewNativeGeminiCompatStream(gemRT)
	anthState := bridge.NewAnthropicEventToResponsesState(rt)
	anthState.Model = clientMdl
	ccState := bridge.NewResponsesEventToChatState(rt)
	ccState.Model = clientMdl
	ccState.IncludeUsage = includeUsage
	restorer := bridge.NewResponsesClientToolStreamRestorer(mapping)

	var out []sse.Frame
	emitResponsesEvent := func(resEvt bridge.ResponsesStreamEvent) {
		if slug == "responses_to_gemini" {
			raw, err := json.Marshal(resEvt)
			if err != nil {
				return
			}
			restored, _, err := restorer.RestoreEvent(raw)
			if err != nil {
				return
			}
			for _, r := range restored {
				var hdr struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(r, &hdr)
				out = append(out, sse.Frame{Event: hdr.Type, Data: r})
			}
			return
		}
		for _, ch := range bridge.ResponsesEventToChatChunks(&resEvt, ccState) {
			raw, err := json.Marshal(ch)
			if err == nil {
				out = append(out, sse.Frame{Data: raw})
			}
		}
	}
	emitAnthropicEvent := func(evt *bridge.AnthropicStreamEvent) {
		for _, resEvt := range bridge.AnthropicEventToResponsesEvents(rt, evt, anthState) {
			emitResponsesEvent(resEvt)
		}
	}
	emitCompatStreamError := func(errMsg string) []sse.Frame {
		if slug == "responses_to_gemini" {
			errRaw, _ := json.Marshal(map[string]any{
				"type": "response.failed",
				"response": map[string]any{
					"id":         "resp_stream_error",
					"object":     "response",
					"created_at": rt.Now().Unix(),
					"model":      clientMdl,
					"status":     "failed",
					"output":     []any{},
					"error":      map[string]any{"code": "upstream_error", "message": errMsg},
				},
			})
			out = append(out, sse.Frame{Event: "response.failed", Data: errRaw})
			return annotate(out)
		}
		errRaw, _ := json.Marshal(map[string]any{
			"error": map[string]any{"type": "upstream_error", "message": errMsg},
		})
		out = append(out, sse.Frame{Data: errRaw})
		return annotate(out)
	}

	for ev := range st.Begin("msg_legacy_gemini", clientMdl) {
		emitAnthropicEvent(ev)
	}

	var mergedUsage map[string]json.RawMessage
	completed := false
	for _, f := range rawFrames {
		payload, rawData, skip, done, stepComp, errMsg, hasErr := legacyGeminiFrameStep(f, &mergedUsage)
		if skip {
			continue
		}
		if hasErr {
			return emitCompatStreamError(errMsg), nil
		}
		if done {
			completed = true
			break
		}
		if stepComp {
			completed = true
		}
		for ev := range st.Process(payload, rawData) {
			emitAnthropicEvent(ev)
		}
	}

	if len(mergedUsage) > 0 {
		usageBytes, _ := json.Marshal(map[string]any{"usageMetadata": mergedUsage})
		var usagePayload map[string]any
		_ = json.Unmarshal(usageBytes, &usagePayload)
		for range st.Process(usagePayload, usageBytes) {
		}
	}

	if !completed {
		return emitCompatStreamError("Upstream stream ended before completion"), nil
	}

	for ev := range st.Finish() {
		if ev.Type == "message_delta" {
			u := st.Usage()
			anthState.InputTokens = u.InputTokens
			anthState.CacheReadInputTokens = u.CacheReadInputTokens
		}
		emitAnthropicEvent(ev)
	}
	for _, resEvt := range bridge.FinalizeAnthropicResponsesStream(anthState) {
		emitResponsesEvent(resEvt)
	}
	if slug == "chat_to_gemini" {
		for _, ch := range bridge.FinalizeResponsesChatStream(ccState) {
			raw, err := json.Marshal(ch)
			if err == nil {
				out = append(out, sse.Frame{Data: raw})
			}
		}
		out = append(out, sse.Frame{Data: []byte("[DONE]")})
	}
	return annotate(out), nil
}

// TestLegacyDiffStage3GeminiScenarios runs full Stage 3 Gemini differential
// verification (scope "stage3_gemini") across {Messages, Responses, Chat} -> Gemini
// requests, streams, per-frame Semantic/Terminal flags, billing TokenUsage
// accumulators, and lowered Gemini tool names against legacy bridge converters.
// Every observed difference must belong to categories D1 through D13 in
// diff_ledger.json with programmatic acceptance checks, zero billing usage
// divergence, zero unaccounted frame normalization, and zero pending items.
func TestLegacyDiffStage3GeminiScenarios(t *testing.T) {
	acc := &ledgerAccumulator{
		scope:      stage3LedgerScope,
		indexByKey: make(map[string]int),
	}

	t.Run("requests", func(t *testing.T) {
		diffStage3GeminiRequests(t, acc)
	})

	t.Run("streams_flags_and_usage", func(t *testing.T) {
		diffStage3GeminiStreamsAndUsage(t, acc)
	})

	t.Run("tool_names", func(t *testing.T) {
		diffStage3GeminiToolNames(t, acc)
	})

	require.NotEmpty(t, acc.entries, "Stage 3 Gemini diff ledger must contain categorized entries")
	testkit.AssertDiffLedgerScope(t, diffLedgerTestdataDir, stage3LedgerScope, acc.entries)
}

// diffStage3GeminiRequests compares converted Gemini upstream requests across
// messages_to_gemini, responses_to_gemini, and chat_to_gemini over all wire and
// recorded client corpus fixtures plus synthetic Gemini identifier-sanitization
// cases. It enforces strict Q3, Q4, and Q5 laws, upstream tool and historical
// call name parity, programmatic D2, D3, D5, D7, D8, D11, and D13 acceptance
// checks, and stateful LookupToolCall versus CallMemory parity.
func diffStage3GeminiRequests(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	registeredRules := indexRegisteredRuleIDs()

	for _, spec := range stage3GeminiRoutes {
		reqs := allProtocolRequestFixtures(t, spec.route.Client)
		for _, fix := range reqs {
			evalOneRequestFixture(t, acc, registeredRules, spec, fix.Path, fix.Scenario, fix.Data)
		}
	}

	// Exercise Gemini D3+D8 identifier sanitization where legacy NativeConvertClaudeToolsToGeminiTools
	// forwarded digit-prefixed or >64-byte tool names verbatim, violating GEM-TOOL-NAME.
	evalOneRequestFixture(
		t,
		acc,
		registeredRules,
		stage3GeminiRoutes[0],
		"synthetic/messages/gemini_digit_prefix_and_overlong_tool_names.json",
		"gemini_tool_name_sanitization",
		[]byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":256,
			"tools":[
				{"name":"0_rank_candidates","description":"Rank items","input_schema":{"type":"object","properties":{"limit":{"type":"integer"}}}},
				{"name":"enterprise_observability_cluster_diagnostic_latency_histogram_report_v2","description":"Overlong 71-byte Messages tool","input_schema":{"type":"object","properties":{}}}
			],
			"messages":[
				{"role":"user","content":"Rank now."},
				{"role":"assistant","content":[{"type":"tool_use","id":"toolu_rank_1","name":"0_rank_candidates","input":{"limit":3}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_rank_1","content":"ok"}]}
			]
		}`),
	)

	// Verify exact zero-diff parity between legacy LookupToolCall and convert CallMemory
	// across explicit IDs, nameless calls, unsigned parallel siblings (4b05d79a5), and result reordering.
	verifyStage3GeminiCallMemoryParity(t)
}

// verifyStage3GeminiCallMemoryParity asserts strictly zero Essence and semantic
// wire-JSON divergence between legacy NativeGeminiOptions.LookupToolCall and
// convert Options.Calls across Messages, Responses, and Chat origins. It covers
// explicit Gemini call IDs, nameless signed calls, reordered tool results, and
// unsigned parallel sibling calls where only the step-initial call receives a placeholder.
func verifyStage3GeminiCallMemoryParity(t *testing.T) {
	t.Helper()

	for _, tc := range []struct {
		name     string
		bindings map[string]CallBinding
	}{
		{
			name: "explicit_id_and_nameless_signed_calls_with_reordered_results",
			bindings: map[string]CallBinding{
				"toolu_paris": {
					UpstreamID: "gemini-paris",
					Token:      &ir.ReplayToken{Scheme: ir.SchemeGemini, Data: "sig_paris_1"},
				},
				"toolu_london": {
					UpstreamID: "",
					Token:      &ir.ReplayToken{Scheme: ir.SchemeGemini, Data: "sig_london_2"},
				},
			},
		},
		{
			name: "unsigned_parallel_calls_step_first_placeholder_only",
			bindings: map[string]CallBinding{
				"toolu_paris":  {UpstreamID: "gemini-u1", Token: nil},
				"toolu_london": {UpstreamID: "gemini-u2", Token: nil},
			},
		},
	} {
		for _, spec := range stage3GeminiRoutes {
			body := buildTwoCallClientHistory(spec.route.Client, "toolu_paris", "toolu_london")
			mem := newMemCallMemory()
			for k, b := range tc.bindings {
				mem.Remember(k, b)
			}
			lookup := func(id string) (bridge.NativeGeminiToolCall, bool) {
				b, ok := tc.bindings[id]
				if !ok {
					return bridge.NativeGeminiToolCall{}, false
				}
				var sig string
				if b.Token != nil {
					sig = b.Token.Data
				}
				return bridge.NativeGeminiToolCall{ID: b.UpstreamID, Signature: sig}, true
			}

			legBytes, err := legacyConvertGeminiWithLookup(spec.slug, body, lookup)
			require.NoError(t, err, "%s/%s legacy", tc.name, spec.slug)

			ex, err := NewExchange(body, Options{
				Route:       spec.route,
				ClientModel: spec.clientMdl,
				Runtime:     newDeterministicRuntime(),
				Calls:       mem,
			})
			require.NoError(t, err)
			newBytes, err := ex.UpstreamRequest()
			require.NoError(t, err)

			require.Empty(t, testkit.ValidateRequestRules(protocol.ProtocolGeminiGenerateContent, newBytes, spec.validation))
			legIR, err := DecodeRequest(protocol.ProtocolGeminiGenerateContent, legBytes)
			require.NoError(t, err)
			newIR, err := DecodeRequest(protocol.ProtocolGeminiGenerateContent, newBytes)
			require.NoError(t, err)

			essDiffs, err := compareRequestEssence(ir.Essence(legIR), ir.Essence(newIR))
			require.NoError(t, err)
			require.Empty(t, essDiffs, "CallMemory Essence diff on %s/%s: %s", tc.name, spec.slug, testkit.FormatJSONDiff(essDiffs))

			jsonDiffs, err := compareSemanticRequestJSON(protocol.ProtocolGeminiGenerateContent, legBytes, newBytes)
			require.NoError(t, err)
			require.Empty(t, jsonDiffs, "CallMemory JSON diff on %s/%s: %s", tc.name, spec.slug, testkit.FormatJSONDiff(jsonDiffs))
		}
	}
}

// legacyConvertGeminiWithLookup runs the legacy Stage 3 Gemini request pipeline
// with a stateful LookupToolCall callback populated. Responses and Chat client
// payloads traverse their production intermediate Messages hops before
// invoking NativeConvertClaudeMessagesToGeminiGenerateContent.
func legacyConvertGeminiWithLookup(
	slug string,
	clientBody []byte,
	lookup func(string) (bridge.NativeGeminiToolCall, bool),
) ([]byte, error) {
	claudeBody := clientBody
	switch slug {
	case "responses_to_gemini":
		adapted, _, err := legacyAdaptResponsesBody(clientBody)
		if err != nil {
			return nil, err
		}
		var req bridge.ResponsesRequest
		if err := json.Unmarshal(adapted, &req); err != nil {
			return nil, err
		}
		anthReq, err := bridge.ResponsesToAnthropicRequest(&req)
		if err != nil {
			return nil, err
		}
		claudeBody, err = json.Marshal(anthReq)
		if err != nil {
			return nil, err
		}
	case "chat_to_gemini":
		var req bridge.ChatCompletionsRequest
		if err := json.Unmarshal(clientBody, &req); err != nil {
			return nil, err
		}
		rReq, err := bridge.ChatCompletionsToResponses(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, err
		}
		anthReq, err := bridge.ResponsesToAnthropicRequest(rReq)
		if err != nil {
			return nil, err
		}
		claudeBody, err = json.Marshal(anthReq)
		if err != nil {
			return nil, err
		}
	}
	thinking, err := bridge.ResolveGeminiThinking(bridge.ParseGeminiThinkingInput(clientBody), bridge.GeminiThinkingOptions{})
	if err != nil {
		return nil, err
	}
	return bridge.NativeConvertClaudeMessagesToGeminiGenerateContent(bridge.NativeGeminiOptions{
		DummyThoughtSignature: bridge.DummyThoughtSignature,
		LookupToolCall:        lookup,
		Thinking:              thinking,
	}, claudeBody)
}

// diffStage3GeminiStreamsAndUsage runs stream content differential verification,
// independent per-frame Semantic/Terminal flag validation, and ledger-gated
// frame alignment across all three Stage 3 Gemini routes over wire, corpus, and
// tokenless-thought fixtures. It also enforces strictly zero TokenUsage
// divergence between Exchange.Stream, standalone StreamDecoder, and legacy
// Gemini stream usage accumulators.
func diffStage3GeminiStreamsAndUsage(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()

	for _, spec := range stage3GeminiRoutes {
		wireStreams, err := testkit.WireFixtures(spec.route.Upstream, testkit.FixtureStream)
		require.NoError(t, err)
		corpusStreams, err := testkit.CorpusStreams(spec.route.Upstream)
		require.NoError(t, err)
		streams := append(slices.Clone(wireStreams), corpusStreams...)
		// Include a tokenless Gemini thought summary stream so section 6.2.4 D6's
		// unsigned-thought trc1:plain carrier branch is verified alongside trc1:gemini.
		streams = append(streams, testkit.Fixture{
			Protocol: spec.route.Upstream,
			Kind:     testkit.FixtureStream,
			Scenario: "unsigned_thought_summary",
			Path:     "synthetic/gemini/unsigned_thought_summary.sse",
			Data: []byte(
				"data: {\"responseId\":\"gem_unsigned_thought\",\"modelVersion\":\"gemini-2.5-flash\",\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Drafting answer without signature.\",\"thought\":true}]}}]}\n\n" +
					"data: {\"responseId\":\"gem_unsigned_thought\",\"modelVersion\":\"gemini-2.5-flash\",\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Final answer.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":14,\"candidatesTokenCount\":6,\"thoughtsTokenCount\":8,\"totalTokenCount\":28}}\n\n",
			),
		})

		clientWireReqs, err := testkit.WireFixtures(spec.route.Client, testkit.FixtureRequest)
		require.NoError(t, err)
		reqByScenario := make(map[string][]byte, len(clientWireReqs))
		for _, cf := range clientWireReqs {
			reqByScenario[cf.Scenario] = cf.Data
		}

		for _, sFix := range streams {
			reqBytes, ok := reqByScenario[sFix.Scenario]
			if !ok {
				reqBytes = minimalClientRequest(spec.route.Client, true)
			}

			_, mapping, incUsage, legReqErr := legacyConvertRequest(spec.slug, reqBytes)
			require.NoError(t, legReqErr, "legacyConvertRequest(%s) for stream %s", spec.slug, sFix.Path)

			rawFrames, err := sFix.Frames()
			require.NoError(t, err)

			legFrames, err := legacyRunStream(spec.slug, spec.clientMdl, mapping, incUsage, rawFrames)
			require.NoError(t, err)

			ex, err := NewExchange(reqBytes, Options{
				Route:       spec.route,
				ClientModel: spec.clientMdl,
				Runtime:     newDeterministicRuntime(),
			})
			require.NoError(t, err)
			_, err = ex.UpstreamRequest()
			require.NoError(t, err)

			st := ex.Stream()
			var newFrames []sse.Frame
			for _, f := range rawFrames {
				batch, wErr := st.Write(f)
				require.NoError(t, wErr)
				newFrames = append(newFrames, batch...)
			}
			tail, cErr := st.Close(nil)
			require.NoError(t, cErr)
			newFrames = append(newFrames, tail...)

			// 1. Billing usage parity: strictly zero difference allowed across all Gemini streams.
			legUsage := legacyAccumulateUpstreamUsage(spec.route.Upstream, rawFrames)
			var newStreamUsage protocol.TokenUsage
			if st.Summary().Usage != nil {
				newStreamUsage = st.Summary().Usage.ToTokenUsage()
			}
			require.Equal(t, legUsage, newStreamUsage,
				"billing TokenUsage mismatch on Exchange.Stream (%s | %s)", spec.slug, sFix.Path)

			decUsage := decodeStandaloneUpstreamUsage(t, spec.route.Upstream, rawFrames)
			require.Equal(t, legUsage, decUsage,
				"billing TokenUsage mismatch on standalone StreamDecoder (%s | %s)", spec.route.Upstream, sFix.Path)

			// 2. Client stream grammar and independent per-frame wire (Semantic, Terminal) check.
			abnormal := sFix.Scenario == "stream_truncated" || sFix.Scenario == "stream_error_event"
			newViol := testkit.ValidateStreamGrammar(spec.route.Client, newFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})
			require.Empty(t, newViol, "new client stream failed grammar on %s (%s): %v", sFix.Path, spec.slug, newViol)
			verifyClientFrameOutputMeaning(t, spec.route.Client, newFrames, sFix.Path, spec.slug)

			legViol := testkit.ValidateStreamGrammar(spec.route.Client, legFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})

			ctx := streamEvalContext{
				spec:               spec,
				fixturePath:        sFix.Path,
				scenario:           sFix.Scenario,
				abnormal:           abnormal,
				clientIncludeUsage: ex.Info().IncludeUsage,
				legFrames:          legFrames,
				newFrames:          newFrames,
				newLosses:          ex.Losses(),
			}

			// 3. Compare accumulated client responses across all dimensions on normal scenarios.
			if !abnormal {
				legResp, legDecErr := tryDecodeClientStream(spec.route.Client, legFrames)
				_, newResp := decodeRawStreamToResponse(t, spec.route.Client, formatSSEFrames(newFrames))
				ctx.legResp = legResp
				ctx.newResp = newResp
				verifyNewStreamFlagInvariants(t, ctx)

				evalStreamContentDiffs(t, acc, ctx, legViol, legDecErr)
			} else {
				verifyNewStreamFlagInvariants(t, ctx)
			}

			// 4. Strictly compare per-frame (Semantic, Terminal) sequences under D3/D12 ledger gating.
			evalStreamFlagDiffs(t, acc, ctx, legViol)
		}
	}
}

// diffStage3GeminiToolNames evaluates the shared cross-stage tool-name
// differential suite against testdata/golden/diff/tool_names.json and records
// all Stage 3 Gemini D8 tool-name entries into acc. Stage 1, Stage 4, and
// Stage 5 D8 entries returned by the shared suite remain isolated in their own
// scope slices.
func diffStage3GeminiToolNames(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	_, stage3D8, _, _ := runFullToolNameDiffSuite(t)
	for _, entry := range stage3D8 {
		acc.add(entry)
	}
}

// matchStage3GeminiRequestDiffs returns exact JSONPath-scoped D2, D3, D5, D7,
// D8, D11, and D13 ledger exemptions for one Stage 3 Gemini request evaluation.
// Every returned exemption must consume at least one observed Essence or
// semantic wire-JSON diff path in evalOneRequestFixture.
func matchStage3GeminiRequestDiffs(
	spec routeSpec,
	fixturePath string,
	scenario string,
	legViol []testkit.RuleViolation,
	legDecErr error,
) []requestDiffExemption {
	var out []requestDiffExemption
	addLedger := func(
		cat testkit.DiffCategory,
		summary, ref string,
		allowEss func(testkit.JSONDiffItem) bool,
		allowJSON func(testkit.JSONDiffItem) bool,
	) {
		out = append(out, requestDiffExemption{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage3LedgerScope,
				Category:  cat,
				Route:     spec.slug,
				Client:    spec.route.Client,
				Upstream:  spec.route.Upstream,
				Direction: testkit.DiffDirRequest,
				Fixture:   fixturePath,
				Summary:   summary,
				Reference: ref,
			},
			allowEss:  allowEss,
			allowJSON: allowJSON,
		})
	}

	legRules := collectViolationRuleIDs(legViol)

	// 1. D3 + D8: Legacy violated GEM-TOOL-NAME on digit-prefixed or >64-byte tool names.
	if len(legRules) > 0 {
		ref := strings.Join(legRules, ", ")
		summary := fmt.Sprintf("New Gemini request satisfies strict validation whereas legacy output violated [%s].", ref)
		if legDecErr != nil {
			summary = fmt.Sprintf("New Gemini request encodes valid wire fields whereas legacy output violated [%s] (%v).", ref, legDecErr)
		}
		addLedger(testkit.DiffD3, summary, ref,
			pathStartsWith("$.tools", "$.messages"),
			pathStartsWith("$.tools", "$.contents"))
		if slices.Contains(legRules, "GEM-TOOL-NAME") {
			addLedger(testkit.DiffD8,
				"Sanitizes client tool identifiers to Gemini's [a-zA-Z_][a-zA-Z0-9_.:-]{0,63} grammar while restoring original client tool names via ToolMap.", "",
				pathStartsWith("$.tools", "$.messages"),
				pathStartsWith("$.tools", "$.contents"))
		}
	}

	// 2. D5: Foreign Anthropic server_tool_use and web_search_tool_result blocks dropped as OpaqueItems
	// whereas legacy gemini_native.go stringified raw block JSON into Gemini model text parts.
	if spec.slug == "messages_to_gemini" && scenario == "tools_hosted_search" {
		addLedger(testkit.DiffD5,
			"Drops foreign Anthropic server_tool_use and web_search_tool_result history blocks as OpaqueItems with opaque_item_dropped while preserving surviving assistant text instead of stringifying raw block JSON into Gemini model text.", "",
			pathStartsWith("$.messages[1].parts"),
			pathStartsWith("$.contents[1].parts"))
	}

	// 3. D7: Continuity token selection, foreign carrier stripping, and trc1:gemini unpacking
	// on fixtures where legacy and new wire outputs genuinely diverge.
	if scenario == "reasoning_carrier_native" && spec.slug == "messages_to_gemini" {
		addLedger(testkit.DiffD7,
			"Drops foreign trc1:anthropic, trc1:xai, and trc1:openai carriers with replay_token_dropped and coalesces adjacent user turns left by emptied reasoning-only turns.", "",
			pathStartsWith("$.messages"),
			pathStartsWith("$.contents"))
	}
	if scenario == "reasoning_carrier_roundtrip" && spec.slug == "responses_to_gemini" {
		addLedger(testkit.DiffD7,
			"Drops foreign trc1:anthropic carrier with replay_token_dropped and unpacks matching trc1:gemini carrier into a signed Gemini thought part.", "",
			pathStartsWith("$.messages[3].parts"),
			pathStartsWith("$.contents[3].parts"))
	}

	// 4. D11: Chat -> Gemini HistoryNone unsigned reasoning_content drop without <thinking> tags.
	if spec.slug == "chat_to_gemini" && scenario == "reasoning_tool_replay" {
		addLedger(testkit.DiffD11,
			"Drops unsigned historical Chat reasoning_content under HistoryNone with reasoning_text_dropped instead of injecting <thinking>...</thinking> text across intermediate chaining.", "",
			pathStartsWith("$.messages[1].parts"),
			pathStartsWith("$.contents[1].parts"))
	}

	// 5. D2: Single-hop and intermediate-Messages-chaining feature preservation on Gemini requests.
	switch scenario {
	case "document_input":
		if spec.slug == "messages_to_gemini" {
			addLedger(testkit.DiffD2,
				"Encodes base64 PDF document blocks as native Gemini inlineData parts instead of stringifying raw Anthropic document JSON into user text.", "",
				pathStartsWith("$.messages[0].parts"),
				pathStartsWith("$.contents[0].parts"))
		} else {
			addLedger(testkit.DiffD2,
				"Direct conversion to Gemini preserves base64 PDF document blocks as native inlineData parts instead of losing them across intermediate Messages chaining.", "",
				pathStartsWith("$.messages[0].parts"),
				pathStartsWith("$.contents[0].parts"))
		}

	case "image_input":
		addLedger(testkit.DiffD2,
			"Preserves remote HTTPS image URLs as native Gemini fileData parts instead of dropping URL-sourced images in legacy conversion.", "",
			pathStartsWith("$.messages[0].parts"),
			pathStartsWith("$.contents[0].parts"))

	case "structured_output":
		addLedger(testkit.DiffD2,
			"Maps client json_schema structured output constraints onto Gemini generationConfig.responseMimeType and cleaned responseSchema instead of dropping them.", "",
			pathStartsWith("$.output"),
			pathStartsWith("$.generationConfig.responseMimeType", "$.generationConfig.responseSchema"))

	case "max_tokens":
		if spec.slug == "chat_to_gemini" {
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Gemini conversion preserves client max_completion_tokens=32 instead of inheriting the intermediate Responses 128-token floor.", "",
				pathEquals("$.max_output_tokens"),
				pathEquals("$.generationConfig.maxOutputTokens"))
		}

	case "stop_sequence":
		if spec.slug == "chat_to_gemini" {
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Gemini conversion maps Chat stop sequences onto Gemini generationConfig.stopSequences instead of losing them across the intermediate Responses hop.", "",
				pathStartsWith("$.stop"),
				pathStartsWith("$.generationConfig.stopSequences"))
		}

	case "refusal":
		if spec.slug == "responses_to_gemini" || spec.slug == "chat_to_gemini" {
			addLedger(testkit.DiffD2,
				"Direct conversion to Gemini preserves historical assistant refusal turns as model text with refusal_inlined instead of losing them across intermediate Messages chaining.", "",
				pathStartsWith("$.messages"),
				pathStartsWith("$.contents"))
		}

	case "system_roles":
		if spec.slug == "chat_to_gemini" {
			addLedger(testkit.DiffD2,
				"Direct Chat-to-Gemini conversion relocates mid-turn developer instructions into Gemini systemInstruction.parts instead of downgrading them to user messages in the intermediate Responses hop.", "",
				pathStartsWith("$.system", "$.messages"),
				pathStartsWith("$.systemInstruction", "$.contents"))
		} else {
			addLedger(testkit.DiffD2,
				"Preserves discrete multi-block system and developer instructions as separate Gemini systemInstruction.parts entries instead of joining them with newlines.", "",
				pathStartsWith("$.system"),
				pathStartsWith("$.systemInstruction"))
		}

	case "usage_cache":
		if spec.slug == "messages_to_gemini" {
			addLedger(testkit.DiffD2,
				"Preserves discrete multi-block Messages system text as separate Gemini systemInstruction.parts entries instead of joining blocks with newlines.", "",
				pathStartsWith("$.system"),
				pathStartsWith("$.systemInstruction"))
		}

	case "tool_result_error":
		addLedger(testkit.DiffD2,
			"Preserves tool_result error status inside Gemini functionResponse.response.error and maps client tool_choice onto Gemini toolConfig instead of flattening errors into plain content and dropping tool_choice.", "",
			pathStartsWith("$.tool_choice", "$.messages[2].parts[0].result"),
			pathStartsWith("$.toolConfig", "$.contents[2].parts[0].functionResponse.response"))

	case "tool_result_image":
		if spec.slug == "messages_to_gemini" || spec.slug == "responses_to_gemini" {
			addLedger(testkit.DiffD2,
				"Relocates nested tool_result base64 image attachments into sibling Gemini user inlineData parts with media_relocated and maps tool_choice onto toolConfig instead of dropping tool_result images and tool_choice.", "",
				pathStartsWith("$.tool_choice", "$.messages[3]"),
				pathStartsWith("$.toolConfig", "$.contents[2].parts[1]"))
		} else {
			addLedger(testkit.DiffD2,
				"Maps explicit client tool_choice onto Gemini toolConfig.functionCallingConfig instead of dropping tool_choice in legacy conversion.", "",
				pathStartsWith("$.tool_choice"),
				pathStartsWith("$.toolConfig"))
		}
	}

	// D2: Client tool_choice -> Gemini toolConfig.functionCallingConfig on fixtures carrying tool_choice.
	switch scenario {
	case "legacy_history", "reasoning_carrier_native", "reasoning_carrier_roundtrip",
		"reasoning_encrypted_only", "reasoning_token_foreign", "reasoning_tool_replay",
		"tool_single", "tools_custom", "tools_namespace", "tools_search":
		addLedger(testkit.DiffD2,
			"Maps client tool_choice onto Gemini toolConfig.functionCallingConfig instead of dropping tool_choice in legacy conversion.", "",
			pathStartsWith("$.tool_choice"),
			pathStartsWith("$.toolConfig"))
	case "tool_parallel":
		if spec.slug == "messages_to_gemini" {
			addLedger(testkit.DiffD2,
				"Maps client tool_choice onto Gemini toolConfig.functionCallingConfig instead of dropping tool_choice in legacy conversion.", "",
				pathStartsWith("$.tool_choice"),
				pathStartsWith("$.toolConfig"))
		}
	case "tools_hosted_search":
		if spec.slug == "responses_to_gemini" {
			addLedger(testkit.DiffD2,
				"Maps client tool_choice onto Gemini toolConfig.functionCallingConfig instead of dropping tool_choice in legacy conversion.", "",
				pathStartsWith("$.tool_choice"),
				pathStartsWith("$.toolConfig"))
		}
	}

	// D2: Structured JSON-object tool outputs preserved inside Gemini functionResponse.response.
	switch scenario {
	case "legacy_history", "reasoning_carrier_native", "reasoning_carrier_roundtrip",
		"reasoning_encrypted_only", "reasoning_token_foreign", "reasoning_tool_replay",
		"tool_parallel", "tool_single", "tools_namespace", "tools_search":
		addLedger(testkit.DiffD2,
			"Preserves structured JSON object tool outputs inside Gemini functionResponse.response instead of double-encoding JSON objects as stringified content.", "",
			nil,
			func(it testkit.JSONDiffItem) bool {
				return strings.Contains(it.Path, ".functionResponse.response.") ||
					(strings.HasSuffix(it.Path, ".functionResponse") && it.Got != "" && !strings.Contains(it.Got, `"content":`))
			})
	}

	if spec.slug == "messages_to_gemini" && strings.HasPrefix(fixturePath, "corpus/clients/claude-code/") {
		addLedger(testkit.DiffD13,
			"Strips client-only x-anthropic-billing-header telemetry text from Gemini systemInstruction with client_marker_dropped while preserving all remaining system prompt blocks.", "",
			pathEquals("$.system[0].text"),
			pathEquals("$.systemInstruction.parts[0].text"))
		addLedger(testkit.DiffD2,
			"Preserves discrete multi-block Messages system instructions as separate Gemini systemInstruction.parts entries instead of joining blocks with newlines.", "",
			pathStartsWith("$.system[1]"),
			pathStartsWith("$.systemInstruction.parts[1]"))
	}
	if spec.slug == "responses_to_gemini" && strings.HasPrefix(fixturePath, "corpus/clients/codex/") {
		addLedger(testkit.DiffD2,
			"Direct Codex Responses-to-Gemini conversion preserves discrete systemInstruction.parts, maps tool_choice and mixed-tool includeServerSideToolInvocations onto toolConfig, and omits synthetic intermediate 8192 maxOutputTokens.", "",
			pathStartsWith("$.system", "$.tool_choice"),
			pathStartsWith("$.systemInstruction", "$.toolConfig", "$.generationConfig.maxOutputTokens"))
	}

	return out
}

// isValidUpstreamToolIdentifier reports whether name satisfies upProto's
// callable tool identifier character set. Gemini FunctionDeclaration names
// additionally require an ASCII letter or underscore at byte index 0.
func isValidUpstreamToolIdentifier(upProto protocol.ProtocolID, name string) bool {
	if !isValidToolIdentifierChars(name) {
		return false
	}
	if upProto == protocol.ProtocolGeminiGenerateContent {
		c0 := name[0]
		return (c0 >= 'a' && c0 <= 'z') || (c0 >= 'A' && c0 <= 'Z') || c0 == '_'
	}
	return true
}

// isGeminiToolNameSanitizationCase reports whether fixturePath is a synthetic
// D8 tool-identifier sanitization fixture whose upstream tool names intentionally change.
func isGeminiToolNameSanitizationCase(fixturePath string) bool {
	return strings.HasPrefix(fixturePath, "synthetic/messages/gemini_digit_prefix") ||
		strings.HasPrefix(fixturePath, "synthetic/chat/gemini_digit_and_hyphen_prefix")
}

// assertGeminiUpstreamToolsAndCallsMatch verifies item-by-item equality between
// legacy and new declared Gemini functionDeclarations names and historical
// functionCall names on non-D8 request fixtures. Any declared name, call count,
// or call name divergence fails t immediately.
func assertGeminiUpstreamToolsAndCallsMatch(t *testing.T, routeSlug, fixturePath string, legacyBytes, newBytes []byte) {
	t.Helper()
	legTools, legCalls := extractUpstreamToolsAndCalls(t, protocol.ProtocolGeminiGenerateContent, legacyBytes)
	newTools, newCalls := extractUpstreamToolsAndCalls(t, protocol.ProtocolGeminiGenerateContent, newBytes)
	require.Equal(t, legTools, newTools,
		"unexpected Gemini declared tool name mismatch on %s (%s)", fixturePath, routeSlug)
	require.Len(t, newCalls, len(legCalls),
		"unexpected Gemini historical call count mismatch on %s (%s)", fixturePath, routeSlug)
	for i := range newCalls {
		require.Equal(t, legCalls[i].Name, newCalls[i].Name,
			"unexpected Gemini historical call[%d] name mismatch on %s (%s)", i, fixturePath, routeSlug)
	}
}

// isGroundingSourcesDeltaFrame reports whether f is a client text delta frame
// carrying the Markdown "\nSources:\n" footer appended from Gemini
// groundingMetadata. Malformed JSON payloads or non-text events return false
// across Messages, Responses, and Chat client protocols.
func isGroundingSourcesDeltaFrame(clientProto protocol.ProtocolID, f sse.Frame) bool {
	trimmed := bytes.TrimSpace(f.Data)
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		if strings.TrimSpace(f.Event) != "content_block_delta" {
			return false
		}
		var p struct {
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		}
		return jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) == nil &&
			p.Delta.Type == "text_delta" && strings.Contains(p.Delta.Text, "\nSources:\n")

	case protocol.ProtocolOpenAIResponses:
		var p struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		}
		return jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) == nil &&
			p.Type == "response.output_text.delta" && strings.Contains(p.Delta, "\nSources:\n")

	case protocol.ProtocolOpenAIChatCompletions:
		var p struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		return jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) == nil &&
			len(p.Choices) == 1 && strings.Contains(p.Choices[0].Delta.Content, "\nSources:\n")
	}
	return false
}

// countGroundingSourcesDeltas counts client text delta frames in frames that
// carry the Gemini groundingMetadata Markdown Sources footer.
func countGroundingSourcesDeltas(clientProto protocol.ProtocolID, frames []sse.Frame) int {
	n := 0
	for _, f := range frames {
		if isGroundingSourcesDeltaFrame(clientProto, f) {
			n++
		}
	}
	return n
}

// TestLegacyDiffStage5ResponsesToolsScenarios executes full Stage 5 differential
// verification between legacy bridge same-protocol Responses client-tool
// adaptation (AdaptResponsesClientToolsJSONWithMapping,
// RestoreResponsesClientToolPayload, NewResponsesClientToolStreamRestorer, and
// CompatOutputMeaning) and convert's lightweight entry points
// (NeedsResponsesToolAdaptation, AdaptResponsesTools, RestoreResponsesTools, and
// NewResponsesToolStream). Every wire fixture, recorded client corpus request,
// WS warmup continuation turn, and hosted-tool stream must either match with
// zero Essence, JSON, and billing TokenUsage divergence or satisfy programmatic
// D2, D3, D8, and D12 acceptance checks inside diff_ledger.json with zero
// uncategorized differences.
func TestLegacyDiffStage5ResponsesToolsScenarios(t *testing.T) {
	acc := &ledgerAccumulator{
		scope:      stage5LedgerScope,
		indexByKey: make(map[string]int),
	}

	t.Run("requests", func(t *testing.T) {
		diffStage5ResponsesToolRequests(t, acc)
	})

	t.Run("streams_buffered_flags_and_usage", func(t *testing.T) {
		diffStage5ResponsesToolStreamsAndBuffered(t, acc)
	})

	t.Run("tool_names", func(t *testing.T) {
		diffStage5ResponsesToolNames(t, acc)
	})

	require.NotEmpty(t, acc.entries, "Stage 5 diff ledger must contain categorized entries")
	testkit.AssertDiffLedgerScope(t, diffLedgerTestdataDir, stage5LedgerScope, acc.entries)
}

// diffStage5ResponsesToolRequests compares AdaptResponsesTools against legacy
// bridge.AdaptResponsesClientToolsJSONWithMapping across all Responses wire and
// recorded corpus fixtures plus synthetic WS warmup, reset, empty-namespace,
// allowed_tools, and custom-sanitization probes. Every Essence or wire-JSON
// difference must satisfy programmatic D2, D3, or D8 acceptance rules.
func diffStage5ResponsesToolRequests(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	registeredRules := indexRegisteredRuleIDs()
	fnOnlyDialect := Dialect{
		Name:             "openai-apikey",
		Tools:            ToolSupportFunction,
		ToolNameMaxBytes: defaultOpenAIToolNameMaxBytes,
	}

	var cases []stage5RequestCase
	for _, fix := range allProtocolRequestFixtures(t, protocol.ProtocolOpenAIResponses) {
		cases = append(cases, stage5RequestCase{
			fixture: fix.Path,
			body:    fix.Data,
		})
	}

	// Probe 1: additional_tools promotion + plain discovered function "js" alias -> exact zero diff.
	cases = append(cases, stage5RequestCase{
		fixture: "synthetic/responses/stage5_additional_tools_and_discovered_js.json",
		body: []byte(`{
			"model":"gpt-5.3-codex",
			"tool_choice":{"type":"function","namespace":"js","name":"js"},
			"input":[
				{"type":"additional_tools","tools":[{"type":"namespace","name":"browser","tools":[{"type":"function","name":"open","parameters":{"type":"object"}}]}]},
				{"id":"tsc_1","type":"tool_search_call","call_id":"s1","execution":"client","arguments":{"query":"js"}},
				{"type":"tool_search_output","call_id":"s1","execution":"client","status":"completed","tools":[{"type":"function","name":"js","parameters":{"type":"object"}}]},
				{"id":"fc_1","type":"function_call","call_id":"c1","namespace":"js","name":"js","arguments":"{}"},
				{"type":"function_call_output","call_id":"c1","output":"ok"},
				{"id":"fc_2","type":"function_call","call_id":"c2","namespace":"browser","name":"open","arguments":"{}"},
				{"type":"function_call_output","call_id":"c2","output":"opened"}
			],
			"tools":[{"type":"tool_search"}]
		}`),
	})

	// Probe 2: WS warmup turn 1 -> omitted-tools turn 2 with LoweredTools inheritance -> exact zero diff.
	warmupTurn1 := []byte(`{
		"model":"gpt-5.3-codex",
		"tools":[
			{"type":"function","name":"static_first","parameters":{"type":"object"}},
			{"type":"tool_search"},
			{"type":"custom","name":"apply_patch","description":"Patch files","format":{"type":"grammar","syntax":"lark"}},
			{"type":"namespace","name":"codex_app","tools":[{"type":"function","name":"read_resource","parameters":{"type":"object"}}]}
		],
		"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"warmup"}]}]
	}`)
	legWarmBytes, legWarmMap, err := bridge.AdaptResponsesClientToolsJSON(warmupTurn1, "OpenAI")
	require.NoError(t, err)
	var legWarmParsed map[string]any
	require.NoError(t, json.Unmarshal(legWarmBytes, &legWarmParsed))
	legWarmLowered, _ := legWarmParsed["tools"].([]any)

	_, newWarmTM, _, err := AdaptResponsesTools(warmupTurn1, fnOnlyDialect, nil)
	require.NoError(t, err)
	require.NotNil(t, newWarmTM)

	cases = append(cases, stage5RequestCase{
		fixture:         "synthetic/responses/stage5_ws_warmup_omitted_tools_turn2.json",
		legInherited:    legWarmMap,
		legLoweredTools: legWarmLowered,
		newInherited:    newWarmTM,
		body: []byte(`{
			"model":"gpt-5.3-codex",
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"run patch and search"}]},
				{"id":"ctc_w1","type":"custom_tool_call","call_id":"c_p1","name":"apply_patch","input":"*** Begin Patch\n+line"},
				{"type":"custom_tool_call_output","call_id":"c_p1","output":"patched"},
				{"id":"tsc_w2","type":"tool_search_call","call_id":"c_s1","execution":"client","arguments":{"query":"subagent"}},
				{"type":"tool_search_output","call_id":"c_s1","execution":"client","status":"completed","tools":[
					{"type":"namespace","name":"multi_agent_v1","tools":[{"type":"function","name":"spawn_agent","parameters":{"type":"object"}}]}
				]}
			]
		}`),
	})

	// Probe 3: explicit tools: [] reset with historical custom/search/namespace calls (legacy D3 bug).
	resetFixture := "synthetic/responses/stage5_explicit_reset_history_lowering.json"
	cases = append(cases, stage5RequestCase{
		fixture:           resetFixture,
		legInherited:      legWarmMap,
		legLoweredTools:   legWarmLowered,
		newInherited:      newWarmTM,
		allowToolNameDiff: true,
		body: []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"summarize prior steps"}]},
				{"id":"ctc_r1","type":"custom_tool_call","call_id":"c_p1","name":"apply_patch","input":"*** Begin Patch"},
				{"id":"ctco_r1","type":"custom_tool_call_output","call_id":"c_p1","output":"ok"},
				{"id":"tsc_r2","type":"tool_search_call","call_id":"c_s1","execution":"client","arguments":{"query":"git"}},
				{"id":"tso_r2","type":"tool_search_output","call_id":"c_s1","execution":"client","status":"completed","tools":[]},
				{"id":"fc_r3","type":"function_call","call_id":"c_g1","namespace":"codex_app","name":"read_resource","arguments":"{}"},
				{"type":"function_call_output","call_id":"c_g1","output":"resource"}
			]
		}`),
		exemptions: []requestDiffExemption{{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage5LedgerScope,
				Category:  testkit.DiffD3,
				Route:     stage5ResponsesRouteSlug,
				Client:    protocol.ProtocolOpenAIResponses,
				Upstream:  protocol.ProtocolOpenAIResponses,
				Direction: testkit.DiffDirRequest,
				Fixture:   resetFixture,
				Summary:   "Lowers historical custom_tool_call, custom_tool_call_output, tool_search_call, and tool_search_output items when tools is explicitly reset to [] whereas legacy bridge left them unlowered.",
				Reference: "RSP-DIALECT-FUNCTION-ONLY",
			},
			allowEss:  pathStartsWith("$.messages["),
			allowJSON: pathStartsWith("$.input["),
		}},
	})

	// Probe 4: empty namespace group declaration + namespace group tool_choice (legacy D3 bug).
	emptyNSFixture := "synthetic/responses/stage5_empty_namespace_declaration.json"
	cases = append(cases, stage5RequestCase{
		fixture:           emptyNSFixture,
		allowToolNameDiff: true,
		body: []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[{"type":"namespace","name":"empty_ns","tools":[]}],
			"tool_choice":{"type":"namespace","name":"empty_ns"},
			"input":"hello"
		}`),
		exemptions: []requestDiffExemption{{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage5LedgerScope,
				Category:  testkit.DiffD3,
				Route:     stage5ResponsesRouteSlug,
				Client:    protocol.ProtocolOpenAIResponses,
				Upstream:  protocol.ProtocolOpenAIResponses,
				Direction: testkit.DiffDirRequest,
				Fixture:   emptyNSFixture,
				Summary:   "Strips empty namespace declarations and lowers their namespace group tool_choice to auto whereas legacy FlattenResponsesNamespaces left unlowered namespace declarations in tools[].",
				Reference: "RSP-DIALECT-FUNCTION-ONLY",
			},
			allowEss:  pathStartsWith("$.tool_choice"),
			allowJSON: pathStartsWith("$.tools", "$.tool_choice"),
		}},
	})

	// Probe 5: allowed_tools selector referencing custom, tool_search, namespace group, and namespaced function tools (legacy D3 bug).
	allowedToolsFixture := "synthetic/responses/stage5_allowed_tools_choice_lowering.json"
	cases = append(cases, stage5RequestCase{
		fixture: allowedToolsFixture,
		body: []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[
				{"type":"custom","name":"apply_patch"},
				{"type":"tool_search"},
				{"type":"namespace","name":"git","tools":[
					{"type":"function","name":"status","parameters":{"type":"object"}},
					{"type":"function","name":"diff","parameters":{"type":"object"}}
				]}
			],
			"tool_choice":{
				"type":"allowed_tools",
				"mode":"required",
				"tools":[
					{"type":"custom","name":"apply_patch"},
					{"type":"tool_search"},
					{"type":"namespace","name":"git"},
					{"type":"function","namespace":"git","name":"status"}
				]
			},
			"input":"check repo"
		}`),
		exemptions: []requestDiffExemption{{
			entry: testkit.DiffLedgerEntry{
				Scope:     stage5LedgerScope,
				Category:  testkit.DiffD3,
				Route:     stage5ResponsesRouteSlug,
				Client:    protocol.ProtocolOpenAIResponses,
				Upstream:  protocol.ProtocolOpenAIResponses,
				Direction: testkit.DiffDirRequest,
				Fixture:   allowedToolsFixture,
				Summary:   "Lowers custom, tool_search, namespace-group, and namespaced function selectors inside tool_choice.allowed_tools to standard function references whereas legacy bridge left unlowered client tool kinds in tool_choice.tools[].",
				Reference: refOpenAIResponsesSpec,
			},
			allowEss:  pathStartsWith("$.tool_choice"),
			allowJSON: pathStartsWith("$.tool_choice"),
		}},
	})

	// Probe 6: sanitized punctuation custom tool + custom child inside namespace (D2 + D3 + D8).
	sanitizedCustomFixture := "synthetic/responses/stage5_custom_punctuation_and_namespaced_custom.json"
	cases = append(cases, stage5RequestCase{
		fixture:           sanitizedCustomFixture,
		allowToolNameDiff: true,
		body: []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[
				{"type":"custom","name":"code.exec","description":"Run code"},
				{"type":"namespace","name":"patcher","tools":[
					{"type":"custom","name":"apply_patch","description":"Scoped patch"},
					{"type":"function","name":"check","parameters":{"type":"object"}}
				]}
			],
			"tool_choice":{"type":"custom","name":"code.exec"},
			"input":[
				{"type":"message","role":"user","content":"run"},
				{"id":"ctc_1","type":"custom_tool_call","call_id":"c1","name":"code.exec","input":"pwd"},
				{"type":"custom_tool_call_output","call_id":"c1","output":"ok"}
			]
		}`),
		exemptions: []requestDiffExemption{
			{
				entry: testkit.DiffLedgerEntry{
					Scope:     stage5LedgerScope,
					Category:  testkit.DiffD2,
					Route:     stage5ResponsesRouteSlug,
					Client:    protocol.ProtocolOpenAIResponses,
					Upstream:  protocol.ProtocolOpenAIResponses,
					Direction: testkit.DiffDirRequest,
					Fixture:   sanitizedCustomFixture,
					Summary:   "Preserves and lowers custom tools declared inside namespace groups (patcher__apply_patch) whereas legacy FlattenResponsesNamespaces silently dropped non-function namespace children.",
				},
				allowEss:  pathStartsWith("$.tools[1]", "$.tools[2]"),
				allowJSON: pathStartsWith("$.tools[1]", "$.tools[2]"),
			},
			{
				entry: testkit.DiffLedgerEntry{
					Scope:     stage5LedgerScope,
					Category:  testkit.DiffD3,
					Route:     stage5ResponsesRouteSlug,
					Client:    protocol.ProtocolOpenAIResponses,
					Upstream:  protocol.ProtocolOpenAIResponses,
					Direction: testkit.DiffDirRequest,
					Fixture:   sanitizedCustomFixture,
					Summary:   "Sanitizes lowered custom tool identifier code.exec to code_exec in tools[] and tool_choice to satisfy ^[a-zA-Z0-9_-]{1,64}$ whereas legacy bridge emitted illegal punctuation.",
					Reference: "RSP-TOOL-NAME",
				},
				allowEss:  pathStartsWith("$.tools[0]", "$.tool_choice"),
				allowJSON: pathStartsWith("$.tools[0]", "$.tool_choice"),
			},
			{
				entry: testkit.DiffLedgerEntry{
					Scope:     stage5LedgerScope,
					Category:  testkit.DiffD8,
					Route:     stage5ResponsesRouteSlug,
					Client:    protocol.ProtocolOpenAIResponses,
					Upstream:  protocol.ProtocolOpenAIResponses,
					Direction: testkit.DiffDirRequest,
					Fixture:   sanitizedCustomFixture,
					Summary:   "Rewrites lowered historical custom tool call name code.exec -> code_exec upstream while restoring original client names.",
				},
				allowEss:  pathStartsWith("$.messages["),
				allowJSON: pathStartsWith("$.input["),
			},
		},
	})

	spec := routeSpec{
		slug: stage5ResponsesRouteSlug,
		route: Route{
			Client:   protocol.ProtocolOpenAIResponses,
			Upstream: protocol.ProtocolOpenAIResponses,
			Dialect:  fnOnlyDialect,
		},
		clientMdl: "gpt-5",
		validation: testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			var legBytes []byte
			var err error
			if len(tc.legLoweredTools) > 0 {
				legBytes, _, err = bridge.AdaptResponsesClientToolsJSONWithMapping(tc.body, "OpenAI", tc.legInherited, tc.legLoweredTools)
			} else {
				legBytes, _, err = bridge.AdaptResponsesClientToolsJSONWithMapping(tc.body, "OpenAI", tc.legInherited)
			}
			require.NoError(t, err)

			needs := NeedsResponsesToolAdaptation(fnOnlyDialect, tc.body, tc.newInherited)
			newBytes, _, newLosses, err := AdaptResponsesTools(tc.body, fnOnlyDialect, tc.newInherited)
			require.NoError(t, err)
			newBytes2, _, _, err := AdaptResponsesTools(tc.body, fnOnlyDialect, tc.newInherited)
			require.NoError(t, err)

			require.True(t, bytes.Equal(newBytes, newBytes2), "AdaptResponsesTools must satisfy Q5 byte determinism on %s", tc.fixture)
			if !needs {
				require.True(t, bytes.Equal(tc.body, newBytes), "non-adapted request %s must stay byte-for-byte identical", tc.fixture)
			}

			violations := testkit.ValidateResponsesRequest(newBytes, testkit.RequestValidationOptions{
				DialectRules: []string{"function-only"},
			})
			require.Empty(t, violations, "function-only violations on %s: %v", tc.fixture, violations)

			if !tc.allowToolNameDiff {
				legTools, legCalls := extractUpstreamToolsAndCalls(t, protocol.ProtocolOpenAIResponses, legBytes)
				newTools, newCalls := extractUpstreamToolsAndCalls(t, protocol.ProtocolOpenAIResponses, newBytes)
				require.Equal(t, legTools, newTools, "declared upstream tool names must match legacy on %s", tc.fixture)
				require.Equal(t, legCalls, newCalls, "historical call names must match legacy on %s", tc.fixture)
			}

			legIR, err := DecodeRequest(protocol.ProtocolOpenAIResponses, legBytes)
			require.NoError(t, err)
			newIR, err := DecodeRequest(protocol.ProtocolOpenAIResponses, newBytes)
			require.NoError(t, err)

			essDiffs, err := compareRequestEssence(ir.Essence(legIR), ir.Essence(newIR))
			require.NoError(t, err)
			semDiffs, err := compareSemanticRequestJSON(protocol.ProtocolOpenAIResponses, legBytes, newBytes)
			require.NoError(t, err)

			if len(essDiffs) == 0 && len(semDiffs) == 0 {
				require.Empty(t, tc.exemptions, "unused exemptions declared on zero-diff Stage 5 fixture %s", tc.fixture)
				return
			}

			reqCtx := requestEvalContext{
				spec:        spec,
				fixturePath: tc.fixture,
				clientBody:  tc.body,
				legacyBytes: legBytes,
				newBytes:    newBytes,
				newLosses:   newLosses,
			}
			remEss := slices.Clone(essDiffs)
			remSem := slices.Clone(semDiffs)
			for _, ex := range tc.exemptions {
				hits := 0
				if ex.allowEss != nil {
					before := len(remEss)
					remEss = slices.DeleteFunc(remEss, ex.allowEss)
					hits += before - len(remEss)
				}
				if ex.allowJSON != nil {
					before := len(remSem)
					remSem = slices.DeleteFunc(remSem, ex.allowJSON)
					hits += before - len(remSem)
				}
				require.Greater(t, hits, 0, "unused Stage 5 request exemption %s on %s", ex.entry.Category, tc.fixture)
				verifyRequestLedgerAcceptance(t, ex.entry, reqCtx, registeredRules)
				acc.add(ex.entry)
			}

			if len(remEss) > 0 || len(remSem) > 0 {
				t.Fatalf("uncategorized Stage 5 request diffs on %s:\n  essence=%s\n  wire=%s",
					tc.fixture, testkit.FormatJSONDiff(remEss), testkit.FormatJSONDiff(remSem))
			}
		})
	}
}

// diffStage5ResponsesToolStreamsAndBuffered compares NewResponsesToolStream and
// RestoreResponsesTools against legacy NewResponsesClientToolStreamRestorer,
// RestoreResponsesClientToolPayload, and CompatOutputMeaning across all wire
// Responses streams/responses and synthetic lowered tool + hosted-event streams.
// Billing TokenUsage must match identically while frame and payload diffs record
// verified D2, D3, D8, or D12 ledger entries.
func diffStage5ResponsesToolStreamsAndBuffered(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()

	var cases []stage5StreamCase
	streamFixtures, err := testkit.WireFixtures(protocol.ProtocolOpenAIResponses, testkit.FixtureStream)
	require.NoError(t, err)
	respFixtures, err := testkit.WireFixtures(protocol.ProtocolOpenAIResponses, testkit.FixtureResponse)
	require.NoError(t, err)
	respByScenario := make(map[string][]byte, len(respFixtures))
	for _, rf := range respFixtures {
		respByScenario[rf.Scenario] = rf.Data
	}
	for _, sf := range streamFixtures {
		cases = append(cases, stage5StreamCase{
			fixture:      sf.Path,
			scenario:     sf.Scenario,
			rawSSE:       sf.Data,
			bufferedBody: respByScenario[sf.Scenario],
			abnormal:     sf.Scenario == "stream_truncated" || sf.Scenario == "stream_error_event",
		})
	}

	sharedLegMap := bridge.ResponsesClientToolMapping{
		CustomTools: map[string]bool{"apply_patch": true},
		ToolSearch:  true,
		NamespaceTools: map[string]bridge.ResponsesNamespaceName{
			"collaboration__spawn_agent": {Namespace: "collaboration", Name: "spawn_agent"},
			"enterprise_observability_telemetry_connector__query_di__5375327d": {
				Namespace: "enterprise_observability_telemetry_connector",
				Name:      "query_distributed_trace_spans_by_service",
			},
			"read_text_file": {Namespace: "", Name: "read_text_file"},
		},
	}
	sharedNewTM := &ToolMap{
		CustomTools: map[string]bool{"apply_patch": true},
		ToolSearch:  true,
		NamespaceTools: map[string]NamespacedName{
			"collaboration__spawn_agent": {Namespace: "collaboration", Name: "spawn_agent"},
			"enterprise_observability_telemetry_connector__query_di__5375327d": {
				Namespace: "enterprise_observability_telemetry_connector",
				Name:      "query_distributed_trace_spans_by_service",
			},
			"read_text_file": {Namespace: "", Name: "read_text_file"},
		},
	}

	// Synthetic stream 1: lowered custom + tool_search + namespaces + hosted events + >53-bit integer + item_ext.
	cases = append(cases, stage5StreamCase{
		fixture:        "synthetic/responses_stream/stage5_lowered_custom_search_namespace_and_hosted.sse",
		legMapping:     sharedLegMap,
		newTM:          sharedNewTM,
		expectD2Stream: true,
		rawSSE: []byte(strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_s5_1","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5.3-codex","output":[]}}`,
			``,
			`event: response.in_progress`,
			`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_s5_1","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5.3-codex","output":[]}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"ig_1","type":"image_generation_call","status":"in_progress"}}`,
			``,
			`event: response.image_generation_call.partial_image`,
			`data: {"type":"response.image_generation_call.partial_image","sequence_number":3,"output_index":0,"item_id":"ig_1","partial_image_index":0,"partial_image_b64":"cGFydGlhbA=="}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"ig_1","type":"image_generation_call","status":"completed","result":"Zm9v"}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":5,"output_index":1,"item":{"id":"fc_p1","type":"function_call","status":"in_progress","call_id":"call_p1","name":"apply_patch","arguments":"","item_ext":9007199254740993}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":6,"output_index":1,"item_id":"fc_p1","delta":"{\"input\":\"*** Begin "}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":7,"output_index":1,"item_id":"fc_p1","delta":"Patch\\n+ok\"}"}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":8,"output_index":1,"item_id":"fc_p1","arguments":"{\"input\":\"*** Begin Patch\\n+ok\"}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":9,"output_index":1,"item":{"id":"fc_p1","type":"function_call","status":"completed","call_id":"call_p1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n+ok\"}","item_ext":9007199254740993}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":10,"output_index":2,"item":{"id":"fc_s1","type":"function_call","status":"in_progress","call_id":"call_s1","name":"tool_search","arguments":""}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":11,"output_index":2,"item_id":"fc_s1","delta":"{\"query\":\"pager\",\"limit\":2}"}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":12,"output_index":2,"item_id":"fc_s1","arguments":"{\"query\":\"pager\",\"limit\":2}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":13,"output_index":2,"item":{"id":"fc_s1","type":"function_call","status":"completed","call_id":"call_s1","name":"tool_search","arguments":"{\"query\":\"pager\",\"limit\":2}"}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":14,"output_index":3,"item":{"id":"fc_ns1","type":"function_call","status":"in_progress","call_id":"call_ns1","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":""}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":15,"output_index":3,"item_id":"fc_ns1","delta":"{\"service\":\"api\"}"}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":16,"output_index":3,"item_id":"fc_ns1","arguments":"{\"service\":\"api\"}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":17,"output_index":3,"item":{"id":"fc_ns1","type":"function_call","status":"completed","call_id":"call_ns1","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":"{\"service\":\"api\"}"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","sequence_number":18,"response":{"id":"resp_s5_1","object":"response","created_at":1760000000,"status":"completed","model":"gpt-5.3-codex","big_id":9007199254740993,"output":[{"id":"ig_1","type":"image_generation_call","status":"completed","result":"Zm9v"},{"id":"fc_p1","type":"function_call","status":"completed","call_id":"call_p1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n+ok\"}","item_ext":9007199254740993},{"id":"fc_s1","type":"function_call","status":"completed","call_id":"call_s1","name":"tool_search","arguments":"{\"query\":\"pager\",\"limit\":2}"},{"id":"fc_ns1","type":"function_call","status":"completed","call_id":"call_ns1","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":"{\"service\":\"api\"}"}],"usage":{"input_tokens":80,"output_tokens":35,"total_tokens":115,"input_tokens_details":{"cached_tokens":16},"output_tokens_details":{"reasoning_tokens":8}}}}`,
			``,
		}, "\n")),
		bufferedBody: []byte(`{"id":"resp_s5_1","object":"response","created_at":1760000000,"status":"completed","model":"gpt-5.3-codex","big_id":9007199254740993,"output":[{"id":"ig_1","type":"image_generation_call","status":"completed","result":"Zm9v"},{"id":"fc_p1","type":"function_call","status":"completed","call_id":"call_p1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n+ok\"}","item_ext":9007199254740993},{"id":"fc_s1","type":"function_call","status":"completed","call_id":"call_s1","name":"tool_search","arguments":"{\"query\":\"pager\",\"limit\":2}"},{"id":"fc_ns1","type":"function_call","status":"completed","call_id":"call_ns1","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":"{\"service\":\"api\"}"}],"usage":{"input_tokens":80,"output_tokens":35,"total_tokens":115,"input_tokens_details":{"cached_tokens":16},"output_tokens_details":{"reasoning_tokens":8}}}`),
	})

	// Synthetic stream 2: custom tool declared inside namespace ("patcher/apply_patch") alongside scoped function ("patcher/check"),
	// deriving legMapping and newTM directly from each adapter on the same client request.
	scopedCustomReq := []byte(`{
		"model":"gpt-5.3-codex",
		"tools":[
			{"type":"namespace","name":"patcher","tools":[
				{"type":"custom","name":"apply_patch","description":"Scoped patch"},
				{"type":"function","name":"check","parameters":{"type":"object"}}
			]}
		],
		"input":"run"
	}`)
	_, scopedLegMap, err := bridge.AdaptResponsesClientToolsJSON(scopedCustomReq, "OpenAI")
	require.NoError(t, err)
	_, scopedNewTM, _, err := AdaptResponsesTools(scopedCustomReq, Dialect{
		Name:             "openai-apikey",
		Tools:            ToolSupportFunction,
		ToolNameMaxBytes: defaultOpenAIToolNameMaxBytes,
	}, nil)
	require.NoError(t, err)

	cases = append(cases, stage5StreamCase{
		fixture:              "synthetic/responses_stream/stage5_namespaced_custom_and_function.sse",
		legMapping:           scopedLegMap,
		newTM:                scopedNewTM,
		expectScopedCustomD2: true,
		rawSSE: []byte(strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_s5_2","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5.3-codex","output":[]}}`,
			``,
			`event: response.in_progress`,
			`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_s5_2","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5.3-codex","output":[]}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"fc_c2","type":"function_call","status":"in_progress","call_id":"call_c2","name":"patcher__apply_patch","arguments":""}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":3,"output_index":0,"item_id":"fc_c2","delta":"{\"input\":\"*** Begin Patch\"}"}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":4,"output_index":0,"item_id":"fc_c2","arguments":"{\"input\":\"*** Begin Patch\"}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"fc_c2","type":"function_call","status":"completed","call_id":"call_c2","name":"patcher__apply_patch","arguments":"{\"input\":\"*** Begin Patch\"}"}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":6,"output_index":1,"item":{"id":"fc_fn1","type":"function_call","status":"in_progress","call_id":"call_fn1","name":"patcher__check","arguments":""}}`,
			``,
			`event: response.function_call_arguments.delta`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":7,"output_index":1,"item_id":"fc_fn1","delta":"{}"}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":8,"output_index":1,"item_id":"fc_fn1","arguments":"{}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":9,"output_index":1,"item":{"id":"fc_fn1","type":"function_call","status":"completed","call_id":"call_fn1","name":"patcher__check","arguments":"{}"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","sequence_number":10,"response":{"id":"resp_s5_2","object":"response","created_at":1760000000,"status":"completed","model":"gpt-5.3-codex","output":[{"id":"fc_c2","type":"function_call","status":"completed","call_id":"call_c2","name":"patcher__apply_patch","arguments":"{\"input\":\"*** Begin Patch\"}"},{"id":"fc_fn1","type":"function_call","status":"completed","call_id":"call_fn1","name":"patcher__check","arguments":"{}"}],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`,
			``,
		}, "\n")),
		bufferedBody: []byte(`{"id":"resp_s5_2","object":"response","created_at":1760000000,"status":"completed","model":"gpt-5.3-codex","output":[{"id":"fc_c2","type":"function_call","status":"completed","call_id":"call_c2","name":"patcher__apply_patch","arguments":"{\"input\":\"*** Begin Patch\"}"},{"id":"fc_fn1","type":"function_call","status":"completed","call_id":"call_fn1","name":"patcher__check","arguments":"{}"}],"usage":{"input_tokens":20,"output_tokens":10,"total_tokens":30,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}`),
	})

	stage5Spec := routeSpec{
		slug:  stage5ResponsesRouteSlug,
		route: Route{Client: protocol.ProtocolOpenAIResponses, Upstream: protocol.ProtocolOpenAIResponses},
	}

	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			legFrames := runStage5LegacyStreamRestorer(t, tc.rawSSE, tc.legMapping)
			newFrames := runStage5NewToolStream(t, tc.rawSSE, tc.newTM)

			// 1. Billing usage parity: must be strictly zero divergence on every stream.
			legUsage := parseResponsesStreamBillingUsage(tc.rawSSE)
			newUsage := parseResponsesStreamBillingUsage(formatSSEFrames(newFrames))
			require.Equal(t, legUsage, newUsage, "billing TokenUsage must have zero divergence on %s", tc.fixture)

			// 2. When no restorations are configured, payload bytes per frame must stay byte-for-byte identical.
			if !tc.newTM.HasRestorations() {
				require.Len(t, newFrames, len(legFrames))
				for i := range newFrames {
					require.True(t, bytes.Equal(legFrames[i].Data, newFrames[i].Data),
						"unmapped stream frame[%d] data must stay byte-identical on %s", i, tc.fixture)
				}
				if len(tc.bufferedBody) > 0 {
					restoredBuf, err := RestoreResponsesTools(tc.bufferedBody, tc.newTM)
					require.NoError(t, err)
					require.True(t, bytes.Equal(tc.bufferedBody, restoredBuf),
						"unmapped buffered response must stay byte-identical on %s", tc.fixture)
				}
			} else {
				require.Empty(t, testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, newFrames, testkit.GrammarOptions{
					AllowAbnormal: tc.abnormal,
				}))
			}

			var legResp, newResp *ir.Response
			// 3. Compare decoded client stream & buffered response content on every non-abnormal fixture.
			if !tc.abnormal {
				var lErr, nErr error
				legResp, lErr = tryDecodeClientStream(protocol.ProtocolOpenAIResponses, legFrames)
				require.NoError(t, lErr)
				newResp, nErr = tryDecodeClientStream(protocol.ProtocolOpenAIResponses, newFrames)
				require.NoError(t, nErr)

				require.Equal(t, extractVisibleText(legResp), extractVisibleText(newResp))
				require.Equal(t, extractVisibleReasoningText(legResp), extractVisibleReasoningText(newResp))
				require.Equal(t, legResp.Finish, newResp.Finish)
				require.Equal(t, legResp.Usage, newResp.Usage)

				if len(tc.bufferedBody) > 0 {
					newBufRestored, bErr := RestoreResponsesTools(tc.bufferedBody, tc.newTM)
					require.NoError(t, bErr)
					newBufResp, bDecErr := DecodeResponse(protocol.ProtocolOpenAIResponses, newBufRestored)
					require.NoError(t, bDecErr)
					streamEss := ir.ResponseEssence(newResp)
					bufEss := ir.ResponseEssence(newBufResp)
					bufEss.HasExtra = streamEss.HasExtra
					require.Equal(t, streamEss, bufEss,
						"stream and buffered tool restoration must yield identical ResponseEssence on %s", tc.fixture)
				}

				streamCtx := streamEvalContext{
					spec:        stage5Spec,
					fixturePath: tc.fixture,
					legFrames:   legFrames,
					newFrames:   newFrames,
					legResp:     legResp,
					newResp:     newResp,
				}

				if tc.expectScopedCustomD2 {
					require.Len(t, newResp.Parts, 2)
					require.Equal(t, ir.ToolRef{Kind: ir.ToolCustom, Namespace: "patcher", Name: "apply_patch"}, newResp.Parts[0].Call.Tool)
					require.Equal(t, "*** Begin Patch", newResp.Parts[0].Call.Arguments)
					require.Equal(t, ir.ToolRef{Kind: ir.ToolFunction, Namespace: "patcher", Name: "check"}, newResp.Parts[1].Call.Tool)

					legBufRestored, _, bErr := bridge.RestoreResponsesClientToolPayload(tc.bufferedBody, tc.legMapping)
					require.NoError(t, bErr)
					legBufResp, lbErr := DecodeResponse(protocol.ProtocolOpenAIResponses, legBufRestored)
					require.NoError(t, lbErr)
					require.Equal(t, ir.ToolRef{Kind: ir.ToolFunction, Name: "patcher__apply_patch"}, legBufResp.Parts[0].Call.Tool)

					d2Entry := testkit.DiffLedgerEntry{
						Scope:     stage5LedgerScope,
						Category:  testkit.DiffD2,
						Route:     stage5ResponsesRouteSlug,
						Client:    protocol.ProtocolOpenAIResponses,
						Upstream:  protocol.ProtocolOpenAIResponses,
						Direction: testkit.DiffDirStream,
						Fixture:   tc.fixture,
						Summary:   "Restores custom_tool_call identity and unwrapped input for custom tools declared inside namespace groups (patcher/apply_patch) across streaming and buffered Responses outputs whereas legacy FlattenResponsesNamespaces dropped scoped custom mappings.",
					}
					verifyStreamLedgerAcceptance(t, d2Entry, streamCtx)
					acc.add(d2Entry)
				} else {
					legEss := normalizeStreamResponseEssence(ir.ResponseEssence(legResp), false)
					newEss := normalizeStreamResponseEssence(ir.ResponseEssence(newResp), false)
					if tc.expectD2Stream {
						newRendered := string(formatSSEFrames(newFrames))
						legRendered := string(formatSSEFrames(legFrames))
						require.Contains(t, newRendered, `"big_id":9007199254740993`)
						require.Contains(t, newRendered, `"item_ext":9007199254740993`)
						require.NotContains(t, legRendered, `"big_id":9007199254740993`)
						require.NotContains(t, legRendered, `"item_ext":9007199254740993`)

						legBufRestored, _, bErr := bridge.RestoreResponsesClientToolPayload(tc.bufferedBody, tc.legMapping)
						require.NoError(t, bErr)
						newBufRestored, nBErr := RestoreResponsesTools(tc.bufferedBody, tc.newTM)
						require.NoError(t, nBErr)
						require.Contains(t, string(newBufRestored), `"big_id":9007199254740993`)
						require.NotContains(t, string(legBufRestored), `"big_id":9007199254740993`)

						newEss.HasExtra = legEss.HasExtra
						for i := range newEss.Parts {
							newEss.Parts[i].HasExtra = legEss.Parts[i].HasExtra
						}
						d2Entry := testkit.DiffLedgerEntry{
							Scope:     stage5LedgerScope,
							Category:  testkit.DiffD2,
							Route:     stage5ResponsesRouteSlug,
							Client:    protocol.ProtocolOpenAIResponses,
							Upstream:  protocol.ProtocolOpenAIResponses,
							Direction: testkit.DiffDirStream,
							Fixture:   tc.fixture,
							Summary:   "Preserves >53-bit integer precision and unknown item extension fields across streaming and buffered tool restoration whereas legacy typed RestoreEvent and float64 RestoreResponsesClientToolPayload dropped or rounded them.",
						}
						verifyStreamLedgerAcceptance(t, d2Entry, streamCtx)
						acc.add(d2Entry)
					}
					require.Equal(t, legEss, newEss, "client-visible ResponseEssence mismatch on %s", tc.fixture)
				}
			}

			// 4. Verify client frame flags and compare per-frame (Semantic, Terminal) against legacy CompatOutputMeaning.
			verifyClientFrameOutputMeaning(t, protocol.ProtocolOpenAIResponses, newFrames, tc.fixture, stage5ResponsesRouteSlug)
			if !tc.abnormal {
				verifyNewStreamFlagInvariants(t, streamEvalContext{
					spec:        stage5Spec,
					fixturePath: tc.fixture,
					newFrames:   newFrames,
					newResp:     newResp,
				})
			}

			legFlagBugs := findWireFrameFlagMismatches(protocol.ProtocolOpenAIResponses, legFrames)
			plan := streamFlagAlignmentPlan{
				d3FlagBug:              len(legFlagBugs) > 0,
				d12ScopedCustomRestore: tc.expectScopedCustomD2,
			}
			flagCtx := streamEvalContext{
				spec:        stage5Spec,
				fixturePath: tc.fixture,
				scenario:    tc.scenario,
				abnormal:    tc.abnormal,
				legFrames:   legFrames,
				newFrames:   newFrames,
				legResp:     legResp,
				newResp:     newResp,
				flagPlan:    plan,
			}

			if tc.expectScopedCustomD2 {
				if len(legFlagBugs) > 0 {
					d3FlagEntry := testkit.DiffLedgerEntry{
						Scope:     stage5LedgerScope,
						Category:  testkit.DiffD3,
						Route:     stage5ResponsesRouteSlug,
						Client:    protocol.ProtocolOpenAIResponses,
						Upstream:  protocol.ProtocolOpenAIResponses,
						Direction: testkit.DiffDirStreamFlags,
						Fixture:   tc.fixture,
						Summary:   fmt.Sprintf("Computes exact Responses Semantic/Terminal frame flags whereas legacy CompatOutputMeaning violated [%s].", strings.Join(legFlagBugs, "; ")),
						Reference: refOpenAIResponsesSpec,
					}
					verifyStreamLedgerAcceptance(t, d3FlagEntry, flagCtx)
					acc.add(d3FlagEntry)
				}
				d12FlagEntry := testkit.DiffLedgerEntry{
					Scope:     stage5LedgerScope,
					Category:  testkit.DiffD12,
					Route:     stage5ResponsesRouteSlug,
					Client:    protocol.ProtocolOpenAIResponses,
					Upstream:  protocol.ProtocolOpenAIResponses,
					Direction: testkit.DiffDirStreamFlags,
					Fixture:   tc.fixture,
					Summary:   "Expands restored scoped custom_tool_call arguments.done into custom_tool_call_input.delta and custom_tool_call_input.done frames while keeping all remaining shared frames aligned.",
				}
				verifyStreamLedgerAcceptance(t, d12FlagEntry, flagCtx)
				acc.add(d12FlagEntry)
				return
			}

			require.Len(t, newFrames, len(legFrames), "frame count must match on %s", tc.fixture)
			var flagDiffs []string
			for i := range newFrames {
				if legFrames[i].Semantic != newFrames[i].Semantic || legFrames[i].Terminal != newFrames[i].Terminal {
					lbl := newFrames[i].Event
					if lbl == "" {
						evT, _, _ := classifyResponsesWireFrameWithEvent(newFrames[i].Data, newFrames[i].Event)
						lbl = evT
					}
					flagDiffs = append(flagDiffs, fmt.Sprintf(
						"frame[%d](%s): legacy=(Semantic=%t,Terminal=%t) -> new=(Semantic=%t,Terminal=%t)",
						i, lbl, legFrames[i].Semantic, legFrames[i].Terminal, newFrames[i].Semantic, newFrames[i].Terminal,
					))
				}
			}
			if len(flagDiffs) > 0 {
				entry := testkit.DiffLedgerEntry{
					Scope:     stage5LedgerScope,
					Category:  testkit.DiffD3,
					Route:     stage5ResponsesRouteSlug,
					Client:    protocol.ProtocolOpenAIResponses,
					Upstream:  protocol.ProtocolOpenAIResponses,
					Direction: testkit.DiffDirStreamFlags,
					Fixture:   tc.fixture,
					Summary:   fmt.Sprintf("Computes exact Responses Semantic/Terminal frame flags whereas legacy CompatOutputMeaning misflagged [%s].", strings.Join(flagDiffs, "; ")),
					Reference: refOpenAIResponsesSpec,
				}
				verifyStreamLedgerAcceptance(t, entry, flagCtx)
				acc.add(entry)
			}
		})
	}
}

// diffStage5ResponsesToolNames evaluates the shared cross-stage tool-name
// differential suite against testdata/golden/diff/tool_names.json and records
// all Stage 5 D8 tool-name entries into acc. Stage 1, Stage 3, and Stage 4 D8
// entries returned by the shared suite remain isolated in their own scope slices.
func diffStage5ResponsesToolNames(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	_, _, _, stage5D8 := runFullToolNameDiffSuite(t)
	for _, entry := range stage5D8 {
		acc.add(entry)
	}
}

// runStage5LegacyStreamRestorer drives bridge.NewResponsesClientToolStreamRestorer
// over rawSSE and stamps each output frame with bridge.CompatOutputMeaning.
// Frames without active restoration mappings or non-JSON payloads bypass
// RestoreEvent so passive sentinels match legacy upstream stream behavior.
func runStage5LegacyStreamRestorer(
	t *testing.T,
	rawSSE []byte,
	mapping bridge.ResponsesClientToolMapping,
) []sse.Frame {
	t.Helper()
	hasMapping := len(mapping.CustomTools) > 0 || mapping.ToolSearch || len(mapping.NamespaceTools) > 0
	restorer := bridge.NewResponsesClientToolStreamRestorer(mapping)
	rd := sse.NewReader(bytes.NewReader(rawSSE))
	var out []sse.Frame
	for rd.Scan() {
		f := rd.Frame()
		trimmed := bytes.TrimSpace(f.Data)
		if len(trimmed) == 0 {
			continue
		}
		if !hasMapping || !json.Valid(trimmed) {
			wire := sse.Append(nil, sse.Frame{Event: f.Event, Data: f.Data})
			sem, term := bridge.CompatOutputMeaning(wire)
			out = append(out, sse.Frame{
				Event:    f.Event,
				Data:     bytes.Clone(f.Data),
				Semantic: sem,
				Terminal: term,
			})
			continue
		}
		payloads, _, err := restorer.RestoreEvent(f.Data)
		require.NoError(t, err)
		hadHeader := strings.TrimSpace(f.Event) != ""
		for _, p := range payloads {
			hdr := ""
			if hadHeader {
				evType, _, _ := classifyResponsesWireFrame(p)
				if evType != "" {
					hdr = evType
				} else {
					hdr = f.Event
				}
			}
			wire := sse.Append(nil, sse.Frame{Event: hdr, Data: p})
			sem, term := bridge.CompatOutputMeaning(wire)
			out = append(out, sse.Frame{
				Event:    hdr,
				Data:     p,
				Semantic: sem,
				Terminal: term,
			})
		}
	}
	require.NoError(t, rd.Err())
	return out
}

// runStage5NewToolStream drives NewResponsesToolStream over rawSSE, appends
// any frames flushed by Close(nil), and returns all emitted client frames.
// Any scanner or stream restoration error fails t immediately.
func runStage5NewToolStream(t *testing.T, rawSSE []byte, tm *ToolMap) []sse.Frame {
	t.Helper()
	stream := NewResponsesToolStream(tm)
	rd := sse.NewReader(bytes.NewReader(rawSSE))
	var out []sse.Frame
	for rd.Scan() {
		batch, err := stream.Write(rd.Frame())
		require.NoError(t, err)
		out = append(out, batch...)
	}
	require.NoError(t, rd.Err())
	tail, err := stream.Close(nil)
	require.NoError(t, err)
	out = append(out, tail...)
	return out
}

// parseResponsesStreamBillingUsage scans every SSE frame in rawSSE and
// accumulates billing TokenUsage via protocol/openai's native Responses usage
// parser. Streams without usage fields before completion return zero counts.
func parseResponsesStreamBillingUsage(rawSSE []byte) protocol.TokenUsage {
	rd := sse.NewReader(bytes.NewReader(rawSSE))
	var frames []sse.Frame
	for rd.Scan() {
		frames = append(frames, rd.Frame())
	}
	return legacyAccumulateUpstreamUsage(protocol.ProtocolOpenAIResponses, frames)
}

// TestLegacyDiffStage4AntigravityScenarios executes section 6.2.4 Stage 4
// Antigravity differential verification across all six {Messages, Responses,
// Chat} x {claude-*, gemini-*} route combinations against legacy Antigravity
// stream/buffered response processors (GeminiToAnthropicStreamProcessor,
// GeminiToAnthropicResponseProcessor, compat Responses/Chat chaining, and
// observedSink frame classification), legacy billing usage extraction, and
// lowered tool names. All non-request Stage 4 ledger entries in diff_ledger.json
// must belong to D1..D13 with zero uncategorized or pending-confirmation items.
func TestLegacyDiffStage4AntigravityScenarios(t *testing.T) {
	acc := &ledgerAccumulator{
		scope:      stage4LedgerScope,
		indexByKey: make(map[string]int),
	}

	t.Run("streams_flags_buffered_and_usage", func(t *testing.T) {
		diffStage4AntigravityStreamsBufferedAndUsage(t, acc)
	})

	t.Run("tool_names", func(t *testing.T) {
		diffStage4AntigravityToolNames(t, acc)
	})

	require.NotEmpty(t, acc.entries, "Stage 4 Antigravity stream/flag/tool diff ledger must contain categorized entries")
	testkit.AssertDiffLedgerScopeDirections(
		t,
		diffLedgerTestdataDir,
		stage4LedgerScope,
		[]string{testkit.DiffDirStream, testkit.DiffDirStreamFlags, testkit.DiffDirToolNames},
		acc.entries,
	)
}

// isStage4AntigravityRoute reports whether slug names one of the six Stage 4
// Antigravity differential conversion routes.
func isStage4AntigravityRoute(slug string) bool {
	return strings.HasPrefix(slug, "antigravity_")
}

// diffStage4AntigravityToolNames evaluates the shared cross-stage tool-name
// differential suite against testdata/golden/diff/tool_names.json and records
// all Stage 4 Antigravity D8 tool-name entries into acc. Stage 1, Stage 3, and
// Stage 5 D8 entries returned by the shared suite remain isolated in their own
// scope slices.
func diffStage4AntigravityToolNames(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	_, _, stage4D8, _ := runFullToolNameDiffSuite(t)
	for _, entry := range stage4D8 {
		acc.add(entry)
	}
}

// diffStage4AntigravityStreamsBufferedAndUsage compares Exchange.Stream,
// Exchange.Buffer, and Exchange.Response against legacy Antigravity stream and
// buffered response processors across all six Stage 4 routes over wire, corpus,
// and synthetic inline-image and non-thought-signature fixtures. It enforces
// strictly zero billing TokenUsage divergence, per-frame observedSink flag
// alignment under D3/D12, and zero uncategorized stream/buffered differences.
func diffStage4AntigravityStreamsBufferedAndUsage(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	const pngB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

	wireResps, err := testkit.WireFixtures(protocol.ProtocolGeminiGenerateContent, testkit.FixtureResponse)
	require.NoError(t, err)
	respByScenario := make(map[string][]byte, len(wireResps)+2)
	for _, rf := range wireResps {
		respByScenario[rf.Scenario] = rf.Data
	}
	respByScenario["inline_image_generation"] = []byte(`{
		"responseId":"ag_synth_img",
		"modelVersion":"gemini-3-pro-image",
		"candidates":[{
			"index":0,
			"content":{"role":"model","parts":[
				{"inlineData":{"mimeType":"image/png","data":"` + pngB64 + `"}}
			]},
			"finishReason":"STOP"
		}],
		"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":18,"totalTokenCount":30}
	}`)
	respByScenario["non_thought_text_signature"] = []byte(`{
		"responseId":"ag_synth_txt_sig",
		"modelVersion":"claude-sonnet-4-5-thinking",
		"candidates":[{
			"index":0,
			"content":{"role":"model","parts":[
				{"text":"Signed visible reply.","thoughtSignature":"sig_stage4_plain_text_9"}
			]},
			"finishReason":"STOP"
		}],
		"usageMetadata":{"promptTokenCount":15,"candidatesTokenCount":9,"totalTokenCount":24}
	}`)

	for _, spec := range stage4AntigravityRoutes {
		wireStreams, err := testkit.WireFixtures(spec.route.Upstream, testkit.FixtureStream)
		require.NoError(t, err)
		corpusStreams, err := testkit.CorpusStreams(spec.route.Upstream)
		require.NoError(t, err)
		streams := append(slices.Clone(wireStreams), corpusStreams...)
		streams = append(
			streams,
			testkit.Fixture{
				Protocol: spec.route.Upstream,
				Kind:     testkit.FixtureStream,
				Scenario: "unsigned_thought_summary",
				Path:     "synthetic/antigravity/unsigned_thought_summary.sse",
				Data: []byte(
					"data: {\"responseId\":\"ag_unsigned_thought\",\"modelVersion\":\"gemini-2.5-flash\",\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Drafting answer without signature.\",\"thought\":true}]}}]}}\n\n" +
						"data: {\"responseId\":\"ag_unsigned_thought\",\"modelVersion\":\"gemini-2.5-flash\",\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Final answer.\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":14,\"candidatesTokenCount\":6,\"thoughtsTokenCount\":8,\"totalTokenCount\":28}}}\n\n",
				),
			},
			testkit.Fixture{
				Protocol: spec.route.Upstream,
				Kind:     testkit.FixtureStream,
				Scenario: "inline_image_generation",
				Path:     "synthetic/antigravity/inline_image_generation.sse",
				Data: []byte(
					"data: {\"responseId\":\"ag_synth_img\",\"modelVersion\":\"gemini-3-pro-image\",\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"inlineData\":{\"mimeType\":\"image/png\",\"data\":\"" + pngB64 + "\"}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":12,\"candidatesTokenCount\":18,\"totalTokenCount\":30}}}\n\n",
				),
			},
			testkit.Fixture{
				Protocol: spec.route.Upstream,
				Kind:     testkit.FixtureStream,
				Scenario: "non_thought_text_signature",
				Path:     "synthetic/antigravity/non_thought_text_signature.sse",
				Data: []byte(
					"data: {\"responseId\":\"ag_synth_txt_sig\",\"modelVersion\":\"claude-sonnet-4-5-thinking\",\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Signed visible reply.\",\"thoughtSignature\":\"sig_stage4_plain_text_9\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":15,\"candidatesTokenCount\":9,\"totalTokenCount\":24}}}\n\n",
				),
			},
		)

		clientWireReqs, err := testkit.WireFixtures(spec.route.Client, testkit.FixtureRequest)
		require.NoError(t, err)
		reqByScenario := make(map[string][]byte, len(clientWireReqs))
		for _, cf := range clientWireReqs {
			reqByScenario[cf.Scenario] = cf.Data
		}

		for _, sFix := range streams {
			reqBytes, ok := reqByScenario[sFix.Scenario]
			if !ok {
				reqBytes = minimalClientRequest(spec.route.Client, true)
			}

			_, mapping, incUsage, legReqErr := legacyConvertRequest(spec.slug, reqBytes)
			require.NoError(t, legReqErr, "legacyConvertRequest(%s) for stream %s", spec.slug, sFix.Path)

			rawFrames, err := sFix.Frames()
			require.NoError(t, err)

			legFrames, err := legacyRunStream(spec.slug, spec.clientMdl, mapping, incUsage, rawFrames)
			require.NoError(t, err)

			unwrappedFrames := unwrapOptionalV1InternalFrames(rawFrames)

			ex, err := NewExchange(reqBytes, Options{
				Route:       spec.route,
				ClientModel: spec.clientMdl,
				Runtime:     newDeterministicRuntime(),
			})
			require.NoError(t, err)
			_, err = ex.UpstreamRequest()
			require.NoError(t, err)

			st := ex.Stream()
			var newFrames []sse.Frame
			for _, f := range unwrappedFrames {
				batch, wErr := st.Write(f)
				require.NoError(t, wErr)
				newFrames = append(newFrames, batch...)
			}
			tail, cErr := st.Close(nil)
			require.NoError(t, cErr)
			newFrames = append(newFrames, tail...)

			// 1. Billing usage parity: strictly zero difference allowed across all Stage 4 Antigravity streams.
			legUsage := legacyAccumulateUpstreamUsage(spec.route.Upstream, unwrappedFrames)
			var newStreamUsage protocol.TokenUsage
			if st.Summary().Usage != nil {
				newStreamUsage = st.Summary().Usage.ToTokenUsage()
			}
			require.Equal(t, legUsage, newStreamUsage,
				"Stage 4 Antigravity billing TokenUsage mismatch on Exchange.Stream (%s | %s)", spec.slug, sFix.Path)

			decUsage := decodeStandaloneUpstreamUsage(t, spec.route.Upstream, unwrappedFrames)
			require.Equal(t, legUsage, decUsage,
				"Stage 4 Antigravity billing TokenUsage mismatch on standalone StreamDecoder (%s | %s)", spec.slug, sFix.Path)

			// 2. Client stream grammar and independent per-frame wire (Semantic, Terminal) check.
			abnormal := sFix.Scenario == "stream_truncated" || sFix.Scenario == "stream_error_event"
			newViol := testkit.ValidateStreamGrammar(spec.route.Client, newFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})
			require.Empty(t, newViol, "new Antigravity client stream failed grammar on %s (%s): %v", sFix.Path, spec.slug, newViol)
			verifyClientFrameOutputMeaning(t, spec.route.Client, newFrames, sFix.Path, spec.slug)

			legViol := testkit.ValidateStreamGrammar(spec.route.Client, legFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})

			ctx := streamEvalContext{
				spec:               spec,
				fixturePath:        sFix.Path,
				scenario:           sFix.Scenario,
				abnormal:           abnormal,
				clientIncludeUsage: ex.Info().IncludeUsage,
				legFrames:          legFrames,
				newFrames:          newFrames,
				newLosses:          ex.Losses(),
			}

			// 3. Compare accumulated client stream responses and paired buffered responses on normal scenarios.
			if !abnormal {
				legResp, legDecErr := tryDecodeClientStream(spec.route.Client, legFrames)
				_, newResp := decodeRawStreamToResponse(t, spec.route.Client, formatSSEFrames(newFrames))
				ctx.legResp = legResp
				ctx.newResp = newResp
				verifyNewStreamFlagInvariants(t, ctx)

				evalStreamContentDiffs(t, acc, ctx, legViol, legDecErr)

				if pairedBufJSON, hasBuf := respByScenario[sFix.Scenario]; hasBuf {
					verifyStage4AntigravityBufferedParity(t, acc, ctx, reqBytes, mapping, unwrappedFrames, pairedBufJSON, newResp)
				}
			} else {
				verifyNewStreamFlagInvariants(t, ctx)
			}

			// 4. Strictly compare per-frame (Semantic, Terminal) sequences against legacy observedSink under D3/D12 gating.
			evalStreamFlagDiffs(t, acc, ctx, legViol)
		}
	}
}

// verifyStage4AntigravityBufferedParity compares Exchange.Buffer and
// Exchange.Response against legacy GeminiToAnthropicResponseProcessor (+ compat
// Responses/Chat buffered adapters) on paired non-streaming fixtures. Visible
// text, visible reasoning, and tool calls must match zero-diff outside D2
// grounding citations, while legacy buffered schema violations require explicit D3 ledgering.
func verifyStage4AntigravityBufferedParity(
	t *testing.T,
	acc *ledgerAccumulator,
	ctx streamEvalContext,
	reqBytes []byte,
	mapping bridge.ResponsesClientToolMapping,
	rawFrames []sse.Frame,
	upstreamJSON []byte,
	streamDecodedResp *ir.Response,
) {
	t.Helper()
	spec := ctx.spec
	exBuf, err := NewExchange(reqBytes, Options{
		Route:       spec.route,
		ClientModel: spec.clientMdl,
		Runtime:     newDeterministicRuntime(),
	})
	require.NoError(t, err)
	buf := exBuf.Buffer()
	for _, f := range rawFrames {
		require.NoError(t, buf.Write(f))
	}
	newBufBytes, err := buf.Close(nil)
	require.NoError(t, err)
	newBufResp, err := DecodeResponse(spec.route.Client, newBufBytes)
	require.NoError(t, err)

	exResp, err := NewExchange(reqBytes, Options{
		Route:       spec.route,
		ClientModel: spec.clientMdl,
		Runtime:     newDeterministicRuntime(),
	})
	require.NoError(t, err)
	newRespBytes, err := exResp.Response(upstreamJSON)
	require.NoError(t, err)
	newDirectResp, err := DecodeResponse(spec.route.Client, newRespBytes)
	require.NoError(t, err)

	require.Equal(t, ir.ResponseEssence(streamDecodedResp), ir.ResponseEssence(newBufResp))
	require.Equal(t, ir.ResponseEssence(streamDecodedResp), ir.ResponseEssence(newDirectResp))

	legBufBytes, err := legacyConvertAntigravityBufferedResponse(spec.slug, spec.clientMdl, mapping, upstreamJSON)
	require.NoError(t, err)
	legBufResp, legErr := DecodeResponse(spec.route.Client, legBufBytes)
	if ctx.scenario == "tool_args_empty" && spec.route.Client == protocol.ProtocolAnthropicMessages && legErr != nil {
		require.ErrorContains(t, legErr, "tool_use.input must be a valid JSON object",
			"unexpected legacy buffered decode error on %s (%s)", ctx.fixturePath, spec.slug)
		require.NotNil(t, ctx.legResp)
		require.Equal(t, extractVisibleText(ctx.legResp), extractVisibleText(newBufResp))
		require.Equal(t, extractVisibleReasoningText(ctx.legResp), extractVisibleReasoningText(newBufResp))
		require.True(t, equalVisibleToolCalls(
			extractVisibleToolCallsForRoute(ctx.legResp, false, true),
			extractVisibleToolCallsForRoute(newBufResp, false, true),
		))
		d3BufEntry := testkit.DiffLedgerEntry{
			Scope:     acc.scope,
			Category:  testkit.DiffD3,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  spec.route.Upstream,
			Direction: testkit.DiffDirStream,
			Fixture:   ctx.fixturePath,
			Summary:   "Populates valid \"{}\" tool_use.input JSON objects in buffered Anthropic Messages responses when upstream Gemini functionCall omits args, whereas legacy GeminiToAnthropicResponseProcessor omitted input.",
			Reference: refAnthropicSpec,
		}
		verifyStreamLedgerAcceptance(t, d3BufEntry, ctx)
		acc.add(d3BufEntry)
		return
	}
	require.NoError(t, legErr, "legacy buffered response failed DecodeResponse on %s (%s)", ctx.fixturePath, spec.slug)
	require.Equal(t, extractVisibleText(legBufResp), extractVisibleText(newBufResp),
		"Stage 4 buffered visible text mismatch on %s", spec.slug)
	require.Equal(t, extractVisibleReasoningText(legBufResp), extractVisibleReasoningText(newBufResp),
		"Stage 4 buffered visible reasoning mismatch on %s", spec.slug)
	require.True(t, equalVisibleToolCalls(
		extractVisibleToolCallsForRoute(legBufResp, false, true),
		extractVisibleToolCallsForRoute(newBufResp, false, true),
	), "Stage 4 buffered tool calls mismatch on %s", spec.slug)
}

// legacyConvertAntigravityRequest reproduces the legacy production Antigravity
// request tool-lowering pipeline across all six Stage 4 route slugs without
// importing internal/upstream/antigravity. Routes selecting NativeGemini reuse
// legacyConvertRequest's Stage 3 path, whereas routes selecting TransformClaude
// promote legacy web-search function names to googleSearch and retain all other
// declared and historical Claude tool names verbatim.
func legacyConvertAntigravityRequest(
	slug string,
	clientBody []byte,
) ([]byte, bridge.ResponsesClientToolMapping, bool, error) {
	switch slug {
	case "antigravity_responses_gemini":
		return legacyConvertRequest("responses_to_gemini", clientBody)
	case "antigravity_chat_gemini":
		return legacyConvertRequest("chat_to_gemini", clientBody)
	}

	var anthReq *bridge.AnthropicRequest
	var mapping bridge.ResponsesClientToolMapping
	incUsage := false

	switch slug {
	case "antigravity_messages_claude", "antigravity_messages_gemini":
		var parsed bridge.AnthropicRequest
		if err := json.Unmarshal(clientBody, &parsed); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq = &parsed

	case "antigravity_responses_claude":
		adapted, m, err := legacyAdaptResponsesBody(clientBody)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		mapping = m
		var rReq bridge.ResponsesRequest
		if err := json.Unmarshal(adapted, &rReq); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		conv, err := bridge.ResponsesToAnthropicRequest(&rReq)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq = conv

	case "antigravity_chat_claude":
		var cReq bridge.ChatCompletionsRequest
		if err := json.Unmarshal(clientBody, &cReq); err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		incUsage = cReq.StreamOptions != nil && cReq.StreamOptions.IncludeUsage
		rReq, err := bridge.ChatCompletionsToResponses(&cReq, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		conv, err := bridge.ResponsesToAnthropicRequest(rReq)
		if err != nil {
			return nil, bridge.ResponsesClientToolMapping{}, false, err
		}
		anthReq = conv
	}

	gemBytes, err := legacyEncodeTransformClaudeToolsAndCalls(anthReq)
	return gemBytes, mapping, incUsage, err
}

// legacyEncodeTransformClaudeToolsAndCalls builds the Gemini tools and contents
// JSON structure emitted by legacy TransformClaudeToGeminiWithOptions for
// tool-name differential comparison. Legacy search function names promote to
// googleSearch while empty conversation arrays fall back to a placeholder user turn.
func legacyEncodeTransformClaudeToolsAndCalls(anthReq *bridge.AnthropicRequest) ([]byte, error) {
	var funcDecls []map[string]any
	hasGoogleSearch := false
	for _, rawTool := range anthReq.Tools {
		tType := rawTool.Type
		name := rawTool.Name
		if strings.HasPrefix(tType, "web_search") ||
			name == "web_search" || name == "google_search" || name == "web_search_20250305" {
			hasGoogleSearch = true
			continue
		}
		if strings.TrimSpace(name) == "" {
			continue
		}
		funcDecls = append(funcDecls, map[string]any{
			"name":        name,
			"description": rawTool.Description,
			"parameters":  map[string]any{"type": "object", "properties": map[string]any{}},
		})
	}

	var toolsOut []any
	if len(funcDecls) > 0 {
		toolsOut = append(toolsOut, map[string]any{"functionDeclarations": funcDecls})
	}
	if hasGoogleSearch {
		toolsOut = append(toolsOut, map[string]any{"googleSearch": map[string]any{}})
	}

	var contents []any
	for _, msg := range anthReq.Messages {
		role := "user"
		if msg.Role == "assistant" {
			role = "model"
		}
		var parts []any
		trimmed := bytes.TrimSpace(msg.Content)
		if len(trimmed) > 0 && trimmed[0] == '"' {
			var s string
			if json.Unmarshal(trimmed, &s) == nil && s != "" {
				parts = append(parts, map[string]any{"text": s})
			}
		} else if len(trimmed) > 0 && trimmed[0] == '[' {
			var blocks []bridge.AnthropicContentBlock
			if json.Unmarshal(trimmed, &blocks) == nil {
				for _, bm := range blocks {
					switch bm.Type {
					case "text":
						parts = append(parts, map[string]any{"text": bm.Text})
					case "tool_use":
						var args any = map[string]any{}
						if len(bytes.TrimSpace(bm.Input)) > 0 {
							_ = json.Unmarshal(bm.Input, &args)
						}
						parts = append(parts, map[string]any{
							"functionCall": map[string]any{
								"id":   bm.ID,
								"name": bm.Name,
								"args": args,
							},
						})
					case "tool_result":
						parts = append(parts, map[string]any{
							"functionResponse": map[string]any{
								"id":       bm.ToolUseID,
								"name":     "tool",
								"response": map[string]any{"result": string(bm.Content)},
							},
						})
					}
				}
			}
		}
		if len(parts) > 0 {
			contents = append(contents, map[string]any{"role": role, "parts": parts})
		}
	}
	if len(contents) == 0 {
		contents = append(contents, map[string]any{"role": "user", "parts": []any{map[string]any{"text": "prompt"}}})
	}
	out := map[string]any{"contents": contents}
	if len(toolsOut) > 0 {
		out["tools"] = toolsOut
	}
	return json.Marshal(out)
}

// newDeterministicGeminiConvRuntime returns a repeatable GeminiConversionRuntime
// for legacy GeminiToAnthropicStreamProcessor and GeminiToAnthropicResponseProcessor.
func newDeterministicGeminiConvRuntime() bridge.GeminiConversionRuntime {
	seq := 0
	return bridge.GeminiConversionRuntime{
		RandomID: func() string {
			seq++
			return fmt.Sprintf("agid_%d", seq)
		},
		MessageID: func() string {
			seq++
			return fmt.Sprintf("msg_ag_%d", seq)
		},
	}
}

// legacyRunAntigravityStream drives legacy bridge.GeminiToAnthropicStreamProcessor
// and compatible Responses/Chat stream sessions matching HandleClaudeStreamingResponse,
// HandleAntigravityCompatStream, and observedSink.Emit across all six Stage 4 routes.
// Malformed frames or missing completion markers emit legacy post-start error frames,
// whereas unknown route slugs return an error.
func legacyRunAntigravityStream(
	slug string,
	clientMdl string,
	mapping bridge.ResponsesClientToolMapping,
	includeUsage bool,
	rt bridge.Runtime,
	rawFrames []sse.Frame,
) ([]sse.Frame, error) {
	proc := bridge.NewGeminiToAnthropicStreamProcessor(clientMdl, newDeterministicGeminiConvRuntime())
	var mergedUsage map[string]json.RawMessage
	var claudeChunks [][]byte
	completed := false
	streamFailed := false

	for _, f := range rawFrames {
		_, rawData, skip, done, frameCompleted, _, hasErr := legacyGeminiFrameStep(f, &mergedUsage)
		if hasErr {
			streamFailed = true
			break
		}
		if done {
			completed = true
			break
		}
		if skip {
			continue
		}
		if frameCompleted {
			completed = true
		}
		var gemResp bridge.GeminiResponse
		if err := json.Unmarshal(rawData, &gemResp); err != nil {
			streamFailed = true
			break
		}
		in := bridge.GeminiResponseInput{
			Response:     gemResp,
			ResponseID:   gemResp.ResponseID,
			ModelVersion: gemResp.ModelVersion,
		}
		if chunk := proc.ProcessResponse(&in); len(chunk) > 0 {
			claudeChunks = append(claudeChunks, chunk)
		}
	}

	if !completed {
		streamFailed = true
	}

	if len(mergedUsage) > 0 {
		usageEnvelope, _ := json.Marshal(map[string]any{"usageMetadata": mergedUsage})
		proc.SetUsageSnapshot(bridge.NativeExtractGeminiUsage(usageEnvelope))
	}

	switch slug {
	case "antigravity_messages_claude", "antigravity_messages_gemini":
		var out []sse.Frame
		for _, ch := range claudeChunks {
			out = append(out, parseGeneratedClaudeSSEBatch(ch)...)
		}
		if streamFailed {
			_, _ = proc.Finish()
			if len(out) > 0 {
				out = append(out, sse.Frame{
					Event: "error",
					Data:  []byte(`{"error":"stream_read_error"}`),
				})
			}
			return annotateLegacyAntigravityObservedSink(out), nil
		}
		finalBytes, _ := proc.Finish()
		out = append(out, parseGeneratedClaudeSSEBatch(finalBytes)...)
		return annotateLegacyAntigravityObservedSink(out), nil

	case "antigravity_responses_claude", "antigravity_responses_gemini":
		anthSt := bridge.NewAnthropicEventToResponsesState(rt)
		anthSt.Model = clientMdl
		restorer := bridge.NewResponsesClientToolStreamRestorer(mapping)
		var pending []bridge.AnthropicStreamEvent
		meaningful := false
		var out []sse.Frame

		emitRespEvents := func(evts []bridge.ResponsesStreamEvent) {
			for _, evt := range evts {
				raw, _ := json.Marshal(evt)
				restored, _, _ := restorer.RestoreEvent(raw)
				for _, r := range restored {
					var hdr struct {
						Type string `json:"type"`
					}
					_ = json.Unmarshal(r, &hdr)
					out = append(out, sse.Frame{Event: hdr.Type, Data: r})
				}
			}
		}
		feedClaudeBatch := func(batch []byte) {
			for _, cf := range parseGeneratedClaudeSSEBatch(batch) {
				var evt bridge.AnthropicStreamEvent
				if json.Unmarshal(cf.Data, &evt) != nil {
					continue
				}
				if evt.Type == "" {
					evt.Type = cf.Event
				}
				if meaningful {
					emitRespEvents(bridge.AnthropicEventToResponsesEvents(rt, &evt, anthSt))
					continue
				}
				pending = append(pending, evt)
				if isLegacyMeaningfulCompatEvent(&evt) {
					meaningful = true
					for i := range pending {
						emitRespEvents(bridge.AnthropicEventToResponsesEvents(rt, &pending[i], anthSt))
					}
					pending = nil
				}
			}
		}

		for _, ch := range claudeChunks {
			feedClaudeBatch(ch)
		}
		if streamFailed {
			_, _ = proc.Finish()
			if meaningful {
				out = append(out, sse.Frame{
					Event: "error",
					Data:  []byte(`{"type":"error","error":{"type":"upstream_error","message":"stream_read_error"}}`),
				})
			}
			return annotateLegacyAntigravityObservedSink(out), nil
		}
		finalBytes, _ := proc.Finish()
		feedClaudeBatch(finalBytes)
		emitRespEvents(bridge.FinalizeAnthropicResponsesStream(anthSt))
		return annotateLegacyAntigravityObservedSink(out), nil

	case "antigravity_chat_claude", "antigravity_chat_gemini":
		anthSt := bridge.NewAnthropicEventToResponsesState(rt)
		anthSt.Model = clientMdl
		chatSt := bridge.NewResponsesEventToChatState(rt)
		chatSt.Model = clientMdl
		chatSt.IncludeUsage = includeUsage
		var pending []bridge.AnthropicStreamEvent
		meaningful := false
		var out []sse.Frame

		emitChatFromAnthropic := func(evt *bridge.AnthropicStreamEvent) {
			for _, re := range bridge.AnthropicEventToResponsesEvents(rt, evt, anthSt) {
				for _, ch := range bridge.ResponsesEventToChatChunks(&re, chatSt) {
					raw, _ := json.Marshal(ch)
					out = append(out, sse.Frame{Data: raw})
				}
			}
		}
		feedClaudeBatch := func(batch []byte) {
			for _, cf := range parseGeneratedClaudeSSEBatch(batch) {
				var evt bridge.AnthropicStreamEvent
				if json.Unmarshal(cf.Data, &evt) != nil {
					continue
				}
				if evt.Type == "" {
					evt.Type = cf.Event
				}
				if meaningful {
					emitChatFromAnthropic(&evt)
					continue
				}
				pending = append(pending, evt)
				if isLegacyMeaningfulCompatEvent(&evt) {
					meaningful = true
					for i := range pending {
						emitChatFromAnthropic(&pending[i])
					}
					pending = nil
				}
			}
		}

		for _, ch := range claudeChunks {
			feedClaudeBatch(ch)
		}
		if streamFailed {
			_, _ = proc.Finish()
			if meaningful {
				out = append(out, sse.Frame{
					Data: []byte(`{"error":{"message":"stream_read_error","type":"upstream_error"}}`),
				})
			}
			return annotateLegacyAntigravityObservedSink(out), nil
		}
		finalBytes, _ := proc.Finish()
		feedClaudeBatch(finalBytes)
		for _, re := range bridge.FinalizeAnthropicResponsesStream(anthSt) {
			for _, ch := range bridge.ResponsesEventToChatChunks(&re, chatSt) {
				raw, _ := json.Marshal(ch)
				out = append(out, sse.Frame{Data: raw})
			}
		}
		for _, ch := range bridge.FinalizeResponsesChatStream(chatSt) {
			raw, _ := json.Marshal(ch)
			out = append(out, sse.Frame{Data: raw})
		}
		out = append(out, sse.Frame{Data: []byte("[DONE]")})
		return annotateLegacyAntigravityObservedSink(out), nil
	}
	return nil, fmt.Errorf("unknown Antigravity route %q", slug)
}

// legacyConvertAntigravityBufferedResponse runs legacy GeminiToAnthropicResponseProcessor
// plus compatible Responses and Chat buffered converters over rawBody. Malformed
// JSON inputs, tool-restoration errors, or unknown route slugs return an error.
func legacyConvertAntigravityBufferedResponse(
	slug string,
	clientMdl string,
	mapping bridge.ResponsesClientToolMapping,
	rawBody []byte,
) ([]byte, error) {
	var gemResp bridge.GeminiResponse
	if err := json.Unmarshal(rawBody, &gemResp); err != nil {
		return nil, err
	}
	claudeResp := bridge.NewGeminiToAnthropicResponseProcessor(newDeterministicGeminiConvRuntime()).Process(&gemResp, gemResp.ResponseID, clientMdl)
	claudeBytes, err := json.Marshal(claudeResp)
	if err != nil {
		return nil, err
	}
	switch slug {
	case "antigravity_messages_claude", "antigravity_messages_gemini":
		return claudeBytes, nil

	case "antigravity_responses_claude", "antigravity_responses_gemini":
		var anthResp bridge.AnthropicResponse
		if err := json.Unmarshal(claudeBytes, &anthResp); err != nil {
			return nil, err
		}
		rtSrc := &deterministicBridgeRuntime{}
		respObj := bridge.AnthropicToResponsesResponse(rtSrc.bridgeRuntime(), &anthResp)
		respBytes, err := json.Marshal(respObj)
		if err != nil {
			return nil, err
		}
		restored, _, err := bridge.RestoreResponsesClientToolPayload(respBytes, mapping)
		return restored, err

	case "antigravity_chat_claude", "antigravity_chat_gemini":
		var anthResp bridge.AnthropicResponse
		if err := json.Unmarshal(claudeBytes, &anthResp); err != nil {
			return nil, err
		}
		rtSrc := &deterministicBridgeRuntime{}
		respObj := bridge.AnthropicToResponsesResponse(rtSrc.bridgeRuntime(), &anthResp)
		chatObj := bridge.ResponsesToChatCompletions(rtSrc.bridgeRuntime(), respObj, clientMdl)
		return json.Marshal(chatObj)
	}
	return nil, fmt.Errorf("unknown Antigravity route %q", slug)
}

// annotateLegacyAntigravityObservedSink populates Semantic and Terminal flags
// on frames in place using the observedSink.Emit combination from
// upstream/antigravity/execute.go: bridge.CompatOutputMeaning,
// protocolanthropic.ObserveEvent, and protocolgemini.ObservePayload. It mutates
// each element of frames directly and returns the same slice.
func annotateLegacyAntigravityObservedSink(frames []sse.Frame) []sse.Frame {
	for i := range frames {
		wire := sse.Append(nil, frames[i])
		var sem, term bool
		for line := range strings.SplitSeq(string(wire), "\n") {
			line = strings.TrimSpace(line)
			if after, ok := strings.CutPrefix(line, "data:"); ok {
				line = strings.TrimSpace(after)
			}
			cSem, cTerm := bridge.CompatOutputMeaning([]byte("data: " + line + "\n\n"))
			aObs := protocolanthropic.ObserveEvent(line)
			gObs := protocolgemini.ObservePayload([]byte(line))
			sem = sem || cSem || aObs.Semantic || gObs.Semantic
			term = term || cTerm || aObs.Terminal || gObs.Terminal
		}
		frames[i].Semantic = sem
		frames[i].Terminal = term
	}
	return frames
}

// parseGeneratedClaudeSSEBatch parses single-line event/data SSE frames emitted
// by bridge.GeminiToAnthropicStreamProcessor. Empty byte slices return nil
// without allocating a reader, while non-empty frames return cloned Data slices.
func parseGeneratedClaudeSSEBatch(batch []byte) []sse.Frame {
	if len(batch) == 0 {
		return nil
	}
	rd := sse.NewReader(bytes.NewReader(batch))
	var out []sse.Frame
	for rd.Scan() {
		f := rd.Frame()
		out = append(out, sse.Frame{
			Event: f.Event,
			Data:  bytes.Clone(f.Data),
		})
	}
	return out
}

// isLegacyMeaningfulCompatEvent mirrors IsMeaningfulAntigravityCompatEvent from
// upstream/antigravity/response_compat_stream.go to gate compatible stream
// prelude release. Nil events return false, while message_stop, non-empty
// blocks, and content or stop-reason deltas return true.
func isLegacyMeaningfulCompatEvent(event *bridge.AnthropicStreamEvent) bool {
	if event == nil {
		return false
	}
	if event.Type == "message_stop" {
		return true
	}
	if event.ContentBlock != nil {
		b := event.ContentBlock
		return b.Type == "tool_use" ||
			b.Text != "" ||
			b.Thinking != "" ||
			b.Signature != "" ||
			b.Source != nil
	}
	if event.Delta != nil {
		d := event.Delta
		return d.Text != "" ||
			d.PartialJSON != "" ||
			d.Thinking != "" ||
			d.Signature != "" ||
			d.StopReason != ""
	}
	return false
}

// isEmptyMessagesThinkingDeltaFrame reports whether f is an Anthropic Messages
// content_block_delta SSE frame carrying an empty thinking_delta("") string.
// Non-delta event names, non-empty thinking chunks, and malformed JSON payloads
// return false.
func isEmptyMessagesThinkingDeltaFrame(f sse.Frame) bool {
	if strings.TrimSpace(f.Event) != "content_block_delta" {
		return false
	}
	var p struct {
		Delta struct {
			Type     string  `json:"type"`
			Thinking *string `json:"thinking"`
		} `json:"delta"`
	}
	return jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) == nil &&
		p.Delta.Type == "thinking_delta" && p.Delta.Thinking != nil && *p.Delta.Thinking == ""
}

// hasEmptyMessagesThinkingDeltaFrame reports whether any frame in frames is an
// empty Messages thinking_delta("").
func hasEmptyMessagesThinkingDeltaFrame(frames []sse.Frame) bool {
	return slices.ContainsFunc(frames, isEmptyMessagesThinkingDeltaFrame)
}

// hasCarrierOnlyResponsesReasoningItem reports whether frames contains a
// completed summary-less Responses reasoning item carrying a trc1 carrier.
func hasCarrierOnlyResponsesReasoningItem(frames []sse.Frame) bool {
	for _, f := range frames {
		if _, ok := isCarrierOnlyResponsesReasoningDoneFrame(f); ok {
			return true
		}
	}
	return false
}

// isCarrierOnlyResponsesReasoningDoneFrame reports whether f is a
// response.output_item.done frame for a summary-less reasoning item carrying a
// trc1 carrier in encrypted_content, returning its output_index. Non-matching
// events or malformed payloads return (0, false).
func isCarrierOnlyResponsesReasoningDoneFrame(f sse.Frame) (int, bool) {
	var p struct {
		Type        string `json:"type"`
		OutputIndex *int   `json:"output_index"`
		Item        struct {
			Type             string           `json:"type"`
			Summary          []jsontext.Value `json:"summary"`
			Content          []jsontext.Value `json:"content"`
			EncryptedContent string           `json:"encrypted_content"`
		} `json:"item"`
	}
	if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) != nil ||
		p.Type != "response.output_item.done" || p.OutputIndex == nil {
		return 0, false
	}
	if p.Item.Type == "reasoning" && len(p.Item.Summary) == 0 && len(p.Item.Content) == 0 &&
		strings.HasPrefix(p.Item.EncryptedContent, ir.CarrierPrefix) {
		return *p.OutputIndex, true
	}
	return 0, false
}

// isEmptyLegacyResponsesReasoningDoneFrame reports whether f is a legacy
// response.output_item.done frame for an empty unsigned reasoning shell emitted
// when AnthropicEventToResponsesEvents dropped signature-only thinking blocks.
// Populated summaries, encrypted content, or malformed JSON return (0, false).
func isEmptyLegacyResponsesReasoningDoneFrame(f sse.Frame) (int, bool) {
	var p struct {
		Type        string `json:"type"`
		OutputIndex *int   `json:"output_index"`
		Item        struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			Summary          []struct {
				Text string `json:"text"`
			} `json:"summary"`
		} `json:"item"`
	}
	if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) != nil ||
		p.Type != "response.output_item.done" || p.OutputIndex == nil {
		return 0, false
	}
	if p.Item.Type != "reasoning" || p.Item.EncryptedContent != "" {
		return 0, false
	}
	for _, s := range p.Item.Summary {
		if s.Text != "" {
			return 0, false
		}
	}
	return *p.OutputIndex, true
}

// isSecondGroundingTextBlockToken reports whether f is a block-split boundary
// frame closing content index 0 or opening content index 1 when legacy
// GeminiToAnthropicStreamProcessor appended a groundingMetadata footer.
// Malformed JSON payloads and client protocols other than Messages or Responses
// return false.
func isSecondGroundingTextBlockToken(clientProto protocol.ProtocolID, f sse.Frame, lbl string) bool {
	trimmed := bytes.TrimSpace(f.Data)
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		var p struct {
			Index *int `json:"index"`
		}
		if jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) != nil || p.Index == nil {
			return false
		}
		return (*p.Index == 0 && lbl == "content_block_stop") ||
			(*p.Index == 1 && lbl == "content_block_start:text")

	case protocol.ProtocolOpenAIResponses:
		var p struct {
			ContentIndex *int `json:"content_index"`
		}
		if jsonv2.Unmarshal(trimmed, &p, jsontext.AllowInvalidUTF8(true)) != nil || p.ContentIndex == nil {
			return false
		}
		return (*p.ContentIndex == 0 && (lbl == "response.output_text.done" || lbl == "response.content_part.done")) ||
			(*p.ContentIndex == 1 && lbl == "response.content_part.added")
	}
	return false
}

// hasLegacyNonStandardMessagesToolSignature reports whether frames contains an
// Anthropic Messages content_block_start tool_use block carrying a non-standard
// "signature" member emitted by legacy GeminiToAnthropicStreamProcessor.
// Non-start events and malformed JSON payloads are skipped and return false.
func hasLegacyNonStandardMessagesToolSignature(frames []sse.Frame) bool {
	for _, f := range frames {
		if strings.TrimSpace(f.Event) != "content_block_start" {
			continue
		}
		var p struct {
			ContentBlock struct {
				Type      string `json:"type"`
				Signature string `json:"signature"`
			} `json:"content_block"`
		}
		if jsonv2.Unmarshal(bytes.TrimSpace(f.Data), &p, jsontext.AllowInvalidUTF8(true)) == nil &&
			p.ContentBlock.Type == "tool_use" && p.ContentBlock.Signature != "" {
			return true
		}
	}
	return false
}

// unwrapOptionalV1InternalFrames mirrors upstream/antigravity's v1internal
// {"response": {...}} SSE unwrapping before feeding frames into convert.Stream
// or convert.Buffer. Outer responseId and modelVersion fields propagate into
// the inner payload, while non-wrapped or error frames remain unchanged.
func unwrapOptionalV1InternalFrames(frames []sse.Frame) []sse.Frame {
	out := make([]sse.Frame, len(frames))
	for i, f := range frames {
		out[i] = f
		trimmed := bytes.TrimSpace(f.Data)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var outer map[string]jsontext.Value
		if jsonv2.Unmarshal(trimmed, &outer, jsontext.AllowInvalidUTF8(true)) != nil {
			continue
		}
		if _, hasErr := outer["error"]; hasErr {
			continue
		}
		innerRaw, hasResp := outer["response"]
		if !hasResp {
			continue
		}
		innerTrimmed := bytes.TrimSpace(innerRaw)
		if len(innerTrimmed) == 0 || innerTrimmed[0] != '{' {
			continue
		}
		var inner map[string]jsontext.Value
		if jsonv2.Unmarshal(innerTrimmed, &inner, jsontext.AllowInvalidUTF8(true)) != nil {
			continue
		}
		if respID, ok := outer["responseId"]; ok {
			inner["responseId"] = respID
		}
		if modelVer, ok := outer["modelVersion"]; ok {
			if _, hasInnerModel := inner["modelVersion"]; !hasInnerModel {
				inner["modelVersion"] = modelVer
			}
		}
		if rebuilt, err := jsonv2.Marshal(inner, jsonv2.Deterministic(true)); err == nil {
			out[i].Data = rebuilt
		}
	}
	return out
}
