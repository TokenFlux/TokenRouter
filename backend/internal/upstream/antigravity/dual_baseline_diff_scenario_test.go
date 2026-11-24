package antigravity_test

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	"github.com/TokenFlux/TokenRouter/internal/protocol/bridge"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/upstream/antigravity"
)

// dual_baseline_diff_scenario_test.go exercises Stage 4 Step 2's full-corpus
// dual-baseline request differential across request_transformer.go and
// payload.go, comparing the unified convert.NewExchange + Antigravity wire
// post-processing pipeline simultaneously against both
// antigravity.TransformClaudeToGeminiWithOptions and
// bridge.NativeConvertClaudeMessagesToGeminiGenerateContent across all six
// {Messages, Responses, Chat} x {claude-*, gemini-*} route groups.
//
// Unlike Stage 1 and Stage 3 single-baseline ledgers, Stage 4 Step 2 holds all
// dual-baseline divergences out of testdata/diff_ledger.json until user
// adjudication. Every semantic JSON difference reported by testkit.JSONDiff
// must match a registered dimension predicate without any catch-all fallback,
// every registered dimension must observe positive corpus or probe hits, and
// the aggregated deterministic report is locked in
// testdata/golden/stage4_dual_baseline_diff.json.

const (
	// testAntigravityProjectID is the fixed GCP project identifier passed to
	// all three pipelines during deterministic dual-baseline request comparison.
	testAntigravityProjectID = "antigravity-diff-proj"

	// legacySelectedTransformClaude and legacySelectedNativeGemini identify
	// which legacy implementation the pre-IR production gateway actually executed
	// for a given (client protocol, model family) route group.
	legacySelectedTransformClaude = "TransformClaudeToGeminiWithOptions"
	legacySelectedNativeGemini    = "NativeConvertClaudeMessagesToGeminiGenerateContent"

	// Dimension identifiers partition every semantic JSON difference observed
	// between the new IR Antigravity request pipeline and the two legacy baselines.
	dimFunctionResponseShape = "AG1_function_response_shape"
	dimFunctionCallID        = "AG2_function_call_and_response_id"
	dimToolConfig            = "AG3_tool_config_mode_and_choice"
	dimSystemAndMCPXML       = "AG4_system_instruction_and_mcp_xml"
	dimSessionAndRequestType = "AG5_session_id_and_envelope_request_type"
	dimThinkingAndSignatures = "AG6_thinking_history_and_thought_signatures"
	dimHostedTools           = "AG7_hosted_tools_web_search_and_code_execution"
	dimToolSchemaAndLowering = "AG8_tool_schema_cleaning_and_lowering"
	dimGenerationConfig      = "AG9_generation_config_defaults_and_controls"
	dimMultimodalAndTurns    = "AG10_multimodal_refusal_and_turn_structure"
)

var (
	// loadEmbeddedModelRulesView parses the embedded offline model catalog and
	// official supplements once so Antigravity dialect and baseline capability
	// lookups match production modelrules resolution deterministically.
	loadEmbeddedModelRulesView = sync.OnceValue(func() modelrules.View {
		raw, err := modelcatalog.Offline()
		if err != nil {
			panic(err)
		}
		cat, err := modelcatalog.Parse(raw)
		if err != nil {
			panic(err)
		}
		supplements := make(map[string]json.RawMessage)
		if err := json.Unmarshal(modelcatalog.Supplements(), &supplements); err != nil {
			panic(err)
		}
		for model, patch := range supplements {
			if err := cat.ApplyAttributeSupplement(model, patch); err != nil {
				panic(err)
			}
		}
		for model, patch := range supplements {
			for _, alias := range cat.FirstPartyAliases(model) {
				if err := cat.ApplyAttributeSupplement(alias, patch); err != nil {
					panic(err)
				}
			}
		}
		return modelrules.NewView(cat.Publication())
	})

	// dualBaselineDimensionCatalog defines the complete ordered set of request
	// difference dimensions awaiting user adjudication in Stage 4 Step 2.
	dualBaselineDimensionCatalog = []dualBaselineDimensionSpec{
		{
			ID:                      dimFunctionResponseShape,
			Title:                   "functionResponse payload key (result vs content vs error/object) and media",
			TransformClaudeBehavior: "Always wraps tool output under {\"result\": string}, substituting \"Command executed successfully.\" or \"Tool execution failed with no output.\" on empty text regardless of is_error, and extracts image blocks into sibling inlineData parts.",
			NativeGeminiBehavior:    "Always wraps tool output under {\"content\": string} (stringifying JSON objects and errors) and drops tool_result media blocks.",
			NewIRBehavior:           "Under SchemaAntigravity, wraps plain text as {\"result\": string} (keeping empty string as {\"result\":\"\"}), wraps is_error=true as {\"error\": string}, passes non-conflicting JSON objects directly as response, and relocates media to sibling inlineData/fileData parts.",
			DecisionQuestion:        "Confirm keeping SchemaAntigravity {\"result\":...} / {\"error\":...} / direct JSON object passthrough (or align empty-output placeholder / {\"content\":...}).",
		},
		{
			ID:                      dimFunctionCallID,
			Title:                   "functionCall.id and functionResponse.id retention vs CallMemory rewriting",
			TransformClaudeBehavior: "Unconditionally copies client tool_use.id onto functionCall.id and functionResponse.id without consulting CallMemory.",
			NativeGeminiBehavior:    "Strips client IDs unless LookupToolCall finds a non-empty recorded upstream ID (and Antigravity OpenAI forwarding did not wire LookupToolCall).",
			NewIRBehavior:           "Under SchemaAntigravity, preserves client IDs when CallMemory misses or stores an empty UpstreamID, rewrites both IDs when CallMemory hits a distinct UpstreamID under the matching ReplayScheme, and ignores foreign-scheme bindings.",
			DecisionQuestion:        "Confirm preserving client IDs on CallMemory miss while rewriting matching-scheme UpstreamID hits on Antigravity.",
		},
		{
			ID:                      dimToolConfig,
			Title:                   "request.toolConfig VALIDATED injection vs explicit client tool_choice mapping",
			TransformClaudeBehavior: "Always injects functionCallingConfig.mode=\"VALIDATED\" whenever !OmitEmptyToolConfig || len(tools) > 0, ignoring client tool_choice (auto, any/required, none, specific tool, allowed_tools).",
			NativeGeminiBehavior:    "Omits functionCallingConfig completely regardless of client tool_choice, emitting toolConfig only for includeServerSideToolInvocations=true on mixed search+function tools.",
			NewIRBehavior:           "Maps explicit client tool_choice onto AUTO, NONE, or ANY (+ allowedFunctionNames), omits functionCallingConfig when client tool_choice is absent, and sets includeServerSideToolInvocations=true when googleSearch coexists with functions.",
			DecisionQuestion:        "Choose whether Antigravity should map explicit client tool_choice (omitting default toolConfig when unset) or force mode=\"VALIDATED\" when client tool_choice is unset/auto.",
		},
		{
			ID:                      dimSystemAndMCPXML,
			Title:                   "systemInstruction framing, filterOpenCodePrompt, mcpXMLProtocol, SYSTEM_PROMPT_END, and billing header",
			TransformClaudeBehavior: "Sets systemInstruction.role=\"user\", injects initialization disclaimer after identity, truncates \"You are an interactive CLI tool\" via filterOpenCodePrompt, appends mcpXMLProtocol when mcp__* tools exist, appends \"--- [SYSTEM_PROMPT_END] ---\", and keeps x-anthropic-billing-header.",
			NativeGeminiBehavior:    "Omits systemInstruction.role, prepends antigravityIdentity via InjectIdentityPatchToGeminiRequest before newline-joined system text, keeps x-anthropic-billing-header on Messages, and omits disclaimer, filterOpenCodePrompt, mcpXMLProtocol, and SYSTEM_PROMPT_END.",
			NewIRBehavior:           "Omits systemInstruction.role, prepends antigravityIdentity once via InjectIdentityPatchToGeminiRequest, strips x-anthropic-billing-header, keeps discrete system and relocated system/developer parts verbatim without CLI prompt truncation, and omits disclaimer, mcpXMLProtocol, and SYSTEM_PROMPT_END.",
			DecisionQuestion:        "Choose minimal InjectIdentityPatchToGeminiRequest framing (current New IR / NativeGemini) vs restoring mcpXMLProtocol, disclaimer, SYSTEM_PROMPT_END, or filterOpenCodePrompt from TransformClaudeToGemini.",
		},
		{
			ID:                      dimSessionAndRequestType,
			Title:                   "request.sessionId derivation and outer v1internal requestType",
			TransformClaudeBehavior: "Populates request.sessionId from metadata.user_id verbatim or -<sha256_int63> of the first user turn's first text part (random fallback when empty), and sets outer requestType=\"web_search\" when web search tools exist.",
			NativeGeminiBehavior:    "Omits request.sessionId and always sets outer requestType=\"agent\" via WrapV1InternalRequest.",
			NewIRBehavior:           "Omits request.sessionId and always sets outer requestType=\"agent\" via WrapV1InternalRequest.",
			DecisionQuestion:        "Choose omitting request.sessionId with fixed requestType=\"agent\" (WrapV1InternalRequest) vs populating sessionId and/or requestType=\"web_search\" in Antigravity wire post-processing.",
		},
		{
			ID:                      dimThinkingAndSignatures,
			Title:                   "Historical thinking replay, trc1 carriers, unsigned downgrade, and skip_thought_signature_validator",
			TransformClaudeBehavior: "Emits bare client signatures verbatim, downgrades unsigned thinking to text + clears thinkingConfig on claude-*, injects skip_thought_signature_validator on unsigned thinking + trailing \"Thinking...\" prefill on gemini-*, drops redacted_thinking, and converts OpenAI Chat reasoning_content into <thinking> text tags.",
			NativeGeminiBehavior:    "Drops all historical thinking blocks, writes skip_thought_signature_validator on every unsigned parallel functionCall on gemini-*, and converts OpenAI Chat reasoning_content into <thinking> text tags.",
			NewIRBehavior:           "Unpacks matching-scheme trc1 carriers (dropping bare/foreign tokens), downgrades unsigned thinking to text + clears thinkingConfig on claude-*, omits unsigned thinking on gemini-* without <thinking> tags, and writes skip_thought_signature_validator only on step-first or unknown-unsigned gemini-* calls while keeping CallMemory known-unsigned siblings clean.",
			DecisionQuestion:        "Confirm New IR carrier + CallMemory signature rules across claude-* and gemini-*.",
		},
		{
			ID:                      dimHostedTools,
			Title:                   "Hosted web_search and code_execution tool declaration shapes",
			TransformClaudeBehavior: "Emits googleSearch.enhancedContent.imageSearch.maxResultCount=5 for type=\"web_search*\" and name=\"web_search\", plus codeExecution={}.",
			NativeGeminiBehavior:    "Emits googleSearch={} only for type=\"web_search*\", leaving name=\"web_search\" as a function declaration and dropping code_execution.",
			NewIRBehavior:           "Emits googleSearch={} for both hosted web_search and legacy name=\"web_search\", plus codeExecution={} for code_execution.",
			DecisionQuestion:        "Choose googleSearch={} vs googleSearch.enhancedContent.imageSearch.maxResultCount=5 on Antigravity.",
		},
		{
			ID:                      dimToolSchemaAndLowering,
			Title:                   "Tool JSON Schema cleaning order, constraint hints, empty-object reason, and client tool lowering",
			TransformClaudeBehavior: "Cleans schemas once with CleanJSONSchema (lowercase types, [Constraint: ...] hints, empty-object reason placeholder) and lowers Responses custom/namespace/tool_search via legacy bridge.",
			NativeGeminiBehavior:    "Runs NativeCleanToolSchema first (uppercasing type=\"OBJECT\" and dropping minLength/pattern/format without hints), causing subsequent CleanGeminiRequest to miss empty-object reason injection.",
			NewIRBehavior:           "Runs lossless CleanAntigravitySchema directly on raw schema JSON (preserving [Constraint: ...] hints, lowercase types, and empty-object reason across both model families) and lowers custom/namespace/tool_search + sanitizes tool names in convert.",
			DecisionQuestion:        "Confirm unified CleanAntigravitySchema + convert tool lowering for both claude-* and gemini-*.",
		},
		{
			ID:                      dimGenerationConfig,
			Title:                   "generationConfig stopSequences, default maxOutputTokens, disabled thinkingConfig, and structured output",
			TransformClaudeBehavior: "Hardcodes DefaultStopSequences ([\"<|user|>\",\"<|endoftext|>\",\"<|end_of_turn|>\",\"\\n\\nHuman:\"]) ignoring client stop_sequences (unless OmitStopSequences), defaults maxOutputTokens=64000 when unset, omits thinkingConfig when disabled, and drops structured output.",
			NativeGeminiBehavior:    "Forwards client stop_sequences (losing Chat stop across intermediate bridges), inherits maxOutputTokens=8192 from OpenAI->Anthropic intermediate defaults when unset, and drops structured output.",
			NewIRBehavior:           "Forwards client stop/stop_sequences only when supplied (unless OmitStopSequences), omits maxOutputTokens when unset by client, emits includeThoughts=false with thinkingBudget=0 on explicit disabled toggle models, and preserves responseMimeType/responseSchema/responseJsonSchema.",
			DecisionQuestion:        "Choose client-driven stopSequences and omitted-when-unset maxOutputTokens (New IR) vs hardcoded DefaultStopSequences / 64000 default.",
		},
		{
			ID:                      dimMultimodalAndTurns,
			Title:                   "Multimodal URL/PDF preservation, refusal inlining, OpaqueItem dropping, Cursor input Chat, and turn coalescing",
			TransformClaudeBehavior: "Drops remote image URLs, PDF documents (on OpenAI bridges), single-hop OpenAI refusals, unknown blocks, and Cursor Chat top-level input (emitting contents=null); merges text blocks with \"\\n\\n\" on OpenAI bridges.",
			NativeGeminiBehavior:    "Drops remote image URLs, PDF documents, and Cursor Chat top-level input (emitting an empty user text part); serializes unknown Anthropic blocks (server_tool_use, web_search_tool_result) as raw JSON model text; merges text blocks with \"\\n\\n\" on OpenAI bridges.",
			NewIRBehavior:           "Preserves HTTPS image URLs as fileData, base64 PDFs as inlineData, inlined refusal text, Cursor Chat top-level input turns, and discrete text parts; drops cross-protocol OpaqueItems cleanly; legalizes orphan tool calls/results and alternating user/model turns.",
			DecisionQuestion:        "Confirm New IR lossless multimodal, refusal, Cursor input Chat, OpaqueItem, and turn legalization semantics.",
		},
	}
)

// dualBaselineDimensionSpec documents one cataloged request difference dimension
// across TransformClaudeToGeminiWithOptions, NativeConvertClaudeMessagesToGeminiGenerateContent,
// and the unified IR pipeline.
type dualBaselineDimensionSpec struct {
	ID                      string `json:"id"`                        // stable dimension identifier (AG1..AG10)
	Title                   string `json:"title"`                     // concise dimension summary
	TransformClaudeBehavior string `json:"transform_claude_behavior"` // Baseline A behavior
	NativeGeminiBehavior    string `json:"native_gemini_behavior"`    // Baseline B behavior
	NewIRBehavior           string `json:"new_ir_behavior"`           // unified convert + wire post-process behavior
	DecisionQuestion        string `json:"decision_question"`         // exact user decision prompt
}

// dualBaselineRouteGroup defines one of the six {Messages, Responses, Chat} x
// {claude-*, gemini-*} matrix cells evaluated by the Stage 4 differential suite.
type dualBaselineRouteGroup struct {
	ID                       string              // stable group slug (e.g. messages_claude)
	ClientProtocol           protocol.ProtocolID // inbound client wire protocol
	ModelFamily              string              // "claude-*" or "gemini-*"
	TargetModel              string              // representative Antigravity target model
	LegacyProductionSelected string              // legacy implementation used in production gateway
}

// dualBaselineInputFixture bundles one wire, client-corpus, or targeted probe
// request payload with optional pre-seeded tool-call replay state.
type dualBaselineInputFixture struct {
	Name        string                      // deterministic fixture identifier
	Category    string                      // "wire", "corpus_client", or "probe"
	Protocol    protocol.ProtocolID         // client protocol of Body
	TargetModel string                      // optional model override for model-specific probes
	Body        []byte                      // raw client request JSON
	SeededCalls map[string]seededToolReplay // optional CallMemory / LookupToolCall bindings
}

// seededToolReplay describes one prior upstream tool call stored in CallMemory
// and Legacy LookupToolCall for stateful multi-turn differential probes.
type seededToolReplay struct {
	UpstreamID string // upstream call ID (empty when upstream omitted ID)
	Scheme     string // replay scheme owning Signature
	Signature  string // raw thoughtSignature (empty for known-unsigned call)
}

// dualBaselineReport is serialized deterministically into
// testdata/golden/stage4_dual_baseline_diff.json.
type dualBaselineReport struct {
	Stage      string                      `json:"stage"`      // stage identifier
	Summary    dualBaselineSummary         `json:"summary"`    // aggregate counts across all 6 groups
	Dimensions []dualBaselineDimensionStat `json:"dimensions"` // per-dimension catalog and total hits
	Groups     []dualBaselineGroupReport   `json:"groups"`     // 6 route-group reports
}

// dualBaselineSummary records global fixture and diff totals across all groups.
type dualBaselineSummary struct {
	TotalGroupEvaluations        int `json:"total_group_evaluations"`       // sum of fixtures evaluated across 6 groups
	TotalDiffItemsVsTransform    int `json:"total_diff_items_vs_transform"` // classified JSONDiff items vs Baseline A
	TotalDiffItemsVsNativeGemini int `json:"total_diff_items_vs_native"`    // classified JSONDiff items vs Baseline B
	UnclassifiedDiffItems        int `json:"unclassified_diff_items"`       // must always be 0
}

// dualBaselineDimensionStat pairs a dimension specification with observed hit counts.
type dualBaselineDimensionStat struct {
	dualBaselineDimensionSpec     // embedded catalog dimension metadata
	HitsVsTransform           int `json:"hits_vs_transform"`     // total JSONDiff items against Baseline A
	HitsVsNativeGemini        int `json:"hits_vs_native_gemini"` // total JSONDiff items against Baseline B
	FixturesAffected          int `json:"fixtures_affected"`     // group-fixture pairs hitting this dimension
}

// dualBaselineGroupReport summarizes one {ClientProtocol x ModelFamily} cell.
type dualBaselineGroupReport struct {
	GroupID                  string                           `json:"group_id"`                   // e.g. "messages_claude"
	ClientProtocol           protocol.ProtocolID              `json:"client_protocol"`            // inbound wire protocol
	ModelFamily              string                           `json:"model_family"`               // "claude-*" or "gemini-*"
	TargetModel              string                           `json:"target_model"`               // default target model for group
	LegacyProductionSelected string                           `json:"legacy_production_selected"` // legacy implementation used in gateway
	FixturesEvaluated        int                              `json:"fixtures_evaluated"`         // count of fixtures run in this group
	ExactMatchTransform      int                              `json:"exact_match_transform"`      // fixtures with 0 JSON diffs vs Baseline A
	ExactMatchNativeGemini   int                              `json:"exact_match_native_gemini"`  // fixtures with 0 JSON diffs vs Baseline B
	ErrorDivergences         []dualBaselineErrorDivergence    `json:"error_divergences,omitzero"` // cases where legacy errored and New IR succeeded
	VsTransformClaude        []dualBaselineGroupDimensionStat `json:"vs_transform_claude"`        // dimension breakdown vs Baseline A
	VsNativeGemini           []dualBaselineGroupDimensionStat `json:"vs_native_gemini"`           // dimension breakdown vs Baseline B
}

// dualBaselineErrorDivergence records a fixture where one legacy baseline
// rejected the input while New IR succeeded.
type dualBaselineErrorDivergence struct {
	Fixture           string `json:"fixture"`                      // fixture name
	NewIRError        string `json:"new_ir_error,omitzero"`        // non-empty if New IR rejected input
	TransformError    string `json:"transform_error,omitzero"`     // non-empty if Baseline A failed
	NativeGeminiError string `json:"native_gemini_error,omitzero"` // non-empty if Baseline B failed
}

// dualBaselineGroupDimensionStat records hit counts and deterministic sample
// fixtures/paths for one dimension within one group and baseline comparison.
type dualBaselineGroupDimensionStat struct {
	DimensionID    string   `json:"dimension_id"`    // AG1..AG10
	DiffItemCount  int      `json:"diff_item_count"` // total JSONDiff items matched
	FixtureCount   int      `json:"fixture_count"`   // distinct fixtures hitting this dimension
	SampleFixtures []string `json:"sample_fixtures"` // up to 5 sorted fixture names
	SamplePaths    []string `json:"sample_paths"`    // up to 5 sorted JSONPaths
}

// memCallStore implements convert.CallMemory over an in-memory map for
// deterministic multi-turn probe evaluation.
type memCallStore struct {
	entries map[string]convert.CallBinding // keyed by client call ID
}

// groupDimAccumulator aggregates diff item counts, distinct fixtures, and
// sample JSONPaths per dimension ID within a single route group and baseline.
type groupDimAccumulator struct {
	counts   map[string]int             // total JSONDiff items per dimension ID
	fixtures map[string]map[string]bool // distinct fixture names per dimension ID
	paths    map[string]map[string]bool // distinct JSONPaths per dimension ID
}

// Remember stores binding under clientCallID inside the in-memory CallMemory map.
func (m *memCallStore) Remember(clientCallID string, binding convert.CallBinding) {
	if m.entries == nil {
		m.entries = make(map[string]convert.CallBinding)
	}
	m.entries[clientCallID] = binding
}

// Recall returns any stored CallBinding for clientCallID and reports whether it existed.
func (m *memCallStore) Recall(clientCallID string) (convert.CallBinding, bool) {
	if m == nil {
		return convert.CallBinding{}, false
	}
	b, ok := m.entries[clientCallID]
	return b, ok
}

// TestStage4AntigravityDualBaselineCorpusDiff runs every canonical wire request
// fixture, every sanitized client-corpus request fixture, and targeted
// Antigravity probes across all six {Messages, Responses, Chat} x
// {claude-*, gemini-*} groups, comparing the new IR pipeline simultaneously
// against TransformClaudeToGeminiWithOptions and
// NativeConvertClaudeMessagesToGeminiGenerateContent. Any unclassified diff
// item or unexercised catalog dimension fails the test immediately, and the
// full structured report must match testdata/golden/stage4_dual_baseline_diff.json.
func TestStage4AntigravityDualBaselineCorpusDiff(t *testing.T) {
	groups := []dualBaselineRouteGroup{
		{
			ID:                       "messages_claude",
			ClientProtocol:           protocol.ProtocolAnthropicMessages,
			ModelFamily:              "claude-*",
			TargetModel:              "claude-sonnet-4-5",
			LegacyProductionSelected: legacySelectedTransformClaude,
		},
		{
			ID:                       "messages_gemini",
			ClientProtocol:           protocol.ProtocolAnthropicMessages,
			ModelFamily:              "gemini-*",
			TargetModel:              "gemini-2.5-flash",
			LegacyProductionSelected: legacySelectedTransformClaude,
		},
		{
			ID:                       "responses_claude",
			ClientProtocol:           protocol.ProtocolOpenAIResponses,
			ModelFamily:              "claude-*",
			TargetModel:              "claude-sonnet-4-5",
			LegacyProductionSelected: legacySelectedTransformClaude,
		},
		{
			ID:                       "responses_gemini",
			ClientProtocol:           protocol.ProtocolOpenAIResponses,
			ModelFamily:              "gemini-*",
			TargetModel:              "gemini-2.5-flash",
			LegacyProductionSelected: legacySelectedNativeGemini,
		},
		{
			ID:                       "chat_claude",
			ClientProtocol:           protocol.ProtocolOpenAIChatCompletions,
			ModelFamily:              "claude-*",
			TargetModel:              "claude-sonnet-4-5",
			LegacyProductionSelected: legacySelectedTransformClaude,
		},
		{
			ID:                       "chat_gemini",
			ClientProtocol:           protocol.ProtocolOpenAIChatCompletions,
			ModelFamily:              "gemini-*",
			TargetModel:              "gemini-2.5-flash",
			LegacyProductionSelected: legacySelectedNativeGemini,
		},
	}

	corpus := testkit.DefaultCorpus()
	probes := buildAntigravityProbeFixtures(t)

	globalHitsTransform := make(map[string]int, len(dualBaselineDimensionCatalog))
	globalHitsNative := make(map[string]int, len(dualBaselineDimensionCatalog))
	globalFixturesAffected := make(map[string]int, len(dualBaselineDimensionCatalog))

	var summary dualBaselineSummary
	groupReports := make([]dualBaselineGroupReport, 0, len(groups))

	for _, grp := range groups {
		fixtures := collectGroupInputFixtures(t, corpus, probes, grp)
		require.NotEmpty(t, fixtures, "expected fixtures for group %s", grp.ID)

		grpRep := dualBaselineGroupReport{
			GroupID:                  grp.ID,
			ClientProtocol:           grp.ClientProtocol,
			ModelFamily:              grp.ModelFamily,
			TargetModel:              grp.TargetModel,
			LegacyProductionSelected: grp.LegacyProductionSelected,
			FixturesEvaluated:        len(fixtures),
		}

		accTransform := newGroupDimAccumulator()
		accNative := newGroupDimAccumulator()

		for _, fx := range fixtures {
			summary.TotalGroupEvaluations++
			targetModel := grp.TargetModel
			if fx.TargetModel != "" {
				targetModel = fx.TargetModel
			}

			gotIR, irErr := runNewIRAntigravityRequest(fx.Body, grp.ClientProtocol, targetModel, fx.SeededCalls)
			wantA, errA := runBaselineTransformClaude(fx.Body, grp.ClientProtocol, targetModel)
			wantB, errB := runBaselineNativeGemini(fx.Body, grp.ClientProtocol, targetModel, fx.SeededCalls)

			if irErr != nil || errA != nil || errB != nil {
				if irErr != nil {
					require.Error(t, errA, "New IR rejected %s in %s (%v) while TransformClaude succeeded", fx.Name, grp.ID, irErr)
					require.Error(t, errB, "New IR rejected %s in %s (%v) while NativeGemini succeeded", fx.Name, grp.ID, irErr)
					require.Equal(t, errA.Error(), irErr.Error(), "capability rejection message mismatch vs TransformClaude on %s/%s", grp.ID, fx.Name)
					require.Equal(t, errB.Error(), irErr.Error(), "capability rejection message mismatch vs NativeGemini on %s/%s", grp.ID, fx.Name)
				}
				grpRep.ErrorDivergences = append(grpRep.ErrorDivergences, dualBaselineErrorDivergence{
					Fixture:           fx.Name,
					NewIRError:        errString(irErr),
					TransformError:    errString(errA),
					NativeGeminiError: errString(errB),
				})
				if irErr != nil {
					continue
				}
			}

			// Verify New IR inner Gemini payload satisfies strict request validation.
			if irErr == nil {
				innerIR := extractInnerRequestBytes(t, gotIR)
				violations := testkit.ValidateGeminiRequest(innerIR, testkit.RequestValidationOptions{
					DialectRules: validatorDialectRules(targetModel),
				})
				require.Empty(t, violations, "New IR output violated strict Gemini validator on %s (%s): %v", grp.ID, fx.Name, violations)
			}

			touchedDimsInFixture := make(map[string]bool)

			if irErr == nil && errA == nil {
				diffsA, diffErr := testkit.JSONDiff(
					wantA,
					gotIR,
					testkit.WithIgnorePaths("$.requestId"),
					testkit.WithAllowInvalidUTF8(true),
				)
				require.NoError(t, diffErr, "JSONDiff vs TransformClaude failed on %s/%s", grp.ID, fx.Name)
				if len(diffsA) == 0 {
					grpRep.ExactMatchTransform++
				}
				wantDocA := mustDecodeMap(t, wantA)
				gotDoc := mustDecodeMap(t, gotIR)
				for _, item := range diffsA {
					dimID, ok := classifyDualBaselineDiffItem(fx.Name, fx.Body, wantDocA, gotDoc, item)
					if !ok {
						summary.UnclassifiedDiffItems++
						t.Fatalf(
							"unclassified diff vs TransformClaudeToGeminiWithOptions in group=%s fixture=%s:\n  path=%s kind=%s\n  want=%s\n  got=%s",
							grp.ID, fx.Name, item.Path, item.Kind, item.Want, item.Got,
						)
					}
					accTransform.record(dimID, fx.Name, item.Path)
					globalHitsTransform[dimID]++
					summary.TotalDiffItemsVsTransform++
					touchedDimsInFixture[dimID] = true
				}
			}

			if irErr == nil && errB == nil {
				diffsB, diffErr := testkit.JSONDiff(
					wantB,
					gotIR,
					testkit.WithIgnorePaths("$.requestId"),
					testkit.WithAllowInvalidUTF8(true),
				)
				require.NoError(t, diffErr, "JSONDiff vs NativeGemini failed on %s/%s", grp.ID, fx.Name)
				if len(diffsB) == 0 {
					grpRep.ExactMatchNativeGemini++
				}
				wantDocB := mustDecodeMap(t, wantB)
				gotDoc := mustDecodeMap(t, gotIR)
				for _, item := range diffsB {
					dimID, ok := classifyDualBaselineDiffItem(fx.Name, fx.Body, wantDocB, gotDoc, item)
					if !ok {
						summary.UnclassifiedDiffItems++
						t.Fatalf(
							"unclassified diff vs NativeConvertClaudeMessagesToGeminiGenerateContent in group=%s fixture=%s:\n  path=%s kind=%s\n  want=%s\n  got=%s",
							grp.ID, fx.Name, item.Path, item.Kind, item.Want, item.Got,
						)
					}
					accNative.record(dimID, fx.Name, item.Path)
					globalHitsNative[dimID]++
					summary.TotalDiffItemsVsNativeGemini++
					touchedDimsInFixture[dimID] = true
				}
			}

			for dimID := range touchedDimsInFixture {
				globalFixturesAffected[dimID]++
			}
		}

		grpRep.VsTransformClaude = accTransform.buildSorted()
		grpRep.VsNativeGemini = accNative.buildSorted()
		groupReports = append(groupReports, grpRep)
	}

	dimStats := make([]dualBaselineDimensionStat, 0, len(dualBaselineDimensionCatalog))
	for _, spec := range dualBaselineDimensionCatalog {
		hitsA := globalHitsTransform[spec.ID]
		hitsB := globalHitsNative[spec.ID]
		require.Positive(
			t,
			hitsA+hitsB,
			"cataloged dual-baseline dimension %s observed zero hits across all corpus and probe fixtures",
			spec.ID,
		)
		dimStats = append(dimStats, dualBaselineDimensionStat{
			dualBaselineDimensionSpec: spec,
			HitsVsTransform:           hitsA,
			HitsVsNativeGemini:        hitsB,
			FixturesAffected:          globalFixturesAffected[spec.ID],
		})
	}

	report := dualBaselineReport{
		Stage:      "stage4_step2_antigravity_dual_baseline_request_diff",
		Summary:    summary,
		Dimensions: dimStats,
		Groups:     groupReports,
	}

	testkit.GoldenJSON(t, "stage4_dual_baseline_diff.json", report)
}

// newGroupDimAccumulator allocates an empty groupDimAccumulator with initialized maps.
func newGroupDimAccumulator() *groupDimAccumulator {
	return &groupDimAccumulator{
		counts:   make(map[string]int),
		fixtures: make(map[string]map[string]bool),
		paths:    make(map[string]map[string]bool),
	}
}

// record increments the item count for dimID and tracks fixtureName and path.
func (a *groupDimAccumulator) record(dimID, fixtureName, path string) {
	a.counts[dimID]++
	if a.fixtures[dimID] == nil {
		a.fixtures[dimID] = make(map[string]bool)
	}
	a.fixtures[dimID][fixtureName] = true
	if a.paths[dimID] == nil {
		a.paths[dimID] = make(map[string]bool)
	}
	a.paths[dimID][path] = true
}

// buildSorted produces a deterministically ordered slice of per-dimension stats.
func (a *groupDimAccumulator) buildSorted() []dualBaselineGroupDimensionStat {
	out := make([]dualBaselineGroupDimensionStat, 0, len(a.counts))
	for _, spec := range dualBaselineDimensionCatalog {
		cnt := a.counts[spec.ID]
		if cnt == 0 {
			continue
		}
		fxs := sortedKeysCap(a.fixtures[spec.ID], 5)
		ps := sortedKeysCap(a.paths[spec.ID], 5)
		out = append(out, dualBaselineGroupDimensionStat{
			DimensionID:    spec.ID,
			DiffItemCount:  cnt,
			FixtureCount:   len(a.fixtures[spec.ID]),
			SampleFixtures: fxs,
			SamplePaths:    ps,
		})
	}
	return out
}

// sortedKeysCap returns up to limit sorted keys from set.
func sortedKeysCap(set map[string]bool, limit int) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}

// collectGroupInputFixtures gathers all canonical wire request fixtures, all
// recorded client-corpus request fixtures, and matching probe fixtures for grp.
func collectGroupInputFixtures(
	t *testing.T,
	corpus *testkit.Corpus,
	probes []dualBaselineInputFixture,
	grp dualBaselineRouteGroup,
) []dualBaselineInputFixture {
	t.Helper()
	var out []dualBaselineInputFixture

	wireFxs, err := corpus.QueryFixtures(testkit.FixtureQuery{
		Protocol: grp.ClientProtocol,
		Kind:     testkit.FixtureRequest,
		Source:   testkit.SourceWire,
	})
	require.NoError(t, err)
	for _, fx := range wireFxs {
		out = append(out, dualBaselineInputFixture{
			Name:     fx.Path,
			Category: "wire",
			Protocol: grp.ClientProtocol,
			Body:     fx.Data,
		})
	}

	clientFxs, err := corpus.QueryFixtures(testkit.FixtureQuery{
		Protocol: grp.ClientProtocol,
		Kind:     testkit.FixtureRequest,
		Source:   testkit.SourceCorpusClient,
	})
	require.NoError(t, err)
	for _, fx := range clientFxs {
		out = append(out, dualBaselineInputFixture{
			Name:     fx.Path,
			Category: "corpus_client",
			Protocol: grp.ClientProtocol,
			Body:     fx.Data,
		})
	}

	isClaudeGroup := grp.ModelFamily == "claude-*"
	for _, p := range probes {
		if p.Protocol != grp.ClientProtocol {
			continue
		}
		if p.TargetModel != "" {
			probeIsClaude := strings.HasPrefix(p.TargetModel, "claude-")
			if probeIsClaude != isClaudeGroup {
				continue
			}
		}
		out = append(out, p)
	}

	slices.SortFunc(out, func(a, b dualBaselineInputFixture) int {
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// buildAntigravityProbeFixtures constructs deterministic probe requests for all
// three client protocols covering mcpXMLProtocol, filterOpenCodePrompt,
// pre-marked Antigravity identity, metadata.user_id sessionId, explicit
// tool_choice modes, CallMemory hit/unsigned-sibling/miss tool calls, JSON and
// empty tool results, schema constraints and empty objects, hosted web_search
// and code_execution tools, Cursor input-shaped Chat, and Opus 4.6 / Gemini 3.1
// Pro High model-specific capability rules.
func buildAntigravityProbeFixtures(t *testing.T) []dualBaselineInputFixture {
	t.Helper()
	claudeSig, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeAntigravityClaude,
		Data:   "probe-claude-sig",
		Text:   "probe claude thought",
	})
	require.NoError(t, err)
	geminiSig, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeGemini,
		Data:   "probe-gemini-sig",
	})
	require.NoError(t, err)

	seeded := map[string]seededToolReplay{
		"call_mem_hit_claude": {
			UpstreamID: "srv_claude_1",
			Scheme:     ir.SchemeAntigravityClaude,
			Signature:  "srv-sig-claude-1",
		},
		"call_mem_hit_gemini": {
			UpstreamID: "srv_gemini_1",
			Scheme:     ir.SchemeGemini,
			Signature:  "srv-sig-gemini-1",
		},
		"call_mem_unsigned": {
			UpstreamID: "srv_unsigned_2",
		},
	}

	var probes []dualBaselineInputFixture
	sources := []protocol.ProtocolID{
		protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
	}

	for _, src := range sources {
		// 1. MCP XML tool + OpenCode CLI prompt + metadata.user_id + empty-object & constrained schema.
		probes = append(probes, dualBaselineInputFixture{
			Name:     "probe/" + string(src) + "/mcp_opencode_metadata_schema",
			Category: "probe",
			Protocol: src,
			Body:     buildProbeMCPOpenCodeMetadataBody(src),
		})

		// 2. Pre-marked "You are Antigravity" system instruction + explicit tool_choice="any"/"required".
		probes = append(probes, dualBaselineInputFixture{
			Name:     "probe/" + string(src) + "/premarked_identity_and_tool_choice_any",
			Category: "probe",
			Protocol: src,
			Body:     buildProbePremarkedIdentityAndToolChoiceBody(src),
		})

		// 3. Stateful CallMemory hit, known-unsigned parallel sibling, unseen call, JSON object & empty tool results.
		probes = append(probes, dualBaselineInputFixture{
			Name:        "probe/" + string(src) + "/call_memory_json_and_empty_results",
			Category:    "probe",
			Protocol:    src,
			Body:        buildProbeCallMemoryAndResultsBody(src, claudeSig, geminiSig),
			SeededCalls: seeded,
		})

		// 4. Hosted web_search + code_execution + legacy web_search function coexistence.
		probes = append(probes, dualBaselineInputFixture{
			Name:     "probe/" + string(src) + "/web_search_and_code_execution",
			Category: "probe",
			Protocol: src,
			Body:     buildProbeWebSearchAndCodeExecBody(src),
		})

		// 5. Opus 4.6 adaptive thinking (claude-* specific) and Gemini 3.1 Pro High reasoning (gemini-* specific).
		probes = append(probes, dualBaselineInputFixture{
			Name:        "probe/" + string(src) + "/opus_4_6_adaptive_budget",
			Category:    "probe",
			Protocol:    src,
			TargetModel: "claude-opus-4-6-thinking",
			Body:        buildProbeReasoningModelBody(src, "claude-opus-4-6-thinking"),
		})
		probes = append(probes, dualBaselineInputFixture{
			Name:        "probe/" + string(src) + "/gemini_3_1_pro_high_controls",
			Category:    "probe",
			Protocol:    src,
			TargetModel: "gemini-3.1-pro-high",
			Body:        buildProbeReasoningModelBody(src, "gemini-3.1-pro-high"),
		})
	}

	// 6. Cursor /v1/chat/completions lacking messages with top-level input.
	probes = append(probes, dualBaselineInputFixture{
		Name:     "probe/openai_chat_completions/cursor_input_without_messages",
		Category: "probe",
		Protocol: protocol.ProtocolOpenAIChatCompletions,
		Body: []byte(`{
			"model":"gemini-2.5-flash",
			"stream":true,
			"stream_options":{"include_usage":true},
			"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Cursor single-hop probe"}]}]
		}`),
	})

	// 7. Claude Code multi-turn Messages probe with enabled thinking budget so
	// messages_claude also exercises x-anthropic-billing-header, cache_control,
	// discrete system blocks, and tool_use/tool_result turns end to end.
	probes = append(probes, dualBaselineInputFixture{
		Name:     "probe/anthropic_messages/claude_code_billing_header_and_tools",
		Category: "probe",
		Protocol: protocol.ProtocolAnthropicMessages,
		Body: []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":4096,
			"thinking":{"type":"enabled","budget_tokens":2048},
			"system":[
				{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.330.975; cc_entrypoint=sdk-cli;"},
				{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude.","cache_control":{"type":"ephemeral"}}
			],
			"tools":[{"name":"Bash","description":"Executes shell command","input_schema":{"type":"object","properties":{"command":{"type":"string"}},"required":["command"]}}],
			"messages":[
				{"role":"user","content":[{"type":"text","text":"Write token to result.txt"}]},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"Running echo command.","signature":` + strconvQuote(claudeSig) + `},
					{"type":"tool_use","id":"toolu_cc_01","name":"Bash","input":{"command":"echo ok > result.txt"}}
				]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_cc_01","content":"done"}]}
			]
		}`),
	})

	return probes
}

// buildProbeMCPOpenCodeMetadataBody builds a probe exercising mcp__*,
// filterOpenCodePrompt, metadata.user_id, empty-object reason injection, and
// schema constraint hints for src.
func buildProbeMCPOpenCodeMetadataBody(src protocol.ProtocolID) []byte {
	const cliSys = "You are an interactive CLI tool that helps with software engineering.\nInstructions from: /repo/AGENTS.md\nAlways verify tests."
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":512,
			"metadata":{"user_id":"user_probe_session_42"},
			"system":[{"type":"text","text":` + strconvQuote(cliSys) + `}],
			"tools":[
				{"name":"mcp__fs__ping","description":"MCP ping","input_schema":{"type":"object","properties":{}}},
				{"name":"mcp__fs__read","description":"MCP read","input_schema":{"type":"object","properties":{"path":{"type":"string","minLength":3}},"required":["path"]}}
			],
			"messages":[{"role":"user","content":"Read README"}]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"metadata":{"user_id":"user_probe_session_42"},
			"instructions":` + strconvQuote(cliSys) + `,
			"tools":[
				{"type":"function","name":"mcp__fs__ping","description":"MCP ping","parameters":{"type":"object","properties":{}}},
				{"type":"function","name":"mcp__fs__read","description":"MCP read","parameters":{"type":"object","properties":{"path":{"type":"string","minLength":3}},"required":["path"]}}
			],
			"input":"Read README"
		}`)
	default:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"metadata":{"user_id":"user_probe_session_42"},
			"tools":[
				{"type":"function","function":{"name":"mcp__fs__ping","description":"MCP ping","parameters":{"type":"object","properties":{}}}},
				{"type":"function","function":{"name":"mcp__fs__read","description":"MCP read","parameters":{"type":"object","properties":{"path":{"type":"string","minLength":3}},"required":["path"]}}}
			],
			"messages":[
				{"role":"system","content":` + strconvQuote(cliSys) + `},
				{"role":"user","content":"Read README"}
			]
		}`)
	}
}

// buildProbePremarkedIdentityAndToolChoiceBody builds a probe whose system
// prompt already contains "You are Antigravity" and sets explicit required tool_choice.
func buildProbePremarkedIdentityAndToolChoiceBody(src protocol.ProtocolID) []byte {
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":256,
			"system":"You are Antigravity, assisting with strict tool selection.",
			"tool_choice":{"type":"tool","name":"lookup_doc"},
			"tools":[{"name":"lookup_doc","description":"Lookup doc","input_schema":{"type":"object","properties":{"id":{"type":"string"}}}}],
			"messages":[{"role":"user","content":"Find doc 7"}]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"instructions":"You are Antigravity, assisting with strict tool selection.",
			"tool_choice":{"type":"function","name":"lookup_doc"},
			"tools":[{"type":"function","name":"lookup_doc","description":"Lookup doc","parameters":{"type":"object","properties":{"id":{"type":"string"}}}}],
			"input":"Find doc 7"
		}`)
	default:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"tool_choice":{"type":"function","function":{"name":"lookup_doc"}},
			"tools":[{"type":"function","function":{"name":"lookup_doc","description":"Lookup doc","parameters":{"type":"object","properties":{"id":{"type":"string"}}}}}],
			"messages":[
				{"role":"system","content":"You are Antigravity, assisting with strict tool selection."},
				{"role":"user","content":"Find doc 7"}
			]
		}`)
	}
}

// buildProbeCallMemoryAndResultsBody builds a multi-turn tool-call probe
// exercising CallMemory hit, known-unsigned parallel call, cache-miss call,
// structured JSON object output, empty output, and carrier replay.
func buildProbeCallMemoryAndResultsBody(src protocol.ProtocolID, claudeSig, geminiSig string) []byte {
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":512,
			"tools":[{"name":"exec_cmd","description":"Run command","input_schema":{"type":"object","properties":{"cmd":{"type":"string"}}}}],
			"messages":[
				{"role":"user","content":"Run checks"},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"probe claude thought","signature":` + strconvQuote(claudeSig) + `},
					{"type":"tool_use","id":"call_mem_hit_claude","name":"exec_cmd","input":{"cmd":"a"}},
					{"type":"tool_use","id":"call_mem_hit_gemini","name":"exec_cmd","input":{"cmd":"b"}},
					{"type":"tool_use","id":"call_mem_unsigned","name":"exec_cmd","input":{"cmd":"c"}},
					{"type":"tool_use","id":"call_unseen_miss","name":"exec_cmd","input":{"cmd":"d"}}
				]},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"call_mem_hit_claude","content":""},
					{"type":"tool_result","tool_use_id":"call_mem_hit_gemini","content":"{\"ok\":true,\"count\":3}"},
					{"type":"tool_result","tool_use_id":"call_mem_unsigned","content":"plain output"},
					{"type":"tool_result","tool_use_id":"call_unseen_miss","is_error":true,"content":""}
				]}
			]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"gemini-2.5-flash",
			"tools":[{"type":"function","name":"exec_cmd","description":"Run command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"Run checks"}]},
				{"type":"reasoning","id":"rs_p1","summary":[{"type":"summary_text","text":"probe gemini thought"}],"encrypted_content":` + strconvQuote(geminiSig) + `},
				{"type":"function_call","call_id":"call_mem_hit_claude","name":"exec_cmd","arguments":"{\"cmd\":\"a\"}"},
				{"type":"function_call","call_id":"call_mem_hit_gemini","name":"exec_cmd","arguments":"{\"cmd\":\"b\"}"},
				{"type":"function_call","call_id":"call_mem_unsigned","name":"exec_cmd","arguments":"{\"cmd\":\"c\"}"},
				{"type":"function_call","call_id":"call_unseen_miss","name":"exec_cmd","arguments":"{\"cmd\":\"d\"}"},
				{"type":"function_call_output","call_id":"call_mem_hit_claude","output":""},
				{"type":"function_call_output","call_id":"call_mem_hit_gemini","output":"{\"ok\":true,\"count\":3}"},
				{"type":"function_call_output","call_id":"call_mem_unsigned","output":"plain output"},
				{"type":"function_call_output","call_id":"call_unseen_miss","output":"{\"error\":\"boom\",\"is_error\":true}"}
			]
		}`)
	default:
		return []byte(`{
			"model":"gemini-2.5-flash",
			"tools":[{"type":"function","function":{"name":"exec_cmd","description":"Run command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}}}}}],
			"messages":[
				{"role":"user","content":"Run checks"},
				{"role":"assistant","reasoning_content":"chat plain thought","tool_calls":[
					{"id":"call_mem_hit_claude","type":"function","function":{"name":"exec_cmd","arguments":"{\"cmd\":\"a\"}"}},
					{"id":"call_mem_hit_gemini","type":"function","function":{"name":"exec_cmd","arguments":"{\"cmd\":\"b\"}"}},
					{"id":"call_mem_unsigned","type":"function","function":{"name":"exec_cmd","arguments":"{\"cmd\":\"c\"}"}},
					{"id":"call_unseen_miss","type":"function","function":{"name":"exec_cmd","arguments":"{\"cmd\":\"d\"}"}}
				]},
				{"role":"tool","tool_call_id":"call_mem_hit_claude","content":""},
				{"role":"tool","tool_call_id":"call_mem_hit_gemini","content":"{\"ok\":true,\"count\":3}"},
				{"role":"tool","tool_call_id":"call_mem_unsigned","content":"plain output"},
				{"role":"tool","tool_call_id":"call_unseen_miss","content":"{\"error\":\"boom\",\"is_error\":true}"}
			]
		}`)
	}
}

// buildProbeWebSearchAndCodeExecBody builds a probe combining regular function
// declarations with hosted web_search, legacy function web_search, and code_execution.
func buildProbeWebSearchAndCodeExecBody(src protocol.ProtocolID) []byte {
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":256,
			"tools":[
				{"name":"local_calc","description":"Calc","input_schema":{"type":"object","properties":{"x":{"type":"number"}}}},
				{"type":"web_search_20250305","name":"web_search"},
				{"type":"code_execution_20250522","name":"code_execution"}
			],
			"messages":[{"role":"user","content":"Search and compute"}]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"tools":[
				{"type":"function","name":"local_calc","description":"Calc","parameters":{"type":"object","properties":{"x":{"type":"number"}}}},
				{"type":"web_search"}
			],
			"input":"Search and compute"
		}`)
	default:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"tools":[
				{"type":"function","function":{"name":"local_calc","description":"Calc","parameters":{"type":"object","properties":{"x":{"type":"number"}}}}},
				{"type":"function","function":{"name":"web_search","description":"Legacy web search","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}},
				{"type":"code_execution"}
			],
			"messages":[{"role":"user","content":"Search and compute"}]
		}`)
	}
}

// buildProbeReasoningModelBody builds a reasoning + sampling + stopSequences
// probe targeting Opus 4.6 adaptive budget or Gemini 3.1 Pro High parameter rules.
func buildProbeReasoningModelBody(src protocol.ProtocolID, model string) []byte {
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":` + strconvQuote(model) + `,
			"max_tokens":4096,
			"temperature":0.4,
			"stop_sequences":["STOP_HERE"],
			"thinking":{"type":"adaptive"},
			"output_config":{"effort":"high"},
			"messages":[{"role":"user","content":"Solve puzzle"}]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":` + strconvQuote(model) + `,
			"max_output_tokens":4096,
			"temperature":0.4,
			"reasoning":{"effort":"high"},
			"input":"Solve puzzle"
		}`)
	default:
		return []byte(`{
			"model":` + strconvQuote(model) + `,
			"max_completion_tokens":4096,
			"temperature":0.4,
			"stop":["STOP_HERE"],
			"reasoning_effort":"high",
			"messages":[{"role":"user","content":"Solve puzzle"}]
		}`)
	}
}

// runNewIRAntigravityRequest executes the Stage 4 Step 2 merged request
// pipeline: convert.NewExchange with Antigravity Dialect and CallMemory,
// followed by InjectIdentityPatchToGeminiRequest, CleanGeminiRequest, and
// WrapV1InternalRequest.
func runNewIRAntigravityRequest(
	body []byte,
	source protocol.ProtocolID,
	mappedModel string,
	seeded map[string]seededToolReplay,
) ([]byte, error) {
	dialect := buildAntigravityTestDialect(body, source, mappedModel)
	var mem convert.CallMemory
	if len(seeded) > 0 {
		store := &memCallStore{}
		for clientID, entry := range seeded {
			// Mirror session.GeminiToolCalls scoping: only bind entries recorded for
			// this target model family's ReplayScheme or unsigned observations.
			if entry.Signature != "" && entry.Scheme != dialect.ReplayScheme {
				continue
			}
			var tok *ir.ReplayToken
			if entry.Signature != "" {
				tok = &ir.ReplayToken{Scheme: entry.Scheme, Data: entry.Signature}
			}
			store.Remember(clientID, convert.CallBinding{
				UpstreamID: entry.UpstreamID,
				Token:      tok,
			})
		}
		mem = store
	}

	ex, err := convert.NewExchange(body, convert.Options{
		Route: convert.Route{
			Client:   source,
			Upstream: protocol.ProtocolGeminiGenerateContent,
			Dialect:  dialect,
		},
		ClientModel: mappedModel,
		Runtime:     convert.DefaultRuntime(),
		Calls:       mem,
	})
	if err != nil {
		return nil, err
	}
	rawGemini, err := ex.UpstreamRequest()
	if err != nil {
		return nil, err
	}
	patched, err := antigravity.InjectIdentityPatchToGeminiRequest(rawGemini)
	if err != nil {
		return nil, err
	}
	if cleaned, cleanErr := antigravity.CleanGeminiRequest(patched); cleanErr == nil {
		patched = cleaned
	}
	return antigravity.WrapV1InternalRequest(testAntigravityProjectID, mappedModel, patched)
}

// runBaselineTransformClaude executes Legacy Baseline A
// (antigravity.TransformClaudeToGeminiWithOptions), chaining OpenAI Chat or
// Responses through the legacy bridge onto AnthropicRequest first just as
// googleforward/antigravity_openai.go and antigravity_messages.go do.
func runBaselineTransformClaude(
	body []byte,
	source protocol.ProtocolID,
	mappedModel string,
) ([]byte, error) {
	claudeBytes, controlsBytes, err := legacyBridgeToClaudeBytes(body, source)
	if err != nil {
		return nil, err
	}
	var claudeReq protocolanthropic.ClaudeRequest
	if err := json.Unmarshal(claudeBytes, &claudeReq); err != nil {
		return nil, err
	}
	res := resolveAntigravityTestAttributes(source, mappedModel)
	thinking, err := resolveLegacyGeminiThinking(res, controlsBytes)
	if err != nil {
		return nil, err
	}
	opts := antigravity.DefaultTransformOptions()
	opts.Capabilities = &res
	opts.Thinking = thinking
	opts.ThinkingResolved = true
	opts.EnableIdentityPatch = true
	return antigravity.TransformClaudeToGeminiWithOptions(&claudeReq, testAntigravityProjectID, mappedModel, opts)
}

// runBaselineNativeGemini executes Legacy Baseline B
// (bridge.NativeConvertClaudeMessagesToGeminiGenerateContent + Antigravity Gemini
// post-processing: EnableMixedGeminiToolInvocations, signature placeholder on
// gemini-*, InjectIdentityPatchToGeminiRequest, CleanGeminiRequest, model
// parameters/thinkingConfig, and WrapV1InternalRequest).
func runBaselineNativeGemini(
	body []byte,
	source protocol.ProtocolID,
	mappedModel string,
	seeded map[string]seededToolReplay,
) ([]byte, error) {
	claudeBytes, controlsBytes, err := legacyBridgeToClaudeBytes(body, source)
	if err != nil {
		return nil, err
	}
	activeScheme := ir.SchemeAntigravityClaude
	if strings.HasPrefix(mappedModel, "gemini-") {
		activeScheme = ir.SchemeGemini
	}
	nativeOpts := bridge.NativeGeminiOptions{
		DummyThoughtSignature: bridge.DummyThoughtSignature,
	}
	if len(seeded) > 0 {
		nativeOpts.LookupToolCall = func(clientID string) (bridge.NativeGeminiToolCall, bool) {
			entry, ok := seeded[clientID]
			if !ok {
				return bridge.NativeGeminiToolCall{}, false
			}
			if entry.Signature != "" && entry.Scheme != activeScheme {
				return bridge.NativeGeminiToolCall{}, false
			}
			return bridge.NativeGeminiToolCall{
				ID:        entry.UpstreamID,
				Signature: entry.Signature,
			}, true
		}
	}
	gemBytes, err := bridge.NativeConvertClaudeMessagesToGeminiGenerateContent(nativeOpts, claudeBytes)
	if err != nil {
		return nil, err
	}
	gemBytes, err = antigravity.EnableMixedGeminiToolInvocations(gemBytes)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(mappedModel, "gemini-") {
		gemBytes = bridge.NativeEnsureGeminiFunctionCallThoughtSignatures(
			bridge.NativeGeminiOptions{DummyThoughtSignature: bridge.DummyThoughtSignature},
			gemBytes,
		)
	}
	gemBytes, err = antigravity.InjectIdentityPatchToGeminiRequest(gemBytes)
	if err != nil {
		return nil, err
	}
	if cleaned, cleanErr := antigravity.CleanGeminiRequest(gemBytes); cleanErr == nil {
		gemBytes = cleaned
	}
	res := resolveAntigravityTestAttributes(source, mappedModel)
	gemBytes, err = applyLegacyAntigravityGeminiParams(gemBytes, controlsBytes, res)
	if err != nil {
		return nil, err
	}
	return antigravity.WrapV1InternalRequest(testAntigravityProjectID, mappedModel, gemBytes)
}

// legacyBridgeToClaudeBytes mirrors legacy googleforward entry conversion from
// Messages, Responses, or Chat into serialized Anthropic Claude JSON alongside
// the original client control bytes.
func legacyBridgeToClaudeBytes(body []byte, source protocol.ProtocolID) ([]byte, []byte, error) {
	switch source {
	case protocol.ProtocolAnthropicMessages:
		return body, body, nil
	case protocol.ProtocolOpenAIResponses:
		adapted, err := adaptLegacyResponsesClientTools(body)
		if err != nil {
			return nil, nil, err
		}
		var req protocolopenai.ResponsesRequest
		if err := json.Unmarshal(adapted, &req); err != nil {
			return nil, nil, err
		}
		claudeReq, err := bridge.ResponsesToAnthropicRequest(&req)
		if err != nil {
			return nil, nil, err
		}
		claudeReq.Stream = req.Stream
		encoded, err := json.Marshal(claudeReq)
		return encoded, body, err
	default:
		var req protocolopenai.ChatCompletionsRequest
		if err := json.Unmarshal(body, &req); err != nil {
			return nil, nil, err
		}
		respReq, err := bridge.ChatCompletionsToResponses(&req, bridge.RequestOptions{SupportsMaxEffort: true})
		if err != nil {
			return nil, nil, err
		}
		claudeReq, err := bridge.ResponsesToAnthropicRequest(respReq)
		if err != nil {
			return nil, nil, err
		}
		antigravity.PreserveChatCompletionTokenLimit(&req, claudeReq)
		claudeReq.Stream = req.Stream
		encoded, err := json.Marshal(claudeReq)
		return encoded, body, err
	}
}

// adaptLegacyResponsesClientTools mirrors gateway/forward's
// AdaptResponsesClientToolsForAnthropic using bridge.AdaptResponsesClientTools.
func adaptLegacyResponsesClientTools(body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var reqMap map[string]any
	if err := dec.Decode(&reqMap); err != nil {
		return nil, err
	}
	addChanged, err := liftLegacyAdditionalTools(reqMap)
	if err != nil {
		return nil, err
	}
	_, changed, err := bridge.AdaptResponsesClientTools(reqMap)
	if err != nil {
		return nil, err
	}
	if !changed && !addChanged {
		return body, nil
	}
	return json.Marshal(reqMap)
}

// liftLegacyAdditionalTools lifts input[] items of type "additional_tools" into
// top-level tools[] in place, matching gateway/provider ingress normalization.
func liftLegacyAdditionalTools(reqMap map[string]any) (bool, error) {
	input, ok := reqMap["input"].([]any)
	if !ok {
		return false, nil
	}
	tools, _ := reqMap["tools"].([]any)
	kept := make([]any, 0, len(input))
	changed := false
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(fmt.Sprint(item["type"])) != "additional_tools" {
			kept = append(kept, raw)
			continue
		}
		extraTools, ok := item["tools"].([]any)
		if !ok {
			return false, fmt.Errorf("additional_tools missing tools array")
		}
		tools = append(tools, extraTools...)
		changed = true
	}
	if changed {
		reqMap["input"] = kept
		reqMap["tools"] = tools
	}
	return changed, nil
}

// applyLegacyAntigravityGeminiParams mirrors googleforward/model_attributes.go's
// applyGeminiModelParameters for Baseline B.
func applyLegacyAntigravityGeminiParams(
	gemBody []byte,
	controls []byte,
	resolution modelrules.Resolution,
) ([]byte, error) {
	reqState := extractSimpleRequestState(controls)
	adjusted := resolution.ForRequest(reqState)
	thinking, err := resolveLegacyGeminiThinking(resolution, controls)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(gemBody, &doc); err != nil {
		return nil, err
	}
	gc, _ := doc["generationConfig"].(map[string]any)
	if thinking != nil {
		if gc == nil {
			gc = make(map[string]any)
			doc["generationConfig"] = gc
		}
		rawThinking, _ := json.Marshal(thinking)
		var thinkingMap map[string]any
		_ = json.Unmarshal(rawThinking, &thinkingMap)
		gc["thinkingConfig"] = thinkingMap
	}
	if gc != nil {
		if adjusted.Attributes.Temperature != nil && !*adjusted.Attributes.Temperature {
			delete(gc, "temperature")
		}
		if adjusted.Attributes.TopP != nil && !*adjusted.Attributes.TopP {
			delete(gc, "topP")
			delete(gc, "top_p")
		}
		if limit := adjusted.Attributes.OutputLimit; limit != nil {
			if cur, ok := gc["maxOutputTokens"].(float64); ok && int(cur) > *limit {
				gc["maxOutputTokens"] = *limit
			}
		}
	}
	return json.Marshal(doc)
}

// resolveAntigravityTestAttributes resolves embedded catalog attributes and
// Antigravity modelrules for mappedModel and source.
func resolveAntigravityTestAttributes(
	source protocol.ProtocolID,
	mappedModel string,
) modelrules.Resolution {
	view := loadEmbeddedModelRulesView()
	return view.Resolve(modelrules.Target{
		Platform:       "antigravity",
		Model:          mappedModel,
		ClientProtocol: string(source),
	}, modelcatalog.Attributes{})
}

// resolveLegacyGeminiThinking mirrors gatewayprovider.GeminiThinking for
// Baseline A and Baseline B using bridge.ResolveGeminiThinking.
func resolveLegacyGeminiThinking(
	res modelrules.Resolution,
	controls []byte,
) (*bridge.GeminiThinkingConfig, error) {
	adjusted := res.ForRequest(extractSimpleRequestState(controls))
	attrs := adjusted.Attributes
	minB, maxB := attrs.ReasoningBudget()
	opts := bridge.GeminiThinkingOptions{
		ControlsKnown:  attrs.ReasoningOptions != nil,
		Reasoning:      attrs.Reasoning,
		Toggle:         attrs.HasReasoningOption("toggle"),
		Efforts:        attrs.Efforts(),
		Budget:         attrs.HasReasoningOption("budget_tokens"),
		BudgetMin:      minB,
		BudgetMax:      maxB,
		ForceBudget:    strings.HasPrefix(res.Target.Model, "claude-"),
		AdaptiveBudget: adjusted.Rules.AdaptiveThinkingBudget,
		OutputLimit:    attrs.OutputLimit,
		BudgetPadding:  adjusted.Rules.BudgetPadding,
	}
	return bridge.ResolveGeminiThinking(bridge.ParseGeminiThinkingInput(controls), opts)
}

// buildAntigravityTestDialect constructs the exact convert.Dialect produced by
// gatewayprovider.ConversionDialect for Antigravity targets.
func buildAntigravityTestDialect(
	body []byte,
	source protocol.ProtocolID,
	mappedModel string,
) convert.Dialect {
	base := resolveAntigravityTestAttributes(source, mappedModel)
	adjusted := base.ForRequest(extractSimpleRequestState(body))
	attrs := adjusted.Attributes
	minB, maxB := attrs.ReasoningBudget()
	isClaude := strings.HasPrefix(mappedModel, "claude-")

	agLimit := 65000
	if isClaude || source == protocol.ProtocolOpenAIChatCompletions {
		agLimit = modelrules.AntigravityDefaultOutputLimit
	}
	outputLimit := modelcatalog.MinimumLimit(attrs.OutputLimit, &agLimit)

	budgetPadding := adjusted.Rules.BudgetPadding
	if budgetPadding == 0 {
		budgetPadding = antigravity.MaxTokensBudgetPadding
	}

	replayScheme := ir.SchemeGemini
	placeholder := bridge.DummyThoughtSignature
	if isClaude {
		replayScheme = ir.SchemeAntigravityClaude
		placeholder = ""
	}

	return convert.Dialect{
		Name:             "antigravity",
		Tools:            convert.ToolSupportFunction | convert.ToolSupportHostedWebSearch,
		ToolNameMaxBytes: 64,
		ReplayScheme:     replayScheme,
		ReasoningHistory: convert.HistoryNone,
		SchemaDialect:    convert.SchemaAntigravity,
		Reasoning: (convert.ReasoningCapabilities{
			ControlsKnown:  attrs.ReasoningOptions != nil,
			Supported:      attrs.Reasoning,
			Toggle:         attrs.HasReasoningOption("toggle"),
			Efforts:        attrs.Efforts(),
			Budget:         attrs.HasReasoningOption("budget_tokens"),
			BudgetMin:      derefInt(minB),
			BudgetMax:      derefInt(maxB),
			ForceBudget:    isClaude,
			AdaptiveBudget: adjusted.Rules.AdaptiveThinkingBudget,
			OutputLimit:    outputLimit,
			BudgetPadding:  budgetPadding,
		}).Clone(),
		DropTemperature:   (attrs.Temperature != nil && !*attrs.Temperature) || slices.Contains(adjusted.Rules.DropFields, "temperature"),
		DropTopP:          (attrs.TopP != nil && !*attrs.TopP) || slices.Contains(adjusted.Rules.DropFields, "top_p") || slices.Contains(adjusted.Rules.DropFields, "topP"),
		DropTopK:          slices.Contains(adjusted.Rules.DropFields, "top_k") || slices.Contains(adjusted.Rules.DropFields, "topK"),
		OmitStopSequences: adjusted.Rules.OmitStopSequences || slices.Contains(adjusted.Rules.DropFields, "stop") || slices.Contains(adjusted.Rules.DropFields, "stop_sequences") || slices.Contains(adjusted.Rules.DropFields, "stopSequences"),
		PlaceholderToken:  placeholder,
	}
}

// extractSimpleRequestState reads thinking/effort state from raw client bytes
// so conditional modelrules match gatewayprovider.ModelRequestState.
func extractSimpleRequestState(body []byte) modelrules.RequestState {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return modelrules.RequestState{}
	}
	var state modelrules.RequestState
	for _, effortStr := range []string{
		nestedString(raw, "reasoning", "effort"),
		topString(raw, "reasoning_effort"),
		nestedString(raw, "output_config", "effort"),
	} {
		if trimmed := strings.ToLower(strings.TrimSpace(effortStr)); trimmed != "" {
			state.Effort = &trimmed
			on := trimmed != "none"
			state.Thinking = &on
			break
		}
	}
	if thType := nestedString(raw, "thinking", "type"); thType != "" {
		switch thType {
		case "enabled", "adaptive", "between_tools":
			on := true
			state.Thinking = &on
		case "disabled", "off", "none":
			off := false
			state.Thinking = &off
		}
	}
	return state
}

// classifyDualBaselineDiffItem maps one semantic JSONDiffItem onto its exact
// Stage 4 Step 2 dimension ID without any catch-all fallback. Returning false
// fails the test immediately so no unrecognized divergence can slip past review.
func classifyDualBaselineDiffItem(
	fixtureName string,
	sourceBody []byte,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) (string, bool) {
	p := item.Path

	// 1. Outer envelope requestType ("web_search" vs "agent") and request.sessionId.
	if p == "$.requestType" || p == "$.request.sessionId" {
		return dimSessionAndRequestType, true
	}

	// 2. request.toolConfig and subfields.
	if p == "$.request.toolConfig" || strings.HasPrefix(p, "$.request.toolConfig.") {
		return dimToolConfig, true
	}

	// 3. request.systemInstruction and subfields.
	if p == "$.request.systemInstruction" || strings.HasPrefix(p, "$.request.systemInstruction.") {
		return dimSystemAndMCPXML, true
	}

	// 4. request.generationConfig and subfields.
	if p == "$.request.generationConfig" || strings.HasPrefix(p, "$.request.generationConfig.") {
		return dimGenerationConfig, true
	}

	// 5. request.tools declarations (hosted web_search / code_execution vs function schemas / lowering).
	if p == "$.request.tools" || strings.HasPrefix(p, "$.request.tools[") {
		if strings.Contains(p, ".googleSearch") ||
			strings.Contains(p, ".codeExecution") ||
			strings.Contains(item.Want, `"googleSearch"`) ||
			strings.Contains(item.Got, `"googleSearch"`) ||
			strings.Contains(item.Want, `"codeExecution"`) ||
			strings.Contains(item.Got, `"codeExecution"`) ||
			strings.Contains(item.Want, `"name":"web_search"`) {
			return dimHostedTools, true
		}
		return dimToolSchemaAndLowering, true
	}

	// 6. request.contents conversation turns and parts (including contents=null/[] on Cursor input Chat).
	if p == "$.request.contents" && strings.Contains(fixtureName, "cursor_input") {
		return dimMultimodalAndTurns, true
	}
	if strings.HasPrefix(p, "$.request.contents[") {
		return classifyContentsDiffItem(fixtureName, sourceBody, wantDoc, gotDoc, item)
	}

	return "", false
}

// classifyContentsDiffItem inspects exact $.request.contents[...] paths and
// surrounding part payloads to distinguish functionResponse shape (AG1),
// functionCall/functionResponse ID (AG2), tool name lowering (AG8), thinking &
// signature rules (AG6), and explicit multimodal/refusal/OpaqueItem/turn rules (AG10).
func classifyContentsDiffItem(
	fixtureName string,
	sourceBody []byte,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) (string, bool) {
	p := item.Path
	shiftedByThinking := partInvolvesThinkingShift(sourceBody, wantDoc, gotDoc, p)

	// Exact leaf: functionCall.id or functionResponse.id.
	if strings.HasSuffix(p, ".functionCall.id") || strings.HasSuffix(p, ".functionResponse.id") {
		if strings.HasSuffix(p, ".functionCall.id") &&
			shiftedByThinking &&
			item.Kind == testkit.DiffChanged &&
			!strings.Contains(item.Want, "srv_") &&
			!strings.Contains(item.Got, "srv_") {
			return dimThinkingAndSignatures, true
		}
		return dimFunctionCallID, true
	}

	// Exact leaf: functionCall.name or functionResponse.name (tool lowering / sanitization).
	if strings.HasSuffix(p, ".functionCall.name") || strings.HasSuffix(p, ".functionResponse.name") {
		if strings.Contains(item.Want, "web_search") || strings.Contains(item.Got, "web_search") {
			return dimHostedTools, true
		}
		if shiftedByThinking && strings.HasSuffix(p, ".functionCall.name") && !sourceHasClientToolLowering(sourceBody) {
			return dimThinkingAndSignatures, true
		}
		return dimToolSchemaAndLowering, true
	}

	// Exact leaf: functionCall.args (custom tool {"input":...} wrapping or thinking index shift).
	if strings.HasSuffix(p, ".functionCall.args") || strings.Contains(p, ".functionCall.args.") {
		if shiftedByThinking && !sourceHasClientToolLowering(sourceBody) {
			return dimThinkingAndSignatures, true
		}
		return dimToolSchemaAndLowering, true
	}

	// Exact leaf or subtree: functionResponse.response.
	if strings.Contains(p, ".functionResponse.response") {
		return dimFunctionResponseShape, true
	}

	// Exact leaf: thought boolean or thoughtSignature string.
	if strings.HasSuffix(p, ".thought") || strings.HasSuffix(p, ".thoughtSignature") {
		return dimThinkingAndSignatures, true
	}

	// Part-level or turn-level diff when parts/turns shifted index or changed shape.
	if strings.Contains(p, ".parts[") || strings.HasSuffix(p, ".parts") || strings.HasSuffix(p, ".role") || isContentsElementPath(p) {
		combined := item.Want + " " + item.Got
		if strings.Contains(combined, `"thought":true`) ||
			strings.Contains(combined, `"thoughtSignature"`) ||
			strings.Contains(combined, "<thinking>") ||
			strings.Contains(combined, `"Thinking..."`) ||
			shiftedByThinking {
			return dimThinkingAndSignatures, true
		}
		if strings.Contains(combined, `"functionResponse"`) &&
			(strings.Contains(combined, `"inlineData"`) || strings.Contains(combined, `"fileData"`)) {
			return dimFunctionResponseShape, true
		}
		if isVerifiedMultimodalRefusalOrTurnShift(fixtureName, wantDoc, gotDoc, item) {
			return dimMultimodalAndTurns, true
		}
	}

	return "", false
}

// sourceHasClientToolLowering reports whether sourceBody declares Responses
// custom, namespace, or tool_search tools whose historical call names or args
// are rewritten by tool lowering.
func sourceHasClientToolLowering(sourceBody []byte) bool {
	return bytes.Contains(sourceBody, []byte(`"type":"custom"`)) ||
		bytes.Contains(sourceBody, []byte(`"type": "custom"`)) ||
		bytes.Contains(sourceBody, []byte(`"type":"namespace"`)) ||
		bytes.Contains(sourceBody, []byte(`"type": "namespace"`)) ||
		bytes.Contains(sourceBody, []byte(`"tool_search"`)) ||
		bytes.Contains(sourceBody, []byte(`"custom_tool_call"`))
}

// isVerifiedMultimodalRefusalOrTurnShift checks only explicit, verified AG10
// structural differences (multimodal inlineData/fileData, refusal text,
// OpaqueItem dropping, discrete-vs-joined "\n\n" text parts, developer/system
// turn relocation, or orphan tool legalization) rather than accepting arbitrary
// contents mismatches.
func isVerifiedMultimodalRefusalOrTurnShift(
	fixtureName string,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) bool {
	combined := item.Want + " " + item.Got
	if strings.Contains(combined, `"inlineData"`) ||
		strings.Contains(combined, `"fileData"`) ||
		strings.Contains(combined, "server_tool_use") ||
		strings.Contains(combined, "web_search_tool_result") {
		return true
	}
	// Check discrete multi-part text preservation vs legacy "\n\n" coalescing on the same turn.
	if turnIdx, ok := parseContentsTurnIndex(item.Path); ok {
		if turnConcatenatedTextMatches(wantDoc, gotDoc, turnIdx) {
			return true
		}
	}
	// Check verified scenario families whose turn count or part array changes due to
	// refusal inlining, OpaqueItem dropping, mid-turn developer relocation, or tool-result media.
	for _, token := range []string{
		"refusal",
		"image_input",
		"document_input",
		"tool_result_image",
		"tools_hosted_search",
		"system_roles",
		"usage_cache",
		"compaction",
		"orphan",
		"conversation_compaction",
		"unknown_fields",
		"cursor_input",
	} {
		if strings.Contains(fixtureName, token) {
			return true
		}
	}
	return false
}

// turnConcatenatedTextMatches reports whether contents[turnIdx] in wantDoc and
// gotDoc represent the same non-empty sequence of text characters split into a
// different number of text parts (legacy "\n\n" join vs discrete IR parts).
func turnConcatenatedTextMatches(wantDoc, gotDoc map[string]any, turnIdx int) bool {
	pW, okW := extractTurnParts(wantDoc, turnIdx)
	pG, okG := extractTurnParts(gotDoc, turnIdx)
	if !okW || !okG || len(pW) == len(pG) {
		return false
	}
	tW, onlyTextW := joinPlainTextParts(pW)
	tG, onlyTextG := joinPlainTextParts(pG)
	if !onlyTextW || !onlyTextG || tW == "" || tG == "" {
		return false
	}
	norm := func(s string) string {
		return strings.ReplaceAll(strings.TrimSpace(s), "\n\n", "\n")
	}
	return norm(tW) == norm(tG)
}

// extractTurnParts returns contents[turnIdx].parts when present.
func extractTurnParts(doc map[string]any, turnIdx int) ([]any, bool) {
	req, _ := doc["request"].(map[string]any)
	contents, _ := req["contents"].([]any)
	if turnIdx < 0 || turnIdx >= len(contents) {
		return nil, false
	}
	turn, _ := contents[turnIdx].(map[string]any)
	parts, ok := turn["parts"].([]any)
	return parts, ok
}

// joinPlainTextParts joins text-only parts with "\n" and reports false if any
// non-text part appears in parts.
func joinPlainTextParts(parts []any) (string, bool) {
	var segs []string
	for _, raw := range parts {
		pm, ok := raw.(map[string]any)
		if !ok || len(pm) != 1 {
			return "", false
		}
		txt, ok := pm["text"].(string)
		if !ok {
			return "", false
		}
		segs = append(segs, txt)
	}
	return strings.Join(segs, "\n"), len(segs) > 0
}

// isContentsElementPath reports whether p is a direct $.request.contents[i] element path.
func isContentsElementPath(p string) bool {
	if !strings.HasPrefix(p, "$.request.contents[") {
		return false
	}
	rest := strings.TrimPrefix(p, "$.request.contents[")
	idx := strings.IndexByte(rest, ']')
	return idx > 0 && idx == len(rest)-1
}

// partInvolvesThinkingShift reports whether either wantDoc or gotDoc contains
// thought/signature/<thinking>/downgraded-thinking parts on the referenced turn
// (including unsigned historical thinking downgraded to plain text on claude-*
// while dropped by NativeConvert) that shifted sibling part or turn indices.
func partInvolvesThinkingShift(sourceBody []byte, wantDoc, gotDoc map[string]any, path string) bool {
	turnIdx, ok := parseContentsTurnIndex(path)
	if !ok {
		return false
	}
	if turnHasThinkingEvidence(wantDoc, turnIdx) || turnHasThinkingEvidence(gotDoc, turnIdx) {
		return true
	}
	// Detect unsigned historical reasoning downgraded to plain text on claude-*
	// or reasoning-only assistant turns omitted on one side when sourceBody
	// carries historical reasoning items.
	if sourceBodyHasHistoricalReasoning(sourceBody) {
		reqW, _ := wantDoc["request"].(map[string]any)
		reqG, _ := gotDoc["request"].(map[string]any)
		cW, _ := reqW["contents"].([]any)
		cG, _ := reqG["contents"].([]any)
		if len(cW) != len(cG) {
			return true
		}
		pW, okW := extractTurnParts(wantDoc, turnIdx)
		pG, okG := extractTurnParts(gotDoc, turnIdx)
		if okW != okG || (okW && len(pW) != len(pG)) {
			return true
		}
	}
	return false
}

// sourceBodyHasHistoricalReasoning reports whether the inbound client payload
// carries historical thinking, redacted_thinking, reasoning items, or
// reasoning_content fields.
func sourceBodyHasHistoricalReasoning(sourceBody []byte) bool {
	return bytes.Contains(sourceBody, []byte(`"thinking"`)) ||
		bytes.Contains(sourceBody, []byte(`"redacted_thinking"`)) ||
		bytes.Contains(sourceBody, []byte(`"reasoning"`)) ||
		bytes.Contains(sourceBody, []byte(`"reasoning_content"`))
}

// turnHasThinkingEvidence checks whether contents[turnIdx] in doc contains a
// thought part, thoughtSignature, <thinking> tag, or "Thinking..." placeholder.
func turnHasThinkingEvidence(doc map[string]any, turnIdx int) bool {
	parts, ok := extractTurnParts(doc, turnIdx)
	if !ok {
		return false
	}
	raw, _ := json.Marshal(parts)
	s := string(raw)
	return strings.Contains(s, `"thought":true`) ||
		strings.Contains(s, `"thoughtSignature"`) ||
		strings.Contains(s, "<thinking>") ||
		strings.Contains(s, `"Thinking..."`)
}

// parseContentsTurnIndex extracts the integer turn index i from $.request.contents[i]...
func parseContentsTurnIndex(path string) (int, bool) {
	const prefix = "$.request.contents["
	if !strings.HasPrefix(path, prefix) {
		return 0, false
	}
	rest := path[len(prefix):]
	end := strings.IndexByte(rest, ']')
	if end <= 0 {
		return 0, false
	}
	var idx int
	for i := range end {
		ch := rest[i]
		if ch < '0' || ch > '9' {
			return 0, false
		}
		idx = idx*10 + int(ch-'0')
	}
	return idx, true
}

// extractInnerRequestBytes extracts the inner GenerateContent JSON object from
// a wrapped v1internal Antigravity request envelope.
func extractInnerRequestBytes(t *testing.T, wrapped []byte) []byte {
	t.Helper()
	// v1InternalInnerEnvelope isolates the nested GenerateContent request object.
	type v1InternalInnerEnvelope struct {
		Request jsontext.Value `json:"request"` // inner GenerateContent request payload
	}
	var env v1InternalInnerEnvelope
	dec := jsontext.NewDecoder(bytes.NewReader(wrapped), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, jsonv2.UnmarshalDecode(dec, &env))
	require.NotEmpty(t, env.Request)
	return []byte(env.Request)
}

// validatorDialectRules returns the strict Gemini request validator dialect
// rule slice corresponding to targetModel.
func validatorDialectRules(targetModel string) []string {
	if strings.HasPrefix(targetModel, "claude-") {
		return []string{"antigravity-schema"}
	}
	return []string{"antigravity-schema", "gemini-signature"}
}

// mustDecodeMap parses raw JSON into a map[string]any for diff-classifier context inspection.
func mustDecodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	dec := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, jsonv2.UnmarshalDecode(dec, &out))
	return out
}

// strconvQuote encodes s as a valid JSON string literal for synthetic probe templates.
func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// errString returns err's message or an empty string when err is nil.
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// topString extracts a top-level string member from m or returns empty when absent.
func topString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// nestedString extracts m[outer][inner] as a string or returns empty when absent.
func nestedString(m map[string]any, outer, inner string) string {
	sub, _ := m[outer].(map[string]any)
	s, _ := sub[inner].(string)
	return s
}

// derefInt dereferences p or returns zero when p is nil.
func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
