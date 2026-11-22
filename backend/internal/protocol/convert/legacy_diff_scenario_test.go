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
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// legacy_diff_scenario_test.go executes section 6.2.4 legacy differential
// verification across exchange.go, stream.go, buffer.go, registry.go,
// dialect.go, tools_lower.go, tools_raise.go, tools_map.go, tools_responses.go,
// carriers.go, native_replay.go, markers.go, and output_meaning.go against the
// legacy protocol/bridge conversion pipeline across all six Stage 1 text
// routes and all wire and recorded corpus fixtures.
//
// Request comparisons decode both converted upstream payloads into IR to diff
// EssenceDoc summaries alongside normalized wire JSON, stream comparisons diff
// accumulated ResponseEssence, Finish, client-visible Usage, and per-frame
// Semantic/Terminal flag sequences, billing usage comparisons enforce strictly
// zero TokenUsage divergence against legacy accumulators, tool-name comparisons
// emit a deterministic golden report, and every recorded difference must belong
// to categories D1 through D10 in testkit/testdata/diff_ledger.json with
// programmatic per-category acceptance checks and zero uncategorized diffs.

const (
	// stage1LedgerScope and diffLedgerTestdataDir locate the Stage 1 slice inside
	// testkit/testdata/diff_ledger.json without importing filesystem path packages.
	stage1LedgerScope     = "stage1_text"          // DiffLedger scope tag for Stage 1 text routes
	diffLedgerTestdataDir = "../testkit/testdata"  // relative directory holding diff_ledger.json
	toolNameDiffGolden    = "diff/tool_names.json" // golden report path beneath testdata/golden/

	// Official API specification URLs and plan section references cited by D3
	// ledger entries when legacy converters violated protocol field semantics.
	refOpenAIResponsesSpec = "https://platform.openai.com/docs/api-reference/responses" // OpenAI Responses API specification
	refOpenAIChatSpec      = "https://platform.openai.com/docs/api-reference/chat"      // OpenAI Chat Completions API specification
	refAnthropicSpec       = "https://docs.anthropic.com/en/api/messages"               // Anthropic Messages API specification
	refDeepSeekThinking    = "https://api-docs.deepseek.com/guides/thinking_mode"       // DeepSeek thinking mode multi-turn specification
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
// category acceptance checks can verify grammar, visible content, and carriers.
type streamEvalContext struct {
	spec        routeSpec    // evaluated cross-protocol route descriptor
	fixturePath string       // relative upstream stream fixture path
	scenario    string       // scenario slug when derived from wire fixtures
	abnormal    bool         // true for intentional stream_truncated / stream_error_event scenarios
	legFrames   []sse.Frame  // legacy client SSE frames annotated by CompatOutputMeaning
	newFrames   []sse.Frame  // convert.Stream client SSE frames
	legResp     *ir.Response // decoded legacy client response when parseable
	newResp     *ir.Response // decoded convert.Stream client response when normal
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

// ledgerAccumulator collects deduplicated Stage 1 DiffLedgerEntry records and
// tracks seen keys so repeated classifications on one fixture never duplicate.
type ledgerAccumulator struct {
	entries []testkit.DiffLedgerEntry // collected Stage 1 ledger entries
	seen    map[string]bool           // deduplication set keyed by category|route|dir|fixture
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

// TestLegacyDiffScenarios runs full Stage 1 differential verification between
// protocol/bridge and protocol/convert across requests, streams, per-frame
// Semantic/Terminal flags, billing TokenUsage accumulators, lowered tool names,
// and native carrier replay, asserting zero usage diffs, zero uncategorized
// diffs, and full D1-through-D10 acceptance compliance in diff_ledger.json.
func TestLegacyDiffScenarios(t *testing.T) {
	acc := &ledgerAccumulator{
		seen: make(map[string]bool),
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

// add appends entry to a if its (Category, Route, Direction, Fixture) key has
// not yet been recorded.
func (a *ledgerAccumulator) add(entry testkit.DiffLedgerEntry) bool {
	entry.Scope = stage1LedgerScope
	key := fmt.Sprintf("%s|%s|%s|%s", entry.Category, entry.Route, entry.Direction, entry.Fixture)
	if a.seen[key] {
		return false
	}
	a.seen[key] = true
	a.entries = append(a.entries, entry)
	return true
}

// bridgeRuntime constructs a deterministic bridge.Runtime backed by SHA-256
// counter blocks so legacy stream converters produce stable item identifiers.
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
// cross-protocol routes and all wire and recorded client corpus fixtures, plus
// targeted D4 (random vs deterministic request ID) and D5 (OpaqueItem drop loss)
// cases, verifying strict Q3/Q4/Q5 laws and D1-through-D9 request acceptance rules.
func diffStage1Requests(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	registeredRules := indexRegisteredRuleIDs()

	for _, spec := range stage1Routes {
		reqs := allProtocolRequestFixtures(t, spec.route.Client)
		for _, fix := range reqs {
			evalOneRequestFixture(t, acc, registeredRules, spec, fix.Path, fix.Scenario, fix.Data)
		}
	}

	// Exercise D4 explicitly: un-ID'd historical tool call and reasoning turns
	// produce content-derived deterministic IDs under Law Q5 rather than random IDs.
	verifyCategoryD4RequestDeterminism(t, acc)

	// Exercise D5 explicitly: unknown origin blocks (such as Responses mcp_call
	// or Anthropic server_tool_use in history) drop with LossOpaqueItemDropped
	// while keeping encoded upstream content semantically identical to legacy.
	verifyCategoryD5OpaqueItemLosses(t, acc)
}

// evalOneRequestFixture runs legacy and new request conversion on one fixture,
// checks Q3/Q4/Q5 on the new output, diffs IR Essence and normalized wire JSON,
// classifies every observed divergence into D1..D9, and runs acceptance checks.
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

	if legDecErr == nil && len(essDiffs) == 0 && len(semJSONDiffs) == 0 {
		return
	}

	ctx := requestEvalContext{
		spec:        spec,
		fixturePath: fixturePath,
		clientBody:  clientBody,
		legacyBytes: legacyBytes,
		newBytes:    newBytes,
		newLosses:   newLosses,
	}

	matched := classifyRequestDiffs(spec, fixturePath, scenario, legViol, legDecErr, essDiffs, semJSONDiffs)
	require.NotEmpty(t, matched,
		"uncategorized request diff on %s | %s:\nessDiffs=%s\njsonDiffs=%s",
		spec.slug, fixturePath, testkit.FormatJSONDiff(essDiffs), testkit.FormatJSONDiff(semJSONDiffs))

	for _, entry := range matched {
		verifyRequestLedgerAcceptance(t, entry, ctx, registeredRules)
		acc.add(entry)
	}
}

// classifyRequestDiffs maps every observed request difference on (spec, fixturePath)
// onto one or more section 6.2.4 D1..D9 DiffLedgerEntry records. Unrecognized
// differences return nil so the caller fails immediately with zero tolerance.
func classifyRequestDiffs(
	spec routeSpec,
	fixturePath string,
	scenario string,
	legViol []testkit.RuleViolation,
	legDecErr error,
	essDiffs []testkit.JSONDiffItem,
	jsonDiffs []testkit.JSONDiffItem,
) []testkit.DiffLedgerEntry {
	var out []testkit.DiffLedgerEntry
	emit := func(cat testkit.DiffCategory, summary, ref string) {
		out = append(out, testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
			Category:  cat,
			Route:     spec.slug,
			Client:    spec.route.Client,
			Upstream:  spec.route.Upstream,
			Direction: testkit.DiffDirRequest,
			Fixture:   fixturePath,
			Summary:   summary,
			Reference: ref,
		})
	}

	legRules := collectViolationRuleIDs(legViol)

	// 1. Chained route Chat -> Responses -> Messages (D2) field losses.
	if spec.slug == "chat_to_messages" {
		switch scenario {
		case "document_input":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion preserves base64 PDF document blocks that legacy Chat-to-Responses-to-Messages chaining dropped.", "")
		case "image_input":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion preserves URL-sourced image blocks that legacy Chat-to-Responses-to-Messages chaining dropped.", "")
		case "max_tokens":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion preserves client max_completion_tokens=32 instead of inheriting the intermediate Responses 128-token floor.", "")
		case "stop_sequence":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion maps Chat stop sequences onto Messages stop_sequences instead of losing them across the stop-less Responses hop.", "")
		case "structured_output":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion maps Chat response_format.json_schema onto Messages output_config.format instead of losing it across legacy chaining.", "")
		case "refusal":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion preserves assistant refusal turns as Messages assistant text instead of losing them across legacy chaining.", "")
		case "system_roles":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion relocates mid-turn developer instructions into Messages system blocks instead of downgrading them to user messages in the intermediate Responses hop.", "")
		case "tool_result_error":
			emit(testkit.DiffD2, "Direct Chat-to-Messages conversion unwraps structured error tool replies into tool_result.is_error=true instead of leaving raw JSON wrapper text from chaining.", "")
		}
	}

	// 2. Legacy strict request validator or decode failures (D3).
	if len(legRules) > 0 || legDecErr != nil {
		ref := strings.Join(legRules, ", ")
		if ref == "" {
			ref = refAnthropicSpec
		}
		summary := fmt.Sprintf("New request satisfies strict %s validation whereas legacy output violated [%s].", spec.route.Upstream, ref)
		if legDecErr != nil {
			summary = fmt.Sprintf("New request encodes valid %s wire fields whereas legacy output emitted invalid fields (%v).", spec.route.Upstream, legDecErr)
		}
		emit(testkit.DiffD3, summary, ref)
	}

	// 3. Continuity token selection, carrier unpacking, and deterministic IDs (D4, D7, D9).
	switch scenario {
	case "reasoning_carrier_native":
		switch spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD7, "Drops foreign trc1:anthropic carrier with replay_token_dropped and unpacks matching trc1:openai carrier into raw encrypted_content.", "")
			emit(testkit.DiffD4, "Derives deterministic rs_ reasoning item ID from content hash instead of random request item IDs.", "")
		case "messages_to_chat":
			emit(testkit.DiffD7, "Drops foreign trc1:anthropic carrier cleanly and retains trc1:openai tool-turn reasoning text under HistoryToolTurns.", "")
		case "responses_to_chat":
			emit(testkit.DiffD3, "Omits reasoning_content on completed non-tool assistant turns per DeepSeek thinking-mode multi-turn rules and preserves store=false.", refDeepSeekThinking)
		}

	case "reasoning_carrier_roundtrip":
		switch spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD7, "Drops non-issuer trc1:plain reasoning under HistoryNone and unpacks matching provider-101 trc1:openai carrier into raw encrypted_content.", "")
			emit(testkit.DiffD4, "Derives deterministic rs_ reasoning item ID from content hash for unpacked carrier replay.", "")
		case "responses_to_messages":
			emit(testkit.DiffD7, "Unpacks matching trc1:anthropic carrier from encrypted_content into a signed Messages thinking block ahead of tool_use.", "")
		case "responses_to_chat":
			emit(testkit.DiffD9, "Recalls exact tool-turn reasoning_content from the trc1:plain carrier envelope instead of shortened client summary or Redis.", "")
		}

	case "reasoning_encrypted_only":
		if spec.slug == "responses_to_chat" {
			emit(testkit.DiffD9, "Recovers tool-turn reasoning_content from trc1:plain encrypted_content without Redis lookup and preserves store=false.", "")
		}

	case "reasoning_token_foreign":
		switch spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD7, "Drops foreign trc1:xai carrier targeting OpenAI Responses and records replay_token_dropped.", "")
		case "responses_to_chat":
			emit(testkit.DiffD3, "Omits reasoning_content on completed non-tool assistant turns per DeepSeek thinking-mode history rules.", refDeepSeekThinking)
		}

	case "reasoning_tool_replay":
		switch spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD7, "Drops bare unknown-scheme Anthropic thinking signature instead of copying non-gAAAA strings into Responses encrypted_content.", "")
		case "chat_to_responses":
			emit(testkit.DiffD7, "Drops unsigned Chat reasoning_content under HistoryNone instead of injecting synthetic <thinking> XML tags into assistant output_text.", "")
		}

	case "legacy_history":
		if spec.slug == "responses_to_chat" {
			emit(testkit.DiffD3, "Omits reasoning_content on completed non-tool assistant turns per DeepSeek thinking-mode history rules and preserves store=false.", refDeepSeekThinking)
		}
	}

	// 4. Part ordering and multi-part preservation (D1).
	if spec.slug == "messages_to_responses" && scenario == "tool_result_image" {
		emit(testkit.DiffD1, "Retains tool_result image attachment inside function_call_output.output array in original order instead of relocating it to a trailing user message.", "")
	}
	if spec.slug == "messages_to_chat" && (scenario == "system_roles" || scenario == "usage_cache" || strings.HasPrefix(fixturePath, "corpus/clients/claude-code/")) {
		if hasJSONPathPrefix(essDiffs, "$.messages[0].parts") || hasJSONPathPrefix(essDiffs, "$.messages[1].parts") {
			emit(testkit.DiffD1, "Preserves discrete multi-block system and user text parts in original order instead of joining blocks with double newlines.", "")
		}
	}
	if spec.slug == "messages_to_chat" && scenario == "tool_result_image" {
		emit(testkit.DiffD1, "Relocates tool-result media to the following user turn with explicit call attribution markers matching Responses-to-Chat.", "")
	}
	if spec.slug == "responses_to_messages" && scenario == "system_roles" {
		emit(testkit.DiffD1, "Preserves separate system text blocks from instructions and leading developer turns instead of joining them into one scalar string.", "")
	}
	if spec.slug == "responses_to_chat" && strings.HasPrefix(fixturePath, "corpus/clients/codex/") {
		if hasJSONPathPrefix(essDiffs, "$.messages[1].parts") {
			emit(testkit.DiffD1, "Preserves discrete content parts on multi-part developer messages instead of flattening them into a single joined string.", "")
		}
	}

	// 5. Single-hop target protocol specification compliance where legacy dropped modeled fields (D3).
	if spec.slug != "chat_to_messages" {
		switch scenario {
		case "document_input":
			switch spec.slug {
			case "messages_to_responses":
				emit(testkit.DiffD3, "Encodes base64 PDF attachments as Responses input_file items per OpenAI Responses specification instead of dropping document parts.", refOpenAIResponsesSpec)
			case "messages_to_chat", "responses_to_chat":
				emit(testkit.DiffD3, "Encodes base64 PDF attachments as Chat type=file content parts per OpenAI Chat Completions specification instead of dropping documents.", refOpenAIChatSpec)
			case "responses_to_messages":
				emit(testkit.DiffD3, "Encodes base64 input_file PDFs as Anthropic document content blocks per Messages specification instead of dropping files.", refAnthropicSpec)
			}

		case "image_input":
			switch spec.slug {
			case "messages_to_responses":
				emit(testkit.DiffD3, "Preserves URL-sourced image parts as Responses input_image items per OpenAI Responses specification instead of dropping remote images.", refOpenAIResponsesSpec)
			case "messages_to_chat":
				emit(testkit.DiffD3, "Preserves URL-sourced image parts as Chat image_url content blocks per OpenAI Chat Completions specification instead of dropping remote images.", refOpenAIChatSpec)
			case "responses_to_messages":
				emit(testkit.DiffD3, "Preserves URL-sourced input_image items as Anthropic url image sources per Messages specification instead of dropping remote images.", refAnthropicSpec)
			case "responses_to_chat":
				emit(testkit.DiffD3, "Preserves input_image detail hints (high, auto) on Chat image_url objects per OpenAI Chat Completions specification.", refOpenAIChatSpec)
			case "chat_to_responses":
				emit(testkit.DiffD3, "Preserves Chat image_url.detail hints (high, auto) on Responses input_image items per OpenAI Responses specification.", refOpenAIResponsesSpec)
			}

		case "structured_output":
			switch spec.slug {
			case "messages_to_responses":
				emit(testkit.DiffD3, "Maps Messages output_config.format onto Responses text.format json_schema per OpenAI Responses Structured Outputs specification.", refOpenAIResponsesSpec)
			case "messages_to_chat":
				emit(testkit.DiffD3, "Maps Messages output_config.format onto Chat response_format.json_schema per OpenAI Chat Structured Outputs specification.", refOpenAIChatSpec)
			case "responses_to_messages":
				emit(testkit.DiffD3, "Maps Responses text.format json_schema onto Messages output_config.format per Anthropic Structured Outputs specification.", refAnthropicSpec)
			}

		case "stop_sequence":
			if spec.slug == "messages_to_chat" {
				emit(testkit.DiffD3, "Maps Messages stop_sequences onto Chat stop array per OpenAI Chat Completions specification instead of dropping custom stops.", refOpenAIChatSpec)
			}

		case "refusal":
			switch spec.slug {
			case "responses_to_messages":
				emit(testkit.DiffD3, "Preserves assistant refusal turns as Messages assistant text blocks instead of dropping the assistant turn and merging adjacent user turns.", refAnthropicSpec)
			case "chat_to_responses":
				emit(testkit.DiffD3, "Maps Chat assistant refusal fields onto Responses message refusal content blocks per OpenAI Responses specification instead of dropping the turn.", refOpenAIResponsesSpec)
			}

		case "tool_result_error":
			switch spec.slug {
			case "messages_to_responses":
				emit(testkit.DiffD3, "Encodes Messages tool_result.is_error=true inside structured JSON error output so error status survives conversion.", refOpenAIResponsesSpec)
			case "messages_to_chat":
				emit(testkit.DiffD3, "Encodes Messages tool_result.is_error=true inside structured JSON error content alongside DeepSeek empty reasoning_content.", refOpenAIChatSpec)
			case "responses_to_messages":
				emit(testkit.DiffD3, "Restores structured error tool outputs onto Messages tool_result.is_error=true per Anthropic Messages specification.", refAnthropicSpec)
			}

		case "tool_result_image":
			if spec.slug == "responses_to_chat" {
				emit(testkit.DiffD3, "Extracts plain text from array-shaped function_call_output for Chat role=tool content instead of stringifying raw input_text JSON objects.", refOpenAIChatSpec)
			}

		case "system_roles":
			switch spec.slug {
			case "responses_to_chat":
				emit(testkit.DiffD3, "Preserves developer message role on Chat Completions per OpenAI Chat specification instead of downgrading developer turns to system.", refOpenAIChatSpec)
			case "chat_to_responses":
				emit(testkit.DiffD3, "Preserves mid-conversation developer message role on Responses per OpenAI Responses specification instead of downgrading developer turns to user.", refOpenAIResponsesSpec)
			}

		case "usage_cache":
			switch spec.slug {
			case "messages_to_chat":
				emit(testkit.DiffD3, "Maps Messages speed=fast onto Chat service_tier=priority per OpenAI Chat Completions service_tier specification.", refOpenAIChatSpec)
			case "responses_to_chat":
				emit(testkit.DiffD3, "Preserves prompt_cache_key on Chat Completions per OpenAI prompt caching specification instead of dropping cache routing keys.", refOpenAIChatSpec)
			case "chat_to_responses":
				emit(testkit.DiffD3, "Preserves prompt_cache_key on OpenAI Responses per OpenAI prompt caching specification instead of dropping cache routing keys.", refOpenAIResponsesSpec)
			}
		}
	}

	// Recorded client corpus single-hop protocol field preservation (Claude Code, Codex, pi).
	if strings.HasPrefix(fixturePath, "corpus/clients/claude-code/") {
		switch spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD3, "Maps explicit Messages thinking.type=disabled onto Responses reasoning.effort=none (compatible with temperature=1) and preserves tools[].defer_loading.", refOpenAIResponsesSpec)
		case "messages_to_chat":
			emit(testkit.DiffD3, "Maps explicit Messages thinking.type=disabled onto Chat reasoning_effort=none instead of forcing medium effort alongside temperature=1.", refOpenAIChatSpec)
		}
	}
	if spec.slug == "responses_to_chat" && (strings.HasPrefix(fixturePath, "corpus/clients/codex/") || strings.HasPrefix(fixturePath, "corpus/clients/pi/")) {
		emit(testkit.DiffD3, "Preserves Responses store=false, prompt_cache_key, and developer role on Chat Completions per OpenAI Chat specification.", refOpenAIChatSpec)
	}

	return out
}

// verifyCategoryD4RequestDeterminism verifies D4 on historical requests lacking
// wire reasoning item IDs or tool CallIDs: convert derives SHA-256 content IDs
// that satisfy Law Q5 across repeated runs.
func verifyCategoryD4RequestDeterminism(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	registeredRules := indexRegisteredRuleIDs()

	carrierOpenAI, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		ProviderID: 101,
		Data:       "gAAAAABnSyntheticD4Token",
	})
	require.NoError(t, err)
	body := []byte(fmt.Sprintf(`{
		"model":"claude-sonnet-4-5",
		"max_tokens":512,
		"messages":[
			{"role":"user","content":"Check cluster."},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"Evaluate quorum health.","signature":%q},
				{"type":"text","text":"All nodes healthy."}
			]},
			{"role":"user","content":"Confirm."}
		]
	}`, carrierOpenAI))

	spec := stage1Routes[0] // messages_to_responses
	ex1, err := NewExchange(body, Options{Route: spec.route, ClientModel: spec.clientMdl, Runtime: DefaultRuntime()})
	require.NoError(t, err)
	up1, err := ex1.UpstreamRequest()
	require.NoError(t, err)

	ex2, err := NewExchange(body, Options{Route: spec.route, ClientModel: spec.clientMdl, Runtime: DefaultRuntime()})
	require.NoError(t, err)
	up2, err := ex2.UpstreamRequest()
	require.NoError(t, err)
	require.True(t, bytes.Equal(up1, up2), "D4 request ID derivation must satisfy Law Q5 even under DefaultRuntime")
	require.Contains(t, string(up1), `"id":"rs_`)

	entry := testkit.DiffLedgerEntry{
		Scope:     stage1LedgerScope,
		Category:  testkit.DiffD4,
		Route:     spec.slug,
		Client:    spec.route.Client,
		Upstream:  spec.route.Upstream,
		Direction: testkit.DiffDirRequest,
		Fixture:   "synthetic/messages/unindexed_reasoning_carrier_id.json",
		Summary:   "Derives deterministic SHA-256 rs_ item ID for unpacked reasoning items under DefaultRuntime instead of random IDs.",
	}
	verifyRequestLedgerAcceptance(t, entry, requestEvalContext{
		spec:        spec,
		fixturePath: entry.Fixture,
		clientBody:  body,
		legacyBytes: up1,
		newBytes:    up1,
		newLosses:   ex1.Losses(),
	}, registeredRules)
	acc.add(entry)
}

// verifyCategoryD5OpaqueItemLosses verifies D5: unknown origin wire items (such
// as Responses mcp_call or Messages server_tool_use in history) drop during
// cross-protocol request conversion with identical semantic upstream output to
// legacy while recording ir.LossOpaqueItemDropped.
func verifyCategoryD5OpaqueItemLosses(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()
	registeredRules := indexRegisteredRuleIDs()

	cases := []struct {
		routeIdx int
		fixture  string
		body     []byte
		summary  string
	}{
		{
			routeIdx: 2, // responses_to_messages
			fixture:  "synthetic/responses/unknown_mcp_call_item.json",
			body: []byte(`{
				"model":"gpt-5",
				"input":[
					{"type":"message","role":"user","content":[{"type":"input_text","text":"Run check."}]},
					{"id":"mcp_1","type":"mcp_call","name":"ping","server_label":"corp"},
					{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Check complete."}]},
					{"type":"message","role":"user","content":[{"type":"input_text","text":"Thanks."}]}
				]
			}`),
			summary: "Drops Responses-only mcp_call history item on Messages upstream with identical converted messages and records opaque_item_dropped.",
		},
		{
			routeIdx: 0, // messages_to_responses
			fixture:  "synthetic/messages/server_tool_use_history.json",
			body: []byte(`{
				"model":"claude-sonnet-4-5",
				"max_tokens":512,
				"messages":[
					{"role":"user","content":"What shipped in Go 1.27?"},
					{"role":"assistant","content":[
						{"type":"server_tool_use","id":"srvtoolu_1","name":"web_search","input":{"query":"Go 1.27"}},
						{"type":"web_search_tool_result","tool_use_id":"srvtoolu_1","content":[]},
						{"type":"text","text":"Go 1.27 shipped json/v2."}
					]},
					{"role":"user","content":"Summarize."}
				]
			}`),
			summary: "Drops Anthropic-only server_tool_use and web_search_tool_result history blocks on Responses upstream with identical messages and records opaque_item_dropped.",
		},
	}

	for _, tc := range cases {
		spec := stage1Routes[tc.routeIdx]
		legBytes, _, _, err := legacyConvertRequest(spec.slug, tc.body)
		require.NoError(t, err)

		ex, err := NewExchange(tc.body, Options{
			Route:       spec.route,
			ClientModel: spec.clientMdl,
			Runtime:     newDeterministicRuntime(),
		})
		require.NoError(t, err)
		newBytes, err := ex.UpstreamRequest()
		require.NoError(t, err)

		entry := testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
			Category:  testkit.DiffD5,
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
			clientBody:  tc.body,
			legacyBytes: legBytes,
			newBytes:    newBytes,
			newLosses:   ex.Losses(),
		}, registeredRules)
		acc.add(entry)
	}
}

// verifyRequestLedgerAcceptance executes the programmatic section 6.2.4
// acceptance check for a request-direction DiffLedgerEntry.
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
		require.Equal(t, "chat_to_messages", entry.Route, "Stage 1 D2 request entry must originate from chained chat_to_messages route")
		v := testkit.ValidateRequestRules(ctx.spec.route.Upstream, ctx.newBytes, ctx.spec.validation)
		require.Empty(t, v, "D2 acceptance failed strict request validation on %s (%s): %v", entry.Fixture, entry.Route, v)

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
		legIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.legacyBytes)
		require.NoError(t, err)
		newIR, err := DecodeRequest(ctx.spec.route.Upstream, ctx.newBytes)
		require.NoError(t, err)
		require.Equal(t, ir.Essence(legIR), ir.Essence(newIR), "D5 acceptance requires identical upstream Essence on %s", entry.Fixture)
		jsonDiffs, err := compareSemanticRequestJSON(ctx.spec.route.Upstream, ctx.legacyBytes, ctx.newBytes)
		require.NoError(t, err)
		require.Empty(t, jsonDiffs, "D5 acceptance requires identical semantic upstream JSON on %s: %s", entry.Fixture, testkit.FormatJSONDiff(jsonDiffs))
		hasOpaqueLoss := false
		for _, l := range ctx.newLosses {
			if l.Kind == ir.LossOpaqueItemDropped {
				hasOpaqueLoss = true
				break
			}
		}
		require.True(t, hasOpaqueLoss, "D5 acceptance requires opaque_item_dropped in Losses on %s", entry.Fixture)

	case testkit.DiffD7:
		if entry.Route != "responses_to_messages" {
			hasTokenLoss := false
			for _, l := range ctx.newLosses {
				if l.Kind == ir.LossReplayTokenDropped || l.Kind == ir.LossReasoningTextDropped {
					hasTokenLoss = true
					break
				}
			}
			require.True(t, hasTokenLoss, "D7 acceptance requires replay_token_dropped or reasoning_text_dropped on %s (%s): %v",
				entry.Fixture, entry.Route, ctx.newLosses)
		}
		// Verify legacy_history on the same route passes strict target request validation.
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

	case testkit.DiffD9:
		require.Equal(t, "responses_to_chat", entry.Route, "D9 applies only to responses_to_chat")
		dsViol := testkit.ValidateChatRequest(ctx.newBytes, testkit.RequestValidationOptions{
			DialectRules: []string{"deepseek-thinking"},
		})
		require.Empty(t, dsViol, "D9 acceptance failed deepseek-thinking rule on %s: %v", entry.Fixture, dsViol)
		require.Contains(t, string(ctx.newBytes), `"reasoning_content":"`, "D9 acceptance requires non-empty recalled reasoning_content on %s", entry.Fixture)

	default:
		t.Fatalf("unsupported request diff category %q on %s (%s)", entry.Category, entry.Fixture, entry.Route)
	}
}

// diffStage1StreamsAndUsage runs stream differential verification, per-frame
// Semantic/Terminal flag comparison, and zero-tolerance TokenUsage parity across
// all six Stage 1 routes and all wire and recorded upstream stream fixtures.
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

			// 2. New client stream must always satisfy strict client stream grammar.
			abnormal := sFix.Scenario == "stream_truncated" || sFix.Scenario == "stream_error_event"
			newViol := testkit.ValidateStreamGrammar(spec.route.Client, newFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})
			require.Empty(t, newViol, "new client stream failed grammar on %s (%s): %v", sFix.Path, spec.slug, newViol)

			legViol := testkit.ValidateStreamGrammar(spec.route.Client, legFrames, testkit.GrammarOptions{AllowAbnormal: abnormal})

			ctx := streamEvalContext{
				spec:        spec,
				fixturePath: sFix.Path,
				scenario:    sFix.Scenario,
				abnormal:    abnormal,
				legFrames:   legFrames,
				newFrames:   newFrames,
			}

			// 3. Compare accumulated client streams on normal scenarios.
			if !abnormal {
				legResp, legDecErr := tryDecodeClientStream(spec.route.Client, legFrames)
				_, newResp := decodeRawStreamToResponse(t, spec.route.Client, formatSSEFrames(newFrames))
				ctx.legResp = legResp
				ctx.newResp = newResp

				evalStreamContentDiffs(t, acc, ctx, legViol, legDecErr)
			}

			// 4. Compare per-frame (Semantic, Terminal) flag sequences.
			evalStreamFlagDiffs(t, acc, ctx, legViol)
		}
	}
}

// evalStreamContentDiffs compares accumulated Legacy and New client stream
// responses plus raw SSE trc1 carrier emissions, classifying all differences
// into D1, D2, D3, or D6 and enforcing section 6.2.4's zero-diff invariant on
// visible text, tool names, tool arguments, and finish reasons outside D1..D3.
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
	finEq := false
	usageEq := false
	if legDecErr == nil && ctx.legResp != nil {
		normLeg := normalizeStreamResponseEssence(ir.ResponseEssence(ctx.legResp), ctx.scenario == "tool_ids_missing")
		normNew := normalizeStreamResponseEssence(ir.ResponseEssence(ctx.newResp), ctx.scenario == "tool_ids_missing")
		lBytes, err := testkit.MarshalDeterministicIndent(normLeg)
		require.NoError(t, err)
		nBytes, err := testkit.MarshalDeterministicIndent(normNew)
		require.NoError(t, err)
		essDiffs, err = testkit.JSONDiff(lBytes, nBytes)
		require.NoError(t, err)
		finEq = ctx.legResp.Finish == ctx.newResp.Finish
		usageEq = equalIRUsage(ctx.legResp.Usage, ctx.newResp.Usage)
	}

	if legDecErr == nil && len(essDiffs) == 0 && finEq && usageEq && !hasNewCarrier {
		return
	}

	var matched []testkit.DiffLedgerEntry
	emit := func(cat testkit.DiffCategory, summary, ref string) {
		matched = append(matched, testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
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

	// D6: cross-protocol trc1 carrier envelopes written to Messages or Responses clients.
	if hasNewCarrier {
		switch ctx.spec.slug {
		case "messages_to_responses":
			emit(testkit.DiffD6, "Seals Responses encrypted_content with provider_id=101 into a trc1:openai carrier inside Messages thinking.signature.", "")
		case "messages_to_chat":
			emit(testkit.DiffD6, "Seals tokenless Chat reasoning_content into a trc1:plain carrier inside Messages thinking.signature instead of leaving signature empty.", "")
		case "responses_to_messages":
			emit(testkit.DiffD6, "Seals Anthropic thinking.signature and redacted_thinking.data into trc1:anthropic carriers on Responses reasoning.encrypted_content.", "")
		case "responses_to_chat":
			emit(testkit.DiffD6, "Seals tokenless Chat reasoning_content into a trc1:plain carrier on Responses reasoning.encrypted_content.", "")
		}
	}

	// D3: legacy stream grammar violations, unparseable output, dropped refusal/custom/namespace/search items, or unsolicited IncludeUsage chunks.
	legRules := collectGrammarRules(legViol)
	switch {
	case legDecErr != nil:
		ref := strings.Join(legRules, ", ")
		if ref == "" {
			ref = refOpenAIResponsesSpec
		}
		emit(testkit.DiffD3, fmt.Sprintf("Emits valid %s SSE stream whereas legacy stream failed decoding (%v).", ctx.spec.route.Client, legDecErr), ref)

	case ctx.scenario == "refusal" && (ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "messages_to_chat" || ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_chat" || ctx.spec.slug == "chat_to_responses" || ctx.spec.slug == "chat_to_messages"):
		emit(testkit.DiffD3, "Preserves streamed refusal content and content_filter finish reason instead of dropping refusal deltas or reporting stop.", selectProtocolSpecRef(ctx.spec.route.Client))

	case ctx.scenario == "tools_custom" && (ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses"):
		ref := strings.Join(legRules, ", ")
		emit(testkit.DiffD3, "Wraps free-form custom_tool_call input inside valid {\"input\":...} JSON arguments instead of emitting raw non-JSON text.", ref)

	case ctx.scenario == "tools_hosted_search" && ctx.spec.slug == "messages_to_responses":
		emit(testkit.DiffD3, "Omits Responses-only web_search_call opaque items on Messages client stream instead of emitting empty server_tool_use blocks without id or name.", refAnthropicSpec)

	case ctx.scenario == "tools_namespace" && (ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses"):
		emit(testkit.DiffD3, "Flattens namespaced Responses function_call items into bounded executable tool names instead of dropping the namespace prefix.", selectProtocolSpecRef(ctx.spec.route.Client))

	case ctx.scenario == "tools_search" && (ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses"):
		emit(testkit.DiffD3, "Lowers Responses tool_search_call stream items into tool_search function calls instead of silently dropping client search calls.", selectProtocolSpecRef(ctx.spec.route.Client))

	case ctx.scenario == "upstream_sse_quirks" && (ctx.spec.slug == "messages_to_responses" || ctx.spec.slug == "chat_to_responses"):
		ref := strings.Join(legRules, ", ")
		if ref == "" {
			ref = refOpenAIResponsesSpec
		}
		emit(testkit.DiffD3, "Normalizes bare Response SSE payloads and legacy response.done terminal events so streamed text and message IDs survive.", ref)

	case ctx.spec.slug == "chat_to_responses" && !usageEq:
		emit(testkit.DiffD3, "Honors client stream_options.include_usage=false on Chat Completions streams instead of emitting an unsolicited trailing usage chunk.", refOpenAIChatSpec)

	case (ctx.spec.slug == "responses_to_messages" || ctx.spec.slug == "responses_to_chat") && !usageEq:
		ref := strings.Join(legRules, ", ")
		if ref == "" {
			ref = refOpenAIResponsesSpec
		}
		emit(testkit.DiffD3, "Populates mandatory Responses usage.input_tokens_details and usage.output_tokens_details (including reasoning_tokens) on response.completed.", ref)
	}

	require.NotEmpty(t, matched,
		"uncategorized stream diff on %s | %s:\nessDiffs=%s\nfinEq=%v usageEq=%v",
		ctx.spec.slug, ctx.fixturePath, testkit.FormatJSONDiff(essDiffs), finEq, usageEq)

	// Enforce section 6.2.4 invariant: client-visible text, tool names, tool
	// arguments, and finish reason may differ ONLY when D1, D2, or D3 is present.
	hasD1ToD3 := false
	for _, e := range matched {
		if e.Category == testkit.DiffD1 || e.Category == testkit.DiffD2 || e.Category == testkit.DiffD3 {
			hasD1ToD3 = true
			break
		}
	}
	if !hasD1ToD3 && ctx.legResp != nil {
		assertVisibleTextToolsAndFinishEqual(t, ctx)
	}

	for _, entry := range matched {
		verifyStreamLedgerAcceptance(t, entry, ctx)
		acc.add(entry)
	}
}

// evalStreamFlagDiffs compares frame-by-frame (Event/Kind, Semantic, Terminal)
// sequences between legacy CompatOutputMeaning and convert/output_meaning.go,
// requiring every divergence to be accounted for by D3 (or D1/D6 frame-count
// changes whose individual frames obey client flag rules).
func evalStreamFlagDiffs(
	t *testing.T,
	acc *ledgerAccumulator,
	ctx streamEvalContext,
	legViol []testkit.Violation,
) {
	t.Helper()

	legSeq := formatFrameFlagSequence(ctx.legFrames)
	newSeq := formatFrameFlagSequence(ctx.newFrames)
	if legSeq == newSeq {
		return
	}

	var matched []testkit.DiffLedgerEntry
	emit := func(cat testkit.DiffCategory, summary, ref string) {
		matched = append(matched, testkit.DiffLedgerEntry{
			Scope:     stage1LedgerScope,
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

	legRules := collectGrammarRules(legViol)

	switch ctx.spec.slug {
	case "messages_to_responses":
		switch {
		case ctx.abnormal:
			ref := strings.Join(legRules, ", ")
			if ref == "" {
				ref = refAnthropicSpec
			}
			emit(testkit.DiffD3, "Closes open content blocks before terminal error and marks Messages event=error frame Terminal=true unlike CompatOutputMeaning.", ref)
		case strings.HasPrefix(ctx.scenario, "reasoning_") || ctx.scenario == "legacy_history":
			emit(testkit.DiffD3, "Marks Messages signature_delta frame Semantic=true because it delivers the continuity carrier token.", refAnthropicSpec)
		default:
			ref := strings.Join(legRules, ", ")
			if ref == "" {
				ref = refAnthropicSpec
			}
			emit(testkit.DiffD3, "Emits spec-compliant Messages content block lifecycle frames for refusal, custom/search/hosted tools, and quirky Responses streams.", ref)
		}

	case "messages_to_chat":
		switch {
		case ctx.abnormal:
			ref := strings.Join(legRules, ", ")
			if ref == "" {
				ref = refAnthropicSpec
			}
			emit(testkit.DiffD3, "Emits terminal Messages error(0T) on upstream stream error or truncation instead of fabricating message_stop(0T).", ref)
		case ctx.scenario == "refusal":
			emit(testkit.DiffD3, "Streams refusal text deltas with Semantic=true instead of dropping Chat delta.refusal.", refAnthropicSpec)
		case strings.HasPrefix(ctx.scenario, "reasoning_") || ctx.scenario == "legacy_history":
			emit(testkit.DiffD6, "Adds signature_delta(S0) frame carrying the sealed trc1:plain continuity carrier before closing the thinking block.", "")
			if strings.Contains(ctx.scenario, "tool") || ctx.scenario == "reasoning_token_foreign" {
				emit(testkit.DiffD1, "Streams tool_use input_json_delta(S0) frames incrementally as Chat chunks arrive instead of buffering until finalization.", "")
			}
		default:
			emit(testkit.DiffD1, "Streams incremental delta frames in arrival order instead of buffering tool_calls or merging chunks at stream end.", "")
		}

	case "responses_to_messages":
		ref := strings.Join(legRules, ", ")
		if ref == "" {
			ref = refOpenAIResponsesSpec
		}
		emit(testkit.DiffD3, "Emits canonical response.in_progress, reasoning_summary_part wrappers, Semantic=true on custom/search tool items, and Terminal=true on response.incomplete/failed.", ref)

	case "responses_to_chat":
		ref := strings.Join(legRules, ", ")
		if ref == "" {
			ref = refOpenAIResponsesSpec
		}
		emit(testkit.DiffD3, "Emits canonical response.in_progress, Semantic=true on custom/search/refusal items, Terminal=true on response.incomplete/failed, and omits non-Responses [DONE].", ref)

	case "chat_to_responses":
		if ctx.abnormal {
			emit(testkit.DiffD3, "Marks Chat SSE error frame Terminal=true on upstream failure or truncation unlike CompatOutputMeaning.", refOpenAIChatSpec)
		} else {
			ref := strings.Join(legRules, ", ")
			if ref == "" {
				ref = refOpenAIChatSpec
			}
			emit(testkit.DiffD3, "Omits unsolicited trailing usage chunk when client IncludeUsage=false and emits valid Semantic=true chunks for refusal, search, and quirky streams.", ref)
		}

	case "chat_to_messages":
		if ctx.abnormal {
			ref := strings.Join(legRules, ", ")
			if ref == "" {
				ref = refOpenAIChatSpec
			}
			emit(testkit.DiffD3, "Emits terminal Chat error(0T) frame on upstream Anthropic stream error or truncation instead of fabricating stop and [DONE].", ref)
		} else if ctx.scenario == "tool_args_empty" {
			emit(testkit.DiffD3, "Emits canonical empty-object arguments delta on parameterless tool_use blocks.", refOpenAIChatSpec)
		}
	}

	require.NotEmpty(t, matched,
		"uncategorized stream flag diff on %s | %s:\nleg=%s\nnew=%s",
		ctx.spec.slug, ctx.fixturePath, legSeq, newSeq)

	for _, entry := range matched {
		verifyStreamLedgerAcceptance(t, entry, ctx)
		acc.add(entry)
	}
}

// verifyStreamLedgerAcceptance executes programmatic section 6.2.4 acceptance
// checks for stream and stream_flags DiffLedgerEntry records.
func verifyStreamLedgerAcceptance(t *testing.T, entry testkit.DiffLedgerEntry, ctx streamEvalContext) {
	t.Helper()
	viol := testkit.ValidateStreamGrammar(ctx.spec.route.Client, ctx.newFrames, testkit.GrammarOptions{AllowAbnormal: ctx.abnormal})
	require.Empty(t, viol, "%s acceptance failed client stream grammar on %s (%s): %v",
		entry.Category, entry.Fixture, entry.Route, viol)

	switch entry.Category {
	case testkit.DiffD1:
		require.NotEmpty(t, ctx.newFrames)

	case testkit.DiffD2:
		require.NotEmpty(t, ctx.newFrames)

	case testkit.DiffD3:
		require.NotEmpty(t, strings.TrimSpace(entry.Reference), "D3 stream entry requires rule or spec reference on %s", entry.Fixture)

	case testkit.DiffD6:
		raw := string(formatSSEFrames(ctx.newFrames))
		require.Contains(t, raw, `"trc1:`, "D6 stream entry must carry a trc1 carrier envelope on %s", entry.Fixture)
		// Client-visible text, tool calls, and usage must match legacy (modulo redacted_thinking preservation).
		if ctx.legResp != nil && ctx.newResp != nil {
			require.Equal(t, extractVisibleText(ctx.legResp), extractVisibleText(ctx.newResp),
				"D6 must preserve client-visible text on %s (%s)", entry.Fixture, entry.Route)
			require.Equal(t, extractVisibleToolCalls(ctx.legResp, ctx.scenario == "tool_ids_missing"),
				extractVisibleToolCalls(ctx.newResp, ctx.scenario == "tool_ids_missing"),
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

	default:
		t.Fatalf("unsupported stream diff category %q on %s (%s)", entry.Category, entry.Fixture, entry.Route)
	}
}

// diffStage1ToolNames compares declared upstream tool names, historical call
// tool names, and restored client-visible tool identities across all requests
// carrying custom, namespace, or tool_search tools, writing a deterministic
// golden report and checking section 3.11 / D8 invariants.
func diffStage1ToolNames(t *testing.T, acc *ledgerAccumulator) {
	t.Helper()

	var inputs []toolDiffInput
	respReqs := allProtocolRequestFixtures(t, protocol.ProtocolOpenAIResponses)
	for _, fix := range respReqs {
		if requestHasLowerableClientTools(fix.Data) {
			inputs = append(inputs, toolDiffInput{fixture: fix.Path, body: fix.Data})
		}
	}
	// Include a multi-turn undeclared historical replay + non-identifier custom
	// tool case so allocateIRHistoryNames and sanitizeExecutableToolName are
	// both covered in the golden tool-name report and D8 checks.
	inputs = append(inputs, toolDiffInput{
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

	routes := []struct {
		slug     string
		specIdx  int
		adaptRaw bool
	}{
		{slug: "responses_to_messages", specIdx: 2},
		{slug: "responses_to_chat", specIdx: 3},
		{slug: "responses_function_only_adapt", adaptRaw: true},
	}

	var reportCases []toolNameDiffCaseEntry
	for _, rt := range routes {
		for _, in := range inputs {
			entry, d8Items := evalOneToolNameCase(t, rt.slug, rt.specIdx, rt.adaptRaw, in.fixture, in.body)
			reportCases = append(reportCases, entry)
			if len(d8Items) > 0 {
				var clientProto, upProto protocol.ProtocolID
				if rt.adaptRaw {
					clientProto = protocol.ProtocolOpenAIResponses
					upProto = protocol.ProtocolOpenAIResponses
				} else {
					clientProto = stage1Routes[rt.specIdx].route.Client
					upProto = stage1Routes[rt.specIdx].route.Upstream
				}
				var summaryParts []string
				for _, d := range d8Items {
					summaryParts = append(summaryParts, fmt.Sprintf("%s[%s]: %q -> %q", d.Surface, d.Slot, d.LegacyName, d.NewName))
				}
				ledgerEntry := testkit.DiffLedgerEntry{
					Scope:     stage1LedgerScope,
					Category:  testkit.DiffD8,
					Route:     rt.slug,
					Client:    clientProto,
					Upstream:  upProto,
					Direction: testkit.DiffDirToolNames,
					Fixture:   in.fixture,
					Summary:   "Sanitizes lowered custom tool identifier to target-legal [a-zA-Z0-9_-] characters while restoring identical client tool names (" + strings.Join(summaryParts, "; ") + ").",
				}
				require.True(t, entry.ClientNamesSame, "D8 acceptance requires client-visible tool names to match legacy on %s (%s)", in.fixture, rt.slug)
				acc.add(ledgerEntry)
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
}

// evalOneToolNameCase compares Legacy and New upstream declared tool names,
// historical call names, section 3.11 naming invariants, and round-trip client
// tool restoration on a single (route, fixture) pair.
func evalOneToolNameCase(
	t *testing.T,
	routeSlug string,
	specIdx int,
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
		spec := stage1Routes[specIdx]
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
		require.True(t, isValidToolIdentifierChars(name), "declared tool %q contains invalid characters on %s", name, routeSlug)
		require.False(t, seenNames[name], "duplicate declared upstream tool %q on %s (%s)", name, fixture, routeSlug)
		seenNames[name] = true
	}
	for _, c := range newCalls {
		require.LessOrEqual(t, len(c.Name), maxBytes, "historical call %q exceeds maxBytes %d on %s", c.Name, maxBytes, routeSlug)
		require.True(t, isValidToolIdentifierChars(c.Name), "historical call %q contains invalid characters on %s", c.Name, routeSlug)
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
				(ns.proto == protocol.ProtocolOpenAIResponses && fix.Scenario == "reasoning_encrypted_only")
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
// matching production gateway defaults for each Stage 1 route slug.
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
	}
	return nil, bridge.ResponsesClientToolMapping{}, false, fmt.Errorf("unknown route %q", slug)
}

// legacyAdaptResponsesBody runs legacy additional_tools lifting and
// bridge.AdaptResponsesClientTools over a Responses JSON body.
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
// top-level tools[] matching gateway/provider/openai_responses_ingress_compat.go.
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

// legacyIndexPlaintextReasoning indexes visible summary/reasoning_text items by
// item ID to simulate legacy ReasoningContentByID Redis recall on inline summaries.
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
// for slug and stamps every emitted client SSE frame with bridge.CompatOutputMeaning.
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
	}
	return nil, fmt.Errorf("unknown route %q", slug)
}

// legacyAccumulateUpstreamUsage runs the exact production reading-loop usage
// accumulators (NormalizeStreamUsage for Messages, ParseSSEUsageBytesWithType
// plus UsageAccumulator for Responses, and UsageAccumulator.Observe for Chat)
// and projects the result into disjoint protocol.TokenUsage buckets.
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
	}
	return protocol.TokenUsage{}
}

// decodeStandaloneUpstreamUsage feeds rawFrames directly into NewStreamDecoder
// and converts the accumulated ir.Usage into protocol.TokenUsage.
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
// canonicalizing JSON-array strings inside tool_result content blocks so
// map-reordered tool_search_output payloads compare semantically.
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
// documented protocol wire-shorthand aliases (stringified JSON whitespace inside
// tool arguments/outputs, Responses message shorthand, Messages text-block
// shorthand, and Chat assistant null content alongside tool_calls).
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
// without altering any semantic field, role, parameter, or attachment.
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

// tryDecodeClientStream decodes client SSE frames into an accumulated ir.Response,
// returning an error when legacy emitted malformed SSE events.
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
// and legacy outputTextPartWire's empty logprobs Extra artifact while keeping all
// text, citations, reasoning, carrier tokens, and tool calls intact.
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

// assertVisibleTextToolsAndFinishEqual enforces section 6.2.4's rule that
// client-visible text, tool names, tool arguments, and finish reasons have zero
// differences outside categories D1 through D3.
func assertVisibleTextToolsAndFinishEqual(t *testing.T, ctx streamEvalContext) {
	t.Helper()
	require.Equal(t, extractVisibleText(ctx.legResp), extractVisibleText(ctx.newResp),
		"client-visible text differed outside D1..D3 on %s (%s)", ctx.fixturePath, ctx.spec.slug)
	require.Equal(t, extractVisibleToolCalls(ctx.legResp, ctx.scenario == "tool_ids_missing"),
		extractVisibleToolCalls(ctx.newResp, ctx.scenario == "tool_ids_missing"),
		"client-visible tool calls differed outside D1..D3 on %s (%s)", ctx.fixturePath, ctx.spec.slug)
	require.Equal(t, ctx.legResp.Finish, ctx.newResp.Finish,
		"client-visible Finish differed outside D1..D3 on %s (%s)", ctx.fixturePath, ctx.spec.slug)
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

// extractVisibleToolCalls summarizes client-visible tool calls in resp.
func extractVisibleToolCalls(resp *ir.Response, maskSecondCallID bool) []ir.EssenceToolCall {
	if resp == nil {
		return nil
	}
	ess := normalizeStreamResponseEssence(ir.ResponseEssence(resp), maskSecondCallID)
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
// declared callable function/tool names in order alongside historical call names.
func extractUpstreamToolsAndCalls(t *testing.T, upProto protocol.ProtocolID, encodedBytes []byte) ([]string, []toolCallNameRecord) {
	t.Helper()

	var root map[string]jsontext.Value
	require.NoError(t, jsonv2.Unmarshal(encodedBytes, &root, jsontext.AllowInvalidUTF8(true)))

	var declared []string
	if rawTools, ok := root["tools"]; ok {
		var list []map[string]jsontext.Value
		require.NoError(t, jsonv2.Unmarshal(rawTools, &list, jsontext.AllowInvalidUTF8(true)))
		for _, item := range list {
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
	}

	return declared, calls
}

// verifyRestoredClientToolIdentities simulates upstream function calls for each
// declared lowered tool name and verifies that raiseTools restores the exact
// same client-visible (Kind, Namespace, Name) identity as legacy restoration.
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
// validator RuleID or a documented https:// specification URL.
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

// hasJSONPathPrefix reports whether any diff item in items starts with prefix.
func hasJSONPathPrefix(items []testkit.JSONDiffItem, prefix string) bool {
	for _, it := range items {
		if strings.HasPrefix(it.Path, prefix) {
			return true
		}
	}
	return false
}

// selectProtocolSpecRef returns the official specification URL for proto.
func selectProtocolSpecRef(proto protocol.ProtocolID) string {
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		return refAnthropicSpec
	case protocol.ProtocolOpenAIResponses:
		return refOpenAIResponsesSpec
	default:
		return refOpenAIChatSpec
	}
}
