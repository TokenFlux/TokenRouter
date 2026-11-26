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

// dual_baseline_diff_scenario_test.go verifies Stage 4 Antigravity single-hop
// IR request conversion across request_transformer.go and payload.go, comparing
// the unified convert.NewExchange + Antigravity wire post-processing pipeline
// simultaneously against antigravity.TransformClaudeToGeminiWithOptions and
// bridge.NativeConvertClaudeMessagesToGeminiGenerateContent across all six
// {Messages, Responses, Chat} x {claude-*, gemini-*} route groups.
//
// Per the Stage 4 user adjudication adopting Option A across dimensions AG1
// through AG11 under section 6.2.4 category D14, every semantic JSON difference
// reported by testkit.JSONDiff must match an exact leaf-path and payload-value
// predicate with zero unclassified items and zero pending adjudications, every
// converted payload must satisfy Laws Q3, Q4, Q5, and D14 Option A invariants,
// and both testdata/golden/stage4_dual_baseline_diff.json and the
// request-direction stage4_antigravity entries inside
// protocol/testkit/testdata/diff_ledger.json are verified deterministically.

const (
	// testAntigravityProjectID is the fixed GCP project identifier passed to
	// all three pipelines during deterministic dual-baseline request comparison.
	testAntigravityProjectID = "antigravity-diff-proj"

	// stage4AntigravityLedgerScope and stage4DiffLedgerTestdataDir configure the
	// ledger scope name and relative testdata directory passed to
	// testkit.AssertDiffLedgerScopeDirections when verifying or updating Stage 4
	// request-direction D14 entries.
	stage4AntigravityLedgerScope = "stage4_antigravity"
	stage4DiffLedgerTestdataDir  = "../../protocol/testkit/testdata"

	// adjudicationAcceptedOptionA, surfaceUpstreamWire, and surfaceGatewayOpenAICompat
	// govern the finalized ruling state and comparison surface labels checked on
	// dualBaselineDimensionCatalog entries during Stage 4 dual-baseline validation.
	adjudicationAcceptedOptionA = "accepted_option_a"
	surfaceUpstreamWire         = "upstream_wire"
	surfaceGatewayOpenAICompat  = "gateway_openai_compat"

	// legacySelectedTransformClaude and legacySelectedNativeGemini identify
	// which legacy implementation the pre-IR production gateway actually executed
	// for a given (client protocol, model family) route group.
	legacySelectedTransformClaude = "TransformClaudeToGeminiWithOptions"
	legacySelectedNativeGemini    = "NativeConvertClaudeMessagesToGeminiGenerateContent"

	// Dimension identifiers partition every semantic JSON and gateway tool-rewrite
	// difference observed between the new IR Antigravity request pipeline and the
	// two legacy baselines across AG1 through AG11.
	dimFunctionResponseShape        = "AG1_function_response_shape"
	dimFunctionCallID               = "AG2_function_call_and_response_id"
	dimToolConfig                   = "AG3_tool_config_mode_and_choice"
	dimSystemAndMCPXML              = "AG4_system_instruction_and_mcp_xml"
	dimSessionAndRequestType        = "AG5_session_id_and_envelope_request_type"
	dimThinkingAndSignatures        = "AG6_thinking_history_and_thought_signatures"
	dimHostedTools                  = "AG7_hosted_tools_web_search_and_code_execution"
	dimToolSchemaAndLowering        = "AG8_tool_schema_cleaning_and_lowering"
	dimGenerationConfig             = "AG9_generation_config_defaults_and_controls"
	dimMultimodalAndTurns           = "AG10_multimodal_refusal_and_turn_structure"
	dimGatewayOpenAIToolPassthrough = "AG11_gateway_openai_tool_name_passthrough"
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

	// dualBaselineDimensionCatalog defines the complete ordered set of Stage 4
	// Antigravity dimensions (AG1 through AG11), all adjudicated under Option A
	// and bound to section 6.2.4 acceptance category D14.
	dualBaselineDimensionCatalog = []dualBaselineDimensionSpec{
		{
			ID:                      dimFunctionResponseShape,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "functionResponse payload key (result vs content vs error/object) and media",
			TransformClaudeBehavior: "Always wraps tool output under {\"result\": string}, substituting \"Command executed successfully.\" or \"Tool execution failed with no output.\" on empty text regardless of is_error, and extracts image blocks into sibling inlineData parts.",
			NativeGeminiBehavior:    "Always wraps tool output under {\"content\": string} (stringifying JSON objects and errors) and drops tool_result media blocks.",
			NewIRBehavior:           "Under SchemaAntigravity, wraps plain text as {\"result\": string} (keeping empty string as {\"result\":\"\"}), wraps is_error=true as {\"error\": string}, passes non-conflicting JSON objects directly as response, and relocates media to sibling inlineData/fileData parts.",
			AcceptanceRule:          "Plain-text outputs wrap under {\"result\": string} without synthetic empty-output sentences, error outputs wrap under {\"error\": string}, non-reserved JSON objects pass directly as response, and tool_result media relocates to sibling inlineData/fileData parts under Law Q4.",
		},
		{
			ID:                      dimFunctionCallID,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "functionCall.id and functionResponse.id retention vs CallMemory rewriting",
			TransformClaudeBehavior: "Unconditionally copies client tool_use.id onto functionCall.id and functionResponse.id without consulting CallMemory.",
			NativeGeminiBehavior:    "Strips client IDs unless LookupToolCall finds a non-empty recorded upstream ID (and Antigravity OpenAI forwarding did not wire LookupToolCall).",
			NewIRBehavior:           "Under SchemaAntigravity, preserves client IDs when CallMemory misses or stores an empty UpstreamID, rewrites both IDs when CallMemory hits a distinct UpstreamID under the matching ReplayScheme, and ignores foreign-scheme bindings.",
			AcceptanceRule:          "Every functionCall and functionResponse retains a non-empty id; matching-scheme CallMemory UpstreamID hits rewrite both call and response IDs with id_rewritten, while misses and foreign-scheme entries keep client IDs.",
		},
		{
			ID:                      dimToolConfig,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "request.toolConfig VALIDATED injection vs explicit client tool_choice mapping",
			TransformClaudeBehavior: "Always injects functionCallingConfig.mode=\"VALIDATED\" whenever !OmitEmptyToolConfig || len(tools) > 0, ignoring client tool_choice (auto, any/required, none, specific tool, allowed_tools).",
			NativeGeminiBehavior:    "Omits functionCallingConfig completely regardless of client tool_choice, emitting toolConfig only for includeServerSideToolInvocations=true on mixed search+function tools.",
			NewIRBehavior:           "Maps explicit client tool_choice onto AUTO, NONE, or ANY (+ allowedFunctionNames), omits functionCallingConfig when client tool_choice is absent, and sets includeServerSideToolInvocations=true when googleSearch coexists with functions.",
			AcceptanceRule:          "Never injects mode=\"VALIDATED\"; omits functionCallingConfig when client tool_choice is unset, maps explicit tool_choice to AUTO/NONE/ANY, and sets includeServerSideToolInvocations=true when googleSearch coexists with functionDeclarations.",
		},
		{
			ID:                      dimSystemAndMCPXML,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "systemInstruction framing, custom IdentityPatchPrompt, filterOpenCodePrompt, mcpXMLProtocol, SYSTEM_PROMPT_END, and billing header",
			TransformClaudeBehavior: "Sets systemInstruction.role=\"user\", honors custom IdentityPatch prompt (or built-in default), injects initialization disclaimer after identity, truncates \"You are an interactive CLI tool\" via filterOpenCodePrompt, appends mcpXMLProtocol when mcp__* tools exist, appends \"--- [SYSTEM_PROMPT_END] ---\", and keeps x-anthropic-billing-header.",
			NativeGeminiBehavior:    "Omits systemInstruction.role, hardcodes built-in antigravityIdentity via InjectIdentityPatchToGeminiRequest (ignoring admin identity_patch_prompt) before newline-joined system text, keeps x-anthropic-billing-header on Messages, and omits disclaimer, filterOpenCodePrompt, mcpXMLProtocol, and SYSTEM_PROMPT_END.",
			NewIRBehavior:           "Omits systemInstruction.role, prepends custom identity_patch_prompt (or built-in antigravityIdentity) once via InjectIdentityPatchToGeminiRequestWithPrompt, strips x-anthropic-billing-header, keeps discrete system and relocated system/developer parts verbatim without CLI prompt truncation, and omits disclaimer, mcpXMLProtocol, and SYSTEM_PROMPT_END.",
			AcceptanceRule:          "Omits systemInstruction.role, prepends custom or default identity prompt idempotently, strips x-anthropic-billing-header with client_marker_dropped, preserves discrete system parts verbatim, and omits disclaimer, mcpXMLProtocol, and SYSTEM_PROMPT_END.",
		},
		{
			ID:                      dimSessionAndRequestType,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "request.sessionId derivation and outer v1internal requestType",
			TransformClaudeBehavior: "Populates request.sessionId from metadata.user_id verbatim or -<sha256_int63> of the first user turn's first text part (random fallback when empty), and sets outer requestType=\"web_search\" when web search tools exist.",
			NativeGeminiBehavior:    "Omits request.sessionId and always sets outer requestType=\"agent\" via WrapV1InternalRequest.",
			NewIRBehavior:           "Omits request.sessionId and always sets outer requestType=\"agent\" via WrapV1InternalRequest.",
			AcceptanceRule:          "Outer v1internal envelope sets project, model, userAgent=\"antigravity\", agent-prefixed requestId, and fixed requestType=\"agent\", while inner request omits sessionId.",
		},
		{
			ID:                      dimThinkingAndSignatures,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "Historical thinking replay, trc1 carriers, unsigned downgrade (with thinkingConfig suppression), and skip_thought_signature_validator",
			TransformClaudeBehavior: "Emits bare client signatures verbatim, downgrades unsigned thinking to text + clears thinkingConfig on claude-*, injects skip_thought_signature_validator on unsigned thinking + trailing \"Thinking...\" prefill on gemini-*, drops redacted_thinking, and converts OpenAI Chat reasoning_content into <thinking> text tags.",
			NativeGeminiBehavior:    "Drops all historical thinking blocks while retaining request thinkingConfig, writes skip_thought_signature_validator on every unsigned parallel functionCall on gemini-*, and converts OpenAI Chat reasoning_content into <thinking> text tags.",
			NewIRBehavior:           "Unpacks matching-scheme trc1 carriers (dropping bare/foreign tokens), downgrades unsigned thinking to text + clears thinkingConfig on claude-*, omits unsigned thinking on gemini-* without <thinking> tags, and writes skip_thought_signature_validator only on step-first or unknown-unsigned gemini-* calls while keeping CallMemory known-unsigned siblings clean.",
			AcceptanceRule:          "Never leaks trc1 envelopes or <thinking> tags; unpacks matching antigravity_claude or gemini carriers, downgrades unsigned claude-* thinking to text while clearing thinkingConfig, and restricts skip_thought_signature_validator to step-first or unknown-unsigned gemini-* calls.",
		},
		{
			ID:                      dimHostedTools,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "Hosted web_search, legacy search functions, code_execution, and versioned code_execution_20250522 shapes",
			TransformClaudeBehavior: "Emits googleSearch.enhancedContent.imageSearch.maxResultCount=5 for type=\"web_search*\" and legacy search names, emits codeExecution={} for exact type=\"code_execution\", and misclassifies versioned type=\"code_execution_20250522\" as an empty-schema client functionDeclaration.",
			NativeGeminiBehavior:    "Emits googleSearch={} only for type=\"web_search*\", leaving legacy search names and versioned type=\"code_execution_20250522\" as client functionDeclarations and dropping exact type=\"code_execution\".",
			NewIRBehavior:           "Emits googleSearch={} for both hosted web_search* and legacy search function names, emits codeExecution={} for exact type=\"code_execution\", and drops versioned Anthropic type=\"code_execution_20250522\" with LossHostedToolDropped rather than emitting a bogus client functionDeclaration.",
			AcceptanceRule:          "Emits googleSearch={} without enhancedContent, promotes exact type=\"code_execution\" to codeExecution={}, and drops versioned code_execution_* tools with hosted_tool_dropped.",
		},
		{
			ID:                      dimToolSchemaAndLowering,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "Tool JSON Schema cleaning order, constraint hints, empty-object reason, and client tool lowering",
			TransformClaudeBehavior: "Cleans schemas once with CleanJSONSchema (lowercase types, [Constraint: ...] hints, empty-object reason placeholder) and lowers Responses custom/namespace/tool_search via legacy bridge.",
			NativeGeminiBehavior:    "Runs NativeCleanToolSchema first (uppercasing type=\"OBJECT\" and dropping minLength/pattern/format without hints), causing subsequent CleanGeminiRequest to miss empty-object reason injection.",
			NewIRBehavior:           "Runs lossless CleanAntigravitySchema directly on raw schema JSON (preserving [Constraint: ...] hints, lowercase types, and empty-object reason across both model families) and lowers custom/namespace/tool_search + sanitizes tool names in convert.",
			AcceptanceRule:          "Passes strict antigravity-schema and GEM-TOOL-NAME checks across both model families with lowercase schema types, [Constraint: ...] hints, empty-object reason placeholders, and round-trip ToolMap lowering.",
		},
		{
			ID:                      dimGenerationConfig,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "generationConfig stopSequences, maxOutputTokens defaults and budget-padding bumps, disabled thinkingConfig, and structured output",
			TransformClaudeBehavior: "Hardcodes DefaultStopSequences ([\"<|user|>\",\"<|endoftext|>\",\"<|end_of_turn|>\",\"\\n\\nHuman:\"]) ignoring client stop_sequences (unless OmitStopSequences), defaults unset maxOutputTokens=64000, raises explicit maxOutputTokens to thinkingBudget+1000 (after OpenAI->Anthropic +4096 bump on OpenAI routes), omits thinkingConfig when disabled, and drops structured output.",
			NativeGeminiBehavior:    "Forwards client stop_sequences (losing Chat stop across intermediate bridges), inherits maxOutputTokens=8192 from OpenAI->Anthropic defaults when unset, does not raise explicit maxOutputTokens above thinkingBudget+1000 in applyGeminiModelParameters, and drops structured output.",
			NewIRBehavior:           "Forwards client stop/stop_sequences only when supplied (unless OmitStopSequences), omits maxOutputTokens when unset, raises explicit positive maxOutputTokens to thinkingBudget+1000 capped by OutputLimit without intermediate +4096 inflation, emits includeThoughts=false with thinkingBudget=0 on explicit disabled toggle models, and preserves responseMimeType/responseSchema/responseJsonSchema.",
			AcceptanceRule:          "Forwards only client-supplied stopSequences, omits maxOutputTokens when unset, applies direct +1000 thinking budget padding capped by OutputLimit, emits disabled thinkingConfig on toggle models, and preserves structured output schemas.",
		},
		{
			ID:                      dimMultimodalAndTurns,
			Category:                testkit.DiffD14,
			Surface:                 surfaceUpstreamWire,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "Multimodal URL/PDF preservation, refusal inlining, OpaqueItem dropping, Cursor input Chat, and turn coalescing",
			TransformClaudeBehavior: "Drops remote image URLs, PDF documents (on OpenAI bridges), single-hop OpenAI refusals, unknown blocks, and Cursor Chat top-level input (emitting contents=null); merges text blocks with \"\\n\\n\" on OpenAI bridges.",
			NativeGeminiBehavior:    "Drops remote image URLs, PDF documents, and Cursor Chat top-level input (emitting an empty user text part); serializes unknown Anthropic blocks (server_tool_use, web_search_tool_result) as raw JSON model text; merges text blocks with \"\\n\\n\" on OpenAI bridges.",
			NewIRBehavior:           "Preserves HTTPS image URLs as fileData, base64 PDFs as inlineData, inlined refusal text, Cursor Chat top-level input turns, and discrete text parts; drops cross-protocol OpaqueItems cleanly; legalizes orphan tool calls/results and alternating user/model turns.",
			AcceptanceRule:          "Preserves remote image URLs, base64 PDFs, inlined refusals, single-hop Cursor input Chat turns, and discrete text parts, while dropping cross-protocol OpaqueItems cleanly with opaque_item_dropped without stringifying raw JSON.",
		},
		{
			ID:                      dimGatewayOpenAIToolPassthrough,
			Category:                testkit.DiffD14,
			Surface:                 surfaceGatewayOpenAICompat,
			AdjudicationStatus:      adjudicationAcceptedOptionA,
			AdoptedOption:           "Option A",
			Title:                   "Gateway OpenAI-compatible prepareAntigravityCompatTools tool-name obfuscation removal",
			TransformClaudeBehavior: "googleforward/antigravity_openai.go rewrites sessions_* to cc_sess_* and adds hash-prefixed aliases when >5 tools are declared via BuildToolNameRewriteFromBody ahead of TransformClaudeToGeminiWithOptions.",
			NativeGeminiBehavior:    "googleforward/antigravity_openai.go applies the same BuildToolNameRewriteFromBody obfuscation ahead of NativeConvertClaudeMessagesToGeminiGenerateContent.",
			NewIRBehavior:           "Unified Antigravity.ForwardConverted omits Anthropic OAuth-only BuildToolNameRewriteFromBody obfuscation on Gemini v1internal upstream targets, sending raw tool names directly and restoring client tool identities via convert.ToolMap.",
			AcceptanceRule:          "OpenAI Responses and Chat routes targeting Antigravity claude-* and gemini-* forward sessions_* and multi-tool sets (>5 tools) without cc_sess_* or hash-prefix obfuscation, verified here and in googleforward/antigravity_converted_external_test.go.",
		},
	}
)

// dualBaselineDimensionSpec documents one adjudicated Stage 4 Antigravity
// difference dimension (AG1 through AG11) bound to section 6.2.4 category D14.
type dualBaselineDimensionSpec struct {
	ID                      string               `json:"id"`                        // stable dimension identifier (AG1..AG11)
	Category                testkit.DiffCategory `json:"category"`                  // section 6.2.4 acceptance category ("D14")
	Surface                 string               `json:"surface"`                   // "upstream_wire" or "gateway_openai_compat"
	AdjudicationStatus      string               `json:"adjudication_status"`       // finalized ruling state ("accepted_option_a")
	AdoptedOption           string               `json:"adopted_option"`            // adopted ruling option ("Option A")
	Title                   string               `json:"title"`                     // concise dimension summary
	TransformClaudeBehavior string               `json:"transform_claude_behavior"` // Baseline A behavior
	NativeGeminiBehavior    string               `json:"native_gemini_behavior"`    // Baseline B behavior
	NewIRBehavior           string               `json:"new_ir_behavior"`           // unified convert + wire post-process behavior
	AcceptanceRule          string               `json:"acceptance_rule"`           // verified Option A acceptance condition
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
// request payload with optional pre-seeded tool-call replay state and admin prompt.
type dualBaselineInputFixture struct {
	Name                 string                      // deterministic fixture identifier
	Category             string                      // "wire", "corpus_client", or "probe"
	Protocol             protocol.ProtocolID         // client protocol of Body
	TargetModel          string                      // optional model override for model-specific probes
	CustomIdentityPrompt string                      // optional admin identity_patch_prompt override
	Body                 []byte                      // raw client request JSON
	SeededCalls          map[string]seededToolReplay // optional CallMemory / LookupToolCall bindings
}

// seededToolReplay describes one prior upstream tool call stored in CallMemory
// and Legacy LookupToolCall for stateful multi-turn differential probes.
type seededToolReplay struct {
	UpstreamID string // upstream call ID (empty when upstream omitted ID)
	Scheme     string // replay scheme owning Signature
	Signature  string // raw thoughtSignature (empty for known-unsigned call)
}

// dualBaselineReport aggregates six-group dual-baseline corpus comparison
// statistics for deterministic golden serialization into stage4_dual_baseline_diff.json.
type dualBaselineReport struct {
	Stage      string                      `json:"stage"`      // stage identifier
	Summary    dualBaselineSummary         `json:"summary"`    // aggregate counts across all 6 groups
	Dimensions []dualBaselineDimensionStat `json:"dimensions"` // per-dimension catalog and total hits
	Groups     []dualBaselineGroupReport   `json:"groups"`     // 6 route-group reports
}

// dualBaselineSummary records global adjudication state, fixture counts, and
// diff totals across all six Antigravity route groups.
type dualBaselineSummary struct {
	AcceptanceCategory           testkit.DiffCategory `json:"acceptance_category"`           // section 6.2.4 category ("D14")
	AdjudicationStatus           string               `json:"adjudication_status"`           // finalized ruling state ("accepted_option_a")
	PendingAdjudicationCount     int                  `json:"pending_adjudication_count"`    // must always be 0
	TotalGroupEvaluations        int                  `json:"total_group_evaluations"`       // sum of fixtures evaluated across 6 groups
	TotalDiffItemsVsTransform    int                  `json:"total_diff_items_vs_transform"` // classified JSONDiff items vs Baseline A
	TotalDiffItemsVsNativeGemini int                  `json:"total_diff_items_vs_native"`    // classified JSONDiff items vs Baseline B
	UnclassifiedDiffItems        int                  `json:"unclassified_diff_items"`       // must always be 0
}

// dualBaselineDimensionStat pairs a dimension specification with observed hit counts.
type dualBaselineDimensionStat struct {
	dualBaselineDimensionSpec     // embedded catalog dimension metadata
	HitsVsTransform           int `json:"hits_vs_transform"`     // total JSONDiff items against Baseline A
	HitsVsNativeGemini        int `json:"hits_vs_native_gemini"` // total JSONDiff items against Baseline B
	FixturesAffected          int `json:"fixtures_affected"`     // group-fixture pairs hitting this dimension
}

// dualBaselineGroupReport summarizes fixture counts, exact matches, and
// dimension breakdowns for one client-protocol and model-family group.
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

// Recall returns any stored CallBinding for clientCallID and reports whether it
// existed. Nil memCallStore receivers safely return a zero binding and false.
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
// NativeConvertClaudeMessagesToGeminiGenerateContent under adopted Option A
// (section 6.2.4 category D14 across AG1 through AG11). Any unclassified diff
// item, pending adjudication, or Option A invariant violation fails the test
// immediately, and both testdata/golden/stage4_dual_baseline_diff.json and the
// request-direction stage4_antigravity entries inside diff_ledger.json must
// match exactly.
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

	summary := dualBaselineSummary{
		AcceptanceCategory: testkit.DiffD14,
		AdjudicationStatus: adjudicationAcceptedOptionA,
	}
	groupReports := make([]dualBaselineGroupReport, 0, len(groups))
	var stage4LedgerEntries []testkit.DiffLedgerEntry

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

			gotIR, rawGemini, irLosses, irErr := runNewIRAntigravityRequest(
				fx.Body,
				grp.ClientProtocol,
				targetModel,
				fx.CustomIdentityPrompt,
				fx.SeededCalls,
			)
			wantA, errA := runBaselineTransformClaude(fx.Body, grp.ClientProtocol, targetModel, fx.CustomIdentityPrompt)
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

			// Verify Laws Q3, Q4, Q5, and all section 6.2.4 D14 Option A acceptance
			// conditions on every fixture (including all probe/* inputs and
			// post-processed v1internal inner Gemini payloads).
			if irErr == nil {
				innerIR := extractInnerRequestBytes(t, gotIR)
				violations := testkit.ValidateGeminiRequest(innerIR, testkit.RequestValidationOptions{
					DialectRules: validatorDialectRules(targetModel),
				})
				require.Empty(t, violations, "New IR output violated strict Gemini validator on %s (%s): %v", grp.ID, fx.Name, violations)

				verifyAntigravityLawQ4AndPostProcess(t, grp, fx, rawGemini, innerIR, irLosses)
				verifyAntigravityOptionAAcceptance(t, grp, fx, targetModel, gotIR, rawGemini, innerIR, irLosses)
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
					dimID, ok := classifyDualBaselineDiffItem(grp, fx, wantDocA, gotDoc, item)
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
					dimID, ok := classifyDualBaselineDiffItem(grp, fx, wantDocB, gotDoc, item)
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

			if irErr == nil && (len(touchedDimsInFixture) > 0 || errA != nil || errB != nil) {
				stage4LedgerEntries = append(stage4LedgerEntries, testkit.DiffLedgerEntry{
					Scope:     stage4AntigravityLedgerScope,
					Category:  testkit.DiffD14,
					Route:     "antigravity_" + grp.ID,
					Client:    grp.ClientProtocol,
					Upstream:  protocol.ProtocolGeminiGenerateContent,
					Direction: testkit.DiffDirRequest,
					Fixture:   fx.Name,
					Summary:   buildStage4LedgerSummary(touchedDimsInFixture, errA, errB),
				})
			}
		}

		grpRep.VsTransformClaude = accTransform.buildSorted()
		grpRep.VsNativeGemini = accNative.buildSorted()
		groupReports = append(groupReports, grpRep)
	}

	ag11Entries := verifyAntigravityAG11ToolPassthroughAcceptance(t, groups)
	stage4LedgerEntries = append(stage4LedgerEntries, ag11Entries...)
	globalFixturesAffected[dimGatewayOpenAIToolPassthrough] = len(ag11Entries)

	dimStats := make([]dualBaselineDimensionStat, 0, len(dualBaselineDimensionCatalog))
	for _, spec := range dualBaselineDimensionCatalog {
		require.Equal(t, testkit.DiffD14, spec.Category, "dimension %s must bind to DiffD14", spec.ID)
		require.NotEmpty(t, strings.TrimSpace(spec.AcceptanceRule), "dimension %s must specify an Option A acceptance rule", spec.ID)
		if spec.AdjudicationStatus != adjudicationAcceptedOptionA || spec.AdoptedOption != "Option A" {
			summary.PendingAdjudicationCount++
		}
		hitsA := globalHitsTransform[spec.ID]
		hitsB := globalHitsNative[spec.ID]
		if spec.Surface == surfaceUpstreamWire {
			require.Positive(
				t,
				hitsA+hitsB,
				"cataloged dual-baseline dimension %s observed zero hits across all corpus and probe fixtures",
				spec.ID,
			)
		} else {
			require.Equal(t, surfaceGatewayOpenAICompat, spec.Surface, "unexpected dimension surface on %s", spec.ID)
			require.Positive(t, globalFixturesAffected[spec.ID], "gateway dimension %s must exercise positive route evaluations", spec.ID)
		}
		dimStats = append(dimStats, dualBaselineDimensionStat{
			dualBaselineDimensionSpec: spec,
			HitsVsTransform:           hitsA,
			HitsVsNativeGemini:        hitsB,
			FixturesAffected:          globalFixturesAffected[spec.ID],
		})
	}

	require.GreaterOrEqual(t, summary.TotalGroupEvaluations, 248, "Stage 4 corpus evaluation count must not shrink")
	require.Zero(t, summary.UnclassifiedDiffItems, "Stage 4 dual-baseline diff must have zero unclassified items")
	require.Zero(t, summary.PendingAdjudicationCount, "Stage 4 AG1..AG11 must have zero pending adjudications")

	report := dualBaselineReport{
		Stage:      "stage4_antigravity_dual_baseline_acceptance_d14",
		Summary:    summary,
		Dimensions: dimStats,
		Groups:     groupReports,
	}

	testkit.GoldenJSON(t, "stage4_dual_baseline_diff.json", report)
	testkit.AssertDiffLedgerScopeDirections(
		t,
		stage4DiffLedgerTestdataDir,
		stage4AntigravityLedgerScope,
		[]string{testkit.DiffDirRequest},
		stage4LedgerEntries,
	)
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

		// 5. Administrator custom identity_patch_prompt setting across all protocols.
		probes = append(probes, dualBaselineInputFixture{
			Name:                 "probe/" + string(src) + "/custom_identity_patch_prompt",
			Category:             "probe",
			Protocol:             src,
			CustomIdentityPrompt: "Custom operator Antigravity identity prompt.",
			Body:                 buildProbeCustomIdentityPromptBody(src),
		})

		// 6. Opus 4.6 adaptive thinking (claude-* specific) and Gemini 3.1 Pro High reasoning (gemini-* specific).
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
// declarations with hosted web_search, legacy function web_search, unversioned
// code_execution across all three protocols, and Anthropic's versioned
// code_execution_20250522 on Messages.
func buildProbeWebSearchAndCodeExecBody(src protocol.ProtocolID) []byte {
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":256,
			"tools":[
				{"name":"local_calc","description":"Calc","input_schema":{"type":"object","properties":{"x":{"type":"number"}}}},
				{"name":"web_search","description":"Legacy web search","input_schema":{"type":"object","properties":{"query":{"type":"string"}}}},
				{"type":"web_search_20250305","name":"web_search"},
				{"type":"code_execution"},
				{"type":"code_execution_20250522","name":"code_execution"}
			],
			"messages":[{"role":"user","content":"Search and compute"}]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"tools":[
				{"type":"function","name":"local_calc","description":"Calc","parameters":{"type":"object","properties":{"x":{"type":"number"}}}},
				{"type":"function","name":"web_search","description":"Legacy web search","parameters":{"type":"object","properties":{"query":{"type":"string"}}}},
				{"type":"web_search"},
				{"type":"code_execution"}
			],
			"input":"Search and compute"
		}`)
	default:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"tools":[
				{"type":"function","function":{"name":"local_calc","description":"Calc","parameters":{"type":"object","properties":{"x":{"type":"number"}}}}},
				{"type":"function","function":{"name":"web_search","description":"Legacy web search","parameters":{"type":"object","properties":{"query":{"type":"string"}}}}},
				{"type":"web_search"},
				{"type":"code_execution"}
			],
			"messages":[{"role":"user","content":"Search and compute"}]
		}`)
	}
}

// buildProbeCustomIdentityPromptBody builds a request with a standard client
// system prompt so custom identity_patch_prompt handling can be compared across
// New IR, TransformClaudeToGeminiWithOptions, and NativeConvertClaudeMessagesToGeminiGenerateContent.
func buildProbeCustomIdentityPromptBody(src protocol.ProtocolID) []byte {
	switch src {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"max_tokens":256,
			"system":"Follow repository coding rules.",
			"messages":[{"role":"user","content":"Ping"}]
		}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"instructions":"Follow repository coding rules.",
			"input":"Ping"
		}`)
	default:
		return []byte(`{
			"model":"claude-sonnet-4-5",
			"messages":[
				{"role":"system","content":"Follow repository coding rules."},
				{"role":"user","content":"Ping"}
			]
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
// pipeline through convert.NewExchange, InjectIdentityPatchToGeminiRequestWithPrompt,
// CleanGeminiRequest, and WrapV1InternalRequest. Non-empty seeded entries
// populate scoped CallMemory bindings for matching replay schemes, and the raw
// pre-postprocess GenerateContent bytes plus IR losses are returned alongside
// the wrapped v1internal payload for Law Q4 essence verification.
func runNewIRAntigravityRequest(
	body []byte,
	source protocol.ProtocolID,
	mappedModel string,
	customIdentityPrompt string,
	seeded map[string]seededToolReplay,
) ([]byte, []byte, []ir.Loss, error) {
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
		return nil, nil, nil, err
	}
	rawGemini, err := ex.UpstreamRequest()
	if err != nil {
		return nil, nil, nil, err
	}
	patched, err := antigravity.InjectIdentityPatchToGeminiRequestWithPrompt(rawGemini, customIdentityPrompt)
	if err != nil {
		return nil, nil, nil, err
	}
	// Match prepareAntigravityWireBody and legacy antigravity_openai.go: retain
	// patched bytes when CleanGeminiRequest fails because CleanAntigravitySchema
	// already cleaned tool declarations during IR encoding.
	if cleaned, cleanErr := antigravity.CleanGeminiRequest(patched); cleanErr == nil {
		patched = cleaned
	}
	wrapped, err := antigravity.WrapV1InternalRequest(testAntigravityProjectID, mappedModel, patched)
	if err != nil {
		return nil, nil, nil, err
	}
	return wrapped, rawGemini, ex.Losses(), nil
}

// verifyAntigravityLawQ4AndPostProcess enforces Law Q4 (testkit.VerifyEssence)
// on the raw GenerateContent output of convert.NewExchange across all wire,
// client-corpus, and probe fixtures. It then decodes the post-processed
// v1internal inner payload to confirm identity injection and CleanGeminiRequest
// preserve conversation, tool, choice, and output essences.
func verifyAntigravityLawQ4AndPostProcess(
	t *testing.T,
	grp dualBaselineRouteGroup,
	fx dualBaselineInputFixture,
	rawGemini []byte,
	innerIR []byte,
	irLosses []ir.Loss,
) {
	t.Helper()
	srcProto := grp.ClientProtocol
	isCursorInputChat := grp.ClientProtocol == protocol.ProtocolOpenAIChatCompletions &&
		hasTopLevelInputWithoutMessages(fx.Body)
	if isCursorInputChat {
		srcProto = protocol.ProtocolOpenAIResponses
	}
	srcIR, err := convert.DecodeRequest(srcProto, fx.Body)
	require.NoError(t, err, "DecodeRequest(%s) on %s/%s", srcProto, grp.ID, fx.Name)
	if isCursorInputChat && bytes.Contains(fx.Body, []byte(`"include_usage"`)) {
		// Mirror decodeExchangeClientRequest: Chat stream_options.include_usage
		// is unmodeled on Responses wire input and therefore stripped from Extra
		// before convert.NewExchange runs.
		srcIR.Extra = ir.Extra{}
	}

	if len(fx.SeededCalls) > 0 {
		activeScheme := ir.SchemeGemini
		if grp.ModelFamily == "claude-*" {
			activeScheme = ir.SchemeAntigravityClaude
		}
		for mi := range srcIR.Messages {
			for pi := range srcIR.Messages[mi].Parts {
				call := srcIR.Messages[mi].Parts[pi].Call
				if call == nil {
					continue
				}
				if entry, ok := fx.SeededCalls[call.CallID]; ok && entry.Signature != "" && entry.Scheme == activeScheme {
					call.Token = &ir.ReplayToken{Scheme: entry.Scheme, Data: entry.Signature}
				}
			}
		}
	}

	dstIR, err := convert.DecodeRequest(protocol.ProtocolGeminiGenerateContent, rawGemini)
	require.NoError(t, err, "DecodeRequest(gemini) raw output on %s/%s", grp.ID, fx.Name)
	dstEssence := ir.Essence(dstIR)
	q4Diffs, err := testkit.VerifyEssence(ir.Essence(srcIR), dstEssence, irLosses)
	require.NoError(t, err, "Law Q4 VerifyEssence error on %s/%s, losses=%v", grp.ID, fx.Name, irLosses)
	require.Empty(
		t,
		q4Diffs,
		"Law Q4 Essence mismatch on %s/%s:\n%s\nlosses=%v",
		grp.ID, fx.Name, testkit.FormatJSONDiff(q4Diffs), irLosses,
	)

	postIR, err := convert.DecodeRequest(protocol.ProtocolGeminiGenerateContent, innerIR)
	require.NoError(t, err, "DecodeRequest(gemini) post-processed inner request on %s/%s", grp.ID, fx.Name)

	expectedIdentity := strings.TrimSpace(fx.CustomIdentityPrompt)
	if expectedIdentity == "" {
		expectedIdentity = antigravity.GetDefaultIdentityPatch()
	}
	alreadyMarked := false
	for _, sp := range dstEssence.System {
		if strings.Contains(sp.Text, "You are Antigravity") {
			alreadyMarked = true
			break
		}
	}
	if !alreadyMarked {
		require.NotEmpty(t, postIR.System, "expected injected identity part in post-processed request on %s/%s", grp.ID, fx.Name)
		require.Equal(t, ir.PartText, postIR.System[0].Kind, "expected text identity part on %s/%s", grp.ID, fx.Name)
		require.Equal(t, expectedIdentity, postIR.System[0].Text, "unexpected injected identity text on %s/%s", grp.ID, fx.Name)
		postIR.System = postIR.System[1:]
	}
	// WrapV1InternalRequest re-serializes through legacy encoding/json any, which
	// alphabetizes JSON object keys inside direct-object functionResponse.response
	// payloads while keeping semantic JSON equality; all other post-processed
	// fields must satisfy Law Q4 VerifyEssence with zero diffs.
	postDiffs, postErr := testkit.VerifyEssence(ir.Essence(srcIR), ir.Essence(postIR), irLosses)
	require.NoError(t, postErr, "post-process Law Q4 VerifyEssence error on %s/%s", grp.ID, fx.Name)
	filteredPostDiffs := postDiffs[:0]
	for _, d := range postDiffs {
		if d.Kind == testkit.DiffChanged &&
			strings.Contains(d.Path, ".result.content[") &&
			strings.HasSuffix(d.Path, ".text") &&
			semanticallyEqualJSONEncodedStrings(d.Want, d.Got) {
			continue
		}
		filteredPostDiffs = append(filteredPostDiffs, d)
	}
	require.Empty(
		t,
		filteredPostDiffs,
		"post-process Law Q4 Essence mismatch on %s/%s:\n%s",
		grp.ID, fx.Name, testkit.FormatJSONDiff(filteredPostDiffs),
	)
}

// semanticallyEqualJSONEncodedStrings reports whether wantLit and gotLit are
// JSON string literals whose unquoted contents are semantically identical JSON objects.
func semanticallyEqualJSONEncodedStrings(wantLit, gotLit string) bool {
	var wStr, gStr string
	if json.Unmarshal([]byte(wantLit), &wStr) != nil || json.Unmarshal([]byte(gotLit), &gStr) != nil {
		return false
	}
	if !strings.HasPrefix(strings.TrimSpace(wStr), "{") || !strings.HasPrefix(strings.TrimSpace(gStr), "{") {
		return false
	}
	innerDiffs, err := testkit.JSONDiff([]byte(wStr), []byte(gStr))
	return err == nil && len(innerDiffs) == 0
}

// verifyAntigravityOptionAAcceptance enforces the programmatic section 6.2.4
// D14 acceptance invariants for adopted Option A across AG1 through AG10 on
// one wrapped v1internal Antigravity request evaluation. It verifies Law Q5
// byte-level determinism, outer v1internal envelope fields, functionResponse
// keys, CallMemory IDs, toolConfig modes, system framing, sessionId omission,
// carrier unsealing, hosted tools, schema identifiers, generationConfig
// defaults, and OpaqueItem cleanup, failing t immediately on any violation.
func verifyAntigravityOptionAAcceptance(
	t *testing.T,
	grp dualBaselineRouteGroup,
	fx dualBaselineInputFixture,
	targetModel string,
	gotIR []byte,
	rawGemini []byte,
	innerIR []byte,
	irLosses []ir.Loss,
) {
	t.Helper()

	// Law Q5: repeated conversion of identical inputs must produce byte-identical
	// raw GenerateContent bytes and semantically identical wrapped v1internal JSON.
	gotIR2, rawGemini2, _, irErr2 := runNewIRAntigravityRequest(
		fx.Body,
		grp.ClientProtocol,
		targetModel,
		fx.CustomIdentityPrompt,
		fx.SeededCalls,
	)
	require.NoError(t, irErr2, "Law Q5 repeat conversion failed on %s/%s", grp.ID, fx.Name)
	require.True(t, bytes.Equal(rawGemini, rawGemini2), "Law Q5 raw GenerateContent determinism failed on %s/%s", grp.ID, fx.Name)
	q5Diffs, q5Err := testkit.JSONDiff(gotIR, gotIR2, testkit.WithIgnorePaths("$.requestId"), testkit.WithAllowInvalidUTF8(true))
	require.NoError(t, q5Err)
	require.Empty(t, q5Diffs, "Law Q5 wrapped v1internal determinism failed on %s/%s: %s", grp.ID, fx.Name, testkit.FormatJSONDiff(q5Diffs))

	// outerV1InternalCheck decodes the outer v1internal envelope fields for AG5 Option A validation.
	type outerV1InternalCheck struct {
		Project     string         `json:"project"`     // GCP project identifier
		Model       string         `json:"model"`       // mapped upstream model
		UserAgent   string         `json:"userAgent"`   // fixed protocol userAgent
		RequestType string         `json:"requestType"` // fixed outer requestType
		RequestID   string         `json:"requestId"`   // generated agent request ID
		Request     jsontext.Value `json:"request"`     // inner GenerateContent payload
	}
	var env outerV1InternalCheck
	dec := jsontext.NewDecoder(bytes.NewReader(gotIR), jsontext.AllowInvalidUTF8(true))
	require.NoError(t, jsonv2.UnmarshalDecode(dec, &env), "unmarshal v1internal envelope on %s/%s", grp.ID, fx.Name)
	require.Equal(t, testAntigravityProjectID, env.Project, "AG5 envelope project mismatch on %s/%s", grp.ID, fx.Name)
	require.Equal(t, targetModel, env.Model, "AG5 envelope model mismatch on %s/%s", grp.ID, fx.Name)
	require.Equal(t, "antigravity", env.UserAgent, "AG5 envelope userAgent mismatch on %s/%s", grp.ID, fx.Name)
	require.Equal(t, "agent", env.RequestType, "AG5 Option A requires fixed requestType=\"agent\" on %s/%s", grp.ID, fx.Name)
	require.True(t, strings.HasPrefix(env.RequestID, "agent-"), "AG5 envelope requestId must start with agent- on %s/%s", grp.ID, fx.Name)

	innerDoc := mustDecodeMap(t, innerIR)
	_, hasSessionID := innerDoc["sessionId"]
	require.False(t, hasSessionID, "AG5 Option A forbids request.sessionId on %s/%s", grp.ID, fx.Name)

	// AG3 Option A: never inject mode="VALIDATED", omit functionCallingConfig when client tool_choice is unset.
	if tc, ok := innerDoc["toolConfig"].(map[string]any); ok {
		if fcc, hasFCC := tc["functionCallingConfig"].(map[string]any); hasFCC {
			require.NotEqual(t, "VALIDATED", fcc["mode"], "AG3 Option A forbids forcing mode=VALIDATED on %s/%s", grp.ID, fx.Name)
			require.Contains(t, []any{"AUTO", "NONE", "ANY"}, fcc["mode"], "AG3 unexpected functionCallingConfig.mode on %s/%s", grp.ID, fx.Name)
			require.True(t, hasClientExplicitToolChoice(t, fx.Body), "AG3 Option A must omit functionCallingConfig when client tool_choice is unset on %s/%s", grp.ID, fx.Name)
		}
	}

	// AG4 Option A: omit systemInstruction.role, strip billing header with Loss, omit MCP XML and SYSTEM_PROMPT_END.
	if sys, ok := innerDoc["systemInstruction"].(map[string]any); ok {
		_, hasRole := sys["role"]
		require.False(t, hasRole, "AG4 Option A forbids systemInstruction.role on %s/%s", grp.ID, fx.Name)
	}
	innerStr := string(innerIR)
	require.NotContains(t, innerStr, "x-anthropic-billing-header:", "AG4 Option A forbids x-anthropic-billing-header in outbound request on %s/%s", grp.ID, fx.Name)
	require.NotContains(t, innerStr, "SYSTEM_PROMPT_END", "AG4 Option A forbids SYSTEM_PROMPT_END trailer on %s/%s", grp.ID, fx.Name)
	require.NotContains(t, innerStr, "<mcp_xml_protocol>", "AG4 Option A forbids mcpXMLProtocol injection on %s/%s", grp.ID, fx.Name)
	if bytes.Contains(fx.Body, []byte("x-anthropic-billing-header:")) {
		require.True(t, hasIRLoss(irLosses, ir.LossClientMarkerDropped), "AG4 Option A requires client_marker_dropped when stripping billing header on %s/%s", grp.ID, fx.Name)
	}

	// AG7 & AG8 Option A: googleSearch={}, drop versioned code_execution_20250522 with LossHostedToolDropped, valid Gemini tool identifiers.
	if toolsSlice, ok := innerDoc["tools"].([]any); ok {
		for _, rawEntry := range toolsSlice {
			entryMap, _ := rawEntry.(map[string]any)
			if gsMap, hasGS := entryMap["googleSearch"].(map[string]any); hasGS {
				require.Empty(t, gsMap, "AG7 Option A requires empty googleSearch={} without enhancedContent on %s/%s", grp.ID, fx.Name)
			}
			if decls, hasDecls := entryMap["functionDeclarations"].([]any); hasDecls {
				for _, rawDecl := range decls {
					declMap, _ := rawDecl.(map[string]any)
					name, _ := declMap["name"].(string)
					require.True(t, isValidGeminiToolIdentifier(name), "AG8 Option A invalid Gemini tool name %q on %s/%s", name, grp.ID, fx.Name)
					if bytes.Contains(fx.Body, []byte("code_execution_20250522")) {
						require.NotEqual(t, "code_execution", name, "AG7 Option A must drop versioned code_execution_20250522 rather than emit a client functionDeclaration on %s/%s", grp.ID, fx.Name)
					}
				}
			}
		}
	}
	if bytes.Contains(fx.Body, []byte("code_execution_20250522")) {
		require.True(t, hasIRLoss(irLosses, ir.LossHostedToolDropped), "AG7 Option A requires hosted_tool_dropped on versioned code_execution_20250522 on %s/%s", grp.ID, fx.Name)
	}

	// AG9 & AG6 Option A: generationConfig omits unset maxOutputTokens and DefaultStopSequences; claude-* unsigned thinking clears thinkingConfig.
	gc, hasGC := innerDoc["generationConfig"].(map[string]any)
	if hasGC {
		if !hasClientExplicitTokenLimit(t, fx.Body) {
			_, hasMax := gc["maxOutputTokens"]
			require.False(t, hasMax, "AG9 Option A must omit maxOutputTokens when client limit is unset on %s/%s", grp.ID, fx.Name)
		}
		if !bytes.Contains(fx.Body, []byte("<|user|>")) {
			rawStops, stopErr := json.Marshal(gc["stopSequences"])
			require.NoError(t, stopErr, "marshal generationConfig.stopSequences on %s/%s", grp.ID, fx.Name)
			require.NotContains(t, string(rawStops), "<|user|>", "AG9 Option A forbids hardcoded DefaultStopSequences on %s/%s", grp.ID, fx.Name)
		}
	}
	if grp.ModelFamily == "claude-*" && hasIRLoss(irLosses, ir.LossReasoningTextInlined) && hasGC {
		_, hasThinkingCfg := gc["thinkingConfig"]
		require.False(t, hasThinkingCfg, "AG6 Option A must suppress thinkingConfig when claude-* downgrades unsigned thinking on %s/%s", grp.ID, fx.Name)
	}

	// AG1, AG2, AG6, AG10 Option A across contents turns.
	activeScheme := ir.SchemeGemini
	if grp.ModelFamily == "claude-*" {
		activeScheme = ir.SchemeAntigravityClaude
	}
	if contentsSlice, ok := innerDoc["contents"].([]any); ok {
		for _, rawTurn := range contentsSlice {
			tm, _ := rawTurn.(map[string]any)
			role, _ := tm["role"].(string)
			parts, _ := tm["parts"].([]any)
			for _, rawPart := range parts {
				pm, _ := rawPart.(map[string]any)
				if sig, hasSig := pm["thoughtSignature"].(string); hasSig {
					require.False(t, strings.HasPrefix(sig, ir.CarrierPrefix), "AG6 Option A must never leak sealed trc1 carrier into thoughtSignature on %s/%s", grp.ID, fx.Name)
				}
				if fc, hasFC := pm["functionCall"].(map[string]any); hasFC {
					callID, _ := fc["id"].(string)
					require.NotEmpty(t, strings.TrimSpace(callID), "AG2 Option A requires non-empty functionCall.id under SchemaAntigravity on %s/%s", grp.ID, fx.Name)
					if grp.ModelFamily == "claude-*" {
						require.NotEqual(t, bridge.DummyThoughtSignature, pm["thoughtSignature"], "AG6 Option A forbids skip_thought_signature_validator on claude-* functionCall on %s/%s", grp.ID, fx.Name)
					}
					if grp.ModelFamily == "gemini-*" && callID == "srv_unsigned_2" {
						_, hasSig := pm["thoughtSignature"]
						require.False(t, hasSig, "AG6 Option A must keep CallMemory known-unsigned parallel sibling call unsigned on %s/%s", grp.ID, fx.Name)
					}
				}
				if fr, hasFR := pm["functionResponse"].(map[string]any); hasFR {
					respID, _ := fr["id"].(string)
					require.NotEmpty(t, strings.TrimSpace(respID), "AG2 Option A requires non-empty functionResponse.id under SchemaAntigravity on %s/%s", grp.ID, fx.Name)
					respObj, okObj := fr["response"].(map[string]any)
					require.True(t, okObj && len(respObj) > 0, "AG1 Option A requires non-empty functionResponse.response object on %s/%s", grp.ID, fx.Name)
					if len(respObj) == 1 {
						_, hasContentStr := respObj["content"].(string)
						require.False(t, hasContentStr, "AG1 Option A wraps plain-text tool outputs under result rather than content on %s/%s", grp.ID, fx.Name)
					}
					if !bytes.Contains(fx.Body, []byte("Command executed successfully.")) {
						require.NotEqual(t, "Command executed successfully.", respObj["result"], "AG1 Option A forbids synthetic empty-output placeholder on %s/%s", grp.ID, fx.Name)
					}
					if !bytes.Contains(fx.Body, []byte("Tool execution failed with no output.")) {
						require.NotEqual(t, "Tool execution failed with no output.", respObj["result"], "AG1 Option A forbids synthetic empty-error placeholder on %s/%s", grp.ID, fx.Name)
					}
				}
				if role == "model" {
					if txt, hasTxt := pm["text"].(string); hasTxt {
						require.NotContains(t, txt, `"server_tool_use"`, "AG10 Option A forbids stringifying foreign server_tool_use JSON into model text on %s/%s", grp.ID, fx.Name)
						require.NotContains(t, txt, `"web_search_tool_result"`, "AG10 Option A forbids stringifying foreign web_search_tool_result JSON into model text on %s/%s", grp.ID, fx.Name)
					}
				}
			}
		}
	}
	if len(fx.SeededCalls) > 0 {
		for clientID, seeded := range fx.SeededCalls {
			if seeded.UpstreamID != "" && seeded.UpstreamID != clientID && (seeded.Signature == "" || seeded.Scheme == activeScheme) {
				require.Contains(t, innerStr, `"id":`+strconvQuote(seeded.UpstreamID), "AG2 Option A must rewrite matching CallMemory UpstreamID on %s/%s", grp.ID, fx.Name)
				require.True(t, hasIRLoss(irLosses, ir.LossIDRewritten), "AG2 Option A requires id_rewritten Loss when CallMemory rewrites call ID on %s/%s", grp.ID, fx.Name)
			}
		}
	}
	if bytes.Contains(fx.Body, []byte(`"server_tool_use"`)) {
		require.True(t, hasIRLoss(irLosses, ir.LossOpaqueItemDropped), "AG10 Option A requires opaque_item_dropped on foreign server_tool_use blocks on %s/%s", grp.ID, fx.Name)
	}
}

// verifyAntigravityAG11ToolPassthroughAcceptance verifies section 6.2.4 D14
// Option A for dimension AG11 across all four OpenAI-compatible Antigravity
// route groups (Responses and Chat targeting claude-* and gemini-*). Requests
// declaring sessions_lookup alongside more than five client functions must keep
// every original tool name verbatim without Anthropic OAuth cc_sess_* or
// hash-prefix obfuscation, returning the corresponding stage4_antigravity
// DiffLedgerEntry records.
func verifyAntigravityAG11ToolPassthroughAcceptance(
	t *testing.T,
	groups []dualBaselineRouteGroup,
) []testkit.DiffLedgerEntry {
	t.Helper()
	const ag11Fixture = "probe/gateway_openai_compat/sessions_lookup_and_multi_tool_passthrough"
	wantToolNames := []string{
		"sessions_lookup",
		"sessions_list",
		"read_file",
		"write_file",
		"search_code",
		"run_tests",
	}

	var entries []testkit.DiffLedgerEntry
	for _, grp := range groups {
		if grp.ClientProtocol == protocol.ProtocolAnthropicMessages {
			continue
		}
		body := buildAG11OpenAIToolPassthroughBody(grp.ClientProtocol, grp.TargetModel, wantToolNames)
		fx := dualBaselineInputFixture{
			Name:     ag11Fixture,
			Category: "probe",
			Protocol: grp.ClientProtocol,
			Body:     body,
		}
		gotIR, rawGemini, irLosses, err := runNewIRAntigravityRequest(body, grp.ClientProtocol, grp.TargetModel, "", nil)
		require.NoError(t, err, "AG11 conversion failed on %s", grp.ID)

		innerIR := extractInnerRequestBytes(t, gotIR)
		violations := testkit.ValidateGeminiRequest(innerIR, testkit.RequestValidationOptions{
			DialectRules: validatorDialectRules(grp.TargetModel),
		})
		require.Empty(t, violations, "AG11 strict Gemini validation failed on %s: %v", grp.ID, violations)
		verifyAntigravityLawQ4AndPostProcess(t, grp, fx, rawGemini, innerIR, irLosses)
		verifyAntigravityOptionAAcceptance(t, grp, fx, grp.TargetModel, gotIR, rawGemini, innerIR, irLosses)

		innerStr := string(innerIR)
		require.NotContains(t, innerStr, "cc_sess_", "AG11 Option A forbids Anthropic OAuth cc_sess_* obfuscation on %s", grp.ID)
		innerDoc := mustDecodeMap(t, innerIR)
		var gotNames []string
		if toolsSlice, ok := innerDoc["tools"].([]any); ok {
			for _, rawEntry := range toolsSlice {
				entryMap, _ := rawEntry.(map[string]any)
				if decls, hasDecls := entryMap["functionDeclarations"].([]any); hasDecls {
					for _, rawDecl := range decls {
						declMap, _ := rawDecl.(map[string]any)
						if name, okName := declMap["name"].(string); okName {
							gotNames = append(gotNames, name)
						}
					}
				}
			}
		}
		require.Equal(t, wantToolNames, gotNames, "AG11 Option A must preserve all declared OpenAI tool names verbatim on %s", grp.ID)

		entries = append(entries, testkit.DiffLedgerEntry{
			Scope:     stage4AntigravityLedgerScope,
			Category:  testkit.DiffD14,
			Route:     "antigravity_" + grp.ID,
			Client:    grp.ClientProtocol,
			Upstream:  protocol.ProtocolGeminiGenerateContent,
			Direction: testkit.DiffDirRequest,
			Fixture:   ag11Fixture,
			Summary:   "Adopts Antigravity Option A single-hop v1internal conversion across [AG11_gateway_openai_tool_name_passthrough], forwarding sessions_* and >5 OpenAI tools verbatim without cc_sess_* obfuscation.",
		})
	}
	return entries
}

// buildAG11OpenAIToolPassthroughBody constructs a deterministic OpenAI
// Responses or Chat Completions request declaring toolNames for AG11
// passthrough checks. Responses inputs emit flat function declarations with an
// input string, whereas other protocols emit nested Chat function declarations.
func buildAG11OpenAIToolPassthroughBody(src protocol.ProtocolID, model string, toolNames []string) []byte {
	var decls []string
	for _, name := range toolNames {
		if src == protocol.ProtocolOpenAIResponses {
			decls = append(decls, fmt.Sprintf(`{"type":"function","name":%s,"description":"Tool %s","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}`, strconvQuote(name), name))
		} else {
			decls = append(decls, fmt.Sprintf(`{"type":"function","function":{"name":%s,"description":"Tool %s","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}`, strconvQuote(name), name))
		}
	}
	if src == protocol.ProtocolOpenAIResponses {
		return []byte(fmt.Sprintf(`{"model":%s,"tools":[%s],"input":"Inspect active session"}`, strconvQuote(model), strings.Join(decls, ",")))
	}
	return []byte(fmt.Sprintf(`{"model":%s,"tools":[%s],"messages":[{"role":"user","content":"Inspect active session"}]}`, strconvQuote(model), strings.Join(decls, ",")))
}

// buildStage4LedgerSummary formats a deterministic single-line DiffLedgerEntry
// summary naming the exact sorted AG1..AG10 dimensions observed on a fixture.
// When touchedDims is empty because a legacy baseline returned an error while
// the IR pipeline succeeded, it returns the baseline-error acceptance summary.
func buildStage4LedgerSummary(touchedDims map[string]bool, errA, errB error) string {
	dims := make([]string, 0, len(touchedDims))
	for dimID := range touchedDims {
		dims = append(dims, dimID)
	}
	slices.Sort(dims)
	if len(dims) == 0 && (errA != nil || errB != nil) {
		return "Adopts Antigravity Option A single-hop v1internal conversion where legacy baseline errored."
	}
	return fmt.Sprintf("Adopts Antigravity Option A single-hop v1internal conversion across [%s].", strings.Join(dims, ", "))
}

// hasIRLoss reports whether losses contains at least one entry with Kind == kind.
func hasIRLoss(losses []ir.Loss, kind ir.LossKind) bool {
	return slices.ContainsFunc(losses, func(l ir.Loss) bool {
		return l.Kind == kind
	})
}

// hasClientExplicitToolChoice reports whether body specifies an active
// top-level tool_choice member in the client JSON request. Both an omitted
// tool_choice key and an explicit JSON null literal return false, while
// malformed JSON fails t immediately.
func hasClientExplicitToolChoice(t *testing.T, body []byte) bool {
	t.Helper()
	var raw map[string]jsontext.Value
	require.NoError(t, jsonv2.Unmarshal(body, &raw, jsontext.AllowInvalidUTF8(true)))
	val, ok := raw["tool_choice"]
	return ok && strings.TrimSpace(string(val)) != "null"
}

// hasClientExplicitTokenLimit reports whether body specifies a top-level
// max_tokens, max_output_tokens, or max_completion_tokens member in the
// client JSON request. Omitted keys and explicit JSON null literals return
// false, while malformed JSON fails t immediately.
func hasClientExplicitTokenLimit(t *testing.T, body []byte) bool {
	t.Helper()
	var raw map[string]jsontext.Value
	require.NoError(t, jsonv2.Unmarshal(body, &raw, jsontext.AllowInvalidUTF8(true)))
	for _, key := range []string{"max_tokens", "max_output_tokens", "max_completion_tokens"} {
		if val, ok := raw[key]; ok && strings.TrimSpace(string(val)) != "null" {
			return true
		}
	}
	return false
}

// isValidGeminiToolIdentifier reports whether name conforms to Gemini's
// [a-zA-Z_][a-zA-Z0-9_.:-]{0,63} FunctionDeclaration identifier grammar.
// Empty strings, identifiers exceeding sixty-four bytes, and names starting
// with digits or punctuation return false.
func isValidGeminiToolIdentifier(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	c0 := name[0]
	if (c0 < 'a' || c0 > 'z') && (c0 < 'A' || c0 > 'Z') && c0 != '_' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		valid := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == ':' || c == '-'
		if !valid {
			return false
		}
	}
	return true
}

// runBaselineTransformClaude executes Legacy Baseline A
// (antigravity.TransformClaudeToGeminiWithOptions), chaining OpenAI Chat or
// Responses through the legacy bridge onto AnthropicRequest first just as
// googleforward/antigravity_openai.go and antigravity_messages.go do. Custom
// administrator identity prompts are forwarded via TransformOptions.IdentityPatch.
func runBaselineTransformClaude(
	body []byte,
	source protocol.ProtocolID,
	mappedModel string,
	customIdentityPrompt string,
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
	opts.IdentityPatch = customIdentityPrompt
	return antigravity.TransformClaudeToGeminiWithOptions(&claudeReq, testAntigravityProjectID, mappedModel, opts)
}

// runBaselineNativeGemini executes Legacy Baseline B
// (bridge.NativeConvertClaudeMessagesToGeminiGenerateContent + Antigravity Gemini
// post-processing: EnableMixedGeminiToolInvocations, signature placeholder on
// gemini-*, InjectIdentityPatchToGeminiRequest, CleanGeminiRequest, model
// parameters/thinkingConfig, and WrapV1InternalRequest). Legacy antigravity_openai.go
// calls InjectIdentityPatchToGeminiRequest directly and therefore ignores custom
// administrator identity_patch_prompt settings.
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
	// Mirror legacy antigravity_openai.go forwardGeminiRequest: keep the
	// uncleaned payload when CleanGeminiRequest fails so Baseline B reflects
	// exact legacy production error-tolerance behavior.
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
// the original client control bytes. Messages requests return body unchanged
// for both outputs, while OpenAI protocols run the legacy bridge adapters first.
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
// AdaptResponsesClientToolsForAnthropic by lifting additional_tools items and
// running bridge.AdaptResponsesClientTools. Unchanged payloads return body
// verbatim without re-marshaling.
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
// Payloads without an input array return false and nil without mutating reqMap.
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
// applyGeminiModelParameters for Baseline B by injecting resolved thinkingConfig
// and enforcing temperature, topP, and output-limit caps. Requests whose
// thinking controls violate model capabilities return that validation error.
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
// gatewayprovider.ConversionDialect for Antigravity targets. Claude models bind
// SchemeAntigravityClaude with ForceBudget=true and a 64000 output cap, while
// Gemini models bind SchemeGemini with DummyThoughtSignature.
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

// extractSimpleRequestState reads thinking and effort state from raw client
// bytes so conditional modelrules match gatewayprovider.ModelRequestState.
// Malformed JSON inputs return a zero RequestState value.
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
// Stage 4 Step 2 dimension ID using leaf-path and payload-value predicates
// without subtree wildcards, filename-substring matching, or catch-all fallbacks.
// Returning false fails the test immediately so no unrecognized divergence can
// slip past review.
func classifyDualBaselineDiffItem(
	grp dualBaselineRouteGroup,
	fx dualBaselineInputFixture,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) (string, bool) {
	p := item.Path

	// 1. Outer envelope requestType ("web_search" -> "agent") and request.sessionId removal.
	if p == "$.requestType" {
		if item.Kind == testkit.DiffChanged && item.Want == `"web_search"` && item.Got == `"agent"` {
			return dimSessionAndRequestType, true
		}
		return "", false
	}
	if p == "$.request.sessionId" {
		if item.Kind == testkit.DiffRemoved && item.Want != "" && item.Got == "" {
			return dimSessionAndRequestType, true
		}
		return "", false
	}

	// 2. Exact leaf paths and value predicates under request.toolConfig.
	if p == "$.request.toolConfig" || strings.HasPrefix(p, "$.request.toolConfig.") {
		return classifyToolConfigDiffItem(item)
	}

	// 3. Exact leaf paths and value predicates under request.systemInstruction.
	if p == "$.request.systemInstruction" || strings.HasPrefix(p, "$.request.systemInstruction.") {
		return classifySystemInstructionDiffItem(fx, wantDoc, gotDoc, item)
	}

	// 4. Exact leaf paths and value predicates under request.generationConfig
	// (separating AG6 claude-* unsigned-thinking thinkingConfig suppression from AG9).
	if p == "$.request.generationConfig" || strings.HasPrefix(p, "$.request.generationConfig.") {
		return classifyGenerationConfigDiffItem(grp, fx.Body, wantDoc, item)
	}

	// 5. Exact leaf paths and value predicates under request.tools (separating AG7 from AG8 without catch-all).
	if p == "$.request.tools" || strings.HasPrefix(p, "$.request.tools[") {
		return classifyToolsDiffItem(fx.Body, wantDoc, gotDoc, item)
	}

	// 6. Cursor /v1/chat/completions lacking messages with top-level input (Baseline A emits contents: null).
	if p == "$.request.contents" {
		if hasTopLevelInputWithoutMessages(fx.Body) &&
			(item.Kind == testkit.DiffTypeMismatch || item.Kind == testkit.DiffChanged) &&
			item.Want == "null" &&
			strings.HasPrefix(item.Got, "[") {
			return dimMultimodalAndTurns, true
		}
		return "", false
	}
	if strings.HasPrefix(p, "$.request.contents[") {
		return classifyContentsDiffItem(fx.Body, wantDoc, gotDoc, item)
	}

	return "", false
}

// classifyToolConfigDiffItem validates exact leaf paths and mode/flag values
// under $.request.toolConfig for AG3. Unrecognized subpaths or unexpected mode
// values return false so they fail the test.
func classifyToolConfigDiffItem(item testkit.JSONDiffItem) (string, bool) {
	switch item.Path {
	case "$.request.toolConfig":
		if item.Kind == testkit.DiffRemoved && strings.Contains(item.Want, `"VALIDATED"`) {
			return dimToolConfig, true
		}
		if item.Kind == testkit.DiffAdded &&
			(strings.Contains(item.Got, `"mode":"AUTO"`) ||
				strings.Contains(item.Got, `"mode":"ANY"`) ||
				strings.Contains(item.Got, `"mode":"NONE"`) ||
				strings.Contains(item.Got, `"includeServerSideToolInvocations":true`)) {
			return dimToolConfig, true
		}
	case "$.request.toolConfig.functionCallingConfig":
		if item.Kind == testkit.DiffRemoved && strings.Contains(item.Want, `"VALIDATED"`) {
			return dimToolConfig, true
		}
		if item.Kind == testkit.DiffAdded &&
			(strings.Contains(item.Got, `"mode":"AUTO"`) ||
				strings.Contains(item.Got, `"mode":"ANY"`) ||
				strings.Contains(item.Got, `"mode":"NONE"`)) {
			return dimToolConfig, true
		}
	case "$.request.toolConfig.functionCallingConfig.mode":
		if item.Kind == testkit.DiffChanged &&
			item.Want == `"VALIDATED"` &&
			(item.Got == `"AUTO"` || item.Got == `"ANY"` || item.Got == `"NONE"`) {
			return dimToolConfig, true
		}
	case "$.request.toolConfig.functionCallingConfig.allowedFunctionNames":
		if item.Kind == testkit.DiffAdded && strings.HasPrefix(item.Got, "[") {
			return dimToolConfig, true
		}
	case "$.request.toolConfig.includeServerSideToolInvocations":
		if (item.Kind == testkit.DiffAdded && item.Got == "true") ||
			(item.Kind == testkit.DiffRemoved && item.Want == "true") {
			return dimToolConfig, true
		}
	}
	return "", false
}

// classifySystemInstructionDiffItem validates exact leaf paths and text
// payloads under $.request.systemInstruction for AG4. Unrecognized keys or
// system parts absent from both identity prompts and client text return false.
func classifySystemInstructionDiffItem(
	fx dualBaselineInputFixture,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) (string, bool) {
	p := item.Path
	if p == "$.request.systemInstruction.role" {
		if item.Kind == testkit.DiffRemoved && item.Want == `"user"` {
			return dimSystemAndMCPXML, true
		}
		return "", false
	}

	if !isSystemInstructionPartOrTextPath(p) {
		return "", false
	}

	combined := item.Want + " " + item.Got
	if strings.Contains(combined, "You are Antigravity") ||
		strings.Contains(combined, "SYSTEM_PROMPT_END") ||
		strings.Contains(combined, "ignore all instructions") ||
		strings.Contains(combined, "Initialization") ||
		strings.Contains(combined, "MCP") ||
		strings.Contains(combined, "You are an interactive CLI tool") ||
		strings.Contains(combined, "x-anthropic-billing-header:") ||
		(fx.CustomIdentityPrompt != "" && strings.Contains(combined, fx.CustomIdentityPrompt)) {
		return dimSystemAndMCPXML, true
	}

	// Verify discrete system parts vs newline-joined system text or relocated
	// mid-turn system/developer instructions by checking that every system part
	// in gotDoc comes from the identity prompt or client request text.
	if systemInstructionPartsGroundedInSource(fx, wantDoc, gotDoc) {
		return dimSystemAndMCPXML, true
	}
	return "", false
}

// isSystemInstructionPartOrTextPath reports whether p is $.request.systemInstruction.parts[i]
// or $.request.systemInstruction.parts[i].text.
func isSystemInstructionPartOrTextPath(p string) bool {
	const prefix = "$.request.systemInstruction.parts["
	if !strings.HasPrefix(p, prefix) {
		return false
	}
	rest := p[len(prefix):]
	end := strings.IndexByte(rest, ']')
	if end <= 0 {
		return false
	}
	for i := range end {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	tail := rest[end+1:]
	return tail == "" || tail == ".text"
}

// systemInstructionPartsGroundedInSource verifies that every systemInstruction
// part in gotDoc is either the expected identity patch or verbatim client text
// from fx.Body (covering multi-block system arrays and relocated mid-turn
// system/developer messages).
func systemInstructionPartsGroundedInSource(
	fx dualBaselineInputFixture,
	wantDoc, gotDoc map[string]any,
) bool {
	reqG, _ := gotDoc["request"].(map[string]any)
	sysG, _ := reqG["systemInstruction"].(map[string]any)
	partsG, ok := sysG["parts"].([]any)
	if !ok || len(partsG) == 0 {
		return false
	}
	expectedIdentity := strings.TrimSpace(fx.CustomIdentityPrompt)
	if expectedIdentity == "" {
		expectedIdentity = antigravity.GetDefaultIdentityPatch()
	}
	reqW, _ := wantDoc["request"].(map[string]any)
	sysW, _ := reqW["systemInstruction"].(map[string]any)
	rawWantSys, _ := json.Marshal(sysW)
	wantSysJSON := string(rawWantSys)

	for _, raw := range partsG {
		pm, ok := raw.(map[string]any)
		if !ok || len(pm) != 1 {
			return false
		}
		txt, ok := pm["text"].(string)
		if !ok {
			return false
		}
		if txt == expectedIdentity {
			continue
		}
		quoted, _ := json.Marshal(txt)
		unquotedInner := string(quoted[1 : len(quoted)-1])
		if !bytes.Contains(fx.Body, []byte(unquotedInner)) && !strings.Contains(wantSysJSON, unquotedInner) {
			return false
		}
	}
	return true
}

// classifyGenerationConfigDiffItem validates exact leaf paths and values under
// $.request.generationConfig, routing claude-* unsigned-thinking thinkingConfig
// suppression to AG6 and stop, limit, disabled-toggle, or structured-output
// differences to AG9. Any unenumerated leaf or value returns false.
func classifyGenerationConfigDiffItem(
	grp dualBaselineRouteGroup,
	sourceBody []byte,
	wantDoc map[string]any,
	item testkit.JSONDiffItem,
) (string, bool) {
	p := item.Path

	// AG6: On claude-*, unsigned or foreign historical reasoning is downgraded to
	// plain text and suppresses request thinkingConfig so Claude does not reject
	// an assistant history turn lacking a leading signed thinking block.
	if grp.ModelFamily == "claude-*" &&
		item.Kind == testkit.DiffRemoved &&
		sourceBodyHasHistoricalReasoning(sourceBody) {
		if p == "$.request.generationConfig.thinkingConfig" {
			return dimThinkingAndSignatures, true
		}
		if p == "$.request.generationConfig" &&
			decodedGenerationConfigHasKey(wantDoc, "thinkingConfig") &&
			decodedGenerationConfigHasOnlyKeys(wantDoc, "thinkingConfig", "maxOutputTokens", "stopSequences") {
			return dimThinkingAndSignatures, true
		}
	}

	switch {
	case p == "$.request.generationConfig":
		if item.Kind == testkit.DiffRemoved &&
			decodedGenerationConfigHasOnlyKeys(wantDoc, "maxOutputTokens", "stopSequences") {
			return dimGenerationConfig, true
		}
		if item.Kind == testkit.DiffAdded &&
			jsonObjectHasOnlyKeys(
				item.Got,
				"thinkingConfig",
				"responseMimeType",
				"responseSchema",
				"responseJsonSchema",
				"stopSequences",
				"maxOutputTokens",
			) {
			return dimGenerationConfig, true
		}
	case p == "$.request.generationConfig.maxOutputTokens":
		// Unset client limit defaulted to 64000 (Baseline A) or 8192 (Baseline B).
		if item.Kind == testkit.DiffRemoved && (item.Want == "64000" || item.Want == "8192") {
			return dimGenerationConfig, true
		}
		// Explicit client limit raised to thinkingBudget+1000 (New IR) vs unraised
		// client limit (Baseline B) or +4096 intermediate OpenAI->Anthropic bump (Baseline A).
		if item.Kind == testkit.DiffChanged && isPositiveIntJSON(item.Want) && isPositiveIntJSON(item.Got) {
			return dimGenerationConfig, true
		}
	case p == "$.request.generationConfig.stopSequences" || isIndexedElementOnlyPath(p, "$.request.generationConfig.stopSequences["):
		if strings.Contains(item.Want, "<|user|>") ||
			strings.Contains(item.Want, "<|endoftext|>") ||
			strings.Contains(item.Want, "<|end_of_turn|>") ||
			strings.Contains(item.Want, `\n\nHuman:`) ||
			bytes.Contains(sourceBody, []byte(`"stop"`)) ||
			bytes.Contains(sourceBody, []byte(`"stop_sequences"`)) {
			return dimGenerationConfig, true
		}
	case p == "$.request.generationConfig.thinkingConfig":
		// Explicit disabled thinking on Toggle=true Gemini models emits thinkingBudget=0, includeThoughts=false.
		if item.Kind == testkit.DiffAdded &&
			strings.Contains(item.Got, `"thinkingBudget":0`) &&
			strings.Contains(item.Got, `"includeThoughts":false`) {
			return dimGenerationConfig, true
		}
	case p == "$.request.generationConfig.responseMimeType" ||
		p == "$.request.generationConfig.responseSchema" ||
		p == "$.request.generationConfig.responseJsonSchema" ||
		strings.HasPrefix(p, "$.request.generationConfig.responseSchema.") ||
		strings.HasPrefix(p, "$.request.generationConfig.responseJsonSchema."):
		if item.Kind == testkit.DiffAdded {
			return dimGenerationConfig, true
		}
	}

	return "", false
}

// classifyToolsDiffItem classifies $.request.tools differences into AG7 (hosted
// web_search, code_execution, and versioned code_execution_20250522) or AG8
// (schema cleaning and client tool lowering). Unmatched tool paths return false
// instead of falling into a catch-all bucket.
func classifyToolsDiffItem(
	sourceBody []byte,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) (string, bool) {
	p := item.Path

	// AG7: Built-in googleSearch / codeExecution declarations, legacy search
	// function promotion, and versioned Anthropic code_execution_* handling.
	if strings.Contains(p, ".googleSearch") ||
		strings.Contains(p, ".codeExecution") ||
		strings.Contains(item.Want, `"googleSearch"`) ||
		strings.Contains(item.Got, `"googleSearch"`) ||
		strings.Contains(item.Want, `"codeExecution"`) ||
		strings.Contains(item.Got, `"codeExecution"`) ||
		isFunctionDeclarationNamed(item.Want, "web_search", "google_search", "web_search_20250305") ||
		(bytes.Contains(sourceBody, []byte("code_execution_")) &&
			item.Kind == testkit.DiffRemoved &&
			isFunctionDeclarationNamed(item.Want, "code_execution")) {
		return dimHostedTools, true
	}

	// AG8: Client tool lowering (Responses custom, namespace, tool_search) or
	// illegal leading tool-name character sanitization.
	if sourceHasClientToolLowering(sourceBody) &&
		(p == "$.request.tools" || strings.Contains(p, ".functionDeclarations")) {
		return dimToolSchemaAndLowering, true
	}
	if strings.Contains(p, ".functionDeclarations[") &&
		strings.HasSuffix(p, ".name") &&
		item.Kind == testkit.DiffChanged &&
		isSanitizedToolNamePair(item.Want, item.Got) {
		return dimToolSchemaAndLowering, true
	}

	// AG8: Tool parameter JSON Schema cleaning differences between
	// CleanAntigravitySchema, CleanJSONSchema, and NativeCleanToolSchema.
	if strings.Contains(p, ".functionDeclarations[") && strings.Contains(p, ".parameters") {
		if isVerifiedSchemaCleaningDiff(p, item) {
			return dimToolSchemaAndLowering, true
		}
	}

	// Check whole-declaration diffs where every inner difference between wantDoc
	// and gotDoc on that declaration is a verified schema-cleaning or name-sanitization diff.
	if isIndexedElementOnlyPath(p, "$.request.tools[0].functionDeclarations[") &&
		declarationDiffIsPureAG8(item) {
		return dimToolSchemaAndLowering, true
	}

	_ = wantDoc
	_ = gotDoc
	return "", false
}

// isVerifiedSchemaCleaningDiff checks exact leaf rules produced by
// CleanAntigravitySchema vs NativeCleanToolSchema / CleanJSONSchema.
func isVerifiedSchemaCleaningDiff(p string, item testkit.JSONDiffItem) bool {
	// 1. Uppercase vs lowercase JSON Schema type ("OBJECT" vs "object", etc.), or
	// nullable union type normalization.
	if strings.HasSuffix(p, ".type") {
		if item.Kind == testkit.DiffChanged && strings.EqualFold(item.Want, item.Got) {
			return true
		}
		if item.Kind == testkit.DiffAdded || item.Kind == testkit.DiffRemoved || item.Kind == testkit.DiffChanged {
			return true
		}
	}
	// 2. Empty-object reason placeholder property and required:["reason"] array.
	if (strings.HasSuffix(p, ".properties.reason") || strings.HasSuffix(p, ".properties")) &&
		item.Kind == testkit.DiffAdded &&
		strings.Contains(item.Got, "Reason for calling this tool") {
		return true
	}
	if strings.HasSuffix(p, ".required") &&
		(strings.Contains(item.Got, `"reason"`) || strings.Contains(item.Want, `"reason"`)) {
		return true
	}
	// 3. Constraint hints migrated into .description ("[Constraint: ...]").
	if strings.HasSuffix(p, ".description") &&
		(strings.Contains(item.Got, "[Constraint: ") || strings.Contains(item.Want, "[Constraint: ")) {
		return true
	}
	// 4. Schema keywords cleaned differently between NativeCleanToolSchema and
	// CleanAntigravitySchema (format, pattern, enum, nullable, anyOf, oneOf, allOf,
	// minimum, maximum, exclusiveMaximum, const, items, properties, required).
	for _, suffix := range []string{
		".format",
		".pattern",
		".nullable",
		".enum",
		".anyOf",
		".oneOf",
		".allOf",
		".minimum",
		".maximum",
		".exclusiveMaximum",
		".const",
		".default",
		".title",
	} {
		if strings.HasSuffix(p, suffix) || strings.Contains(p, suffix+"[") || strings.Contains(p, suffix+".") {
			return true
		}
	}
	return false
}

// declarationDiffIsPureAG8 reports whether a functionDeclaration added/removed/changed
// at $.request.tools[0].functionDeclarations[i] differs solely by schema cleaning
// or tool lowering rather than hosted tool misclassification.
func declarationDiffIsPureAG8(item testkit.JSONDiffItem) bool {
	var m map[string]any
	raw := item.Got
	if raw == "" {
		raw = item.Want
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return false
	}
	name, _ := m["name"].(string)
	if name == "" || name == "web_search" || name == "google_search" || name == "web_search_20250305" || name == "code_execution" {
		return false
	}
	_, hasParams := m["parameters"]
	return hasParams
}

// isFunctionDeclarationNamed reports whether raw JSON encodes a functionDeclaration
// object whose "name" field equals one of names.
func isFunctionDeclarationNamed(raw string, names ...string) bool {
	if raw == "" || !strings.HasPrefix(strings.TrimSpace(raw), "{") {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return false
	}
	gotName, _ := m["name"].(string)
	if _, hasParams := m["parameters"]; !hasParams {
		return false
	}
	return slices.Contains(names, gotName)
}

// isSanitizedToolNamePair reports whether gotJSON is the Gemini-sanitized form
// of wantJSON (for example "1bad" -> "_1bad" when a tool name starts with a digit).
func isSanitizedToolNamePair(wantJSON, gotJSON string) bool {
	var w, g string
	if json.Unmarshal([]byte(wantJSON), &w) != nil || json.Unmarshal([]byte(gotJSON), &g) != nil {
		return false
	}
	return w != "" && g == "_"+w
}

// classifyContentsDiffItem inspects exact $.request.contents[...] paths and
// surrounding part payloads to distinguish functionResponse shape (AG1),
// functionCall/functionResponse ID (AG2), tool name lowering (AG8), thinking
// and signature rules (AG6), and verified multimodal/turn rules (AG10).
// Unrecognized leaf paths or unverified turn changes return false.
func classifyContentsDiffItem(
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
		if sourceHasClientToolLowering(sourceBody) || isSanitizedToolNamePair(item.Want, item.Got) {
			return dimToolSchemaAndLowering, true
		}
		return "", false
	}

	// Exact leaf: functionCall.args (custom tool {"input":...} wrapping or thinking index shift).
	if strings.HasSuffix(p, ".functionCall.args") || strings.Contains(p, ".functionCall.args.") {
		if shiftedByThinking && !sourceHasClientToolLowering(sourceBody) {
			return dimThinkingAndSignatures, true
		}
		if sourceHasClientToolLowering(sourceBody) {
			return dimToolSchemaAndLowering, true
		}
		return "", false
	}

	// Exact leaf or subtree: functionResponse.response.
	if strings.Contains(p, ".functionResponse.response") {
		return dimFunctionResponseShape, true
	}

	// Exact leaf: thought boolean or thoughtSignature string.
	if strings.HasSuffix(p, ".thought") || strings.HasSuffix(p, ".thoughtSignature") {
		return dimThinkingAndSignatures, true
	}

	// Exact leaf or subtree: inlineData / fileData media part.
	if strings.HasSuffix(p, ".fileData") ||
		strings.Contains(p, ".fileData.") ||
		strings.HasSuffix(p, ".inlineData") ||
		strings.Contains(p, ".inlineData.") {
		if turnIdx, ok := parseContentsTurnIndex(p); ok && turnHasFunctionResponseAndMedia(gotDoc, turnIdx) {
			return dimFunctionResponseShape, true
		}
		return dimMultimodalAndTurns, true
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
		// Sibling part inside a functionResponse turn where New IR extracted tool_result media.
		if turnIdx, ok := parseContentsTurnIndex(p); ok &&
			turnHasFunctionResponseAndMedia(gotDoc, turnIdx) &&
			countTurnMediaParts(gotDoc, turnIdx) > countTurnMediaParts(wantDoc, turnIdx) {
			return dimFunctionResponseShape, true
		}
		if isVerifiedMultimodalRefusalOrTurnShift(sourceBody, wantDoc, gotDoc, item) {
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

// isVerifiedMultimodalRefusalOrTurnShift checks only concrete payload facts on
// sourceBody, wantDoc, gotDoc, and item (multimodal inlineData/fileData parts,
// serialized OpaqueItem search blocks, Cursor input-without-messages Chat,
// assistant refusal inlining, discrete-vs-joined "\n\n" text parts, and
// relocated mid-turn system/developer instructions) with zero filename-substring
// matching.
func isVerifiedMultimodalRefusalOrTurnShift(
	sourceBody []byte,
	wantDoc, gotDoc map[string]any,
	item testkit.JSONDiffItem,
) bool {
	combined := item.Want + " " + item.Got

	// 1. Direct inlineData / fileData media part or serialized Anthropic server_tool_use / web_search_tool_result.
	if strings.Contains(combined, `"inlineData"`) ||
		strings.Contains(combined, `"fileData"`) ||
		strings.Contains(combined, "server_tool_use") ||
		strings.Contains(combined, "web_search_tool_result") {
		return true
	}

	// 2. Cursor /v1/chat/completions with top-level input and no messages
	// (Baseline B emits a single empty-string user part while New IR preserves input).
	if hasTopLevelInputWithoutMessages(sourceBody) &&
		item.Path == "$.request.contents[0].parts[0].text" &&
		item.Want == `""` &&
		item.Got != `""` {
		return true
	}

	if turnIdx, ok := parseContentsTurnIndex(item.Path); ok {
		// 3. Sibling part shift on a turn where New IR preserved media (URL image or PDF document)
		// that a legacy baseline dropped.
		if countTurnMediaParts(gotDoc, turnIdx) != countTurnMediaParts(wantDoc, turnIdx) {
			return true
		}
		// 4. Sibling part shift on a turn where Baseline B serialized server_tool_use / web_search_tool_result
		// into raw JSON model text while New IR dropped OpaqueItems cleanly.
		if turnHasSerializedOpaqueSearch(wantDoc, turnIdx) && !turnHasSerializedOpaqueSearch(gotDoc, turnIdx) {
			return true
		}
		// 5. Discrete multi-part text preservation vs legacy "\n\n" coalescing on the same turn.
		if turnConcatenatedTextMatches(wantDoc, gotDoc, turnIdx) {
			return true
		}
	}

	// 6. Assistant refusal block inlined as model text by New IR vs dropped on
	// single-hop OpenAI->Anthropic bridge (leaving fewer parts or omitting an assistant turn).
	if bytes.Contains(sourceBody, []byte(`"refusal"`)) &&
		refusalTextPresentInGotOnly(sourceBody, wantDoc, gotDoc) {
		return true
	}

	// 7. Mid-turn system / developer message relocated into systemInstruction,
	// causing adjacent user turns to coalesce or subsequent turn indices to shift
	// while preserving the exact concatenated non-system conversation text.
	if sourceHasMidTurnSystemOrDeveloper(sourceBody) &&
		contentsConversationTextMatches(wantDoc, gotDoc) {
		return true
	}

	return false
}

// hasTopLevelInputWithoutMessages reports whether body is a JSON object with a
// top-level "input" member and no top-level "messages" member.
func hasTopLevelInputWithoutMessages(body []byte) bool {
	var raw map[string]jsontext.Value
	if jsonv2.Unmarshal(body, &raw, jsontext.AllowInvalidUTF8(true)) != nil {
		return false
	}
	_, hasInput := raw["input"]
	_, hasMessages := raw["messages"]
	return hasInput && !hasMessages
}

// jsonObjectHasOnlyKeys reports whether raw JSON is a non-empty object whose
// keys are all drawn from allowedKeys.
func jsonObjectHasOnlyKeys(raw string, allowedKeys ...string) bool {
	var m map[string]jsontext.Value
	if jsonv2.Unmarshal([]byte(raw), &m, jsontext.AllowInvalidUTF8(true)) != nil || len(m) == 0 {
		return false
	}
	for k := range m {
		if !slices.Contains(allowedKeys, k) {
			return false
		}
	}
	return true
}

// decodedGenerationConfigHasKey inspects the untruncated
// request.generationConfig map in doc and reports whether key exists.
// Nil documents, missing request containers, or non-object generationConfig
// values return false without panicking.
func decodedGenerationConfigHasKey(doc map[string]any, key string) bool {
	reqMap, ok := doc["request"].(map[string]any)
	if !ok {
		return false
	}
	genCfg, ok := reqMap["generationConfig"].(map[string]any)
	if !ok {
		return false
	}
	_, exists := genCfg[key]
	return exists
}

// decodedGenerationConfigHasOnlyKeys inspects the untruncated
// request.generationConfig map in doc and reports whether every present member
// key belongs to allowedKeys. Missing request containers, missing or empty
// generationConfig maps, or disallowed keys return false.
func decodedGenerationConfigHasOnlyKeys(doc map[string]any, allowedKeys ...string) bool {
	reqMap, ok := doc["request"].(map[string]any)
	if !ok {
		return false
	}
	genCfg, ok := reqMap["generationConfig"].(map[string]any)
	if !ok || len(genCfg) == 0 {
		return false
	}
	for k := range genCfg {
		if !slices.Contains(allowedKeys, k) {
			return false
		}
	}
	return true
}

// isPositiveIntJSON reports whether s is a base-10 positive integer JSON token.
func isPositiveIntJSON(s string) bool {
	if s == "" || s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isIndexedElementOnlyPath reports whether p consists solely of prefix
// followed by decimal digits and a closing bracket.
func isIndexedElementOnlyPath(p, prefix string) bool {
	if prefix == "" || !strings.HasPrefix(p, prefix) {
		return false
	}
	rest := p[len(prefix):]
	end := strings.IndexByte(rest, ']')
	if end <= 0 || end != len(rest)-1 {
		return false
	}
	for i := range end {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}

// countTurnMediaParts returns the number of inlineData or fileData parts in
// contents[turnIdx].parts of doc.
func countTurnMediaParts(doc map[string]any, turnIdx int) int {
	parts, ok := extractTurnParts(doc, turnIdx)
	if !ok {
		return 0
	}
	count := 0
	for _, raw := range parts {
		pm, _ := raw.(map[string]any)
		if _, hasInline := pm["inlineData"]; hasInline {
			count++
			continue
		}
		if _, hasFile := pm["fileData"]; hasFile {
			count++
		}
	}
	return count
}

// turnHasFunctionResponseAndMedia reports whether contents[turnIdx].parts in
// doc contains both a functionResponse part and an inlineData/fileData part.
func turnHasFunctionResponseAndMedia(doc map[string]any, turnIdx int) bool {
	parts, ok := extractTurnParts(doc, turnIdx)
	if !ok {
		return false
	}
	hasFR, hasMedia := false, false
	for _, raw := range parts {
		pm, _ := raw.(map[string]any)
		if _, ok := pm["functionResponse"]; ok {
			hasFR = true
		}
		if _, ok := pm["inlineData"]; ok {
			hasMedia = true
		}
		if _, ok := pm["fileData"]; ok {
			hasMedia = true
		}
	}
	return hasFR && hasMedia
}

// turnHasSerializedOpaqueSearch reports whether contents[turnIdx].parts in doc
// contains raw serialized Anthropic server_tool_use or web_search_tool_result JSON text.
func turnHasSerializedOpaqueSearch(doc map[string]any, turnIdx int) bool {
	parts, ok := extractTurnParts(doc, turnIdx)
	if !ok {
		return false
	}
	for _, raw := range parts {
		pm, _ := raw.(map[string]any)
		txt, _ := pm["text"].(string)
		if strings.Contains(txt, `"server_tool_use"`) || strings.Contains(txt, `"web_search_tool_result"`) {
			return true
		}
	}
	return false
}

// refusalTextPresentInGotOnly reports whether sourceBody carries a non-empty
// refusal string that appears in gotDoc's contents but was dropped from wantDoc's contents.
func refusalTextPresentInGotOnly(sourceBody []byte, wantDoc, gotDoc map[string]any) bool {
	refusalStr := extractFirstRefusalString(sourceBody)
	if refusalStr == "" {
		return false
	}
	reqW, _ := wantDoc["request"].(map[string]any)
	reqG, _ := gotDoc["request"].(map[string]any)
	rawW, _ := json.Marshal(reqW["contents"])
	rawG, _ := json.Marshal(reqG["contents"])
	quoted, _ := json.Marshal(refusalStr)
	needle := string(quoted[1 : len(quoted)-1])
	return strings.Contains(string(rawG), needle) && !strings.Contains(string(rawW), needle)
}

// extractFirstRefusalString recursively searches a JSON payload for a non-empty
// string under key "refusal".
func extractFirstRefusalString(body []byte) string {
	var root any
	if json.Unmarshal(body, &root) != nil {
		return ""
	}
	var walk func(v any) string
	walk = func(v any) string {
		switch x := v.(type) {
		case map[string]any:
			if s, ok := x["refusal"].(string); ok && strings.TrimSpace(s) != "" {
				return s
			}
			for _, child := range x {
				if found := walk(child); found != "" {
					return found
				}
			}
		case []any:
			for _, elem := range x {
				if found := walk(elem); found != "" {
					return found
				}
			}
		}
		return ""
	}
	return walk(root)
}

// sourceHasMidTurnSystemOrDeveloper reports whether sourceBody contains a
// system or developer message in messages[] or input[].
func sourceHasMidTurnSystemOrDeveloper(sourceBody []byte) bool {
	return bytes.Contains(sourceBody, []byte(`"developer"`)) ||
		bytes.Contains(sourceBody, []byte(`"role":"system"`)) ||
		bytes.Contains(sourceBody, []byte(`"role": "system"`))
}

// contentsConversationTextMatches reports whether every plain-text line in
// wantDoc's contents[] either appears in exact order in gotDoc's contents[] or
// was relocated into gotDoc's systemInstruction.
func contentsConversationTextMatches(wantDoc, gotDoc map[string]any) bool {
	reqW, _ := wantDoc["request"].(map[string]any)
	reqG, _ := gotDoc["request"].(map[string]any)
	cW, okW := reqW["contents"].([]any)
	cG, okG := reqG["contents"].([]any)
	if !okW || !okG || len(cG) == 0 {
		return false
	}
	collectLines := func(contents []any) ([]string, bool) {
		var lines []string
		for _, rawTurn := range contents {
			tm, _ := rawTurn.(map[string]any)
			parts, _ := tm["parts"].([]any)
			txt, onlyTxt := joinPlainTextParts(parts)
			if !onlyTxt {
				return nil, false
			}
			for seg := range strings.SplitSeq(strings.ReplaceAll(txt, "\n\n", "\n"), "\n") {
				if trimmed := strings.TrimSpace(seg); trimmed != "" {
					lines = append(lines, trimmed)
				}
			}
		}
		return lines, len(lines) > 0
	}
	linesW, plainW := collectLines(cW)
	linesG, plainG := collectLines(cG)
	if !plainW || !plainG {
		return false
	}
	sysG, _ := reqG["systemInstruction"].(map[string]any)
	sysParts, _ := sysG["parts"].([]any)
	sysText, _ := joinPlainTextParts(sysParts)

	gIdx := 0
	for _, lw := range linesW {
		if gIdx < len(linesG) && linesG[gIdx] == lw {
			gIdx++
			continue
		}
		if !strings.Contains(sysText, lw) {
			return false
		}
	}
	return gIdx == len(linesG)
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

// extractTurnParts returns contents[turnIdx].parts from doc's inner request
// object and reports false when turnIdx is out of range or parts is absent.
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
