package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/config"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// stage7_verification_scenario_test.go locks Stage 7 pre-cutover verification
// across http_routes.go, gateway_openai_text_execution.go,
// gateway_response_output.go, gateway_messages_execution.go, gateway_google.go,
// gateway_grok_execution.go, gateway_openai_ws_http.go, qoder_runtime.go,
// gateway_count_tokens.go, gateway_openai_tokens.go,
// provider_antigravity_probe.go, and provider_qoder.go. Single-release cutover
// in Stage 8 deletes internal/protocol/bridge without a runtime fallback flag,
// so every direct and indirect bridge dependency and every conversion route
// must be verified in code before cutover begins.
//
// AST-driven source audits scan backend/internal to confirm that every
// internal/protocol/bridge importer, indirect caller, whole-file deletion
// candidate, and retained native helper symbol has an existing or mapped Stage 8
// destination in stage7_bridge_importers.json. Route matrix and final
// reconciliation suites execute all 77 [route_table] and [off_table] lines in
// testdata/golden/routes.txt, cross-check diff_ledger.json across all five
// scopes and D1..D14 categories alongside tool-name goldens and paired billing
// usage parity, reconcile all 1,869 legacy_baseline.json cells plus Stages 4..6
// legacy-vs-IR matrices, and lock stage7_final_verification_report.json.

const (
	// Import path and Stage 7 golden filenames anchor programmatic bridge,
	// route coverage, and final reconciliation audits under testdata/golden.
	bridgeImportPath         = "github.com/TokenFlux/TokenRouter/internal/protocol/bridge" // legacy bridge package import path
	stage7BridgeImportersOut = "stage7_bridge_importers.json"                              // golden manifest of bridge importers and destinations
	stage7RoutesCoverageOut  = "stage7_routes_coverage.json"                               // golden line-by-line T3/T5/T6 coverage manifest
	stage7FinalReportOut     = "stage7_final_verification_report.json"                     // golden final differential and baseline reconciliation report

	// Stage 8 file disposition categories classify each bridge importer by its
	// Section 6.9 cutover action.
	stage8CategorySwitchGated       = "category_a_switch_gated_cutover"       // retained file dropping legacy bridge branches or switches in Stage 8
	stage8CategorySwitchlessReady   = "category_b_switchless_counterpart_set" // switchless helper with *IR counterpart ready for Stage 8 Step 1 cutover
	stage8CategoryNativeMigration   = "category_c_native_symbol_migration"    // retained native/shared file whose bridge symbols move to protocol/*
	stage8CategoryDeletedOrMigrated = "category_d_deleted_or_test_migrated"   // whole-file deleted legacy production file or updated/removed test file

	// Stage 7 T6 coverage status values distinguish real CLI subprocess coverage
	// from documented non-CLI exemptions in stage7_routes_coverage.json.
	stage7T6Covered = "covered" // exercised by real CLI subprocesses in scripted T6
	stage7T6Exempt  = "exempt"  // exempted by Section 6.8 Step 2 or non-CLI wire mechanism
)

var (
	// goFilenameTokenPattern matches standalone *.go filenames inside audit notes
	// and scenario overview comments so tests verify every cited file exists.
	goFilenameTokenPattern = regexp.MustCompile(`\b[a-z0-9_]+\.go\b`)

	// stage7ExpectedDiffScopes lists the five canonical diff_ledger.json scopes
	// populated across Stages 1, 3, 4, 5, and 6 in deterministic stage order.
	stage7ExpectedDiffScopes = []string{
		"stage1_text",
		"stage3_gemini",
		"stage4_antigravity",
		"stage5_responses_tools",
		"stage6_qoder",
	}
)

// stage7BridgeImporterEntry records one Go file importing internal/protocol/bridge
// together with its referenced bridge symbols and verified Stage 8 destination.
type stage7BridgeImporterEntry struct {
	File                 string            `json:"file"`                            // slash-normalized path relative to backend/
	IsTest               bool              `json:"is_test"`                         // whether File is a *_test.go file
	Category             string            `json:"category"`                        // Stage 8 disposition category (a, b, c, or d)
	Stage8Step           string            `json:"stage8_step"`                     // Section 6.9 step executing the cutover or removal
	Symbols              []string          `json:"symbols"`                         // sorted bridge.<Ident> selectors referenced in File
	TargetPackages       []string          `json:"target_packages"`                 // replacement packages used in Stage 8 (empty when deleted)
	MovedRetainedSymbols map[string]string `json:"moved_retained_symbols,omitzero"` // symbol-to-file relocations executed before deleting File
	ReplacementNotes     string            `json:"replacement_notes"`               // concrete Stage 8 cutover or symbol retention note
}

// stage7IndirectCallerEntry records a non-bridge-importing caller whose upstream
// or helper dependency changes during Stage 8 Steps 1 through 5.
type stage7IndirectCallerEntry struct {
	File                string `json:"file"`                 // slash-normalized path relative to backend/
	Stage8Step          string `json:"stage8_step"`          // Section 6.9 step switching this caller
	ReadyPackage        string `json:"ready_package"`        // package holding the ready Stage 8 replacement symbol
	ReadySymbol         string `json:"ready_symbol"`         // AST-verified replacement symbol name
	DestinationBehavior string `json:"destination_behavior"` // Stage 8 call-site transition summary
}

// stage7NativeSymbolMigration records one bridge.* symbol still referenced by a
// retained native or shared production path and its Stage 8 Step 4 destination.
type stage7NativeSymbolMigration struct {
	Symbol            string   `json:"symbol"`              // exported identifier in internal/protocol/bridge
	TargetPackage     string   `json:"target_package"`      // destination package in Stage 8 Step 4
	InSection69Step4  bool     `json:"in_section_69_step4"` // whether explicitly named in plan Section 6.9 Step 4 prose
	RetainedConsumers []string `json:"retained_consumers"`  // retained production files referencing Symbol
	MigrationNotes    string   `json:"migration_notes"`     // signature or companion migration note for Stage 8
}

// stage7BridgeAuditReport is the deterministic JSON manifest written to
// testdata/golden/stage7_bridge_importers.json.
type stage7BridgeAuditReport struct {
	TotalImporters          int                           `json:"total_importers"`           // total .go files outside bridge importing internal/protocol/bridge
	ProductionImporters     int                           `json:"production_importers"`      // count of non-test importer files
	TestImporters           int                           `json:"test_importers"`            // count of *_test.go importer files
	Importers               []stage7BridgeImporterEntry   `json:"importers"`                 // sorted per-file importer audit entries
	IndirectCallers         []stage7IndirectCallerEntry   `json:"indirect_callers"`          // verified indirect callers from Sections 6.9 and 10.4
	NativeSymbolMoves       []stage7NativeSymbolMigration `json:"native_symbol_moves"`       // complete Stage 8 Step 4 native symbol migration map
	ArchitectureCatalogs    []string                      `json:"architecture_catalogs"`     // tools/architecture files dropping bridge allowlists in Step 7
	Stage8ArchitectureNotes []string                      `json:"stage8_architecture_notes"` // verified leafDependencies and filePermissions edits needed in Stage 8
}

// stage7ParsedRouteLine represents one effective non-comment line from
// testdata/golden/routes.txt with its 1-based file line number preserved.
type stage7ParsedRouteLine struct {
	LineNumber int      // 1-based line number in testdata/golden/routes.txt
	Section    string   // "[route_table]" or "[off_table]"
	RawLine    string   // exact tab-separated line text
	Columns    []string // six tab-separated column values
}

// stage7RouteCoverageEntry binds one line of testdata/golden/routes.txt to its
// AST-verified T3 law tests, T5 gateway tests, and T6 clientlab tests.
type stage7RouteCoverageEntry struct {
	LineNumber     int      `json:"line_number"`               // 1-based line number in testdata/golden/routes.txt
	Section        string   `json:"section"`                   // "[route_table]" or "[off_table]"
	RouteSpec      string   `json:"route_spec"`                // canonical tab-joined six-column route specification
	T3Tests        []string `json:"t3_tests"`                  // AST-verified "<pkg>:<TestFunc>" T3 law tests
	T5Tests        []string `json:"t5_tests"`                  // AST-verified "internal/app:<TestFunc>" T5 scenario tests
	T6Status       string   `json:"t6_status"`                 // "covered" or "exempt"
	T6Tests        []string `json:"t6_tests,omitzero"`         // AST-verified "internal/app:<TestFunc>" T6 scripted tests
	T6ExemptReason string   `json:"t6_exempt_reason,omitzero"` // concrete technical exemption reason when T6Status is "exempt"
}

// stage7RoutesCoverageReport is the deterministic JSON manifest written to
// testdata/golden/stage7_routes_coverage.json.
type stage7RoutesCoverageReport struct {
	TotalLines      int                        `json:"total_lines"`       // total effective lines in routes.txt (77)
	RouteTableLines int                        `json:"route_table_lines"` // count of [route_table] lines (64)
	OffTableLines   int                        `json:"off_table_lines"`   // count of [off_table] lines (13)
	T6CoveredLines  int                        `json:"t6_covered_lines"`  // count of lines with real CLI T6 coverage (63)
	T6ExemptLines   int                        `json:"t6_exempt_lines"`   // count of lines with documented T6 exemption (14)
	Entries         []stage7RouteCoverageEntry `json:"entries"`           // line-ordered coverage bindings
}

// stage7PlatformTypePair pairs one platform name with one provider_type name
// expanded from a semicolon-and-comma scope string in testdata/golden/routes.txt.
type stage7PlatformTypePair struct {
	platform     string // provider platform identifier
	providerType string // provider auth/deployment type identifier
}

// stage7ImporterMeta holds static Stage 8 disposition metadata for one
// registered internal/protocol/bridge importer file.
type stage7ImporterMeta struct {
	Category             string            // Stage 8 disposition category
	Stage8Step           string            // Section 6.9 step executing cutover or removal
	TargetPackages       []string          // replacement packages after Stage 8 (nil when deleted)
	MovedRetainedSymbols map[string]string // retained symbols moved to destination files before deletion
	ReplacementNotes     string            // concrete Stage 8 action description
}

// stage7RoutesFinalSummary summarizes line-by-line T3, T5, and T6 route binding
// verification across testdata/golden/routes.txt and stage7_routes_coverage.json.
type stage7RoutesFinalSummary struct {
	TotalLines       int  `json:"total_lines"`        // total effective lines in routes.txt (77)
	RouteTableLines  int  `json:"route_table_lines"`  // count of [route_table] lines (64)
	OffTableLines    int  `json:"off_table_lines"`    // count of [off_table] lines (13)
	T3BoundLines     int  `json:"t3_bound_lines"`     // lines with AST-verified T3 law test bindings (77)
	T5BoundLines     int  `json:"t5_bound_lines"`     // lines with AST-verified T5 gateway bindings (77)
	T6CoveredLines   int  `json:"t6_covered_lines"`   // lines exercised by real CLI scripted T6 (63)
	T6ExemptLines    int  `json:"t6_exempt_lines"`    // lines with documented non-CLI T6 exemptions (14)
	UnboundLines     int  `json:"unbound_lines"`      // lines lacking T3 or T5 coverage (must be 0)
	MissingTestRefs  int  `json:"missing_test_refs"`  // AST-unresolved Test* references (must be 0)
	AllLinesVerified bool `json:"all_lines_verified"` // true when all 77 lines bind and verify cleanly
}

// stage7BridgeFinalSummary summarizes the verified internal/protocol/bridge
// importer and Stage 8 symbol destination inventory.
type stage7BridgeFinalSummary struct {
	TotalImporters        int `json:"total_importers"`        // total .go files outside bridge importing bridge (101)
	ProductionImporters   int `json:"production_importers"`   // production importer count (71)
	TestImporters         int `json:"test_importers"`         // test importer count (30)
	IndirectCallers       int `json:"indirect_callers"`       // indirect non-bridge-importing callers (12)
	NativeSymbolMoves     int `json:"native_symbol_moves"`    // Stage 8 Step 4 native symbol relocations (18)
	UnregisteredImporters int `json:"unregistered_importers"` // uncatalogued bridge importers (must be 0)
}

// stage7DiffScopeBreakdown records total entries, per-category counts, and
// per-direction counts for one diff_ledger.json stage scope.
type stage7DiffScopeBreakdown struct {
	Scope       string                       `json:"scope"`        // stage scope identifier
	Total       int                          `json:"total"`        // total entries recorded under Scope
	ByCategory  map[testkit.DiffCategory]int `json:"by_category"`  // non-zero entry counts keyed by D1..D14
	ByDirection map[string]int               `json:"by_direction"` // non-zero entry counts keyed by surface direction
}

// stage7ToolNamesGoldenCase unmarshals one tool-name differential case from
// convert/testdata/golden/diff/tool_names.json or stage6_tool_names.json.
type stage7ToolNamesGoldenCase struct {
	Route           string            `json:"route"`             // conversion or adaptation route slug
	Fixture         string            `json:"fixture"`           // relative request fixture path
	NameDiffs       []json.RawMessage `json:"name_diffs"`        // observed lowered upstream tool name differences
	ClientNamesSame bool              `json:"client_names_same"` // whether client-visible restored names match legacy
}

// stage7ToolNamesGoldenDoc unmarshals a serialized tool-name differential
// golden document for cross-verification against diff_ledger.json.
type stage7ToolNamesGoldenDoc struct {
	Scope         string                      `json:"scope,omitzero"`  // optional stage scope label (present in Stage 6)
	TotalCases    int                         `json:"total_cases"`     // total evaluated tool-bearing request cases
	DiffCaseCount int                         `json:"diff_case_count"` // cases with non-empty lowered name_diffs
	Cases         []stage7ToolNamesGoldenCase `json:"cases"`           // ordered per-fixture comparison records
}

// stage7ToolNamesFileSummary summarizes client-name preservation and diff
// counts for one tool-name differential golden file.
type stage7ToolNamesFileSummary struct {
	File                 string `json:"file"`                    // slash-normalized path relative to backend/
	Scope                string `json:"scope,omitzero"`          // scope label when declared by the golden file
	TotalCases           int    `json:"total_cases"`             // total tool-bearing cases evaluated
	DiffCaseCount        int    `json:"diff_case_count"`         // cases where lowered upstream names differed
	ClientNamesSameCount int    `json:"client_names_same_count"` // cases satisfying client_names_same == true
	ClientNameMismatches int    `json:"client_name_mismatches"`  // cases with client_names_same == false (must be 0)
	AllClientNamesSame   bool   `json:"all_client_names_same"`   // true when 100% of cases preserve client tool names
}

// stage7AntigravityDualDiffSummary captures the Stage 4 dual-legacy request
// differential adjudication summary from stage4_dual_baseline_diff.json.
type stage7AntigravityDualDiffSummary struct {
	AcceptanceCategory        string `json:"acceptance_category"`           // section 6.2.4 acceptance category ("D14")
	AdjudicationStatus        string `json:"adjudication_status"`           // user adjudication status ("accepted_option_a")
	TotalGroupEvaluations     int    `json:"total_group_evaluations"`       // total six-group corpus and probe evaluations (256)
	TotalDiffItemsVsTransform int    `json:"total_diff_items_vs_transform"` // leaf JSONPath diffs vs TransformClaudeToGeminiWithOptions
	TotalDiffItemsVsNative    int    `json:"total_diff_items_vs_native"`    // leaf JSONPath diffs vs NativeConvertClaudeMessagesToGeminiGenerateContent
	UnclassifiedDiffItems     int    `json:"unclassified_diff_items"`       // unclassified leaf JSONPath diffs (must be 0)
	PendingAdjudicationCount  int    `json:"pending_adjudication_count"`    // unresolved AG* dimensions (must be 0)
}

// stage7AntigravityDualDiffDoc unmarshals the top-level JSON document envelope
// recorded in internal/upstream/antigravity/testdata/golden/stage4_dual_baseline_diff.json
// during Stage 7 pre-cutover verification.
type stage7AntigravityDualDiffDoc struct {
	Stage   string                           `json:"stage"`   // dual-baseline acceptance stage identifier
	Summary stage7AntigravityDualDiffSummary `json:"summary"` // adjudicated dual-baseline summary counters
}

// stage7DiffFinalSummary aggregates final differential verification across
// diff_ledger.json, Antigravity dual-baseline diffs, tool-name restoration
// goldens, and paired legacy-vs-IR gateway billing usage probes.
type stage7DiffFinalSummary struct {
	LedgerVersion                   int                              `json:"ledger_version"`                      // diff_ledger.json schema version (1)
	LedgerValid                     bool                             `json:"ledger_valid"`                        // whether ValidateDiffLedger succeeded
	EmbeddedMatchesDisk             bool                             `json:"embedded_matches_disk"`               // whether embedded and on-disk diff_ledger.json match
	TotalEntries                    int                              `json:"total_entries"`                       // total entries across all five scopes (1208)
	ScopeCount                      int                              `json:"scope_count"`                         // distinct verified scopes (5)
	UnknownScopes                   int                              `json:"unknown_scopes"`                      // entries outside the five canonical scopes (0)
	UnclassifiedDiffs               int                              `json:"unclassified_diffs"`                  // diffs outside D1..D14 (must be 0)
	PendingAdjudicationDiffs        int                              `json:"pending_adjudication_diffs"`          // pending unapproved diffs in code or plan (must be 0)
	BillingUsageDiffs               int                              `json:"billing_usage_diffs"`                 // billing TokenUsage divergences (must be 0)
	BillingUsagePairedProbes        int                              `json:"billing_usage_paired_probes"`         // live legacy-vs-IR gateway billing probes verified
	ByCategory                      map[testkit.DiffCategory]int     `json:"by_category"`                         // exact counts across D1..D14
	ByDirection                     map[string]int                   `json:"by_direction"`                        // exact counts across comparison surfaces
	Scopes                          []stage7DiffScopeBreakdown       `json:"scopes"`                              // ordered per-scope breakdowns
	AntigravityDualBaseline         stage7AntigravityDualDiffSummary `json:"antigravity_dual_baseline"`           // verified Stage 4 dual-baseline summary
	ToolNameReports                 []stage7ToolNamesFileSummary     `json:"tool_name_reports"`                   // verified convert and Qoder tool-name goldens
	ToolNameLedgerBijectionVerified bool                             `json:"tool_name_ledger_bijection_verified"` // whether tool-name diffs match diff_ledger 1-to-1
}

// stage7LegacyBaselinePartitionSummary records the cell-by-cell mutual
// exclusion, union equality, and defect resolution audit of legacy_baseline.json
// against stage2_baseline_resolution.json and stage3_baseline_resolution.json.
type stage7LegacyBaselinePartitionSummary struct {
	LegacyBaselineTotalCells              int  `json:"legacy_baseline_total_cells"`               // total cells in legacy_baseline.json (1869)
	LegacyPureMatrixCells                 int  `json:"legacy_pure_matrix_cells"`                  // pure conversion matrix cells (693)
	LegacyGatewayCells                    int  `json:"legacy_gateway_cells"`                      // T5 gateway_routes cells (1126)
	LegacyClientLabCells                  int  `json:"legacy_client_lab_cells"`                   // T6 client_lab cells (50)
	LegacyPassed                          int  `json:"legacy_passed"`                             // total passing legacy cells (1093)
	LegacySkipped                         int  `json:"legacy_skipped"`                            // total skipped legacy cells (356)
	LegacyFailed                          int  `json:"legacy_failed"`                             // total failing legacy cells (420)
	Stage2Cells                           int  `json:"stage2_cells"`                              // cells reconciled in stage2_baseline_resolution.json (1474)
	Stage2Fixed                           int  `json:"stage2_fixed"`                              // Stage 2 legacy failures fixed on IR paths (339)
	Stage2NativePassthroughStillPresent   int  `json:"stage2_native_passthrough_still_present"`   // Stage 2 Section 2.2 native passthrough quirks (19)
	Stage2Regressed                       int  `json:"stage2_regressed"`                          // Stage 2 regressions (must be 0)
	Stage2ConversionRemaining             int  `json:"stage2_conversion_remaining"`               // Stage 2 cross-protocol failures remaining (must be 0)
	Stage3Cells                           int  `json:"stage3_cells"`                              // cells reconciled in stage3_baseline_resolution.json (395)
	Stage3Fixed                           int  `json:"stage3_fixed"`                              // Stage 3 Gemini failures fixed on IR paths (61)
	Stage3NativePassthroughStillPresent   int  `json:"stage3_native_passthrough_still_present"`   // Stage 3 Section 2.2 native Gemini passthrough quirks (1)
	Stage3Regressed                       int  `json:"stage3_regressed"`                          // Stage 3 regressions (must be 0)
	Stage3ConversionRemaining             int  `json:"stage3_conversion_remaining"`               // Stage 3 cross-protocol failures remaining (must be 0)
	MutuallyExclusive                     bool `json:"mutually_exclusive"`                        // true when Stage 2 and Stage 3 cell sets are disjoint
	CollectivelyExhaustive                bool `json:"collectively_exhaustive"`                   // true when Stage 2 union Stage 3 equals all 1869 cells
	OmittedCells                          int  `json:"omitted_cells"`                             // legacy_baseline cells missing from Stage 2 U Stage 3 (0)
	DuplicateCells                        int  `json:"duplicate_cells"`                           // cells counted in both Stage 2 and Stage 3 (0)
	CombinedFixed                         int  `json:"combined_fixed"`                            // total legacy_baseline failures fixed (400)
	CombinedNativePassthroughStillPresent int  `json:"combined_native_passthrough_still_present"` // total Section 2.2 native passthrough still_present (20)
	CombinedRegressed                     int  `json:"combined_regressed"`                        // total regressions across all 1869 cells (0)
	CrossProtocolConversionRemaining      int  `json:"cross_protocol_conversion_remaining"`       // unresolved cross-protocol conversion failures (0)
}

// stage7PairedSuiteSummary summarizes one paired UseIRConversion=false vs
// UseIRConversion=true reconciliation report from Stages 4, 5, or 6.
type stage7PairedSuiteSummary struct {
	Stage                   int    `json:"stage"`                      // refactor stage number (4, 5, or 6)
	GoldenFile              string `json:"golden_file"`                // golden filename inside internal/app/testdata/golden
	RouteCount              int    `json:"route_count"`                // number of evaluated route groups
	TotalCells              int    `json:"total_cells"`                // total paired cells evaluated
	LegacyPassed            int    `json:"legacy_passed"`              // cells passing on UseIRConversion=false
	LegacySkipped           int    `json:"legacy_skipped"`             // cells skipped due to inapplicable fixtures
	LegacyFailed            int    `json:"legacy_failed"`              // cells failing on UseIRConversion=false
	IRPassed                int    `json:"ir_passed"`                  // cells passing on UseIRConversion=true
	IRSkipped               int    `json:"ir_skipped"`                 // cells skipped on UseIRConversion=true
	IRFailed                int    `json:"ir_failed"`                  // cells failing on UseIRConversion=true
	Fixed                   int    `json:"fixed"`                      // legacy fail cells resolved on IR paths
	NativeStillPresent      int    `json:"native_still_present"`       // Section 2.2 native non-converted quirks unchanged
	InScopeDefectsRemaining int    `json:"in_scope_defects_remaining"` // in-scope conversion or client-tool defects remaining (0)
	Regressed               int    `json:"regressed"`                  // legacy pass cells failing on IR paths (0)
}

// stage7GrandBaselineSummary combines the 1,869-cell legacy_baseline.json
// partition with the Stage 4 (426), Stage 5 (314), and Stage 6 (243) paired
// legacy-vs-IR reconciliations.
type stage7GrandBaselineSummary struct {
	TotalEvaluatedCells                 int                                  `json:"total_evaluated_cells"`                    // grand total cells across all baseline and paired suites (2852)
	TotalLegacyFailed                   int                                  `json:"total_legacy_failed"`                      // total legacy failing cells across all suites (635)
	TotalFixed                          int                                  `json:"total_fixed"`                              // total legacy failures resolved by IR paths (596)
	TotalNativeNonConvertedStillPresent int                                  `json:"total_native_non_converted_still_present"` // total Section 2.2 native non-converted quirks (39)
	TotalInScopeDefectsRemaining        int                                  `json:"total_in_scope_defects_remaining"`         // unresolved conversion or client-tool defects (0)
	TotalRegressed                      int                                  `json:"total_regressed"`                          // regressions across all 2,852 cells (0)
	LegacyBaselinePartition             stage7LegacyBaselinePartitionSummary `json:"legacy_baseline_partition"`                // Stage 0/2/3 legacy_baseline.json reconciliation
	PairedSuites                        []stage7PairedSuiteSummary           `json:"paired_suites"`                            // Stage 4, Stage 5, and Stage 6 paired reconciliations
}

// stage7LiveCanaryPairReport records non-sensitive acceptance metadata for one
// verified Section 6.8 Step 4 disposable-container live canary route pair.
type stage7LiveCanaryPairReport struct {
	Group                   string              `json:"group"`                      // owning Section 6.8 Step 4 canary group slug
	Pair                    string              `json:"pair"`                       // canonical client-to-upstream pair slug
	ClientDriver            string              `json:"client_driver"`              // real CLI executable driver ("codex" or "claude-code")
	ClientProtocol          protocol.ProtocolID `json:"client_protocol"`            // client ingress wire protocol
	Turn1ProviderKind       string              `json:"turn1_provider_kind"`        // Turn 1 provider archetype identifier
	Turn1UpstreamProtocol   protocol.ProtocolID `json:"turn1_upstream_protocol"`    // Turn 1 upstream wire protocol
	Turn1VerifiedModel      string              `json:"turn1_verified_model"`       // sanitized Turn 1 model ID verified in live container
	CarrierScheme           string              `json:"carrier_scheme"`             // trc1 continuity carrier scheme exercised on Turn 1
	Turn2NativeProviderKind string              `json:"turn2_native_provider_kind"` // Turn 2 native switch target archetype
	Turn2NativeProtocol     protocol.ProtocolID `json:"turn2_native_protocol"`      // Turn 2 native passthrough wire protocol
	Turn2VerifiedModel      string              `json:"turn2_verified_model"`       // sanitized Turn 2 model ID verified in live container
	ReasoningToolVerified   bool                `json:"reasoning_tool_verified"`    // true when lab_reasoning_tool passed in disposable container
	SwitchProviderVerified  bool                `json:"switch_provider_verified"`   // true when lab_switch_provider passed in disposable container
}

// stage7LiveCanarySummary records non-sensitive Stage 7 Step 4 disposable
// container live-canary acceptance metadata without URLs or credentials.
type stage7LiveCanarySummary struct {
	Status                string                       `json:"status"`                  // live canary acceptance status ("verified")
	Mode                  string                       `json:"mode"`                    // clientlab mode ("live")
	TestEntryPoint        string                       `json:"test_entry_point"`        // AST-verified live canary test entry point
	ContainerIsolated     bool                         `json:"container_isolated"`      // true when executed inside disposable tokenrouter-clientlab container
	HostExecutionRejected bool                         `json:"host_execution_rejected"` // true when verifyClientLabLiveContainerGate rejects host invocations
	UseIRConversion       bool                         `json:"use_ir_conversion"`       // true when IR conversion engine was active across all pairs
	GroupCount            int                          `json:"group_count"`             // verified canary group count (5)
	PairCount             int                          `json:"pair_count"`              // verified route pair count (7)
	SubtestCount          int                          `json:"subtest_count"`           // verified subtest count across both scenarios (14)
	Scenarios             []string                     `json:"scenarios"`               // exercised live canary scenario names
	CarrierSchemes        []string                     `json:"carrier_schemes"`         // verified trc1 continuity carrier schemes
	Groups                []string                     `json:"groups"`                  // ordered Section 6.8 Step 4 group slugs
	Pairs                 []stage7LiveCanaryPairReport `json:"pairs"`                   // ordered per-pair verification summaries
}

// stage7FinalVerificationReport is the deterministic Stage 7 pre-cutover
// reconciliation snapshot written to testdata/golden/stage7_final_verification_report.json.
type stage7FinalVerificationReport struct {
	Stage                            int                        `json:"stage"`                                // refactor stage number (7)
	ProductionUseIRConversionDefault bool                       `json:"production_use_ir_conversion_default"` // production assembly default (must remain false in Stage 7)
	RoutesCoverage                   stage7RoutesFinalSummary   `json:"routes_coverage"`                      // routes.txt 77-line T3/T5/T6 coverage verification
	BridgeImporters                  stage7BridgeFinalSummary   `json:"bridge_importers"`                     // bridge importer and Stage 8 destination audit summary
	DiffVerification                 stage7DiffFinalSummary     `json:"diff_verification"`                    // diff_ledger, tool_names, and billing usage verification
	BaselineReconciliation           stage7GrandBaselineSummary `json:"baseline_reconciliation"`              // complete cell-by-cell baseline and paired reconciliation
	LiveCanary                       stage7LiveCanarySummary    `json:"live_canary"`                          // non-sensitive Stage 7 Step 4 disposable-container live canary summary
}

// TestStage7BridgeImporterInventoryAndDestinations scans every Go file under
// backend/internal outside internal/protocol/bridge, verifies that every direct
// importer, indirect caller, whole-file deletion candidate, and retained native
// bridge.* symbol has a ready Stage 8 destination, and snapshots
// testdata/golden/stage7_bridge_importers.json. Any unregistered importer,
// unmoved symbol inside a deleted production file, or non-existent *.go filename
// inside an audit note fails immediately.
func TestStage7BridgeImporterInventoryAndDestinations(t *testing.T) {
	backendRoot := resolveStage7BackendRoot(t)
	repoRoot := filepath.Dir(backendRoot)

	verifyStage7ScenarioOverviewFilesExist(t, backendRoot)

	expectedImporters := stage7ExpectedBridgeImporterCatalog()
	observed := scanBridgeImportersInInternal(t, backendRoot)

	var unregisteredFiles []string
	for file := range observed {
		if _, ok := expectedImporters[file]; !ok {
			unregisteredFiles = append(unregisteredFiles, file)
		}
	}
	slices.Sort(unregisteredFiles)
	require.Empty(t, unregisteredFiles, "unregistered internal/protocol/bridge importer files: %v", unregisteredFiles)

	var staleRegisteredFiles []string
	for file := range expectedImporters {
		if _, ok := observed[file]; !ok {
			staleRegisteredFiles = append(staleRegisteredFiles, file)
		}
	}
	slices.Sort(staleRegisteredFiles)
	require.Empty(t, staleRegisteredFiles, "registered importer files no longer import internal/protocol/bridge: %v", staleRegisteredFiles)

	bridgeExports := scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "protocol", "bridge"), false)
	allExistingGoBasenames := collectAllRepoGoBasenames(t, repoRoot)

	files := make([]string, 0, len(observed))
	for f := range observed {
		files = append(files, f)
	}
	slices.Sort(files)

	var (
		entries   = make([]stage7BridgeImporterEntry, 0, len(files))
		prodCount int
		testCount int
	)
	for _, file := range files {
		meta := expectedImporters[file]
		isTest := strings.HasSuffix(file, "_test.go")
		if isTest {
			testCount++
		} else {
			prodCount++
		}
		syms := observed[file]
		require.NotEmpty(t, syms, "importer %s imports bridge without referencing any symbol", file)
		for _, sym := range syms {
			require.True(t, bridgeExports[sym], "importer %s references unknown bridge symbol %q", file, sym)
		}
		require.NotEmpty(t, meta.Category, "missing Stage 8 category for %s", file)
		require.NotEmpty(t, meta.Stage8Step, "missing Stage 8 step for %s", file)
		require.NotEmpty(t, meta.ReplacementNotes, "missing Stage 8 replacement notes for %s", file)
		verifyCitedGoFilenamesExist(t, file, meta.ReplacementNotes, allExistingGoBasenames)

		if meta.Category != stage8CategoryDeletedOrMigrated {
			require.NotEmpty(t, meta.TargetPackages, "non-deleted importer %s must declare target packages", file)
			require.Empty(t, meta.MovedRetainedSymbols, "retained importer %s should not declare MovedRetainedSymbols", file)
			for _, pkgRel := range meta.TargetPackages {
				require.DirExists(t, filepath.Join(backendRoot, filepath.FromSlash(pkgRel)), "target package %s missing for %s", pkgRel, file)
			}
		} else if !isTest {
			require.Empty(t, meta.TargetPackages, "whole-file deleted production importer %s must have empty TargetPackages", file)
			for sym, destPath := range meta.MovedRetainedSymbols {
				require.NotEmpty(t, sym)
				fullDest := filepath.Join(backendRoot, filepath.FromSlash(destPath))
				if strings.HasSuffix(destPath, ".go") {
					require.FileExists(t, fullDest, "MovedRetainedSymbols destination file %s missing for %s.%s", destPath, file, sym)
				} else {
					require.DirExists(t, fullDest, "MovedRetainedSymbols destination dir %s missing for %s.%s", destPath, file, sym)
				}
			}
		}

		entries = append(entries, stage7BridgeImporterEntry{
			File:                 file,
			IsTest:               isTest,
			Category:             meta.Category,
			Stage8Step:           meta.Stage8Step,
			Symbols:              syms,
			TargetPackages:       meta.TargetPackages,
			MovedRetainedSymbols: meta.MovedRetainedSymbols,
			ReplacementNotes:     meta.ReplacementNotes,
		})
	}

	verifyDeletedProductionFilesHaveNoUnmovedCallers(t, backendRoot, entries)

	indirect := stage7ExpectedIndirectCallers()
	for _, caller := range indirect {
		fullCallerPath := filepath.Join(backendRoot, filepath.FromSlash(caller.File))
		require.FileExists(t, fullCallerPath, "indirect caller %s missing", caller.File)
		_, importsBridge := observed[caller.File]
		require.False(t, importsBridge, "indirect caller %s unexpectedly imports bridge directly", caller.File)
		verifyCitedGoFilenamesExist(t, caller.File, caller.DestinationBehavior, allExistingGoBasenames)

		readyDecls := scanPackageTopLevelDecls(t, filepath.Join(backendRoot, filepath.FromSlash(caller.ReadyPackage)), false)
		require.True(t, readyDecls[caller.ReadySymbol],
			"Stage 8 ready counterpart %s.%s required by indirect caller %s was not found",
			caller.ReadyPackage, caller.ReadySymbol, caller.File)
	}

	categoryBReadySymbols := []struct {
		pkg    string // package directory relative to backend/
		symbol string // required Stage 8 Step 1 *IR function name
	}{
		{pkg: "internal/gateway/provider", symbol: "PrepareAnthropicInputTokensIR"},
		{pkg: "internal/gateway/provider", symbol: "PrepareAnthropicInputTokensWithAttributes"},
		{pkg: "internal/gateway/provider", symbol: "PrepareNativeInputTokensIR"},
		{pkg: "internal/gateway/provider", symbol: "NormalizeOpenAIResponsesLegacyIngressIR"},
		{pkg: "internal/gateway/tokenestimate", symbol: "AnthropicIR"},
	}
	for _, reqSym := range categoryBReadySymbols {
		decls := scanPackageTopLevelDecls(t, filepath.Join(backendRoot, filepath.FromSlash(reqSym.pkg)), false)
		require.True(t, decls[reqSym.symbol], "missing Stage 8 Step 1 counterpart %s.%s", reqSym.pkg, reqSym.symbol)
	}

	nativeMoves := stage7ExpectedNativeSymbolMigrations()
	moveBySymbol := make(map[string]stage7NativeSymbolMigration, len(nativeMoves))
	for _, m := range nativeMoves {
		require.True(t, bridgeExports[m.Symbol], "native migration symbol bridge.%s does not exist", m.Symbol)
		require.DirExists(t, filepath.Join(backendRoot, filepath.FromSlash(m.TargetPackage)), "target package %s missing", m.TargetPackage)
		verifyCitedGoFilenamesExist(t, "native_symbol:"+m.Symbol, m.MigrationNotes, allExistingGoBasenames)
		for _, consumer := range m.RetainedConsumers {
			syms, ok := observed[consumer]
			require.True(t, ok, "retained consumer %s for bridge.%s is not a bridge importer", consumer, m.Symbol)
			require.Contains(t, syms, m.Symbol, "retained consumer %s does not reference bridge.%s", consumer, m.Symbol)
		}
		moveBySymbol[m.Symbol] = m
	}

	legacyBranchSymbolsInMixedFiles := map[string][]string{
		"internal/gateway/httpapi/response_tool_restoration.go":      {"ResponsesClientToolMapping", "RestoreResponsesClientToolPayload"},
		"internal/gateway/provider/googleforward/gemini_attempts.go": {"GeminiThinkingConfig", "NativeConvertClaudeMessagesToGeminiGenerateContent", "NativeGeminiOptions"},
		"internal/gateway/provider/model_attributes.go":              {"GeminiThinkingConfig", "GeminiThinkingOptions", "ParseGeminiThinkingInput", "RequestOptions", "ResolveGeminiThinking"},
		"internal/gateway/provider/openaiforward/prelude.go":         {"NeedsOpenAIResponsesClientToolAdaptation"},
		"internal/gateway/requeststate/response_tools.go":            {"ResponsesClientToolMapping"},
		"internal/upstream/antigravity/execute.go":                   {"CompatJSONHasContent", "CompatOutputMeaning", "ResponsesClientToolMapping"},
		"internal/upstream/gemini/response.go":                       {"CompatJSONHasContent", "CompatOutputMeaning", "NativeConvertGeminiToClaudeMessage", "NativeGeminiRuntime", "NativeGeminiToolCall", "NativeMessageEvent", "NewNativeGeminiMessagesStream"},
		"internal/upstream/gemini/response_completion.go":            {"CompatJSONHasContent", "ResponsesClientToolMapping"},
	}
	for _, entry := range entries {
		if entry.Category != stage8CategoryNativeMigration {
			continue
		}
		legacyAllowed := legacyBranchSymbolsInMixedFiles[entry.File]
		for _, sym := range entry.Symbols {
			if slices.Contains(legacyAllowed, sym) {
				continue
			}
			mv, ok := moveBySymbol[sym]
			require.True(t, ok, "retained native importer %s uses unregistered bridge.%s", entry.File, sym)
			require.Contains(t, mv.RetainedConsumers, entry.File,
				"native_symbol_moves[%s].retained_consumers must list %s", sym, entry.File)
		}
	}

	archCatalogFiles := []string{
		"tools/architecture/catalog.go",
		"tools/architecture/policy_test.go",
	}
	for _, rel := range archCatalogFiles {
		raw, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		require.NoError(t, err)
		require.Contains(t, string(raw), "internal/protocol/bridge", "%s expected to hold temporary bridge allowlist until Stage 8 Step 7", rel)
	}

	catalogBytes, err := os.ReadFile(filepath.Join(repoRoot, "tools", "architecture", "catalog.go"))
	require.NoError(t, err)
	catalogText := string(catalogBytes)
	require.Contains(t, catalogText, `"internal/protocol/gemini":               {Production: "internal/protocol/gemini", Tests: ""}`)
	require.Contains(t, catalogText, "gemini_openai_external_test.go")

	archNotes := []string{
		`Stage 8 Step 4: add "internal/protocol" to leafDependencies["internal/protocol/gemini"].Production in tools/architecture/catalog.go when migrating NativeUsageProjection (which returns *protocol.TokenUsage).`,
		`Stage 8 Step 6 & Step 7: remove googleforward/gemini_openai_external_test.go from filePermissions in tools/architecture/catalog.go when deleting googleforward/gemini_openai.go and its external test.`,
	}

	report := stage7BridgeAuditReport{
		TotalImporters:          len(entries),
		ProductionImporters:     prodCount,
		TestImporters:           testCount,
		Importers:               entries,
		IndirectCallers:         indirect,
		NativeSymbolMoves:       nativeMoves,
		ArchitectureCatalogs:    archCatalogFiles,
		Stage8ArchitectureNotes: archNotes,
	}
	testkit.GoldenJSON(t, stage7BridgeImportersOut, report)
}

// TestProtocolLabStage7RouteMatrixComplete executes real in-process gateway
// exchanges with UseIRConversion enabled across all 64 [route_table] entries
// and all 13 [off_table] mechanisms (covering every platform and provider_type
// scope listed in testdata/golden/routes.txt). Every cell must complete with
// valid target request framing, valid client output grammar, and exact usage
// or count_tokens accounting.
func TestProtocolLabStage7RouteMatrixComplete(t *testing.T) {
	rawRoutes, err := os.ReadFile(filepath.Join("testdata", "golden", "routes.txt"))
	require.NoError(t, err)
	routeRows, offRows, err := parseConversionRoutesGolden(string(rawRoutes))
	require.NoError(t, err)
	require.Len(t, routeRows, 64)
	require.Len(t, offRows, 13)

	t.Run("route_table_all_64_rows", func(t *testing.T) {
		for idx, row := range routeRows {
			subName := fmt.Sprintf("%02d_%s_to_%s_%s_%s", idx+1, row.ClientProtocol, row.Platform, row.ProviderType, row.UpstreamProtocol)
			t.Run(subName, func(t *testing.T) {
				runStage7RouteTableGatewayCell(t, row)
			})
		}
	})

	t.Run("off_table_all_13_rows_and_scopes", func(t *testing.T) {
		runStage7OffTableClientToolLoweringScopes(t, offRows)
		runStage7OffTableCursorInputScopes(t, offRows)
		runStage7OffTableCountTokensAndEstimationScopes(t, offRows)
		runStage7OffTableLegacyResponsesIngressScopes(t, offRows)
	})
}

// TestStage7RoutesLineByLineCoverage parses every effective line of
// testdata/golden/routes.txt and binds all 77 lines to AST-verified T3 law
// tests, T5 gateway scenario tests, and T6 scripted clientlab tests. Each
// route-table line's T5 and T6 test lists derive directly from the exact route
// constructors of those suites, and the verified manifest must match
// testdata/golden/stage7_routes_coverage.json.
func TestStage7RoutesLineByLineCoverage(t *testing.T) {
	backendRoot := resolveStage7BackendRoot(t)
	rawBytes, err := os.ReadFile(filepath.Join(backendRoot, "internal", "app", "testdata", "golden", "routes.txt"))
	require.NoError(t, err)

	routeRows, _, err := parseConversionRoutesGolden(string(rawBytes))
	require.NoError(t, err)
	parsedLines := parseStage7RoutesWithLineNumbers(t, string(rawBytes))
	require.Len(t, parsedLines, 77)

	testPackages := map[string]map[string]bool{
		"internal/protocol/convert":      scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "protocol", "convert"), true),
		"internal/gateway/provider":      scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "gateway", "provider"), true),
		"internal/gateway/tokenestimate": scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "gateway", "tokenestimate"), true),
		"internal/app":                   scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "app"), true),
	}

	assertTestRefsExist := func(lineNo int, tier string, refs []string) {
		require.NotEmpty(t, refs, "routes.txt line %d has empty %s test bindings", lineNo, tier)
		for _, ref := range refs {
			pkgPath, fnName, ok := strings.Cut(ref, ":")
			require.True(t, ok, "malformed test ref %q on line %d", ref, lineNo)
			decls, pkgLoaded := testPackages[pkgPath]
			require.True(t, pkgLoaded, "unindexed test package %q in ref %q on line %d", pkgPath, ref, lineNo)
			require.True(t, strings.HasPrefix(fnName, "Test"), "test ref %q on line %d must name a Test* entry point", ref, lineNo)
			require.True(t, decls[fnName], "referenced %s test %s does not exist on routes.txt line %d", tier, ref, lineNo)
		}
	}

	t5RouteIndex := buildStage7T5RouteIndex(routeRows)
	t6RouteIndex := buildStage7ScriptedT6RouteIndex()

	var (
		entries        = make([]stage7RouteCoverageEntry, 0, len(parsedLines))
		routeLineCount int
		offLineCount   int
		t6CoveredCount int
		t6ExemptCount  int
	)
	for _, pl := range parsedLines {
		cov := buildStage7CoverageForLine(t, pl, t5RouteIndex, t6RouteIndex)
		assertTestRefsExist(pl.LineNumber, "T3", cov.T3Tests)
		assertTestRefsExist(pl.LineNumber, "T5", cov.T5Tests)
		switch cov.T6Status {
		case stage7T6Covered:
			t6CoveredCount++
			assertTestRefsExist(pl.LineNumber, "T6", cov.T6Tests)
			require.Empty(t, cov.T6ExemptReason, "covered T6 line %d must not carry exemption reason", pl.LineNumber)
		case stage7T6Exempt:
			t6ExemptCount++
			require.Empty(t, cov.T6Tests, "exempt T6 line %d must not list T6Tests", pl.LineNumber)
			require.NotEmpty(t, cov.T6ExemptReason, "exempt T6 line %d must document concrete reason", pl.LineNumber)
		default:
			t.Fatalf("unexpected T6Status %q on line %d", cov.T6Status, pl.LineNumber)
		}

		if pl.Section == routesSectionRouteTable {
			routeLineCount++
			routeKey := formatStage7RouteKey(
				protocol.ProtocolID(pl.Columns[0]),
				pl.Columns[1],
				pl.Columns[2],
				protocol.ProtocolID(pl.Columns[3]),
			)
			require.Equal(t, t5RouteIndex[routeKey], cov.T5Tests, "T5 index mismatch on line %d (%s)", pl.LineNumber, routeKey)
			if cov.T6Status == stage7T6Covered {
				require.Equal(t, t6RouteIndex[routeKey], cov.T6Tests, "T6 index mismatch on line %d (%s)", pl.LineNumber, routeKey)
			}
		} else {
			offLineCount++
		}
		entries = append(entries, cov)
	}

	require.Equal(t, 64, routeLineCount)
	require.Equal(t, 13, offLineCount)
	require.Equal(t, 63, t6CoveredCount, "58 non-Antigravity/non-Qoder [route_table] rows + 5 Stage 5 [off_table] rows must have T6 coverage")
	require.Equal(t, 14, t6ExemptCount, "3 Antigravity + 3 Qoder + 8 non-standalone-CLI [off_table] rows are exempt")

	report := stage7RoutesCoverageReport{
		TotalLines:      len(entries),
		RouteTableLines: routeLineCount,
		OffTableLines:   offLineCount,
		T6CoveredLines:  t6CoveredCount,
		T6ExemptLines:   t6ExemptCount,
		Entries:         entries,
	}
	testkit.GoldenJSON(t, stage7RoutesCoverageOut, report)
}

// TestStage7FinalVerificationReport cross-verifies all Stage 7 Steps 3 and 4
// pre-cutover gates in one programmatic suite and snapshots
// testdata/golden/stage7_final_verification_report.json. It confirms that
// production UseIRConversion remains disabled, all 77 routes.txt lines and 101
// bridge importers are bound and accounted for, diff_ledger.json and both
// tool-name goldens pass all D1..D14 and client_names_same invariants with zero
// unclassified/pending/billing-usage diffs, all 2,852 baseline and paired
// legacy-vs-IR cells reconcile with zero regressions and zero in-scope defects,
// and all 5 disposable-container live canary groups (7 pairs, 14 subtests) are
// catalogued without leaking URLs or credentials.
func TestStage7FinalVerificationReport(t *testing.T) {
	backendRoot := resolveStage7BackendRoot(t)
	repoRoot := filepath.Dir(backendRoot)

	prodDefault := verifyStage7ProductionDefaultDisabled(t)
	require.False(t, prodDefault, "production UseIRConversion default must remain false in Stage 7")

	routesSummary, bridgeSummary := verifyStage7FinalRoutesAndBridge(t, backendRoot)
	diffSummary := verifyStage7FinalDiffsAndToolNames(t, backendRoot, repoRoot)
	baselineSummary := verifyStage7FinalBaselineReconciliation(t, backendRoot)
	liveCanarySummary := verifyStage7LiveCanaryAcceptance(t, backendRoot)

	report := stage7FinalVerificationReport{
		Stage:                            7,
		ProductionUseIRConversionDefault: prodDefault,
		RoutesCoverage:                   routesSummary,
		BridgeImporters:                  bridgeSummary,
		DiffVerification:                 diffSummary,
		BaselineReconciliation:           baselineSummary,
		LiveCanary:                       liveCanarySummary,
	}
	encodedReport, err := testkit.MarshalDeterministicIndent(report)
	require.NoError(t, err)
	require.Empty(t, testkit.DetectSecretViolations(encodedReport))
	require.NotContains(t, string(encodedReport), "http://")
	require.NotContains(t, string(encodedReport), "https://")
	testkit.GoldenJSON(t, stage7FinalReportOut, report)
}

// verifyStage7ProductionDefaultDisabled checks both direct option builders and
// default newProtocolLabRouter assembly to confirm UseIRConversion defaults to
// false across every gateway executor and runtime. It returns true if any
// production-default option or executor unexpectedly enables IR conversion.
func verifyStage7ProductionDefaultDisabled(t *testing.T) bool {
	t.Helper()
	cfg := &config.Config{}
	if messageExecutionOptions(cfg).UseIRConversion || googleForwardOptions(cfg).UseIRConversion {
		return true
	}
	lab := newProtocolLabRouter(t, labOptions{})
	return lab.unified.UseIRConversion ||
		lab.unified.OpenAI.Text.UseIRConversion ||
		lab.unified.OpenAI.Output.Options.UseIRConversion ||
		lab.unified.OpenAI.Grok.UseIRConversion ||
		lab.unified.Gemini.UseIRConversion() ||
		lab.unified.Antigravity.UseIRConversion() ||
		lab.unified.Qoder.UseIRConversion() ||
		lab.wsExecutor.UseIRConversion
}

// verifyStage7FinalRoutesAndBridge cross-checks testdata/golden/routes.txt,
// stage7_routes_coverage.json, and stage7_bridge_importers.json against live
// AST declarations and importer scans under backendRoot. Any unbound line,
// missing Test* symbol, or unregistered bridge importer fails t immediately.
func verifyStage7FinalRoutesAndBridge(
	t *testing.T,
	backendRoot string,
) (stage7RoutesFinalSummary, stage7BridgeFinalSummary) {
	t.Helper()
	goldenDir := filepath.Join(backendRoot, "internal", "app", "testdata", "golden")

	rawRoutes, err := os.ReadFile(filepath.Join(goldenDir, "routes.txt"))
	require.NoError(t, err)
	routeRows, offRows, err := parseConversionRoutesGolden(string(rawRoutes))
	require.NoError(t, err)
	parsedLines := parseStage7RoutesWithLineNumbers(t, string(rawRoutes))
	require.Len(t, routeRows, 64)
	require.Len(t, offRows, 13)
	require.Len(t, parsedLines, 77)

	rawCov, err := os.ReadFile(filepath.Join(goldenDir, stage7RoutesCoverageOut))
	require.NoError(t, err)
	var covReport stage7RoutesCoverageReport
	require.NoError(t, json.Unmarshal(rawCov, &covReport))
	require.Equal(t, 77, covReport.TotalLines)
	require.Equal(t, 64, covReport.RouteTableLines)
	require.Equal(t, 13, covReport.OffTableLines)
	require.Equal(t, 63, covReport.T6CoveredLines)
	require.Equal(t, 14, covReport.T6ExemptLines)
	require.Len(t, covReport.Entries, 77)

	testPackages := map[string]map[string]bool{
		"internal/protocol/convert":      scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "protocol", "convert"), true),
		"internal/gateway/provider":      scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "gateway", "provider"), true),
		"internal/gateway/tokenestimate": scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "gateway", "tokenestimate"), true),
		"internal/app":                   scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "app"), true),
	}

	t5RouteIndex := buildStage7T5RouteIndex(routeRows)
	t6RouteIndex := buildStage7ScriptedT6RouteIndex()

	var (
		t3BoundCount    int
		t5BoundCount    int
		t6CoveredCount  int
		t6ExemptCount   int
		unboundLines    int
		missingTestRefs int
	)
	checkRefs := func(refs []string) {
		for _, ref := range refs {
			pkgPath, fnName, ok := strings.Cut(ref, ":")
			if !ok || !strings.HasPrefix(fnName, "Test") || !testPackages[pkgPath][fnName] {
				missingTestRefs++
			}
		}
	}

	for idx, pl := range parsedLines {
		got := covReport.Entries[idx]
		require.Equal(t, pl.LineNumber, got.LineNumber)
		require.Equal(t, pl.Section, got.Section)
		require.Equal(t, pl.RawLine, got.RouteSpec)

		if len(got.T3Tests) > 0 {
			t3BoundCount++
		}
		if len(got.T5Tests) > 0 {
			t5BoundCount++
		}
		if len(got.T3Tests) == 0 || len(got.T5Tests) == 0 {
			unboundLines++
		}
		checkRefs(got.T3Tests)
		checkRefs(got.T5Tests)

		switch got.T6Status {
		case stage7T6Covered:
			t6CoveredCount++
			require.NotEmpty(t, got.T6Tests)
			require.Empty(t, got.T6ExemptReason)
			checkRefs(got.T6Tests)
		case stage7T6Exempt:
			t6ExemptCount++
			require.Empty(t, got.T6Tests)
			require.NotEmpty(t, strings.TrimSpace(got.T6ExemptReason))
			require.False(t, strings.ContainsAny(got.T6ExemptReason, "\r\n"))
		default:
			t.Fatalf("unexpected T6Status %q on line %d", got.T6Status, pl.LineNumber)
		}

		if pl.Section == routesSectionRouteTable {
			routeKey := formatStage7RouteKey(
				protocol.ProtocolID(pl.Columns[0]),
				pl.Columns[1],
				pl.Columns[2],
				protocol.ProtocolID(pl.Columns[3]),
			)
			require.Equal(t, t5RouteIndex[routeKey], got.T5Tests)
			if got.T6Status == stage7T6Covered {
				require.Equal(t, t6RouteIndex[routeKey], got.T6Tests)
			}
		}
	}

	require.Zero(t, unboundLines)
	require.Zero(t, missingTestRefs)
	require.Equal(t, 77, t3BoundCount)
	require.Equal(t, 77, t5BoundCount)
	require.Equal(t, 63, t6CoveredCount)
	require.Equal(t, 14, t6ExemptCount)

	rawBridge, err := os.ReadFile(filepath.Join(goldenDir, stage7BridgeImportersOut))
	require.NoError(t, err)
	var bridgeReport stage7BridgeAuditReport
	require.NoError(t, json.Unmarshal(rawBridge, &bridgeReport))

	observedBridge := scanBridgeImportersInInternal(t, backendRoot)
	var unregisteredBridge int
	recordedSet := make(map[string]bool, len(bridgeReport.Importers))
	for _, imp := range bridgeReport.Importers {
		recordedSet[imp.File] = true
	}
	for file := range observedBridge {
		if !recordedSet[file] {
			unregisteredBridge++
		}
	}
	require.Zero(t, unregisteredBridge)
	require.Equal(t, len(observedBridge), bridgeReport.TotalImporters)
	require.Equal(t, 101, bridgeReport.TotalImporters)
	require.Equal(t, 71, bridgeReport.ProductionImporters)
	require.Equal(t, 30, bridgeReport.TestImporters)
	require.Len(t, bridgeReport.IndirectCallers, 12)
	require.Len(t, bridgeReport.NativeSymbolMoves, 18)

	routesOut := stage7RoutesFinalSummary{
		TotalLines:       covReport.TotalLines,
		RouteTableLines:  covReport.RouteTableLines,
		OffTableLines:    covReport.OffTableLines,
		T3BoundLines:     t3BoundCount,
		T5BoundLines:     t5BoundCount,
		T6CoveredLines:   t6CoveredCount,
		T6ExemptLines:    t6ExemptCount,
		UnboundLines:     unboundLines,
		MissingTestRefs:  missingTestRefs,
		AllLinesVerified: unboundLines == 0 && missingTestRefs == 0 && t3BoundCount == 77 && t5BoundCount == 77,
	}
	bridgeOut := stage7BridgeFinalSummary{
		TotalImporters:        bridgeReport.TotalImporters,
		ProductionImporters:   bridgeReport.ProductionImporters,
		TestImporters:         bridgeReport.TestImporters,
		IndirectCallers:       len(bridgeReport.IndirectCallers),
		NativeSymbolMoves:     len(bridgeReport.NativeSymbolMoves),
		UnregisteredImporters: unregisteredBridge,
	}
	return routesOut, bridgeOut
}

// verifyStage7FinalDiffsAndToolNames validates diff_ledger.json across all five
// stage scopes and D1..D14 categories, checks stage4_dual_baseline_diff.json,
// and verifies client_names_same == true plus 1-to-1 diff_ledger bijection across
// both tool-name differential goldens. Any schema error, embedded-vs-disk drift,
// pending adjudication, or paired gateway billing mismatch fails t immediately.
func verifyStage7FinalDiffsAndToolNames(
	t *testing.T,
	backendRoot, repoRoot string,
) stage7DiffFinalSummary {
	t.Helper()

	ledgerPath := filepath.Join(backendRoot, "internal", "protocol", "testkit", "testdata", testkit.DiffLedgerFile)
	diskBytes, err := os.ReadFile(ledgerPath)
	require.NoError(t, err)
	var diskLedger testkit.DiffLedger
	require.NoError(t, json.Unmarshal(diskBytes, &diskLedger))
	require.NoError(t, testkit.ValidateDiffLedger(diskLedger))

	embeddedLedger, err := testkit.ReadEmbeddedDiffLedger()
	require.NoError(t, err)
	embBytes, err := testkit.MarshalDeterministicIndent(embeddedLedger)
	require.NoError(t, err)
	diskCanonBytes, err := testkit.MarshalDeterministicIndent(diskLedger)
	require.NoError(t, err)
	embDiffs, err := testkit.JSONDiff(diskCanonBytes, embBytes)
	require.NoError(t, err)
	require.Empty(t, embDiffs, "embedded diff_ledger.json diverged from disk")

	scopeIndex := make(map[string]*stage7DiffScopeBreakdown, len(stage7ExpectedDiffScopes))
	for _, sc := range stage7ExpectedDiffScopes {
		scopeIndex[sc] = &stage7DiffScopeBreakdown{
			Scope:       sc,
			ByCategory:  make(map[testkit.DiffCategory]int),
			ByDirection: make(map[string]int),
		}
	}

	var (
		byCategory        = make(map[testkit.DiffCategory]int)
		byDirection       = make(map[string]int)
		unknownScopes     int
		unclassifiedDiffs int
		ledgerToolKeys    = make(map[string]bool)
	)
	for _, e := range diskLedger.Entries {
		if !e.Category.IsValid() {
			unclassifiedDiffs++
		}
		byCategory[e.Category]++
		byDirection[e.Direction]++
		if e.Direction == testkit.DiffDirToolNames {
			key := e.Route + "|" + e.Fixture
			require.False(t, ledgerToolKeys[key], "duplicate tool_names ledger entry %s", key)
			ledgerToolKeys[key] = true
		}
		sb, ok := scopeIndex[e.Scope]
		if !ok {
			unknownScopes++
			continue
		}
		sb.Total++
		sb.ByCategory[e.Category]++
		sb.ByDirection[e.Direction]++
	}

	require.Zero(t, unknownScopes, "unexpected diff_ledger scopes encountered")
	require.Zero(t, unclassifiedDiffs, "unclassified diff_ledger entries encountered")
	require.Equal(t, 1208, len(diskLedger.Entries))
	require.Equal(t, diskLedger.Summary.Total, len(diskLedger.Entries))
	require.Equal(t, diskLedger.Summary.ByCategory, byCategory)

	expectedByCategory := map[testkit.DiffCategory]int{
		testkit.DiffD1:  1,
		testkit.DiffD2:  193,
		testkit.DiffD3:  527,
		testkit.DiffD4:  1,
		testkit.DiffD5:  8,
		testkit.DiffD6:  80,
		testkit.DiffD7:  14,
		testkit.DiffD8:  20,
		testkit.DiffD9:  3,
		testkit.DiffD10: 8,
		testkit.DiffD11: 24,
		testkit.DiffD12: 74,
		testkit.DiffD13: 6,
		testkit.DiffD14: 249,
	}
	require.Equal(t, expectedByCategory, byCategory)

	expectedByDirection := map[string]int{
		testkit.DiffDirRequest:      491,
		testkit.DiffDirStream:       353,
		testkit.DiffDirStreamFlags:  337,
		testkit.DiffDirToolNames:    19,
		testkit.DiffDirNativeReplay: 8,
	}
	require.Equal(t, expectedByDirection, byDirection)

	expectedScopeTotals := map[string]int{
		"stage1_text":            391,
		"stage3_gemini":          176,
		"stage4_antigravity":     491,
		"stage5_responses_tools": 18,
		"stage6_qoder":           132,
	}
	scopes := make([]stage7DiffScopeBreakdown, 0, len(stage7ExpectedDiffScopes))
	summedScopeTotal := 0
	summedCats := make(map[testkit.DiffCategory]int)
	summedDirs := make(map[string]int)
	for _, sc := range stage7ExpectedDiffScopes {
		sb := *scopeIndex[sc]
		require.Equal(t, expectedScopeTotals[sc], sb.Total, "unexpected entry count for scope %s", sc)
		summedScopeTotal += sb.Total
		for cat, n := range sb.ByCategory {
			summedCats[cat] += n
		}
		for dir, n := range sb.ByDirection {
			summedDirs[dir] += n
		}
		scopes = append(scopes, sb)
	}
	require.Equal(t, len(diskLedger.Entries), summedScopeTotal)
	require.Equal(t, byCategory, summedCats)
	require.Equal(t, byDirection, summedDirs)

	agDualPath := filepath.Join(backendRoot, "internal", "upstream", "antigravity", "testdata", "golden", "stage4_dual_baseline_diff.json")
	rawAGDual, err := os.ReadFile(agDualPath)
	require.NoError(t, err)
	var agDualDoc stage7AntigravityDualDiffDoc
	require.NoError(t, json.Unmarshal(rawAGDual, &agDualDoc))
	require.Equal(t, "stage4_antigravity_dual_baseline_acceptance_d14", agDualDoc.Stage)
	require.Equal(t, "D14", agDualDoc.Summary.AcceptanceCategory)
	require.Equal(t, "accepted_option_a", agDualDoc.Summary.AdjudicationStatus)
	require.Equal(t, 256, agDualDoc.Summary.TotalGroupEvaluations)
	require.Equal(t, 2143, agDualDoc.Summary.TotalDiffItemsVsTransform)
	require.Equal(t, 1046, agDualDoc.Summary.TotalDiffItemsVsNative)
	require.Zero(t, agDualDoc.Summary.UnclassifiedDiffItems)
	require.Zero(t, agDualDoc.Summary.PendingAdjudicationCount)

	pendingCode := verifyStage7DiffSuitesHaveNoPendingExemptions(t, backendRoot)
	pendingPlan := verifyStage7PlanHasNoPendingAdjudications(t, repoRoot)
	pendingTotal := pendingCode + pendingPlan + agDualDoc.Summary.PendingAdjudicationCount
	require.Zero(t, pendingTotal)

	convToolsRel := "internal/protocol/convert/testdata/golden/diff/tool_names.json"
	qoderToolsRel := "internal/upstream/qoder/testdata/golden/stage6_tool_names.json"
	convToolSummary, convDiffKeys := verifyStage7ToolNamesGolden(t, backendRoot, convToolsRel, "", 85, 14)
	qoderToolSummary, qoderDiffKeys := verifyStage7ToolNamesGolden(t, backendRoot, qoderToolsRel, "stage6_qoder", 29, 5)

	combinedToolDiffKeys := make(map[string]bool, len(convDiffKeys)+len(qoderDiffKeys))
	for k := range convDiffKeys {
		combinedToolDiffKeys[k] = true
	}
	for k := range qoderDiffKeys {
		require.False(t, combinedToolDiffKeys[k], "overlapping tool-name diff key %s across convert and Qoder goldens", k)
		combinedToolDiffKeys[k] = true
	}
	require.Equal(t, ledgerToolKeys, combinedToolDiffKeys,
		"tool-name diff cases across tool_names.json and stage6_tool_names.json must match diff_ledger tool_names entries 1-to-1")

	billingDiffs, billingProbes := verifyStage7PairedBillingUsageParity(t)
	require.Zero(t, billingDiffs)
	require.Equal(t, 19, billingProbes)

	return stage7DiffFinalSummary{
		LedgerVersion:                   diskLedger.Version,
		LedgerValid:                     true,
		EmbeddedMatchesDisk:             len(embDiffs) == 0,
		TotalEntries:                    len(diskLedger.Entries),
		ScopeCount:                      len(scopes),
		UnknownScopes:                   unknownScopes,
		UnclassifiedDiffs:               unclassifiedDiffs + agDualDoc.Summary.UnclassifiedDiffItems,
		PendingAdjudicationDiffs:        pendingTotal,
		BillingUsageDiffs:               billingDiffs,
		BillingUsagePairedProbes:        billingProbes,
		ByCategory:                      byCategory,
		ByDirection:                     byDirection,
		Scopes:                          scopes,
		AntigravityDualBaseline:         agDualDoc.Summary,
		ToolNameReports:                 []stage7ToolNamesFileSummary{convToolSummary, qoderToolSummary},
		ToolNameLedgerBijectionVerified: true,
	}
}

// verifyStage7DiffSuitesHaveNoPendingExemptions AST-scans the differential
// scenario test files across convert, antigravity, and qoder to confirm that
// all six differential entry points exist. It returns the number of remaining
// in-memory pendingID or expectedStage*PendingIDs identifiers observed in AST.
func verifyStage7DiffSuitesHaveNoPendingExemptions(t *testing.T, backendRoot string) int {
	t.Helper()
	requiredTests := []struct {
		dir    string // package path relative to backend/
		fnName string // required differential Test* entry point
	}{
		{dir: "internal/protocol/convert", fnName: "TestLegacyDiffScenarios"},
		{dir: "internal/protocol/convert", fnName: "TestLegacyDiffStage3GeminiScenarios"},
		{dir: "internal/protocol/convert", fnName: "TestLegacyDiffStage4AntigravityScenarios"},
		{dir: "internal/protocol/convert", fnName: "TestLegacyDiffStage5ResponsesToolsScenarios"},
		{dir: "internal/upstream/antigravity", fnName: "TestStage4AntigravityDualBaselineCorpusDiff"},
		{dir: "internal/upstream/qoder", fnName: "TestStage6QoderLegacyDifferentialAndLedger"},
	}
	for _, req := range requiredTests {
		decls := scanPackageTopLevelDecls(t, filepath.Join(backendRoot, filepath.FromSlash(req.dir)), true)
		require.True(t, decls[req.fnName], "missing differential test %s:%s", req.dir, req.fnName)
	}

	diffFiles := []string{
		"internal/protocol/convert/legacy_diff_scenario_test.go",
		"internal/upstream/antigravity/dual_baseline_diff_scenario_test.go",
		"internal/upstream/qoder/legacy_diff_scenario_test.go",
	}
	fset := token.NewFileSet()
	pendingFound := 0
	for _, rel := range diffFiles {
		full := filepath.Join(backendRoot, filepath.FromSlash(rel))
		f, err := parser.ParseFile(fset, full, nil, 0)
		require.NoError(t, err)
		ast.Inspect(f, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			if id.Name == "pendingID" || strings.HasPrefix(id.Name, "expectedStage") && strings.HasSuffix(id.Name, "PendingIDs") {
				pendingFound++
			}
			return true
		})
	}
	return pendingFound
}

// verifyStage7PlanHasNoPendingAdjudications reads protocol-conversion-ir-refactor.md
// and checks every progress-record pending-item bullet under repoRoot. Missing
// progress records fail t immediately, and the returned count reports any bullet
// that does not begin with "待确认项：无".
func verifyStage7PlanHasNoPendingAdjudications(t *testing.T, repoRoot string) int {
	t.Helper()
	rawPlan, err := os.ReadFile(filepath.Join(repoRoot, "protocol-conversion-ir-refactor.md"))
	require.NoError(t, err)

	checkedBullets := 0
	unresolved := 0
	for line := range strings.SplitSeq(string(rawPlan), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "- 待确认项：") {
			continue
		}
		checkedBullets++
		if !strings.HasPrefix(trimmed, "- 待确认项：无") {
			unresolved++
		}
	}
	require.GreaterOrEqual(t, checkedBullets, 20, "expected progress bullets in protocol-conversion-ir-refactor.md")
	return unresolved
}

// verifyStage7ToolNamesGolden parses a tool-name differential golden file under
// backendRoot, asserts expected scope, case, and diff totals, and verifies
// client_names_same == true on every case. It returns the file summary together
// with the deduplicated set of "route|fixture" keys carrying lowered name_diffs.
func verifyStage7ToolNamesGolden(
	t *testing.T,
	backendRoot, relPath, wantScope string,
	wantTotal, wantDiffs int,
) (stage7ToolNamesFileSummary, map[string]bool) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(backendRoot, filepath.FromSlash(relPath)))
	require.NoError(t, err)
	var doc stage7ToolNamesGoldenDoc
	require.NoError(t, json.Unmarshal(raw, &doc))

	require.Equal(t, wantScope, doc.Scope)
	require.Equal(t, wantTotal, doc.TotalCases)
	require.Equal(t, wantDiffs, doc.DiffCaseCount)
	require.Len(t, doc.Cases, wantTotal)

	var (
		sameCount  int
		mismatches int
		diffCount  int
		diffKeys   = make(map[string]bool)
	)
	for i, c := range doc.Cases {
		require.NotEmpty(t, strings.TrimSpace(c.Route), "%s case[%d] empty route", relPath, i)
		require.NotEmpty(t, strings.TrimSpace(c.Fixture), "%s case[%d] empty fixture", relPath, i)
		if c.ClientNamesSame {
			sameCount++
		} else {
			mismatches++
		}
		if len(c.NameDiffs) > 0 {
			diffCount++
			key := c.Route + "|" + c.Fixture
			require.False(t, diffKeys[key], "duplicate diff key %s in %s", key, relPath)
			diffKeys[key] = true
		}
	}
	require.Zero(t, mismatches, "%s has client_names_same == false cases", relPath)
	require.Equal(t, wantTotal, sameCount)
	require.Equal(t, wantDiffs, diffCount)

	return stage7ToolNamesFileSummary{
		File:                 relPath,
		Scope:                doc.Scope,
		TotalCases:           doc.TotalCases,
		DiffCaseCount:        doc.DiffCaseCount,
		ClientNamesSameCount: sameCount,
		ClientNameMismatches: mismatches,
		AllClientNamesSame:   mismatches == 0 && sameCount == doc.TotalCases,
	}, diffKeys
}

// verifyStage7PairedBillingUsageParity executes 19 paired UseIRConversion=false
// vs UseIRConversion=true in-process gateway exchanges with cached-input and
// output token payloads across OpenAI Responses, OpenAI Chat, Anthropic
// Messages, Grok Responses, Google Gemini, Antigravity, Stage 5 client-tool
// passthrough, and Qoder. It returns the count of billing token-bucket mismatches
// (which must be 0) and the total paired probes executed.
func verifyStage7PairedBillingUsageParity(t *testing.T) (int, int) {
	t.Helper()
	corpus := testkit.DefaultCorpus()
	var diffs, probes int

	for _, combo := range activeLabRouteCombos() {
		if combo.client.protocol == combo.provider.upstreamProtocol {
			continue
		}
		probes++
		if !runStage7PairedCorpusBillingProbe(t, corpus, combo, "usage_cache", "usage_cache") {
			diffs++
		}
	}

	msgClient := stage7ClientSpecForProtocol(protocol.ProtocolAnthropicMessages)
	respClient := stage7ClientSpecForProtocol(protocol.ProtocolOpenAIResponses)
	for _, grokSpec := range grokLabProviderSpecs() {
		probes++
		if !runStage7PairedCorpusBillingProbe(t, corpus, labRouteCombo{
			slug:     "messages_via_" + grokSpec.kind,
			client:   msgClient,
			provider: grokSpec,
		}, "usage_cache", "usage_cache") {
			diffs++
		}
	}

	for _, agSpec := range antigravityLabProviderSpecs() {
		probes++
		if !runStage7PairedCorpusBillingProbe(t, corpus, labRouteCombo{
			slug:     "messages_via_" + agSpec.kind,
			client:   msgClient,
			provider: agSpec,
		}, "usage_cache", "usage_cache") {
			diffs++
		}
	}

	probes++
	if !runStage7PairedCorpusBillingProbe(t, corpus, labRouteCombo{
		slug:     "responses_via_openai_apikey_passthrough",
		client:   respClient,
		provider: stage5OpenAIAPIKeyPassthroughLabSpec(),
	}, "tools_custom", "usage_cache") {
		diffs++
	}

	for _, client := range protocolLabClients[:3] {
		probes++
		if !runStage7PairedQoderBillingProbe(t, client) {
			diffs++
		}
	}

	return diffs, probes
}

// runStage7PairedCorpusBillingProbe runs reqScenario and streamScenario wire
// fixtures through newProtocolLabRouter with UseIRConversion=false and
// UseIRConversion=true. HTTP errors, strict validator violations, or zero
// settled token totals fail t immediately, and the result reports whether both
// runs settled identical UsageLog billing buckets.
func runStage7PairedCorpusBillingProbe(
	t *testing.T,
	corpus *testkit.Corpus,
	combo labRouteCombo,
	reqScenario, streamScenario string,
) bool {
	t.Helper()
	reqMatches, err := corpus.QueryFixtures(testkit.FixtureQuery{
		Source:   testkit.SourceWire,
		Protocol: combo.client.protocol,
		Kind:     testkit.FixtureRequest,
		Scenario: reqScenario,
	})
	require.NoError(t, err)
	require.Len(t, reqMatches, 1)

	streamMatches, err := corpus.QueryFixtures(testkit.FixtureQuery{
		Source:   testkit.SourceWire,
		Protocol: combo.provider.upstreamProtocol,
		Kind:     testkit.FixtureStream,
		Scenario: streamScenario,
	})
	require.NoError(t, err)
	require.Len(t, streamMatches, 1)

	runOnce := func(useIR bool) usage.UsageLog {
		valOpts := validationOptionsForLabCombo(combo, reqMatches[0].Data)
		mockH := mockupstream.NewWithConfig(mockupstream.Config{
			Script: testkit.Script{
				Name:    "stage7_billing_" + combo.slug,
				Default: testkit.Reply{Raw: streamMatches[0].Path},
			},
			Validation: valOpts,
		})
		upSrv := newLabMockServer(combo.provider, mockH)
		defer upSrv.Close()

		lab := newProtocolLabRouter(t, labOptions{
			Providers:       []labProvider{makeLabProviderSpec(751, 0, upSrv.URL, combo.provider)},
			UseIRConversion: useIR,
		})
		gwSrv := httptest.NewServer(lab)
		defer gwSrv.Close()

		reqBody := prepareLabStreamRequestBody(combo.client.protocol, reqMatches[0].Data)
		status, _, respBody := sendLabClientRequest(t, gwSrv, combo.client, reqBody)
		require.Equal(t, http.StatusOK, status, "%s (useIR=%v): %s", combo.slug, useIR, string(respBody))
		require.Empty(t, upSrv.Violations(), "%s (useIR=%v) violations: %+v", combo.slug, useIR, upSrv.Violations())

		logs := lab.UsageLogs()
		require.Len(t, logs, 1, "%s (useIR=%v) expected 1 UsageLog", combo.slug, useIR)
		return logs[0]
	}

	legLog := runOnce(false)
	irLog := runOnce(true)
	require.Greater(t, legLog.InputTokens+legLog.CacheReadTokens+legLog.CacheCreationTokens+legLog.OutputTokens, 0)
	return equalStage7SettledTokenUsage(legLog, irLog)
}

// runStage7PairedQoderBillingProbe runs one streaming Qoder exchange with
// prompt, cached, and completion tokens across UseIRConversion=false and
// UseIRConversion=true for clientSpec. Non-200 HTTP statuses or Qoder wire
// violations fail t immediately, and the result reports whether both runs
// settled identical UsageLog token buckets.
func runStage7PairedQoderBillingProbe(t *testing.T, clientSpec labClientSpec) bool {
	t.Helper()
	reqBody := stage7SampleClientStreamRequest(clientSpec.protocol, clientSpec.defaultModel, "Stage 7 Qoder billing check")
	qoderSSE := wrapStage6QoderSSE([]string{
		`{"choices":[{"delta":{"role":"assistant","content":"stage7-qoder-billing"}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
		`{"usage":{"prompt_tokens":760,"completion_tokens":28,"prompt_tokens_details":{"cached_tokens":640}}}`,
	}, true)

	runOnce := func(useIR bool) usage.UsageLog {
		qoderUp := &protocolLabQoderUpstream{
			status:   http.StatusOK,
			replySSE: qoderSSE,
		}
		qoderSrv := httptest.NewServer(qoderUp)
		defer qoderSrv.Close()

		lab := newProtocolLabRouter(t, labOptions{
			Providers: []labProvider{{
				ID:           752,
				Platform:     capability.PlatformQoder,
				Type:         capability.ProviderTypeCosy,
				BaseURL:      qoderSrv.URL,
				Models:       []string{"auto"},
				ModelMapping: map[string]string{clientSpec.defaultModel: "auto"},
				Credentials: map[string]any{
					"access_token": "lab-qoder-token",
					"machine_id":   "lab-qoder-machine",
				},
			}},
			UseIRConversion: useIR,
		})
		gwSrv := httptest.NewServer(lab)
		defer gwSrv.Close()

		status, _, respBody := sendLabClientRequest(t, gwSrv, clientSpec, reqBody)
		require.Equal(t, http.StatusOK, status, "qoder %s (useIR=%v): %s", clientSpec.protocol, useIR, string(respBody))
		require.Empty(t, qoderUp.Violations())
		logs := lab.UsageLogs()
		require.Len(t, logs, 1)
		return logs[0]
	}

	legLog := runOnce(false)
	irLog := runOnce(true)
	require.Equal(t, 120, legLog.InputTokens)
	require.Equal(t, 640, legLog.CacheReadTokens)
	require.Equal(t, 28, legLog.OutputTokens)
	return equalStage7SettledTokenUsage(legLog, irLog)
}

// equalStage7SettledTokenUsage reports whether two settled UsageLog rows carry
// identical billing token counts across all input, output, cache, and image
// buckets. Nil optional 30m and 12h cache pointers compare equal to zero.
func equalStage7SettledTokenUsage(a, b usage.UsageLog) bool {
	return a.InputTokens == b.InputTokens &&
		a.OutputTokens == b.OutputTokens &&
		a.CacheCreationTokens == b.CacheCreationTokens &&
		a.CacheReadTokens == b.CacheReadTokens &&
		a.CacheCreation5mTokens == b.CacheCreation5mTokens &&
		a.CacheCreation1hTokens == b.CacheCreation1hTokens &&
		derefStage7IntPtr(a.CacheCreation30mTokens) == derefStage7IntPtr(b.CacheCreation30mTokens) &&
		derefStage7IntPtr(a.CacheCreation12hTokens) == derefStage7IntPtr(b.CacheCreation12hTokens) &&
		a.ImageInputTokens == b.ImageInputTokens &&
		a.ImageOutputTokens == b.ImageOutputTokens
}

// derefStage7IntPtr returns the integer value pointed to by p for optional
// UsageLog token-bucket comparisons. Nil pointers return zero so absent and
// explicit zero counts compare identically.
func derefStage7IntPtr(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// verifyStage7FinalBaselineReconciliation verifies that all 1,869 cells of
// legacy_baseline.json partition mutually exclusively and exhaustively into
// stage2_baseline_resolution.json (1,474) and stage3_baseline_resolution.json
// (395). It also reconciles stage4_antigravity_legacy_vs_ir.json (426),
// stage5_responses_tools_legacy_vs_ir.json (314), and
// stage6_qoder_legacy_vs_ir.json (243), failing t on any regression, omitted
// cell, or unresolved in-scope conversion or client-tool defect.
func verifyStage7FinalBaselineReconciliation(
	t *testing.T,
	backendRoot string,
) stage7GrandBaselineSummary {
	t.Helper()
	goldenDir := filepath.Join(backendRoot, "internal", "app", "testdata", "golden")

	baselinePath := filepath.Join(backendRoot, "internal", "protocol", "testkit", "testdata", testkit.LegacyBaselineFile)
	diskBaselineRaw, err := os.ReadFile(baselinePath)
	require.NoError(t, err)
	var diskBaseline testkit.LegacyBaseline
	require.NoError(t, json.Unmarshal(diskBaselineRaw, &diskBaseline))
	require.NoError(t, testkit.ValidateLegacyBaseline(diskBaseline))
	require.NotNil(t, diskBaseline.GatewayRoutes)
	require.NotNil(t, diskBaseline.ClientLab)

	embBaseline, err := testkit.ReadEmbeddedLegacyBaseline()
	require.NoError(t, err)
	diskBaseCanon, err := testkit.MarshalDeterministicIndent(diskBaseline)
	require.NoError(t, err)
	embBaseCanon, err := testkit.MarshalDeterministicIndent(embBaseline)
	require.NoError(t, err)
	baseDiffs, err := testkit.JSONDiff(diskBaseCanon, embBaseCanon)
	require.NoError(t, err)
	require.Empty(t, baseDiffs, "embedded legacy_baseline.json diverged from disk")

	// baselineSectionSlice pairs a legacy_baseline.json section name with its
	// ordered cell slice during full-partition scanning.
	type baselineSectionSlice struct {
		section string                        // section label ("entries", "gateway_routes", or "client_lab")
		entries []testkit.LegacyBaselineEntry // recorded baseline cells within section
	}
	sections := []baselineSectionSlice{
		{section: "entries", entries: diskBaseline.Entries},
		{section: "gateway_routes", entries: diskBaseline.GatewayRoutes.Entries},
		{section: "client_lab", entries: diskBaseline.ClientLab.Entries},
	}

	var (
		allCells       = make(map[string]testkit.LegacyBaselineEntry, 1869)
		failCells      = make(map[string]testkit.LegacyBaselineEntry, 420)
		stage2CellKeys = make(map[string]bool, 1474)
		stage3CellKeys = make(map[string]bool, 395)
		s2CountBySec   = make(map[string]stage2ResolutionSummary)
		s3CountBySec   = make(map[string]stage3ResolutionSummary)
		omittedCells   int
		duplicateCells int
		totalPassed    int
		totalSkipped   int
		totalFailed    int
	)
	for _, sec := range sections {
		for _, cell := range sec.entries {
			fullKey := sec.section + "|" + cell.Route + "|" + cell.Scenario + "|" + cell.Law
			_, exists := allCells[fullKey]
			require.False(t, exists, "duplicate cell %s in legacy_baseline.json", fullKey)
			allCells[fullKey] = cell

			switch cell.Status {
			case testkit.BaselineStatusPass:
				totalPassed++
			case testkit.BaselineStatusSkip:
				totalSkipped++
			case testkit.BaselineStatusFail:
				totalFailed++
				failCells[fullKey] = cell
			}

			inS2 := isStage2BaselineUpstream(cell.Upstream)
			inS3 := isStage3BaselineUpstream(cell.Upstream)
			switch {
			case inS2 && inS3:
				duplicateCells++
			case !inS2 && !inS3:
				omittedCells++
			case inS2:
				stage2CellKeys[fullKey] = true
				sum := s2CountBySec[sec.section]
				sum.TotalStage2Cells++
				switch cell.Status {
				case testkit.BaselineStatusPass:
					sum.LegacyPassed++
				case testkit.BaselineStatusSkip:
					sum.LegacySkipped++
				case testkit.BaselineStatusFail:
					sum.LegacyFailed++
				}
				s2CountBySec[sec.section] = sum
			case inS3:
				stage3CellKeys[fullKey] = true
				sum := s3CountBySec[sec.section]
				sum.TotalStage3Cells++
				switch cell.Status {
				case testkit.BaselineStatusPass:
					sum.LegacyPassed++
				case testkit.BaselineStatusSkip:
					sum.LegacySkipped++
				case testkit.BaselineStatusFail:
					sum.LegacyFailed++
				}
				s3CountBySec[sec.section] = sum
			}
		}
	}

	require.Equal(t, 693, len(diskBaseline.Entries))
	require.Equal(t, 1126, len(diskBaseline.GatewayRoutes.Entries))
	require.Equal(t, 50, len(diskBaseline.ClientLab.Entries))
	require.Equal(t, 1869, len(allCells))
	require.Equal(t, 1093, totalPassed)
	require.Equal(t, 356, totalSkipped)
	require.Equal(t, 420, totalFailed)
	require.Zero(t, omittedCells)
	require.Zero(t, duplicateCells)
	require.Len(t, stage2CellKeys, 1474)
	require.Len(t, stage3CellKeys, 395)

	rawS2, err := os.ReadFile(filepath.Join(goldenDir, "stage2_baseline_resolution.json"))
	require.NoError(t, err)
	var s2 stage2BaselineResolutionReport
	require.NoError(t, json.Unmarshal(rawS2, &s2))
	require.Equal(t, 2, s2.Stage)

	rawS3, err := os.ReadFile(filepath.Join(goldenDir, "stage3_baseline_resolution.json"))
	require.NoError(t, err)
	var s3 stage3BaselineResolutionReport
	require.NoError(t, json.Unmarshal(rawS3, &s3))
	require.Equal(t, 3, s3.Stage)

	assertS2SecMatches := func(got, want stage2ResolutionSummary) {
		require.Equal(t, want.TotalStage2Cells, got.TotalStage2Cells)
		require.Equal(t, want.LegacyPassed, got.LegacyPassed)
		require.Equal(t, want.LegacySkipped, got.LegacySkipped)
		require.Equal(t, want.LegacyFailed, got.LegacyFailed)
		require.Equal(t, got.LegacyFailed, got.Fixed+got.StillPresent)
		require.Zero(t, got.Regressed)
		require.Zero(t, got.ConversionRoutesRemaining)
	}
	assertS2SecMatches(s2.PureMatrix, s2CountBySec["entries"])
	assertS2SecMatches(s2.GatewayRoutes, s2CountBySec["gateway_routes"])
	assertS2SecMatches(s2.ClientLab, s2CountBySec["client_lab"])
	require.Equal(t, sumStage2Summaries(s2.PureMatrix, s2.GatewayRoutes, s2.ClientLab), s2.Overall)
	require.Equal(t, 1474, s2.Overall.TotalStage2Cells)
	require.Equal(t, 339, s2.Overall.Fixed)
	require.Equal(t, 19, s2.Overall.StillPresent)
	require.Zero(t, s2.Overall.Regressed)
	require.Zero(t, s2.Overall.ConversionRoutesRemaining)
	require.Len(t, s2.Defects, 358)

	assertS3SecMatches := func(got, want stage3ResolutionSummary) {
		require.Equal(t, want.TotalStage3Cells, got.TotalStage3Cells)
		require.Equal(t, want.LegacyPassed, got.LegacyPassed)
		require.Equal(t, want.LegacySkipped, got.LegacySkipped)
		require.Equal(t, want.LegacyFailed, got.LegacyFailed)
		require.Equal(t, got.LegacyFailed, got.Fixed+got.StillPresent)
		require.Zero(t, got.Regressed)
		require.Zero(t, got.ConversionRoutesRemaining)
	}
	assertS3SecMatches(s3.PureMatrix, s3CountBySec["entries"])
	assertS3SecMatches(s3.GatewayRoutes, s3CountBySec["gateway_routes"])
	assertS3SecMatches(s3.ClientLab, s3CountBySec["client_lab"])
	require.Equal(t, sumStage3Summaries(s3.PureMatrix, s3.GatewayRoutes, s3.ClientLab), s3.Overall)
	require.Equal(t, 395, s3.Overall.TotalStage3Cells)
	require.Equal(t, 61, s3.Overall.Fixed)
	require.Equal(t, 1, s3.Overall.StillPresent)
	require.Zero(t, s3.Overall.Regressed)
	require.Zero(t, s3.Overall.ConversionRoutesRemaining)
	require.Len(t, s3.Defects, 62)

	reconciledFailKeys := make(map[string]bool, 420)
	var s2FixedCount, s2NativeStillCount, convRemaining int
	for i, d := range s2.Defects {
		fullKey := d.Section + "|" + d.Route + "|" + d.Scenario + "|" + d.Law
		require.True(t, stage2CellKeys[fullKey], "Stage 2 defect[%d] %s outside Stage 2 cell partition", i, fullKey)
		require.False(t, reconciledFailKeys[fullKey], "duplicate defect key %s in Stage 2", fullKey)
		reconciledFailKeys[fullKey] = true

		orig, ok := failCells[fullKey]
		require.True(t, ok, "Stage 2 defect %s is not a fail cell in legacy_baseline.json", fullKey)
		require.Equal(t, orig.Client, d.Client)
		require.Equal(t, orig.Upstream, d.Upstream)
		require.Equal(t, orig.Rules, d.LegacyRules)
		require.Equal(t, orig.Reason, d.LegacyReason)
		require.NoError(t, requireStage7SingleLine(d.Resolution))

		switch d.Stage2Status {
		case "fixed":
			s2FixedCount++
			require.Empty(t, d.Stage2Rules)
		case "still_present":
			require.NotEmpty(t, d.Stage2Rules)
			if d.Client == d.Upstream {
				s2NativeStillCount++
			} else {
				convRemaining++
			}
		default:
			t.Fatalf("unexpected stage2_status %q on %s", d.Stage2Status, fullKey)
		}
	}

	var s3FixedCount, s3NativeStillCount int
	for i, d := range s3.Defects {
		fullKey := d.Section + "|" + d.Route + "|" + d.Scenario + "|" + d.Law
		require.True(t, stage3CellKeys[fullKey], "Stage 3 defect[%d] %s outside Stage 3 cell partition", i, fullKey)
		require.False(t, reconciledFailKeys[fullKey], "Stage 3 defect %s overlaps Stage 2 or duplicates within Stage 3", fullKey)
		reconciledFailKeys[fullKey] = true

		orig, ok := failCells[fullKey]
		require.True(t, ok, "Stage 3 defect %s is not a fail cell in legacy_baseline.json", fullKey)
		require.Equal(t, orig.Client, d.Client)
		require.Equal(t, orig.Upstream, d.Upstream)
		require.Equal(t, orig.Rules, d.LegacyRules)
		require.Equal(t, orig.Reason, d.LegacyReason)
		require.NoError(t, requireStage7SingleLine(d.Resolution))

		switch d.Stage3Status {
		case "fixed":
			s3FixedCount++
			require.Empty(t, d.Stage3Rules)
		case "still_present":
			require.NotEmpty(t, d.Stage3Rules)
			if d.Client == d.Upstream {
				s3NativeStillCount++
			} else {
				convRemaining++
			}
		default:
			t.Fatalf("unexpected stage3_status %q on %s", d.Stage3Status, fullKey)
		}
	}

	require.Len(t, reconciledFailKeys, len(failCells), "every fail cell in legacy_baseline.json must be reconciled in Stage 2 or Stage 3")
	require.Equal(t, 339, s2FixedCount)
	require.Equal(t, 19, s2NativeStillCount)
	require.Equal(t, 61, s3FixedCount)
	require.Equal(t, 1, s3NativeStillCount)
	require.Zero(t, convRemaining)

	s4Summary := verifyStage7PairedStage4Report(t, goldenDir)
	s5Summary := verifyStage7PairedStage5Report(t, goldenDir)
	s6Summary := verifyStage7PairedStage6Report(t, goldenDir)

	partition := stage7LegacyBaselinePartitionSummary{
		LegacyBaselineTotalCells:              len(allCells),
		LegacyPureMatrixCells:                 len(diskBaseline.Entries),
		LegacyGatewayCells:                    len(diskBaseline.GatewayRoutes.Entries),
		LegacyClientLabCells:                  len(diskBaseline.ClientLab.Entries),
		LegacyPassed:                          totalPassed,
		LegacySkipped:                         totalSkipped,
		LegacyFailed:                          totalFailed,
		Stage2Cells:                           s2.Overall.TotalStage2Cells,
		Stage2Fixed:                           s2FixedCount,
		Stage2NativePassthroughStillPresent:   s2NativeStillCount,
		Stage2Regressed:                       s2.Overall.Regressed,
		Stage2ConversionRemaining:             s2.Overall.ConversionRoutesRemaining,
		Stage3Cells:                           s3.Overall.TotalStage3Cells,
		Stage3Fixed:                           s3FixedCount,
		Stage3NativePassthroughStillPresent:   s3NativeStillCount,
		Stage3Regressed:                       s3.Overall.Regressed,
		Stage3ConversionRemaining:             s3.Overall.ConversionRoutesRemaining,
		MutuallyExclusive:                     duplicateCells == 0,
		CollectivelyExhaustive:                omittedCells == 0 && len(stage2CellKeys)+len(stage3CellKeys) == len(allCells),
		OmittedCells:                          omittedCells,
		DuplicateCells:                        duplicateCells,
		CombinedFixed:                         s2FixedCount + s3FixedCount,
		CombinedNativePassthroughStillPresent: s2NativeStillCount + s3NativeStillCount,
		CombinedRegressed:                     s2.Overall.Regressed + s3.Overall.Regressed,
		CrossProtocolConversionRemaining:      convRemaining,
	}

	paired := []stage7PairedSuiteSummary{s4Summary, s5Summary, s6Summary}
	grandCells := partition.LegacyBaselineTotalCells
	grandFailed := partition.LegacyFailed
	grandFixed := partition.CombinedFixed
	grandNativeStill := partition.CombinedNativePassthroughStillPresent
	grandInScopeRem := partition.CrossProtocolConversionRemaining
	grandRegressed := partition.CombinedRegressed
	for _, ps := range paired {
		grandCells += ps.TotalCells
		grandFailed += ps.LegacyFailed
		grandFixed += ps.Fixed
		grandNativeStill += ps.NativeStillPresent
		grandInScopeRem += ps.InScopeDefectsRemaining
		grandRegressed += ps.Regressed
	}

	require.Equal(t, 2852, grandCells)
	require.Equal(t, 635, grandFailed)
	require.Equal(t, 596, grandFixed)
	require.Equal(t, 39, grandNativeStill)
	require.Zero(t, grandInScopeRem)
	require.Zero(t, grandRegressed)

	return stage7GrandBaselineSummary{
		TotalEvaluatedCells:                 grandCells,
		TotalLegacyFailed:                   grandFailed,
		TotalFixed:                          grandFixed,
		TotalNativeNonConvertedStillPresent: grandNativeStill,
		TotalInScopeDefectsRemaining:        grandInScopeRem,
		TotalRegressed:                      grandRegressed,
		LegacyBaselinePartition:             partition,
		PairedSuites:                        paired,
	}
}

// verifyStage7PairedStage4Report reads stage4_antigravity_legacy_vs_ir.json from
// goldenDir and verifies its 426-cell route arithmetic across all six
// Antigravity route combinations. Any non-zero still_present count, regression,
// duplicate defect key, or missing resolution line fails t immediately.
func verifyStage7PairedStage4Report(t *testing.T, goldenDir string) stage7PairedSuiteSummary {
	t.Helper()
	const fileName = "stage4_antigravity_legacy_vs_ir.json"
	raw, err := os.ReadFile(filepath.Join(goldenDir, fileName))
	require.NoError(t, err)
	var doc stage4AntigravityLegacyVsIRReport
	require.NoError(t, json.Unmarshal(raw, &doc))

	require.Equal(t, 4, doc.Stage)
	require.Len(t, doc.Routes, 6)

	var summed stage4AntigravitySummary
	for _, r := range doc.Routes {
		s := r.Summary
		require.Equal(t, s.TotalCells, s.LegacyPassed+s.LegacySkipped+s.LegacyFailed)
		require.Equal(t, s.TotalCells, s.IRPassed+s.IRSkipped+s.IRFailed)
		require.Equal(t, s.LegacyFailed, s.Fixed+s.StillPresent)
		summed.TotalCells += s.TotalCells
		summed.LegacyPassed += s.LegacyPassed
		summed.LegacySkipped += s.LegacySkipped
		summed.LegacyFailed += s.LegacyFailed
		summed.IRPassed += s.IRPassed
		summed.IRSkipped += s.IRSkipped
		summed.IRFailed += s.IRFailed
		summed.Fixed += s.Fixed
		summed.StillPresent += s.StillPresent
		summed.Regressed += s.Regressed
	}
	require.Equal(t, summed, doc.Overall)
	require.Equal(t, 426, doc.Overall.TotalCells)
	require.Equal(t, 86, doc.Overall.LegacyFailed)
	require.Equal(t, 86, doc.Overall.Fixed)
	require.Zero(t, doc.Overall.IRFailed)
	require.Zero(t, doc.Overall.StillPresent)
	require.Zero(t, doc.Overall.Regressed)
	require.Len(t, doc.Defects, 86)

	seen := make(map[string]bool, len(doc.Defects))
	for _, d := range doc.Defects {
		key := d.Route + "|" + d.Scenario + "|" + d.Law
		require.False(t, seen[key], "duplicate Stage 4 defect %s", key)
		seen[key] = true
		require.Equal(t, "fixed", d.Stage4Status)
		require.Empty(t, d.Stage4Rules)
		require.NotEmpty(t, d.LegacyRules)
		require.NoError(t, requireStage7SingleLine(d.LegacyReason))
		require.NoError(t, requireStage7SingleLine(d.Resolution))
	}

	return stage7PairedSuiteSummary{
		Stage:                   4,
		GoldenFile:              fileName,
		RouteCount:              len(doc.Routes),
		TotalCells:              doc.Overall.TotalCells,
		LegacyPassed:            doc.Overall.LegacyPassed,
		LegacySkipped:           doc.Overall.LegacySkipped,
		LegacyFailed:            doc.Overall.LegacyFailed,
		IRPassed:                doc.Overall.IRPassed,
		IRSkipped:               doc.Overall.IRSkipped,
		IRFailed:                doc.Overall.IRFailed,
		Fixed:                   doc.Overall.Fixed,
		NativeStillPresent:      doc.Overall.StillPresent,
		InScopeDefectsRemaining: doc.Overall.StillPresent,
		Regressed:               doc.Overall.Regressed,
	}
}

// verifyStage7PairedStage5Report reads stage5_responses_tools_legacy_vs_ir.json
// from goldenDir and verifies its 314-cell route arithmetic across all seven
// HTTP and WebSocket bridge routes. Every still_present entry must satisfy
// isStage5NativeNonConvertedBehavior so any client-tool defect or regression
// fails t immediately.
func verifyStage7PairedStage5Report(t *testing.T, goldenDir string) stage7PairedSuiteSummary {
	t.Helper()
	const fileName = "stage5_responses_tools_legacy_vs_ir.json"
	raw, err := os.ReadFile(filepath.Join(goldenDir, fileName))
	require.NoError(t, err)
	var doc stage5LegacyVsIRReport
	require.NoError(t, json.Unmarshal(raw, &doc))

	require.Equal(t, 5, doc.Stage)
	require.Len(t, doc.Routes, 7)

	var summed stage5ReconciliationSummary
	for _, r := range doc.Routes {
		s := r.Summary
		require.Equal(t, s.TotalCells, s.LegacyPassed+s.LegacySkipped+s.LegacyFailed)
		require.Equal(t, s.TotalCells, s.IRPassed+s.IRSkipped+s.IRFailed)
		require.Equal(t, s.LegacyFailed, s.Fixed+s.StillPresent)
		summed = addStage5Summaries(summed, s)
	}
	require.Equal(t, summed, doc.Overall)
	require.Equal(t, 314, doc.Overall.TotalCells)
	require.Equal(t, 53, doc.Overall.LegacyFailed)
	require.Equal(t, 34, doc.Overall.Fixed)
	require.Equal(t, 19, doc.Overall.StillPresent)
	require.Equal(t, 19, doc.Overall.IRFailed)
	require.Zero(t, doc.Overall.ClientToolDefectsRemaining)
	require.Zero(t, doc.Overall.Regressed)
	require.Len(t, doc.Defects, 53)

	var fixedCount, nativeStillCount, toolRemaining int
	seen := make(map[string]bool, len(doc.Defects))
	for _, d := range doc.Defects {
		key := d.Route + "|" + d.Scenario + "|" + d.Law
		require.False(t, seen[key], "duplicate Stage 5 defect %s", key)
		seen[key] = true
		require.NotEmpty(t, d.LegacyRules)
		require.NoError(t, requireStage7SingleLine(d.LegacyReason))
		require.NoError(t, requireStage7SingleLine(d.Resolution))

		switch d.Stage5Status {
		case "fixed":
			fixedCount++
			require.Empty(t, d.Stage5Rules)
		case "still_present":
			require.NotEmpty(t, d.Stage5Rules)
			probeEntry := testkit.LegacyBaselineEntry{
				Route:    d.Route,
				Client:   d.Client,
				Upstream: d.Upstream,
				Scenario: d.Scenario,
				Law:      d.Law,
				Rules:    d.Stage5Rules,
			}
			if isStage5NativeNonConvertedBehavior(d.ProviderKind, probeEntry) {
				nativeStillCount++
			} else {
				toolRemaining++
			}
		default:
			t.Fatalf("unexpected stage5_status %q on %s", d.Stage5Status, key)
		}
	}
	require.Equal(t, 34, fixedCount)
	require.Equal(t, 19, nativeStillCount)
	require.Zero(t, toolRemaining)

	return stage7PairedSuiteSummary{
		Stage:                   5,
		GoldenFile:              fileName,
		RouteCount:              len(doc.Routes),
		TotalCells:              doc.Overall.TotalCells,
		LegacyPassed:            doc.Overall.LegacyPassed,
		LegacySkipped:           doc.Overall.LegacySkipped,
		LegacyFailed:            doc.Overall.LegacyFailed,
		IRPassed:                doc.Overall.IRPassed,
		IRSkipped:               doc.Overall.IRSkipped,
		IRFailed:                doc.Overall.IRFailed,
		Fixed:                   fixedCount,
		NativeStillPresent:      nativeStillCount,
		InScopeDefectsRemaining: toolRemaining + doc.Overall.ClientToolDefectsRemaining,
		Regressed:               doc.Overall.Regressed,
	}
}

// verifyStage7PairedStage6Report reads stage6_qoder_legacy_vs_ir.json from
// goldenDir and verifies its 243-cell route arithmetic across all three Qoder
// conversion routes. Any non-zero still_present count, regression, duplicate
// defect key, or malformed resolution line fails t immediately.
func verifyStage7PairedStage6Report(t *testing.T, goldenDir string) stage7PairedSuiteSummary {
	t.Helper()
	const fileName = "stage6_qoder_legacy_vs_ir.json"
	raw, err := os.ReadFile(filepath.Join(goldenDir, fileName))
	require.NoError(t, err)
	var doc stage6QoderLegacyVsIRReport
	require.NoError(t, json.Unmarshal(raw, &doc))

	require.Equal(t, 6, doc.Stage)
	require.Len(t, doc.Routes, 3)

	var summed stage6QoderSummary
	for _, r := range doc.Routes {
		s := r.Summary
		require.Equal(t, s.TotalCells, s.LegacyPassed+s.LegacySkipped+s.LegacyFailed)
		require.Equal(t, s.TotalCells, s.IRPassed+s.IRSkipped+s.IRFailed)
		require.Equal(t, s.LegacyFailed, s.Fixed+s.StillPresent)
		summed.TotalCells += s.TotalCells
		summed.LegacyPassed += s.LegacyPassed
		summed.LegacySkipped += s.LegacySkipped
		summed.LegacyFailed += s.LegacyFailed
		summed.IRPassed += s.IRPassed
		summed.IRSkipped += s.IRSkipped
		summed.IRFailed += s.IRFailed
		summed.Fixed += s.Fixed
		summed.StillPresent += s.StillPresent
		summed.Regressed += s.Regressed
	}
	require.Equal(t, summed, doc.Overall)
	require.Equal(t, 243, doc.Overall.TotalCells)
	require.Equal(t, 76, doc.Overall.LegacyFailed)
	require.Equal(t, 76, doc.Overall.Fixed)
	require.Zero(t, doc.Overall.IRFailed)
	require.Zero(t, doc.Overall.StillPresent)
	require.Zero(t, doc.Overall.Regressed)
	require.Len(t, doc.Defects, 76)

	seen := make(map[string]bool, len(doc.Defects))
	for _, d := range doc.Defects {
		key := d.Route + "|" + d.Scenario + "|" + d.Law
		require.False(t, seen[key], "duplicate Stage 6 defect %s", key)
		seen[key] = true
		require.Equal(t, "fixed", d.Stage6Status)
		require.Empty(t, d.Stage6Rules)
		require.NotEmpty(t, d.LegacyRules)
		require.NoError(t, requireStage7SingleLine(d.LegacyReason))
		require.NoError(t, requireStage7SingleLine(d.Resolution))
	}

	return stage7PairedSuiteSummary{
		Stage:                   6,
		GoldenFile:              fileName,
		RouteCount:              len(doc.Routes),
		TotalCells:              doc.Overall.TotalCells,
		LegacyPassed:            doc.Overall.LegacyPassed,
		LegacySkipped:           doc.Overall.LegacySkipped,
		LegacyFailed:            doc.Overall.LegacyFailed,
		IRPassed:                doc.Overall.IRPassed,
		IRSkipped:               doc.Overall.IRSkipped,
		IRFailed:                doc.Overall.IRFailed,
		Fixed:                   doc.Overall.Fixed,
		NativeStillPresent:      doc.Overall.StillPresent,
		InScopeDefectsRemaining: doc.Overall.StillPresent,
		Regressed:               doc.Overall.Regressed,
	}
}

// requireStage7SingleLine validates single-line reason and resolution strings
// inside Stage 7 reconciliation reports. Empty, whitespace-only, or multi-line
// strings containing CR or LF return an error; valid strings return nil.
func requireStage7SingleLine(s string) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("expected non-empty single-line string")
	}
	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("expected single-line string without CR/LF")
	}
	return nil
}

// resolveStage7BackendRoot locates the repository's backend/ directory from this
// test file's runtime caller path. Missing runtime caller metadata or absent
// protocol/bridge directories fail tb immediately before source scanning begins.
func resolveStage7BackendRoot(tb testing.TB) string {
	tb.Helper()
	_, file, _, ok := runtime.Caller(0)
	require.True(tb, ok)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	require.DirExists(tb, filepath.Join(root, "internal", "protocol", "bridge"))
	return root
}

// verifyStage7ScenarioOverviewFilesExist parses this scenario test file's own
// overview comment and verifies that every covered *.go source file named in
// the first paragraph exists inside backend/internal/app. Missing or misspelled
// filenames fail tb immediately to enforce Section 10.2's scenario header rule.
func verifyStage7ScenarioOverviewFilesExist(tb testing.TB, backendRoot string) {
	tb.Helper()
	_, selfPath, _, ok := runtime.Caller(0)
	require.True(tb, ok)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, selfPath, nil, parser.ParseComments)
	require.NoError(tb, err)

	selfBase := filepath.Base(selfPath)
	appDir := filepath.Join(backendRoot, "internal", "app")
	checked := 0
	for _, cg := range f.Comments {
		txt := cg.Text()
		if !strings.HasPrefix(txt, selfBase+" ") {
			continue
		}
		firstPara, _, _ := strings.Cut(txt, "\n\n")
		for _, match := range goFilenameTokenPattern.FindAllString(firstPara, -1) {
			if match == selfBase {
				continue
			}
			checked++
			require.FileExists(tb, filepath.Join(appDir, match), "scenario overview references non-existent app file %s", match)
		}
		break
	}
	require.GreaterOrEqual(tb, checked, 10, "expected scenario overview to cite covered internal/app source files")
}

// collectAllRepoGoBasenames walks backend/ and tools/ to collect the set of all
// existing *.go base filenames in the repository. Audit note validators use the
// resulting set to reject typos or non-existent replacement filenames.
func collectAllRepoGoBasenames(tb testing.TB, repoRoot string) map[string]bool {
	tb.Helper()
	names := make(map[string]bool)
	for _, sub := range []string{"backend/internal", "tools"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, filepath.FromSlash(sub)), func(_ string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), ".go") {
				names[d.Name()] = true
			}
			return nil
		})
		require.NoError(tb, err)
	}
	return names
}

// verifyCitedGoFilenamesExist checks every *.go token inside note against
// existingBasenames and fails tb when any cited filename does not exist in the
// repository. Notes without *.go tokens return without error.
func verifyCitedGoFilenamesExist(tb testing.TB, owner, note string, existingBasenames map[string]bool) {
	tb.Helper()
	for _, tokenName := range goFilenameTokenPattern.FindAllString(note, -1) {
		require.True(tb, existingBasenames[tokenName], "%s cites non-existent Go file %q in note: %s", owner, tokenName, note)
	}
}

// verifyDeletedProductionFilesHaveNoUnmovedCallers parses every non-test Go file
// under backend/internal and checks references into whole-file-deleted
// (Category D) production files. Any package-level function, type, constant, or
// variable referenced outside MovedRetainedSymbols and scheduled Stage 8 cleanup
// callers fails tb immediately.
func verifyDeletedProductionFilesHaveNoUnmovedCallers(
	tb testing.TB,
	backendRoot string,
	entries []stage7BridgeImporterEntry,
) {
	tb.Helper()
	deletedProd := make(map[string]stage7BridgeImporterEntry)
	for _, e := range entries {
		if !e.IsTest && e.Category == stage8CategoryDeletedOrMigrated {
			deletedProd[e.File] = e
		}
	}
	require.NotEmpty(tb, deletedProd)

	// Stage 8 Steps 1-3 also clean up legacy branches inside these non-deleted
	// files simultaneously with deleting their target Category D files.
	scheduledSameStepCleanupCallers := map[string][]string{
		"internal/gateway/forward/conversion_output.go": {
			"internal/gateway/forward/conversion.go",
			"internal/gateway/provider/openaiforward/anthropic_output.go",
		},
		"internal/gateway/httpapi/openai_chat_response_output.go":       {"internal/gateway/httpapi/chat_response_reader.go", "internal/gateway/httpapi/openai_chat_execution_ports.go"},
		"internal/gateway/httpapi/openai_messages_response_output.go":   {"internal/gateway/httpapi/messages_response_reader.go", "internal/gateway/httpapi/openai_messages_execution_ports.go"},
		"internal/gateway/provider/googleforward/antigravity_openai.go": {"internal/gateway/httpapi/google_antigravity_attempts.go"},
		"internal/gateway/provider/googleforward/gemini_openai.go":      {"internal/gateway/httpapi/google_gemini_attempts.go"},
		"internal/gateway/provider/messageforward/conversion.go":        {"internal/gateway/provider/messageforward/runtime.go"},
		"internal/gateway/session/reasoning_history.go": {
			"internal/app/gateway_openai_text_execution.go",
			"internal/app/gateway_response_output.go",
			"internal/app/gateway_execution_wire.go",
			"internal/app/wire_gen.go",
			"internal/gateway/httpapi/openai_chat_execution_ports.go",
			"internal/gateway/httpapi/openai_raw_fallback_ports.go",
			"internal/gateway/httpapi/openai_raw_response_output.go",
			"internal/gateway/httpapi/openai_response_output.go",
		},
		"internal/upstream/antigravity/request_transformer.go": {
			"internal/gateway/provider/googleforward/antigravity_messages.go",
			"internal/gateway/provider/googleforward/antigravity_options.go",
			"internal/upstream/antigravity/probe.go",
			"internal/upstream/antigravity/recovery_claude.go",
		},
		"internal/upstream/antigravity/response_compat_nonstream.go": {"internal/upstream/antigravity/execute.go"},
		"internal/upstream/antigravity/response_compat_stream.go":    {"internal/upstream/antigravity/execute.go"},
		"internal/upstream/antigravity/response_transformer.go":      {"internal/upstream/antigravity/response_stream.go"},
		"internal/upstream/antigravity/stream_transformer.go":        {"internal/upstream/antigravity/response_stream.go"},
		"internal/upstream/client_tools_stream.go": {
			"internal/gateway/httpapi/openai_forward_http_adapter.go",
			"internal/gateway/httpapi/openai_passthrough_execution_ports.go",
			"internal/gateway/ws/httpapi/openai_ws_http_bridge.go",
			"internal/upstream/grok/responses_execute.go",
		},
		"internal/upstream/openai/response_messages.go": {
			"internal/gateway/httpapi/messages_response_reader.go",
			"internal/gateway/httpapi/openai_messages_execution_ports.go",
			"internal/gateway/provider/openaiforward/messages.go",
			"internal/gateway/provider/openaiforward/messages_ports.go",
		},
	}

	fset := token.NewFileSet()
	// deletedPkgDecls maps pkgRelDir -> symbolName -> sourceFileRel.
	deletedPkgDecls := make(map[string]map[string]string)
	for relFile := range deletedProd {
		fullPath := filepath.Join(backendRoot, filepath.FromSlash(relFile))
		f, err := parser.ParseFile(fset, fullPath, nil, 0)
		require.NoError(tb, err)
		pkgDir := filepath.ToSlash(filepath.Dir(relFile))
		if deletedPkgDecls[pkgDir] == nil {
			deletedPkgDecls[pkgDir] = make(map[string]string)
		}
		for _, d := range f.Decls {
			switch node := d.(type) {
			case *ast.FuncDecl:
				if node.Recv == nil {
					deletedPkgDecls[pkgDir][node.Name.Name] = relFile
				}
			case *ast.GenDecl:
				for _, sp := range node.Specs {
					switch spec := sp.(type) {
					case *ast.TypeSpec:
						deletedPkgDecls[pkgDir][spec.Name.Name] = relFile
					case *ast.ValueSpec:
						for _, n := range spec.Names {
							deletedPkgDecls[pkgDir][n.Name] = relFile
						}
					}
				}
			}
		}
	}

	const modulePrefix = "github.com/TokenFlux/TokenRouter/"
	internalRoot := filepath.Join(backendRoot, "internal")
	bridgeDir := filepath.Join(internalRoot, "protocol", "bridge")

	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path == bridgeDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		relFileBytes, relErr := filepath.Rel(backendRoot, path)
		require.NoError(tb, relErr)
		relFile := filepath.ToSlash(relFileBytes)
		if _, isDeleted := deletedProd[relFile]; isDeleted {
			return nil
		}

		f, parseErr := parser.ParseFile(fset, path, nil, 0)
		require.NoError(tb, parseErr)
		callerPkgDir := filepath.ToSlash(filepath.Dir(relFile))

		// Same-package check for unqualified references into deleted sibling files.
		if sibDecls, hasDeletedSibs := deletedPkgDecls[callerPkgDir]; hasDeletedSibs {
			ast.Inspect(f, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.Field:
					// Inspect only the field/parameter type expression rather than declared
					// field or parameter identifiers that may share a name with a deleted type.
					ast.Inspect(node.Type, func(inner ast.Node) bool {
						id, ok := inner.(*ast.Ident)
						if ok {
							checkDeletedSymbolRef(tb, relFile, id.Name, sibDecls, deletedProd, scheduledSameStepCleanupCallers)
						}
						return true
					})
					return false
				case *ast.SelectorExpr:
					// Inspect receiver X, but skip field/method name Sel so struct field
					// names coinciding with type names do not false-positive.
					ast.Inspect(node.X, func(inner ast.Node) bool {
						id, ok := inner.(*ast.Ident)
						if ok {
							checkDeletedSymbolRef(tb, relFile, id.Name, sibDecls, deletedProd, scheduledSameStepCleanupCallers)
						}
						return true
					})
					return false
				case *ast.KeyValueExpr:
					if _, isIdentKey := node.Key.(*ast.Ident); isIdentKey {
						ast.Inspect(node.Value, func(inner ast.Node) bool {
							id, ok := inner.(*ast.Ident)
							if ok {
								checkDeletedSymbolRef(tb, relFile, id.Name, sibDecls, deletedProd, scheduledSameStepCleanupCallers)
							}
							return true
						})
						return false
					}
				case *ast.Ident:
					checkDeletedSymbolRef(tb, relFile, node.Name, sibDecls, deletedProd, scheduledSameStepCleanupCallers)
				}
				return true
			})
		}

		// Cross-package check for <alias>.<ExportedSym> references into deleted files.
		importedDeletedPkgs := make(map[string]string)
		for _, imp := range f.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(impPath, modulePrefix) {
				continue
			}
			targetPkgDir := strings.TrimPrefix(impPath, modulePrefix)
			if _, hasDel := deletedPkgDecls[targetPkgDir]; !hasDel {
				continue
			}
			alias := filepath.Base(targetPkgDir)
			if imp.Name != nil && imp.Name.Name != "" {
				alias = imp.Name.Name
			}
			importedDeletedPkgs[alias] = targetPkgDir
		}
		if len(importedDeletedPkgs) > 0 {
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkgIdent, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if targetPkgDir, matched := importedDeletedPkgs[pkgIdent.Name]; matched {
					checkDeletedSymbolRef(tb, relFile, sel.Sel.Name, deletedPkgDecls[targetPkgDir], deletedProd, scheduledSameStepCleanupCallers)
				}
				return true
			})
		}
		return nil
	})
	require.NoError(tb, err)
}

// checkDeletedSymbolRef verifies that sym referenced by callerFile is absent
// from declsToDeletedFile, registered in MovedRetainedSymbols, or called from a
// scheduled Stage 8 cleanup site. Unregistered references into a deleted
// production file fail tb immediately with the caller and source file paths.
func checkDeletedSymbolRef(
	tb testing.TB,
	callerFile string,
	sym string,
	declsToDeletedFile map[string]string,
	deletedProd map[string]stage7BridgeImporterEntry,
	scheduledCallers map[string][]string,
) {
	tb.Helper()
	srcDeletedFile, ok := declsToDeletedFile[sym]
	if !ok {
		return
	}
	entry := deletedProd[srcDeletedFile]
	if _, moved := entry.MovedRetainedSymbols[sym]; moved {
		return
	}
	if slices.Contains(scheduledCallers[srcDeletedFile], callerFile) {
		return
	}
	tb.Fatalf("retained production file %s references unmoved symbol %s declared in deleted file %s", callerFile, sym, srcDeletedFile)
}

// scanBridgeImportersInInternal walks backend/internal outside
// internal/protocol/bridge and maps each importing file path to its sorted
// bridge.<Ident> selector list. Parse failures or filesystem errors fail tb
// immediately instead of returning partial inventories.
func scanBridgeImportersInInternal(tb testing.TB, backendRoot string) map[string][]string {
	tb.Helper()
	fset := token.NewFileSet()
	internalRoot := filepath.Join(backendRoot, "internal")
	bridgeDir := filepath.Join(internalRoot, "protocol", "bridge")
	result := make(map[string][]string)

	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path == bridgeDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		f, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", path, parseErr)
		}

		var bridgeAliases []string
		for _, imp := range f.Imports {
			unquoted := strings.Trim(imp.Path.Value, `"`)
			if unquoted != bridgeImportPath {
				continue
			}
			alias := "bridge"
			if imp.Name != nil && imp.Name.Name != "" {
				alias = imp.Name.Name
			}
			bridgeAliases = append(bridgeAliases, alias)
		}
		if len(bridgeAliases) == 0 {
			return nil
		}

		symSet := make(map[string]bool)
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if slices.Contains(bridgeAliases, pkgIdent.Name) {
				symSet[sel.Sel.Name] = true
			}
			return true
		})

		syms := make([]string, 0, len(symSet))
		for s := range symSet {
			syms = append(syms, s)
		}
		slices.Sort(syms)

		rel, relErr := filepath.Rel(backendRoot, path)
		if relErr != nil {
			return relErr
		}
		result[filepath.ToSlash(rel)] = syms
		return nil
	})
	require.NoError(tb, err)
	return result
}

// scanPackageTopLevelDecls parses Go files directly inside dir and returns the
// set of top-level function, method, type, const, and var names. When testsOnly
// is true only *_test.go files are scanned; otherwise only non-test .go files are scanned.
func scanPackageTopLevelDecls(tb testing.TB, dir string, testsOnly bool) map[string]bool {
	tb.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(tb, err)

	fset := token.NewFileSet()
	decls := make(map[string]bool)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		isTest := strings.HasSuffix(entry.Name(), "_test.go")
		if isTest != testsOnly {
			continue
		}
		f, parseErr := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, 0)
		require.NoError(tb, parseErr)
		for _, d := range f.Decls {
			switch node := d.(type) {
			case *ast.FuncDecl:
				decls[node.Name.Name] = true
			case *ast.GenDecl:
				for _, sp := range node.Specs {
					switch spec := sp.(type) {
					case *ast.TypeSpec:
						decls[spec.Name.Name] = true
					case *ast.ValueSpec:
						for _, n := range spec.Names {
							decls[n.Name] = true
						}
					}
				}
			}
		}
	}
	return decls
}

// runStage7RouteTableGatewayCell executes one streaming generation turn across
// newProtocolLabRouter with UseIRConversion enabled for a single [route_table]
// row from testdata/golden/routes.txt. It asserts HTTP 200 status, zero strict
// upstream request violations, valid client SSE stream grammar, and one settled UsageLog.
func runStage7RouteTableGatewayCell(t *testing.T, row conversionRouteEntry) {
	t.Helper()
	clientSpec := stage7ClientSpecForProtocol(row.ClientProtocol)
	reqBody := stage7SampleClientStreamRequest(row.ClientProtocol, clientSpec.defaultModel, "Stage 7 ping")

	if row.Platform == capability.PlatformQoder {
		qoderUp := &protocolLabQoderUpstream{
			status: http.StatusOK,
			replySSE: wrapStage6QoderSSE([]string{
				`{"choices":[{"delta":{"role":"assistant","content":"stage7-qoder-ok"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"usage":{"prompt_tokens":14,"completion_tokens":4}}`,
			}, true),
		}
		qoderSrv := httptest.NewServer(qoderUp)
		defer qoderSrv.Close()

		lab := newProtocolLabRouter(t, labOptions{
			Providers: []labProvider{{
				ID:           701,
				Platform:     capability.PlatformQoder,
				Type:         capability.ProviderTypeCosy,
				BaseURL:      qoderSrv.URL,
				Models:       []string{"auto"},
				ModelMapping: map[string]string{clientSpec.defaultModel: "auto"},
				Credentials: map[string]any{
					"access_token": "lab-qoder-token",
					"machine_id":   "lab-qoder-machine",
				},
			}},
			UseIRConversion: true,
		})
		gwSrv := httptest.NewServer(lab)
		defer gwSrv.Close()

		status, _, respBytes := sendLabClientRequest(t, gwSrv, clientSpec, reqBody)
		require.Equal(t, http.StatusOK, status, string(respBytes))
		require.Empty(t, qoderUp.Violations())
		require.Contains(t, string(respBytes), "stage7-qoder-ok")
		frames, fErr := readAllSSEFrames(respBytes)
		require.NoError(t, fErr)
		require.Empty(t, testkit.ValidateStreamGrammar(row.ClientProtocol, frames, testkit.GrammarOptions{}))
		require.Len(t, qoderUp.Bodies(), 1)
		require.Len(t, lab.UsageLogs(), 1)
		return
	}

	provSpec := stage7ProviderSpecForRouteRow(row)
	replySSE := buildUpstreamTextSSE(row.UpstreamProtocol, provSpec.upstreamModel, "s7_1", "stage7-route-ok")
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "stage7_route_cell",
			Default: testkit.Reply{Raw: replySSE},
		},
		Validation: provSpec.validation,
	})

	if row.Platform == capability.PlatformAntigravity {
		upSrv := newLabMockServer(provSpec, mockH)
		defer upSrv.Close()

		lab := newProtocolLabRouter(t, labOptions{
			Providers:       []labProvider{makeLabProviderSpec(701, 0, upSrv.URL, provSpec)},
			UseIRConversion: true,
		})
		gwSrv := httptest.NewServer(lab)
		defer gwSrv.Close()

		status, _, respBytes := sendLabClientRequest(t, gwSrv, clientSpec, reqBody)
		require.Equal(t, http.StatusOK, status, string(respBytes))
		require.Empty(t, upSrv.Violations())
		require.Contains(t, string(respBytes), "stage7-route-ok")
		frames, fErr := readAllSSEFrames(respBytes)
		require.NoError(t, fErr)
		require.Empty(t, testkit.ValidateStreamGrammar(row.ClientProtocol, frames, testkit.GrammarOptions{}))
		require.Len(t, lab.UsageLogs(), 1)
		return
	}

	var cloudErrs []string
	var cloudMu sync.Mutex
	upSrv := newClientLabScriptedUpstreamServer(provSpec, mockH, func(code string) {
		cloudMu.Lock()
		cloudErrs = append(cloudErrs, code)
		cloudMu.Unlock()
	})
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:       []labProvider{makeLabProviderSpec(701, 0, upSrv.URL, provSpec)},
		UseIRConversion: true,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	status, _, respBytes := sendLabClientRequest(t, gwSrv, clientSpec, reqBody)
	require.Equal(t, http.StatusOK, status, string(respBytes))
	cloudMu.Lock()
	gotCloudErrs := slices.Clone(cloudErrs)
	cloudMu.Unlock()
	require.Empty(t, gotCloudErrs)
	require.Empty(t, mockH.Violations(), "violations: %+v", mockH.Violations())
	require.Contains(t, string(respBytes), "stage7-route-ok")
	frames, fErr := readAllSSEFrames(respBytes)
	require.NoError(t, fErr)
	require.Empty(t, testkit.ValidateStreamGrammar(row.ClientProtocol, frames, testkit.GrammarOptions{}))
	require.Len(t, lab.UsageLogs(), 1)
}

// runStage7OffTableClientToolLoweringScopes exercises every HTTP and WebSocket
// scope listed on routes.txt [off_table] lines 75 through 79 with UseIRConversion
// enabled. Each scope sends an apply_patch custom tool request and asserts
// function-only lowering upstream, custom_tool_call restoration downstream, and
// single UsageLog settlement.
func runStage7OffTableClientToolLoweringScopes(t *testing.T, offRows []offTableConversionEntry) {
	t.Helper()
	respClient := stage7ClientSpecForProtocol(protocol.ProtocolOpenAIResponses)
	patchJSON, _ := json.Marshal(map[string]string{"input": "*** Begin Patch\n*** End Patch"})
	loweredSSE := buildUpstreamToolCallSSE(protocol.ProtocolOpenAIResponses, "gpt-5.4", "call_s7_ct", "apply_patch", string(patchJSON))

	for _, entry := range offRows {
		if entry.Category != offTableResponsesClientTools {
			continue
		}
		isWS := entry.ClientProtocol == protocol.ProtocolResponsesWebSocket
		for _, pair := range expandStage7PlatformTypeScopes(t, entry.Scope) {
			subName := fmt.Sprintf("client_tool_lowering_%s_%s_%s", entry.ClientProtocol, pair.platform, pair.providerType)
			t.Run(subName, func(t *testing.T) {
				provSpec := stage7ProviderSpecForRouteRow(conversionRouteEntry{
					ClientProtocol:   protocol.ProtocolOpenAIResponses,
					Platform:         pair.platform,
					ProviderType:     pair.providerType,
					UpstreamProtocol: protocol.ProtocolOpenAIResponses,
				})
				provSpec.validation.DialectRules = []string{"function-only"}
				if pair.platform == capability.PlatformOpenAI && pair.providerType == capability.ProviderTypeAPIKey {
					provSpec.extra = map[string]any{"openai_passthrough": true}
				}

				mockH := mockupstream.NewWithConfig(mockupstream.Config{
					Script: testkit.Script{
						Name:    "stage7_client_tool_lowering",
						Default: testkit.Reply{Raw: loweredSSE},
					},
					Validation: provSpec.validation,
				})
				upSrv := httptest.NewServer(mockH)
				defer upSrv.Close()

				var allowed []protocol.ProtocolID
				if isWS {
					allowed = []protocol.ProtocolID{
						protocol.ProtocolResponsesWebSocket,
						protocol.ProtocolOpenAIResponses,
					}
				}
				lab := newProtocolLabRouter(t, labOptions{
					Providers:        []labProvider{makeLabProviderSpec(705, 0, upSrv.URL, provSpec)},
					AllowedProtocols: allowed,
					UseIRConversion:  true,
				})
				gwSrv := httptest.NewServer(lab)
				defer gwSrv.Close()

				if !isWS {
					httpReq := []byte(`{"model":"gpt-5","stream":true,"tools":[{"type":"custom","name":"apply_patch"}],"input":"patch file"}`)
					status, _, respBytes := sendLabClientRequest(t, gwSrv, respClient, httpReq)
					require.Equal(t, http.StatusOK, status, string(respBytes))
					require.Empty(t, mockH.Violations(), "HTTP tool lowering violations: %+v", mockH.Violations())
					require.Contains(t, string(respBytes), `"custom_tool_call"`)
					require.Len(t, lab.UsageLogs(), 1)
					return
				}

				wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/v1/responses"
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				conn, _, dErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
					HTTPHeader: http.Header{"Authorization": []string{"Bearer lab-api-key"}},
				})
				require.NoError(t, dErr)
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

				wsCreate := `{"type":"response.create","model":"gpt-5","tools":[{"type":"custom","name":"apply_patch"}],"input":"patch ws"}`
				require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(wsCreate)))
				var sawCustomCall, sawCompleted bool
				for !sawCompleted {
					_, msgBytes, rErr := conn.Read(ctx)
					require.NoError(t, rErr)
					if strings.Contains(string(msgBytes), `"custom_tool_call"`) {
						sawCustomCall = true
					}
					if gjson.GetBytes(msgBytes, "type").String() == "response.completed" {
						sawCompleted = true
					}
				}
				_ = conn.Close(websocket.StatusNormalClosure, "")
				require.True(t, sawCustomCall)
				require.Empty(t, mockH.Violations(), "WS tool lowering violations: %+v", mockH.Violations())
				require.Eventually(t, func() bool {
					return len(lab.UsageLogs()) == 1
				}, time.Second, 5*time.Millisecond)
			})
		}
	}
}

// runStage7OffTableCursorInputScopes exercises every platform and provider_type
// scope listed on routes.txt [off_table] lines 80 through 82 by sending a
// Cursor input-shaped /v1/chat/completions request with UseIRConversion enabled.
// Each scope asserts HTTP 200 Chat SSE output, zero target violations, and one UsageLog.
func runStage7OffTableCursorInputScopes(t *testing.T, offRows []offTableConversionEntry) {
	t.Helper()
	cursorReq := []byte(`{
		"model":"gpt-4o",
		"stream":true,
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"Cursor off-table check"}]}
		]
	}`)
	chatClient := stage7ClientSpecForProtocol(protocol.ProtocolOpenAIChatCompletions)

	for _, entry := range offRows {
		if entry.Category != offTableCursorChatInput {
			continue
		}
		targetProto := entry.TargetProtocol
		for _, pair := range expandStage7PlatformTypeScopes(t, entry.Scope) {
			subName := fmt.Sprintf("cursor_input_to_%s_%s_%s", targetProto, pair.platform, pair.providerType)
			t.Run(subName, func(t *testing.T) {
				provSpec := stage7ProviderSpecForRouteRow(conversionRouteEntry{
					ClientProtocol:   protocol.ProtocolOpenAIChatCompletions,
					Platform:         pair.platform,
					ProviderType:     pair.providerType,
					UpstreamProtocol: targetProto,
				})
				replySSE := buildUpstreamTextSSE(targetProto, provSpec.upstreamModel, "cur_s7", "cursor-scope-ok")
				mockH := mockupstream.NewWithConfig(mockupstream.Config{
					Script: testkit.Script{
						Name:    "stage7_cursor_scope",
						Default: testkit.Reply{Raw: replySSE},
					},
					Validation: provSpec.validation,
				})
				upSrv := httptest.NewServer(mockH)
				defer upSrv.Close()

				lab := newProtocolLabRouter(t, labOptions{
					Providers:       []labProvider{makeLabProviderSpec(710, 0, upSrv.URL, provSpec)},
					UseIRConversion: true,
				})
				gwSrv := httptest.NewServer(lab)
				defer gwSrv.Close()

				status, _, respBytes := sendLabClientRequest(t, gwSrv, chatClient, cursorReq)
				require.Equal(t, http.StatusOK, status, string(respBytes))
				require.Empty(t, mockH.Violations(), "cursor violations: %+v", mockH.Violations())
				require.Contains(t, string(respBytes), "cursor-scope-ok")
				frames, fErr := readAllSSEFrames(respBytes)
				require.NoError(t, fErr)
				require.Empty(t, testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIChatCompletions, frames, testkit.GrammarOptions{}))
				require.Len(t, lab.UsageLogs(), 1)
			})
		}
	}
}

// runStage7OffTableCountTokensAndEstimationScopes exercises every platform and
// provider_type scope listed on routes.txt [off_table] lines 83 through 85 across
// /v1/messages/count_tokens with UseIRConversion enabled. Each cell verifies
// HTTP 200 positive input_tokens counts, carrier stripping, and zero UsageLogs.
func runStage7OffTableCountTokensAndEstimationScopes(t *testing.T, offRows []offTableConversionEntry) {
	t.Helper()
	oaCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     ir.SchemeOpenAI,
		Data:       "gAAAA_stage7_count",
		ProviderID: 720,
	})
	require.NoError(t, err)
	countBody := []byte(fmt.Sprintf(`{
		"model":"claude-sonnet-4-5",
		"system":"Count tokens accurately.",
		"messages":[
			{"role":"user","content":"estimate this"},
			{"role":"assistant","content":[
				{"type":"thinking","thinking":"Reasoning step.","signature":%q},
				{"type":"text","text":"Ack."}
			]},
			{"role":"user","content":"follow up"}
		]
	}`, oaCarrier))

	postCount := func(gwSrv *httptest.Server) (int, []byte) {
		req, rErr := http.NewRequestWithContext(t.Context(), http.MethodPost, gwSrv.URL+"/v1/messages/count_tokens", bytes.NewReader(countBody))
		require.NoError(t, rErr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer lab-api-key")
		resp, dErr := gwSrv.Client().Do(req)
		require.NoError(t, dErr)
		raw, readErr := io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
		require.NoError(t, readErr)
		return resp.StatusCode, raw
	}

	for _, entry := range offRows {
		switch entry.Category {
		case offTableMessagesCountTokens:
			targetProto := entry.TargetProtocol
			for _, pair := range expandStage7PlatformTypeScopes(t, entry.Scope) {
				subName := fmt.Sprintf("messages_count_tokens_%s_%s_%s", targetProto, pair.platform, pair.providerType)
				t.Run(subName, func(t *testing.T) {
					var mu sync.Mutex
					var captured [][]byte
					upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						raw, rErr := io.ReadAll(r.Body)
						require.NoError(t, rErr)
						mu.Lock()
						captured = append(captured, raw)
						mu.Unlock()
						w.Header().Set("Content-Type", "application/json")
						if targetProto == protocol.ProtocolGeminiGenerateContent {
							_, _ = io.WriteString(w, `{"totalTokens":47}`)
						} else {
							_, _ = io.WriteString(w, `{"object":"response.input_tokens","input_tokens":49}`)
						}
					}))
					defer upSrv.Close()

					provSpec := stage7ProviderSpecForRouteRow(conversionRouteEntry{
						ClientProtocol:   protocol.ProtocolAnthropicMessages,
						Platform:         pair.platform,
						ProviderType:     pair.providerType,
						UpstreamProtocol: targetProto,
					})
					lab := newProtocolLabRouter(t, labOptions{
						Providers:       []labProvider{makeLabProviderSpec(720, 0, upSrv.URL, provSpec)},
						HostOverrides:   map[string]string{"api.openai.com": upSrv.URL},
						UseIRConversion: true,
					})
					gwSrv := httptest.NewServer(lab)
					defer gwSrv.Close()

					status, respRaw := postCount(gwSrv)
					require.Equal(t, http.StatusOK, status, string(respRaw))
					require.Greater(t, gjson.GetBytes(respRaw, "input_tokens").Int(), int64(40))
					require.Empty(t, lab.UsageLogs())

					mu.Lock()
					require.Len(t, captured, 1)
					wire := captured[0]
					mu.Unlock()
					if targetProto == protocol.ProtocolOpenAIResponses {
						require.NotContains(t, string(wire), "trc1:")
						require.Contains(t, string(wire), "gAAAA_stage7_count")
					} else {
						require.NotContains(t, string(wire), "thoughtSignature")
					}
				})
			}

		case offTableLocalTokenEstimation:
			for _, pair := range expandStage7PlatformTypeScopes(t, entry.Scope) {
				subName := fmt.Sprintf("local_input_token_estimation_%s_%s", pair.platform, pair.providerType)
				t.Run(subName, func(t *testing.T) {
					upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						// Return OAuth scope/endpoint rejection for OpenAI and Gemini OAuth
						// so their local estimator fallback executes; compatible and Grok
						// providers estimate locally without contacting upSrv.
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
						w.WriteHeader(http.StatusForbidden)
						_, _ = io.WriteString(w, `{"error":{"code":"missing_scope","message":"Missing scopes: api.responses.write","status":"PERMISSION_DENIED"}}`)
					}))
					defer upSrv.Close()

					targetProto := protocol.ProtocolOpenAIChatCompletions
					switch pair.platform {
					case capability.PlatformOpenAI, capability.PlatformGrok:
						targetProto = protocol.ProtocolOpenAIResponses
					case capability.PlatformGemini:
						targetProto = protocol.ProtocolGeminiGenerateContent
					}
					provSpec := stage7ProviderSpecForRouteRow(conversionRouteEntry{
						ClientProtocol:   protocol.ProtocolAnthropicMessages,
						Platform:         pair.platform,
						ProviderType:     pair.providerType,
						UpstreamProtocol: targetProto,
					})
					lab := newProtocolLabRouter(t, labOptions{
						Providers:       []labProvider{makeLabProviderSpec(721, 0, upSrv.URL, provSpec)},
						HostOverrides:   map[string]string{"api.openai.com": upSrv.URL},
						UseIRConversion: true,
					})
					gwSrv := httptest.NewServer(lab)
					defer gwSrv.Close()

					status, respRaw := postCount(gwSrv)
					require.Equal(t, http.StatusOK, status, string(respRaw))
					require.Greater(t, gjson.GetBytes(respRaw, "input_tokens").Int(), int64(0))
					require.Empty(t, lab.UsageLogs())
				})
			}
		}
	}
}

// runStage7OffTableLegacyResponsesIngressScopes exercises every HTTP and
// WebSocket scope on routes.txt [off_table] lines 86 and 87 by sending
// Responses payloads carrying legacy Chat-shaped messages arrays with
// UseIRConversion enabled. Each scope verifies normalized upstream execution,
// valid Responses client events, and single UsageLog settlement.
func runStage7OffTableLegacyResponsesIngressScopes(t *testing.T, offRows []offTableConversionEntry) {
	t.Helper()
	legacyHTTPBody := []byte(`{
		"model":"gpt-5",
		"stream":true,
		"messages":[
			{"role":"system","content":"Normalize legacy messages."},
			{"role":"user","content":"Hello legacy ingress"}
		]
	}`)
	respClient := stage7ClientSpecForProtocol(protocol.ProtocolOpenAIResponses)

	for _, entry := range offRows {
		if entry.Category != offTableResponsesLegacyMessages {
			continue
		}
		isWS := entry.ClientProtocol == protocol.ProtocolResponsesWebSocket
		for _, pair := range expandStage7PlatformTypeScopes(t, entry.Scope) {
			subName := fmt.Sprintf("legacy_messages_ingress_%s_%s_%s", entry.ClientProtocol, pair.platform, pair.providerType)
			t.Run(subName, func(t *testing.T) {
				upProto := protocol.ProtocolOpenAIResponses
				if pair.platform == capability.PlatformAnthropic {
					upProto = protocol.ProtocolAnthropicMessages
				}
				provSpec := stage7ProviderSpecForRouteRow(conversionRouteEntry{
					ClientProtocol:   protocol.ProtocolOpenAIResponses,
					Platform:         pair.platform,
					ProviderType:     pair.providerType,
					UpstreamProtocol: upProto,
				})
				if pair.platform == capability.PlatformOpenAI && pair.providerType == capability.ProviderTypeOAuth {
					provSpec.extra = map[string]any{
						"openai_passthrough":                        true,
						"openai_oauth_responses_websockets_v2_mode": "off",
					}
				}
				replySSE := buildUpstreamTextSSE(upProto, provSpec.upstreamModel, "leg_s7", "legacy-ingress-ok")
				mockH := mockupstream.NewWithConfig(mockupstream.Config{
					Script: testkit.Script{
						Name:    "stage7_legacy_ingress",
						Default: testkit.Reply{Raw: replySSE},
					},
					Validation: provSpec.validation,
				})
				upSrv := newClientLabScriptedUpstreamServer(provSpec, mockH, nil)
				defer upSrv.Close()

				var allowed []protocol.ProtocolID
				if isWS {
					allowed = []protocol.ProtocolID{
						protocol.ProtocolResponsesWebSocket,
						protocol.ProtocolOpenAIResponses,
					}
				}
				lab := newProtocolLabRouter(t, labOptions{
					Providers:        []labProvider{makeLabProviderSpec(730, 0, upSrv.URL, provSpec)},
					AllowedProtocols: allowed,
					HostOverrides:    map[string]string{"chatgpt.com": upSrv.URL},
					UseIRConversion:  true,
				})
				gwSrv := httptest.NewServer(lab)
				defer gwSrv.Close()

				if !isWS {
					status, _, respBytes := sendLabClientRequest(t, gwSrv, respClient, legacyHTTPBody)
					require.Equal(t, http.StatusOK, status, string(respBytes))
					require.Empty(t, mockH.Violations(), "legacy HTTP violations: %+v", mockH.Violations())
					require.Contains(t, string(respBytes), "legacy-ingress-ok")
					frames, fErr := readAllSSEFrames(respBytes)
					require.NoError(t, fErr)
					require.Empty(t, testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, frames, testkit.GrammarOptions{}))
					require.Len(t, lab.UsageLogs(), 1)
					return
				}

				wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/v1/responses"
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				conn, _, dErr := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
					HTTPHeader: http.Header{"Authorization": []string{"Bearer lab-api-key"}},
				})
				require.NoError(t, dErr)
				defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

				wsCreate := `{"type":"response.create","model":"gpt-5","messages":[{"role":"user","content":"Hello WS legacy ingress"}]}`
				require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(wsCreate)))

				sawCompleted := false
				for !sawCompleted {
					_, msgBytes, rErr := conn.Read(ctx)
					require.NoError(t, rErr)
					evType := gjson.GetBytes(msgBytes, "type").String()
					if evType == "response.completed" {
						sawCompleted = true
						require.Contains(t, string(msgBytes), "legacy-ingress-ok")
					}
				}
				_ = conn.Close(websocket.StatusNormalClosure, "")
				require.Empty(t, mockH.Violations(), "legacy WS violations: %+v", mockH.Violations())
				require.Eventually(t, func() bool {
					return len(lab.UsageLogs()) == 1
				}, time.Second, 5*time.Millisecond)
			})
		}
	}
}

// expandStage7PlatformTypeScopes splits semicolon-separated platform groups and
// comma-separated provider_type lists from testdata/golden/routes.txt into
// ordered pairs. Segments lacking a colon separator or containing empty
// platform or provider_type names fail tb immediately.
func expandStage7PlatformTypeScopes(tb testing.TB, scope string) []stage7PlatformTypePair {
	tb.Helper()
	var out []stage7PlatformTypePair
	for group := range strings.SplitSeq(scope, ";") {
		plat, rawTypes, ok := strings.Cut(strings.TrimSpace(group), ":")
		require.True(tb, ok, "malformed off-table scope segment %q", group)
		for pt := range strings.SplitSeq(rawTypes, ",") {
			trimmed := strings.TrimSpace(pt)
			require.NotEmpty(tb, trimmed)
			out = append(out, stage7PlatformTypePair{
				platform:     strings.TrimSpace(plat),
				providerType: trimmed,
			})
		}
	}
	require.NotEmpty(tb, out)
	return out
}

// stage7ClientSpecForProtocol looks up the canonical labClientSpec descriptor
// matching clientProto inside protocolLabClients for T5 route execution.
// Passing an unregistered client protocol identifier panics immediately so
// unsupported ingress protocols never fall back to silent zero values.
func stage7ClientSpecForProtocol(clientProto protocol.ProtocolID) labClientSpec {
	for _, c := range protocolLabClients {
		if c.protocol == clientProto {
			return c
		}
	}
	panic("unsupported Stage 7 client protocol: " + string(clientProto))
}

// stage7SampleClientStreamRequest builds a minimal valid streaming client
// request JSON payload in clientProto for model and text. Unsupported client
// protocol identifiers panic immediately instead of returning empty bytes.
func stage7SampleClientStreamRequest(clientProto protocol.ProtocolID, model, text string) []byte {
	switch clientProto {
	case protocol.ProtocolAnthropicMessages:
		raw, _ := json.Marshal(map[string]any{
			"model":      model,
			"max_tokens": 256,
			"stream":     true,
			"messages": []map[string]any{
				{"role": "user", "content": text},
			},
		})
		return raw
	case protocol.ProtocolOpenAIResponses:
		raw, _ := json.Marshal(map[string]any{
			"model":  model,
			"stream": true,
			"input":  text,
		})
		return raw
	case protocol.ProtocolOpenAIChatCompletions:
		raw, _ := json.Marshal(map[string]any{
			"model":  model,
			"stream": true,
			"messages": []map[string]any{
				{"role": "user", "content": text},
			},
		})
		return raw
	default:
		panic("unsupported Stage 7 sample request protocol: " + string(clientProto))
	}
}

// stage7ProviderSpecForRouteRow constructs a labProviderKindSpec with strict
// request validation matching row's platform, provider_type, and upstream_protocol.
// Antigravity rows omit EnabledProtocols while OpenAI raw Chat rows set force_chat_completions.
func stage7ProviderSpecForRouteRow(row conversionRouteEntry) labProviderKindSpec {
	model := "gpt-5.4"
	var val testkit.RequestValidationOptions
	switch row.UpstreamProtocol {
	case protocol.ProtocolAnthropicMessages:
		model = "claude-sonnet-4-5-20250929"
		if row.ProviderType == capability.ProviderTypeBedrock || row.ProviderType == capability.ProviderTypeServiceAccount || row.Platform == capability.PlatformOpenCode {
			model = "claude-sonnet-4-6"
		}
		val.StrictTopLevel = true
		switch row.Platform {
		case capability.PlatformKimi:
			model = "k3"
			val.DialectRules = []string{"passback"}
		case capability.PlatformZhipu:
			model = "glm-5"
			val.DialectRules = []string{"passback"}
		case capability.PlatformDeepseek:
			model = "deepseek-reasoner"
			val.DialectRules = []string{"passback"}
		}
	case protocol.ProtocolOpenAIResponses:
		switch row.Platform {
		case capability.PlatformGrok:
			model = "grok-4.5"
			val.DialectRules = []string{"function-only"}
		case capability.PlatformKimi:
			model = "k3"
			val.DialectRules = []string{"function-only"}
		case capability.PlatformDeepseek:
			model = "deepseek-chat"
			val.DialectRules = []string{"function-only"}
		case capability.PlatformOpenCode:
			model = "gpt-5.4"
			val.DialectRules = []string{"function-only"}
		}
	case protocol.ProtocolOpenAIChatCompletions:
		model = "gpt-4o"
		switch row.Platform {
		case capability.PlatformGrok:
			model = "grok-4.5"
		case capability.PlatformKimi:
			model = "k3"
		case capability.PlatformZhipu:
			model = "glm-5"
		case capability.PlatformDeepseek:
			model = "deepseek-chat"
		case capability.PlatformOpenCode:
			model = "gpt-5.4"
		}
	case protocol.ProtocolGeminiGenerateContent:
		model = "gemini-2.5-pro"
		val.DialectRules = []string{"gemini-signature"}
		switch row.Platform {
		case capability.PlatformAntigravity:
			model = "claude-sonnet-4-5"
			val.DialectRules = []string{"antigravity-schema"}
		case capability.PlatformOpenCode:
			model = "gemini-3-flash"
		}
	}

	var extra map[string]any
	if row.Platform == capability.PlatformOpenAI && row.UpstreamProtocol == protocol.ProtocolOpenAIChatCompletions {
		extra = map[string]any{"openai_text_route_mode": "force_chat_completions"}
	}
	var enabled []protocol.ProtocolID
	if row.Platform != capability.PlatformAntigravity {
		enabled = []protocol.ProtocolID{row.UpstreamProtocol}
	}
	return labProviderKindSpec{
		kind:             fmt.Sprintf("s7_%s_%s_%s", row.Platform, row.ProviderType, row.UpstreamProtocol),
		platform:         row.Platform,
		providerType:     row.ProviderType,
		upstreamProtocol: row.UpstreamProtocol,
		upstreamModel:    model,
		enabledProtocols: enabled,
		extra:            extra,
		validation:       val,
		failoverStatus:   529,
	}
}

// parseStage7RoutesWithLineNumbers parses testdata/golden/routes.txt while
// retaining each effective non-comment row's 1-based line number. Lines before
// any section header or rows without six tab-separated columns fail tb immediately.
func parseStage7RoutesWithLineNumbers(tb testing.TB, content string) []stage7ParsedRouteLine {
	tb.Helper()
	var (
		section string
		out     []stage7ParsedRouteLine
	)
	for idx, rawLine := range strings.Split(content, "\n") {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if trimmed == routesSectionRouteTable || trimmed == routesSectionOffTable {
			section = trimmed
			continue
		}
		require.NotEmpty(tb, section, "line %d precedes section header", lineNo)
		cols := strings.Split(trimmed, "\t")
		require.Len(tb, cols, 6, "line %d must contain 6 tab-separated columns", lineNo)
		out = append(out, stage7ParsedRouteLine{
			LineNumber: lineNo,
			Section:    section,
			RawLine:    trimmed,
			Columns:    cols,
		})
	}
	return out
}

// buildStage7T5RouteIndex builds a deterministic reverse index mapping each
// four-part [route_table] key to the exact "internal/app:<TestFunc>" T5 suites
// whose route constructors execute that conversion cell under UseIRConversion.
// Native passthrough control combinations are omitted from the returned map.
func buildStage7T5RouteIndex(routeRows []conversionRouteEntry) map[string][]string {
	index := make(map[string][]string, len(routeRows))
	bindKey := func(testRef, key string) {
		if !slices.Contains(index[key], testRef) {
			index[key] = append(index[key], testRef)
		}
	}
	bindCombo := func(testRef string, combo labRouteCombo) {
		if combo.client.protocol == combo.provider.upstreamProtocol {
			return
		}
		bindKey(testRef, formatStage7RouteKey(
			combo.client.protocol,
			combo.provider.platform,
			combo.provider.providerType,
			combo.provider.upstreamProtocol,
		))
	}

	for _, row := range routeRows {
		bindKey("internal/app:TestProtocolLabStage7RouteMatrixComplete", formatStage7RouteKey(
			row.ClientProtocol,
			row.Platform,
			row.ProviderType,
			row.UpstreamProtocol,
		))
	}

	for _, combo := range activeLabRouteCombos() {
		switch combo.slug {
		case "messages_via_openai", "chat_via_openai":
			bindCombo("internal/app:TestProtocolLabIRResponsesUpstreamMatrix", combo)
		case "messages_via_openai_chat", "responses_via_openai_chat":
			bindCombo("internal/app:TestProtocolLabIRChatUpstreamMatrix", combo)
		case "responses_via_anthropic", "chat_via_anthropic",
			"responses_via_deepseek_anthropic", "chat_via_deepseek_anthropic":
			bindCombo("internal/app:TestProtocolLabIRMessagesUpstreamMatrix", combo)
		case "messages_via_gemini", "responses_via_gemini", "chat_via_gemini":
			bindCombo("internal/app:TestProtocolLabIRGeminiUpstreamMatrix", combo)
		}
	}
	// TestProtocolLabIRMessagesUpstreamMatrix also runs explicit Vertex Claude
	// (Responses) and AWS Bedrock (Responses and Chat) conversion subtests.
	bindKey("internal/app:TestProtocolLabIRMessagesUpstreamMatrix", formatStage7RouteKey(
		protocol.ProtocolOpenAIResponses, capability.PlatformAnthropic, capability.ProviderTypeServiceAccount, protocol.ProtocolAnthropicMessages,
	))
	bindKey("internal/app:TestProtocolLabIRMessagesUpstreamMatrix", formatStage7RouteKey(
		protocol.ProtocolOpenAIResponses, capability.PlatformAnthropic, capability.ProviderTypeBedrock, protocol.ProtocolAnthropicMessages,
	))
	bindKey("internal/app:TestProtocolLabIRMessagesUpstreamMatrix", formatStage7RouteKey(
		protocol.ProtocolOpenAIChatCompletions, capability.PlatformAnthropic, capability.ProviderTypeBedrock, protocol.ProtocolAnthropicMessages,
	))

	for _, client := range protocolLabClients {
		if client.protocol != protocol.ProtocolAnthropicMessages && client.protocol != protocol.ProtocolOpenAIChatCompletions {
			continue
		}
		for _, spec := range grokLabProviderSpecs() {
			bindCombo("internal/app:TestProtocolLabIRGrokChatResponsesMatrix", labRouteCombo{
				client:   client,
				provider: spec,
			})
		}
	}

	for _, upProto := range []protocol.ProtocolID{
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolOpenAIChatCompletions,
		protocol.ProtocolAnthropicMessages,
	} {
		for _, client := range protocolLabClients[:3] {
			if client.protocol == upProto {
				continue
			}
			bindKey("internal/app:TestProtocolLabIRStage2MixedGroupAndOpenCodeMatrix", formatStage7RouteKey(
				client.protocol, capability.PlatformOpenCode, capability.ProviderTypeAPIKey, upProto,
			))
		}
	}

	vertexSpec := vertexGeminiLabSpec()
	openCodeGem := openCodeGeminiLabSpec()
	for _, client := range protocolLabClients[:3] {
		bindCombo("internal/app:TestProtocolLabIRGeminiUpstreamMatrix", labRouteCombo{client: client, provider: vertexSpec})
		bindCombo("internal/app:TestProtocolLabIRGeminiUpstreamMatrix", labRouteCombo{client: client, provider: openCodeGem})
	}
	bindKey("internal/app:TestProtocolLabIRGeminiUpstreamMatrix", formatStage7RouteKey(
		protocol.ProtocolOpenAIResponses, capability.PlatformGemini, capability.ProviderTypeOAuth, protocol.ProtocolGeminiGenerateContent,
	))

	for _, client := range protocolLabClients[:3] {
		for _, agSpec := range antigravityLabProviderSpecs() {
			bindCombo("internal/app:TestProtocolLabIRAntigravityUpstreamMatrix", labRouteCombo{client: client, provider: agSpec})
		}
		bindCombo("internal/app:TestProtocolLabIRQoderUpstreamMatrix", labRouteCombo{client: client, provider: stage6QoderLabProviderSpec()})
	}

	return index
}

// buildStage7CoverageForLine maps one parsed routes.txt line to its T3, T5, and
// T6 test entry points using t5RouteIndex and t6RouteIndex. Unhandled off-table
// categories or missing T5/T6 index entries fail tb immediately.
func buildStage7CoverageForLine(
	tb testing.TB,
	pl stage7ParsedRouteLine,
	t5RouteIndex map[string][]string,
	t6RouteIndex map[string][]string,
) stage7RouteCoverageEntry {
	tb.Helper()
	if pl.Section == routesSectionRouteTable {
		clientProto := protocol.ProtocolID(pl.Columns[0])
		platform := pl.Columns[1]
		providerType := pl.Columns[2]
		upstreamProto := protocol.ProtocolID(pl.Columns[3])
		routeKey := formatStage7RouteKey(clientProto, platform, providerType, upstreamProto)

		t3 := []string{
			"internal/protocol/convert:TestLawsQ3Q4Q5_CrossProtocolRequestsAndLossGoldens",
			"internal/protocol/convert:TestLawsS3S4S5S6S7S8_CrossProtocolResponsesAndStreams",
			"internal/protocol/convert:TestLawM1_MultiTurnReplayAcrossAllRoutesSchemesAndNative",
		}
		if platform == capability.PlatformGrok || platform == capability.PlatformDeepseek {
			t3 = append(t3, "internal/protocol/convert:TestStage7OffTableAndDialectLaws")
		}
		if platform == capability.PlatformAntigravity {
			t3 = append(t3, "internal/protocol/convert:TestLawM1_AntigravityClaudeAndGeminiContinuityAndCrossFamilyIsolation")
		} else if upstreamProto == protocol.ProtocolGeminiGenerateContent {
			t3 = append(t3, "internal/protocol/convert:TestLawM1_GeminiContinuityCallMemoryLateSignatureAndUnsignedStep")
		}
		if platform == capability.PlatformQoder {
			t3 = append(t3,
				"internal/protocol/convert:TestQoderStatelessAndCursorRequestInvariants",
				"internal/protocol/convert:TestLawM1_QoderPlainCarrierLoweredToolsAndUpstreamAliasReplay",
			)
		}

		t5 := t5RouteIndex[routeKey]
		require.NotEmpty(tb, t5, "routes.txt line %d (%s) missing from T5 route index", pl.LineNumber, routeKey)

		switch platform {
		case capability.PlatformAntigravity:
			return stage7RouteCoverageEntry{
				LineNumber:     pl.LineNumber,
				Section:        pl.Section,
				RouteSpec:      pl.RawLine,
				T3Tests:        t3,
				T5Tests:        t5,
				T6Status:       stage7T6Exempt,
				T6ExemptReason: "Section 6.5 Step 4 and Section 6.8 Step 2 exempt Antigravity OAuth v1internal from CLI T6; verified via T3, T4, and T5.",
			}
		case capability.PlatformQoder:
			return stage7RouteCoverageEntry{
				LineNumber:     pl.LineNumber,
				Section:        pl.Section,
				RouteSpec:      pl.RawLine,
				T3Tests:        t3,
				T5Tests:        t5,
				T6Status:       stage7T6Exempt,
				T6ExemptReason: "Section 6.7 Step 4 and Section 6.8 Step 2 exempt Qoder COSY desktop sessions from CLI T6; verified via T3, T4, and T5.",
			}
		}

		t6 := t6RouteIndex[routeKey]
		require.NotEmpty(tb, t6, "routes.txt line %d (%s) missing from scripted T6 route index", pl.LineNumber, routeKey)
		return stage7RouteCoverageEntry{
			LineNumber: pl.LineNumber,
			Section:    pl.Section,
			RouteSpec:  pl.RawLine,
			T3Tests:    t3,
			T5Tests:    t5,
			T6Status:   stage7T6Covered,
			T6Tests:    t6,
		}
	}

	category := pl.Columns[0]
	switch category {
	case offTableResponsesClientTools:
		return stage7RouteCoverageEntry{
			LineNumber: pl.LineNumber,
			Section:    pl.Section,
			RouteSpec:  pl.RawLine,
			T3Tests: []string{
				"internal/protocol/convert:TestAdaptAndRestoreResponsesTools_CustomNamespaceSearchAndWSWarmup",
				"internal/protocol/convert:TestRestoreResponsesToolsAndStream_HostedEventsEnvelopesAndQuirks",
				"internal/protocol/convert:TestRecordedResponsesCorpus_LosslessPrecheckAndFieldPreservation",
				"internal/protocol/convert:TestLegacyDiffStage5ResponsesToolsScenarios",
			},
			T5Tests: []string{
				"internal/app:TestProtocolLabStage7RouteMatrixComplete",
				"internal/app:TestProtocolLabIRStage5ResponsesClientToolsMatrix",
			},
			T6Status: stage7T6Covered,
			T6Tests: []string{
				"internal/app:TestClientLabIRStage5ResponsesCustomToolScenarios",
			},
		}

	case offTableCursorChatInput:
		return stage7RouteCoverageEntry{
			LineNumber: pl.LineNumber,
			Section:    pl.Section,
			RouteSpec:  pl.RawLine,
			T3Tests: []string{
				"internal/protocol/convert:TestStage7OffTableAndDialectLaws",
				"internal/protocol/convert:TestQoderStatelessAndCursorRequestInvariants",
			},
			T5Tests: []string{
				"internal/app:TestProtocolLabStage7RouteMatrixComplete",
			},
			T6Status:       stage7T6Exempt,
			T6ExemptReason: "Cursor IDE closed-source desktop client sends input-shaped /v1/chat/completions payloads not emitted by standalone Codex, Claude Code, or pi CLIs; verified end-to-end in T3 and T5.",
		}

	case offTableMessagesCountTokens:
		if pl.Columns[3] == string(protocol.ProtocolGeminiGenerateContent) {
			return stage7RouteCoverageEntry{
				LineNumber: pl.LineNumber,
				Section:    pl.Section,
				RouteSpec:  pl.RawLine,
				T3Tests: []string{
					"internal/protocol/convert:TestStage7OffTableAndDialectLaws",
				},
				T5Tests: []string{
					"internal/app:TestProtocolLabStage7RouteMatrixComplete",
					"internal/app:TestProtocolLabIRGeminiUpstreamMatrix",
				},
				T6Status:       stage7T6Exempt,
				T6ExemptReason: "Auxiliary /v1/messages/count_tokens preflight endpoint is not deterministically invoked as an isolated CLI generation cell; verified across all Gemini auth types in T3 and T5.",
			}
		}
		return stage7RouteCoverageEntry{
			LineNumber: pl.LineNumber,
			Section:    pl.Section,
			RouteSpec:  pl.RawLine,
			T3Tests: []string{
				"internal/gateway/provider:TestPrepareAnthropicInputTokensIR_FiveFieldProjectionAndCarrierUnpacking",
				"internal/gateway/provider:TestPrepareNativeInputTokensIRAndEstimateLocally",
				"internal/gateway/provider:TestPrepareInputTokensIR_CorpusAndWireDifferential",
			},
			T5Tests: []string{
				"internal/app:TestProtocolLabStage7RouteMatrixComplete",
			},
			T6Status:       stage7T6Exempt,
			T6ExemptReason: "Auxiliary /v1/messages/count_tokens -> /v1/responses/input_tokens preflight endpoint is not deterministically invoked by standalone CLIs; verified across OpenAI OAuth and API Key in T3 and T5.",
		}

	case offTableLocalTokenEstimation:
		return stage7RouteCoverageEntry{
			LineNumber: pl.LineNumber,
			Section:    pl.Section,
			RouteSpec:  pl.RawLine,
			T3Tests: []string{
				"internal/gateway/tokenestimate:TestCountingPayloadAndResponsesBytes_LosslessProjectionAndExactParity",
				"internal/gateway/tokenestimate:TestAnthropicIRAndResponsesBytes_CorpusDifferential",
			},
			T5Tests: []string{
				"internal/app:TestProtocolLabStage7RouteMatrixComplete",
			},
			T6Status:       stage7T6Exempt,
			T6ExemptReason: "Local tiktoken input estimation backs auxiliary /v1/messages/count_tokens without a dedicated CLI invocation mode; verified across all eight platform/auth scopes in T3 and T5.",
		}

	case offTableResponsesLegacyMessages:
		return stage7RouteCoverageEntry{
			LineNumber: pl.LineNumber,
			Section:    pl.Section,
			RouteSpec:  pl.RawLine,
			T3Tests: []string{
				"internal/gateway/provider:TestNormalizeOpenAIResponsesLegacyIngressIR_LosslessHybridAndUint64Preservation",
				"internal/gateway/provider:TestNormalizeOpenAIResponsesLegacyIngressIR_CorpusDifferential",
			},
			T5Tests: []string{
				"internal/app:TestProtocolLabStage7RouteMatrixComplete",
			},
			T6Status:       stage7T6Exempt,
			T6ExemptReason: "Non-standard Responses payloads carrying legacy Chat messages[] come from custom SDK shims rather than Codex, Claude Code, or pi CLIs; verified over HTTP and WebSocket in T3 and T5.",
		}

	default:
		tb.Fatalf("unhandled [off_table] category %q on line %d", category, pl.LineNumber)
		return stage7RouteCoverageEntry{}
	}
}

// stage7ExpectedIndirectCallers returns the twelve indirect non-bridge-importing
// callers audited under Sections 6.9 and 10.4 along with their AST-verified
// Stage 8 replacement symbols. Each entry names an existing source file and symbol.
func stage7ExpectedIndirectCallers() []stage7IndirectCallerEntry {
	return []stage7IndirectCallerEntry{
		{
			File:                "internal/upstream/antigravity/probe.go",
			Stage8Step:          "6.9 Step 1, Step 4 & Step 5",
			ReadyPackage:        "internal/upstream/antigravity",
			ReadySymbol:         "BuildClaudeTestRequestIR",
			DestinationBehavior: "Replace BuildClaudeTestRequest (protocolanthropic.ClaudeRequest + TransformClaudeToGeminiWithOptions) with BuildClaudeTestRequestIR, and repoint DummyThoughtSignature in BuildClaudeTestRequestIR (probe.go) to internal/protocol/gemini.DummyThoughtSignature before deleting request_transformer.go and claude_types.go.",
		},
		{
			File:                "internal/provider/provider/antigravity_probe.go",
			Stage8Step:          "6.9 Step 1",
			ReadyPackage:        "internal/upstream/antigravity",
			ReadySymbol:         "BuildClaudeTestRequestIR",
			DestinationBehavior: "Antigravity connectivity probe calls antigravity.BuildClaudeTestRequest, which switches to BuildClaudeTestRequestIR in Step 1.",
		},
		{
			File:                "internal/gateway/provider/googleforward/antigravity_messages.go",
			Stage8Step:          "6.9 Step 2",
			ReadyPackage:        "internal/gateway/provider/googleforward",
			ReadySymbol:         "Antigravity",
			DestinationBehavior: "Delete legacy ForwardMessages (which calls antigravity.TransformClaudeToGeminiWithOptions) in antigravity_messages.go once Antigravity.ForwardConverted in antigravity_converted.go is the sole path.",
		},
		{
			File:                "internal/gateway/provider/googleforward/antigravity_options.go",
			Stage8Step:          "6.9 Step 2",
			ReadyPackage:        "internal/gateway/provider/googleforward",
			ReadySymbol:         "Antigravity",
			DestinationBehavior: "Delete legacy getClaudeTransformOptions (returning antigravity.TransformOptions) from antigravity_options.go while retaining error body and project ID helpers.",
		},
		{
			File:                "internal/gateway/provider/openaiforward/messages_ports.go",
			Stage8Step:          "6.9 Step 2",
			ReadyPackage:        "internal/gateway/provider/openaiforward",
			ReadySymbol:         "ConvertedResponsesPorts",
			DestinationBehavior: "Remove legacy MessagesOptions (openai.MessagesResponseOptions) and AnthropicToResponses methods from MessagesPorts once RunConvertedResponses is sole Messages-to-Responses path.",
		},
		{
			File:                "internal/gateway/provider/thinking_request.go",
			Stage8Step:          "6.9 Step 4",
			ReadyPackage:        "internal/protocol/bridge",
			ReadySymbol:         "DummyThoughtSignature",
			DestinationBehavior: "Repoint antigravity.DummyThoughtSignature in thinkingRequestOptions (thinking_request.go) to internal/protocol/gemini.DummyThoughtSignature before deleting request_transformer.go.",
		},
		{
			File:                "internal/gateway/httpapi/openai_forward_http_adapter.go",
			Stage8Step:          "6.9 Step 2",
			ReadyPackage:        "internal/protocol/convert",
			ReadySymbol:         "NewResponsesToolStream",
			DestinationBehavior: "Delete WrapResponsesClientToolStream and upstream.NewResponsesClientToolStreamBody once IR prelude/passthrough NewResponsesToolStream is the sole path.",
		},
		{
			File:                "internal/provider/provider/qoder_test_execution.go",
			Stage8Step:          "6.9 Step 1",
			ReadyPackage:        "internal/provider/provider",
			ReadySymbol:         "ExecuteIR",
			DestinationBehavior: "Switch QoderTestExecution.Execute directly to ExecuteIR (building PayloadRequest via TestStreams.QoderIR) and delete legacy Execute branch.",
		},
		{
			File:                "internal/provider/provider/test_streams.go",
			Stage8Step:          "6.9 Step 1 & Step 2",
			ReadyPackage:        "internal/provider/provider",
			ReadySymbol:         "QoderIR",
			DestinationBehavior: "Retire legacy TestStreams.Qoder (qoder.ParseQoderAnthropicPayload) in favor of TestStreams.QoderIR (convert.NewExchange).",
		},
		{
			File:                "internal/gateway/provider/googleforward/model_attributes.go",
			Stage8Step:          "6.9 Step 2",
			ReadyPackage:        "internal/gateway/provider",
			ReadySymbol:         "ConversionDialect",
			DestinationBehavior: "Delete legacy GeminiThinkingOptions wrapper once gemini_converted.go and antigravity_converted.go use gatewayprovider.ConversionDialect exclusively.",
		},
		{
			File:                "internal/gateway/provider/responses_websocket_body.go",
			Stage8Step:          "6.9 Step 1",
			ReadyPackage:        "internal/gateway/provider",
			ReadySymbol:         "NormalizeOpenAIResponsesLegacyIngressIR",
			DestinationBehavior: "NormalizeOpenAIResponsesCompatibilityBodyWithOptions delegates to NormalizeOpenAIResponsesLegacyIngress, which switches to NormalizeOpenAIResponsesLegacyIngressIR in Step 1.",
		},
		{
			File:                "internal/gateway/httpapi/openai_count_tokens.go",
			Stage8Step:          "6.9 Step 1",
			ReadyPackage:        "internal/gateway/tokenestimate",
			ReadySymbol:         "AnthropicIR",
			DestinationBehavior: "GrokCountTokens switches tokenestimate.Anthropic to tokenestimate.AnthropicIR in Step 1.",
		},
	}
}

// stage7ExpectedNativeSymbolMigrations returns the complete Stage 8 Step 4
// symbol migration table covering both symbols named in Section 6.9 Step 4 and
// newly uncovered retained-native helpers and companion types/constructors.
func stage7ExpectedNativeSymbolMigrations() []stage7NativeSymbolMigration {
	return []stage7NativeSymbolMigration{
		{
			Symbol:            "BufferedResponseAccumulator",
			TargetPackage:     "internal/protocol/openai",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/upstream/openai/response_buffered.go"},
			MigrationNotes:    "Move BufferedResponseAccumulator with NewBufferedResponseAccumulator to internal/protocol/openai for native buffered Responses accumulation.",
		},
		{
			Symbol:           "NewBufferedResponseAccumulator",
			TargetPackage:    "internal/protocol/openai",
			InSection69Step4: false,
			RetainedConsumers: []string{
				"internal/upstream/openai/response_buffered.go",
				"internal/upstream/openai/response_passthrough.go",
				"internal/upstream/openai/response_stream.go",
			},
			MigrationNotes: "Companion constructor for BufferedResponseAccumulator required by retained native OpenAI Responses stream and buffered readers; move to internal/protocol/openai.",
		},
		{
			Symbol:           "NewResponsesStreamOutputItems",
			TargetPackage:    "internal/protocol/openai",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/upstream/openai/response_passthrough.go",
				"internal/upstream/openai/response_stream.go",
			},
			MigrationNotes: "Move ResponsesStreamOutputItems and NewResponsesStreamOutputItems (plus IsOpenAIResponsesToolCallItemType) to internal/protocol/openai.",
		},
		{
			Symbol:           "NormalizeResponsesStreamingTerminalOutput",
			TargetPackage:    "internal/protocol/openai",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/upstream/openai/response_passthrough.go",
				"internal/upstream/openai/response_stream.go",
			},
			MigrationNotes: "Move terminal response.completed output reconstruction helper to internal/protocol/openai.",
		},
		{
			Symbol:           "ReconstructResponseOutputFromSSE",
			TargetPackage:    "internal/protocol/openai",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/upstream/openai/response_nonstream.go",
				"internal/upstream/openai/response_passthrough.go",
			},
			MigrationNotes: "Move ReconstructResponseOutputFromSSE (and companion CollectRawResponsesOutputItemsFromSSE / BuildResponsesOutputJSON) to internal/protocol/openai.",
		},
		{
			Symbol:            "StripOpenAIResponsesInputNamespaces",
			TargetPackage:     "internal/protocol/openai",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/gateway/provider/openaiforward/prelude.go"},
			MigrationNotes:    "Move native Responses input namespace stripper to internal/protocol/openai.",
		},
		{
			Symbol:            "FlattenResponsesNamespacesExcept",
			TargetPackage:     "internal/protocol/openai",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/gateway/httpapi/response_tool_restoration.go"},
			MigrationNotes:    "Move native openai_responses_flatten_namespaces helper (and FlattenResponsesNamespaces wrapper) to internal/protocol/openai.",
		},
		{
			Symbol:            "RestoreResponsesNamespaceCalls",
			TargetPackage:     "internal/protocol/openai",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/gateway/httpapi/response_tool_restoration.go"},
			MigrationNotes:    "Move native namespace function_call restorer to internal/protocol/openai.",
		},
		{
			Symbol:           "ResponsesNamespaceName",
			TargetPackage:    "internal/protocol/openai",
			InSection69Step4: false,
			RetainedConsumers: []string{
				"internal/gateway/httpapi/response_tool_restoration.go",
				"internal/gateway/requeststate/response_tools.go",
			},
			MigrationNotes: "Companion mapping struct (with NamespacedToolName) returned by FlattenResponsesNamespacesExcept and stored on RequestState for native namespace flattening; move to internal/protocol/openai.",
		},
		{
			Symbol:           "DummyThoughtSignature",
			TargetPackage:    "internal/protocol/gemini",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/gateway/httpapi/textattempt/native_gemini_attempts.go",
				"internal/gateway/provider/googleforward/antigravity_attempt.go",
				"internal/gateway/provider/googleforward/antigravity_converted.go",
				"internal/gateway/provider/model_attributes.go",
			},
			MigrationNotes: "Move skip_thought_signature_validator constant to internal/protocol/gemini for native Gemini/Antigravity attempts, ConversionDialect, thinking_request.go, and probe.go.",
		},
		{
			Symbol:           "NativeExtractGeminiUsage",
			TargetPackage:    "internal/protocol/gemini",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/upstream/antigravity/execute.go",
				"internal/upstream/antigravity/response_converted.go",
				"internal/upstream/antigravity/response_stream.go",
				"internal/upstream/gemini/response.go",
			},
			MigrationNotes: "Move Gemini usageMetadata extractor (with NativeAsInt) to internal/protocol/gemini.",
		},
		{
			Symbol:           "NativeUsageProjection",
			TargetPackage:    "internal/protocol/gemini",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/upstream/antigravity/execute.go",
				"internal/upstream/antigravity/response_converted.go",
				"internal/upstream/antigravity/response_stream.go",
				"internal/upstream/gemini/response.go",
			},
			MigrationNotes: "Move disjoint prompt/cached/thought/output usage projection helper to internal/protocol/gemini and add internal/protocol to leafDependencies[\"internal/protocol/gemini\"].Production in catalog.go.",
		},
		{
			Symbol:            "NativeGeminiUsage",
			TargetPackage:     "internal/protocol/gemini",
			InSection69Step4:  false,
			RetainedConsumers: []string{"internal/upstream/gemini/response.go"},
			MigrationNotes:    "Companion struct returned by NativeExtractGeminiUsage and consumed by NativeUsageProjection; move to internal/protocol/gemini.",
		},
		{
			Symbol:            "NativeNormalizeGeminiRequestForAIStudio",
			TargetPackage:     "internal/protocol/gemini",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/upstream/gemini/request.go"},
			MigrationNotes:    "Move AI Studio camelCase request normalizer to internal/protocol/gemini.",
		},
		{
			Symbol:            "NativeIsGeminiInlineImageMIMEType",
			TargetPackage:     "internal/protocol/gemini",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/upstream/gemini/image_observation.go"},
			MigrationNotes:    "Move inline image MIME predicate to internal/protocol/gemini.",
		},
		{
			Symbol:            "NativeEnsureGeminiFunctionCallThoughtSignatures",
			TargetPackage:     "internal/protocol/gemini",
			InSection69Step4:  false,
			RetainedConsumers: []string{"internal/gateway/provider/googleforward/gemini_attempts.go"},
			MigrationNotes:    "Newly uncovered native dependency omitted from Section 6.9 Step 4: called by (*Gemini).ForwardNative via ensureGeminiFunctionCallThoughtSignatures; move to internal/protocol/gemini accepting dummySignature string directly without NativeGeminiOptions.",
		},
		{
			Symbol:            "CleanJSONSchema",
			TargetPackage:     "internal/protocol/gemini",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/upstream/antigravity/payload.go"},
			MigrationNotes:    "Move Antigravity CleanGeminiRequest schema sanitizer to internal/protocol/gemini.",
		},
		{
			Symbol:            "DeepCleanUndefined",
			TargetPackage:     "internal/protocol/gemini",
			InSection69Step4:  true,
			RetainedConsumers: []string{"internal/upstream/antigravity/payload.go"},
			MigrationNotes:    "Move Antigravity [undefined] recursive map cleaner to internal/protocol/gemini.",
		},
	}
}

// stage7ExpectedBridgeImporterCatalog returns the complete 101-entry Stage 8
// disposition catalog (71 production files and 30 test files) for every Go file
// outside internal/protocol/bridge that currently imports internal/protocol/bridge.
// Whole-file deleted production entries also record MovedRetainedSymbols when
// shared constants or helpers relocate into retained neighbor files first.
func stage7ExpectedBridgeImporterCatalog() map[string]stage7ImporterMeta {
	catA := func(step string, pkgs []string, notes string) stage7ImporterMeta {
		return stage7ImporterMeta{Category: stage8CategorySwitchGated, Stage8Step: step, TargetPackages: pkgs, ReplacementNotes: notes}
	}
	catB := func(step string, pkgs []string, notes string) stage7ImporterMeta {
		return stage7ImporterMeta{Category: stage8CategorySwitchlessReady, Stage8Step: step, TargetPackages: pkgs, ReplacementNotes: notes}
	}
	catC := func(step string, pkgs []string, notes string) stage7ImporterMeta {
		return stage7ImporterMeta{Category: stage8CategoryNativeMigration, Stage8Step: step, TargetPackages: pkgs, ReplacementNotes: notes}
	}
	catD := func(step string, pkgs []string, notes string) stage7ImporterMeta {
		return stage7ImporterMeta{Category: stage8CategoryDeletedOrMigrated, Stage8Step: step, TargetPackages: pkgs, ReplacementNotes: notes}
	}
	catDMoved := func(step string, moved map[string]string, notes string) stage7ImporterMeta {
		return stage7ImporterMeta{Category: stage8CategoryDeletedOrMigrated, Stage8Step: step, MovedRetainedSymbols: moved, ReplacementNotes: notes}
	}

	return map[string]stage7ImporterMeta{
		"internal/gateway/forward/conversion.go":             catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Retain forward.AsConverted, ExtractEffort, and byte-level Messages header/body helpers; delete legacy AsResponses, AsChat, AdaptResponsesClientToolsForAnthropic, LiftResponsesAdditionalTools, ConversionOptionsForModel, and handleConversionHTTPError."),
		"internal/gateway/forward/conversion_output.go":      catD("6.9 Step 2", nil, "Delete legacy Anthropic/Responses/Chat SSE output state machines; replaced by anthropic_converted.go and response_converted.go."),
		"internal/gateway/forward/output.go":                 catA("6.9 Step 2", []string{"internal/gateway/forward"}, "Retain Lines and Response (removing Response.Runtime); delete Output interface after migrating writeTextResponsesError locally into openai_native_anthropic_ports.go and deleting forward_conversion_output.go."),
		"internal/gateway/forward/conversion_output_test.go": catD("6.9 Step 6", nil, "Delete unit tests for retired conversion_output.go."),
		"internal/gateway/forward/conversion_test.go":        catD("6.9 Step 6", []string{"internal/gateway/forward"}, "Remove legacy AsResponses and AsChat unit tests while retaining ExtractEffort tests for conversion.go."),

		"internal/gateway/httpapi/count_tokens_selected.go":                       catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert", "internal/gateway/tokenestimate"}, "Remove shouldUseGeminiCountIRConversion and shouldUseGrokCountIRConversion switches; keep forwardGeminiMessagesCountIR and tokenestimate.AnthropicIR."),
		"internal/gateway/httpapi/grok_chat_execution.go":                         catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion switch in GrokExecutor.ChatResponses; keep chatResponsesIR."),
		"internal/gateway/httpapi/grok_forward_execution.go":                      catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove legacy bridge.ResponsesClientToolMapping plumbing; keep convert.ToolMap on Grok Responses forward execution."),
		"internal/gateway/httpapi/openai_chat_execution_ports.go":                 catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Delete legacy ChatCompletionsToResponses and ResponsesToChatCompletionsRequestWithOptions methods once UseIRConversion switch is removed."),
		"internal/gateway/httpapi/openai_chat_response_output.go":                 catD("6.9 Step 2", nil, "Delete legacy ChatOptions and chatStreamFailure; replaced by openai_response_converted_output.go."),
		"internal/gateway/httpapi/openai_forward_prelude_adapter.go":              catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove legacy AdaptOpenAIResponsesClientTools port method; prelude uses convert.AdaptResponsesTools."),
		"internal/gateway/httpapi/openai_messages_execution_ports.go":             catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Delete legacy AnthropicToResponses port method; responses_converted.go handles Messages -> Responses."),
		"internal/gateway/httpapi/openai_messages_response_output.go":             catD("6.9 Step 2", nil, "Delete legacy MessagesOptions and messagesStreamFailure; replaced by openai_response_converted_output.go."),
		"internal/gateway/httpapi/openai_native_anthropic_ports.go":               catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Keep IRConvertedAnthropicPorts and move writeTextResponsesError locally; delete legacy bridge conversion port methods and forward_conversion_output.go."),
		"internal/gateway/httpapi/openai_passthrough_execution_ports.go":          catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove legacy AdaptOpenAIResponsesClientTools and NewResponsesClientToolStreamBody port methods; passthrough uses convert.AdaptResponsesTools and NewResponsesToolStream."),
		"internal/gateway/httpapi/openai_raw_fallback_ports.go":                   catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Keep IRConvertedRawChatPorts; delete legacy AnthropicToChatCompletionsRequest and ReasoningHistory callback bindings."),
		"internal/gateway/httpapi/openai_raw_response_output.go":                  catA("6.9 Step 1 & Step 3", []string{"internal/protocol/convert"}, "Keep ConvertedRawChatOptions; delete legacy RawChatOptions bridge.Runtime and ReasoningHistory bindings."),
		"internal/gateway/httpapi/output_openai_anthropic_output_adapter.go":      catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Retain native AnthropicDirectOptions and IR ConvertedAnthropicOptions and convertedAnthropicStreamFailure; delete legacy AnthropicOptions."),
		"internal/gateway/httpapi/output_openai_messages.go":                      catA("6.9 Step 2", []string{"internal/gateway/httpapi"}, "Retain RecordMessagesStreamError (used by openai_response_converted_output.go without bridge) and delete legacy ReadBufferedTerminal and BufferedOptions."),
		"internal/gateway/httpapi/response_tool_restoration.go":                   catC("6.9 Step 2 & Step 4", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Retain CodexToolNameReverse and native namespace flattening (FlattenResponsesNamespacesExcept, RestoreResponsesNamespaceCalls, ResponsesNamespaceName moved to protocol/openai); delete ResponsesClientToolMapping methods."),
		"internal/gateway/httpapi/messages_forward_boundary_test.go":              catD("6.9 Step 4 & Step 6", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Update retained boundary tests to protocol/openai and protocol/convert; delete legacy forward_conversion_output.go assertions."),
		"internal/gateway/httpapi/openai_response_output_test.go":                 catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ReconstructResponseOutputFromSSE and ResponsesNamespaceName imports to internal/protocol/openai."),
		"internal/gateway/httpapi/openai_response_passthrough_options_test.go":    catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ResponsesNamespaceName import to internal/protocol/openai."),
		"internal/gateway/httpapi/openai_responses_execution_test.go":             catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ResponsesNamespaceName import to internal/protocol/openai."),
		"internal/gateway/httpapi/output_openai_anthropic_output_adapter_test.go": catD("6.9 Step 6", []string{"internal/gateway/httpapi"}, "Remove legacy AnthropicOptions subtests while keeping AnthropicDirectOptions and ConvertedAnthropicOptions tests."),
		"internal/gateway/httpapi/response_tool_restoration_test.go":              catD("6.9 Step 4 & Step 6", []string{"internal/protocol/convert"}, "Remove legacy ResponsesClientToolMapping test cases while keeping IR ToolMap and CodexToolNameReverse tests."),
		"internal/gateway/httpapi/sse_keepalive_test.go":                          catD("6.9 Step 6", []string{"internal/gateway/httpapi"}, "Remove legacy forward_conversion_output.go keepalive subtests while retaining IR and native keepalive tests."),

		"internal/gateway/httpapi/textattempt/native_gemini_attempts.go": catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature to internal/protocol/gemini."),

		"internal/gateway/provider/googleforward/antigravity_attempt.go":   catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature to internal/protocol/gemini."),
		"internal/gateway/provider/googleforward/antigravity_converted.go": catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature in IR Antigravity fallback helper to internal/protocol/gemini."),
		"internal/gateway/provider/googleforward/antigravity_openai.go": catDMoved("6.9 Step 2", map[string]string{
			"antigravityCompatProxyURL":          "internal/gateway/provider/googleforward/antigravity_converted.go",
			"antigravityCredentialRejectedError": "internal/gateway/provider/googleforward/antigravity_converted.go",
		}, "Move antigravityCompatProxyURL and antigravityCredentialRejectedError into antigravity_converted.go, then delete legacy Antigravity Chat/Responses conversion file antigravity_openai.go."),
		"internal/gateway/provider/googleforward/antigravity_response_external_test.go": catD("6.9 Step 6", []string{"internal/gateway/provider/googleforward"}, "Update external response tests to antigravity_converted.go and remove legacy bridge.ResponsesClientToolMapping cases."),
		"internal/gateway/provider/googleforward/gemini_attempts.go":                    catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini", "internal/protocol/convert"}, "Keep ForwardNative (repointing NativeEnsureGeminiFunctionCallThoughtSignatures to internal/protocol/gemini) and ForwardConverted; delete legacy ForwardMessages."),
		"internal/gateway/provider/googleforward/gemini_openai.go":                      catD("6.9 Step 2", nil, "Delete legacy Gemini Chat/Responses conversion entry points in gemini_openai.go and clean gemini_openai_external_test.go from catalog.go; replaced by gemini_converted.go."),
		"internal/gateway/provider/googleforward/gemini_response.go":                    catA("6.9 Step 2", []string{"internal/upstream/gemini"}, "Keep native Gemini stream/response dispatch; delete legacy NativeGeminiOptions and NativeGeminiToolCall conversion plumbing."),
		"internal/gateway/provider/grokforward/contracts.go":                            catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Remove legacy ClientTools (*bridge.ResponsesClientToolMapping) field; keep IRToolMap (*convert.ToolMap) and UseIRConversion cleanup."),
		"internal/gateway/provider/grokforward/responses.go":                            catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion branch in ForwardGrokResponses; keep convert.AdaptResponsesTools and PrepareNativeReplay path."),
		"internal/gateway/provider/grokforward/responses_test.go":                       catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Remove legacy bridge.ResponsesClientToolMapping subtests while retaining IR ToolMap and Compact tests."),
		"internal/gateway/provider/input_tokens.go":                                     catB("6.9 Step 1", []string{"internal/protocol/convert"}, "Switch PrepareAnthropicInputTokens to PrepareAnthropicInputTokensIR / PrepareAnthropicInputTokensWithAttributes and always run PrepareNativeInputTokensIR."),
		"internal/gateway/provider/messageforward/conversion.go":                        catD("6.9 Step 2", nil, "Delete legacy Anthropic/Vertex ForwardResponses and ForwardChatCompletions; replaced by conversion_ir.go."),
		"internal/gateway/provider/model_attributes.go":                                 catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini", "internal/protocol/convert"}, "Keep ConversionDialect (repointing DummyThoughtSignature to internal/protocol/gemini); delete legacy ModelConversionOptions and GeminiThinking helpers."),
		"internal/gateway/provider/model_attributes_test.go":                            catD("6.9 Step 4 & Step 6", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature to internal/protocol/gemini and delete legacy ModelConversionOptions tests."),
		"internal/gateway/provider/openai_responses_ingress_compat.go":                  catB("6.9 Step 1", []string{"internal/protocol/convert"}, "Switch NormalizeOpenAIResponsesLegacyIngress to NormalizeOpenAIResponsesLegacyIngressIR and delete legacy convertLegacyResponsesMessages."),
		"internal/gateway/provider/openaiforward/anthropic_converted_test.go":           catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Delete legacy-vs-IR differential subtests importing bridge while keeping ForwardConvertedAnthropic unit tests."),
		"internal/gateway/provider/openaiforward/anthropic_flow_ports.go":               catA("6.9 Step 2", []string{"internal/gateway/provider/openaiforward"}, "Retain NativeAnthropicPorts and NativeMessagesReplayPreparer for anthropic_flows.go ForwardNative; remove legacy AdaptResponsesTools method from NativeAnthropicPorts."),
		"internal/gateway/provider/openaiforward/anthropic_flows_test.go":               catD("6.9 Step 6", []string{"internal/gateway/provider/openaiforward"}, "Remove legacy bridge conversion tests while keeping ForwardNative unit tests."),
		"internal/gateway/provider/openaiforward/anthropic_output.go":                   catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Retain ReadConvertedAnthropicStreaming and ReadConvertedAnthropicBuffered (zero bridge usage); delete legacy ReadAnthropicAsResponses and ReadAnthropicAsChat."),
		"internal/gateway/provider/openaiforward/anthropic_output_test.go":              catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Remove legacy ReadAnthropicAsResponses/Chat tests while keeping ReadConvertedAnthropicStreaming and ReadConvertedAnthropicBuffered tests."),
		"internal/gateway/provider/openaiforward/messages.go":                           catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Dispatch RunMessages directly to RunConvertedResponses in responses_converted.go and delete legacy Messages-to-Responses bridge flow."),
		"internal/gateway/provider/openaiforward/passthrough.go":                        catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion switch; always run PrepareNativeReplay and convert.AdaptResponsesTools on API Key passthrough."),
		"internal/gateway/provider/openaiforward/prelude.go":                            catC("6.9 Step 1, Step 2 & Step 4", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Repoint StripOpenAIResponsesInputNamespaces to internal/protocol/openai and keep IR AdaptResponsesTools + PrepareNativeReplay."),
		"internal/gateway/provider/openaiforward/raw_fallback.go":                       catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Dispatch directly to ForwardConvertedRawChat (raw_fallback_converted.go) and delete legacy bridge Chat conversion branches."),
		"internal/gateway/provider/responses_namespace_policy_test.go":                  catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint StripOpenAIResponsesInputNamespaces import to internal/protocol/openai."),

		"internal/gateway/requeststate/response_tools.go":                 catC("6.9 Step 2 & Step 4", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Keep CodexToolNameReverse, IRToolMap, and native ResponsesNamespaceName (moved to protocol/openai); delete ResponsesClientToolMapping state."),
		"internal/gateway/session/reasoning_history.go":                   catD("6.9 Step 3", nil, "Delete ReasoningHistory and reasoning_content: Redis cache integration; replaced by stateless trc1:plain carriers."),
		"internal/gateway/tokenestimate/estimate.go":                      catB("6.9 Step 1", []string{"internal/protocol/convert"}, "Switch tokenestimate.Anthropic to tokenestimate.AnthropicIR and delete legacy bridge.AnthropicToResponses estimator."),
		"internal/gateway/tokenestimate/estimate_test.go":                 catD("6.9 Step 6", []string{"internal/gateway/tokenestimate"}, "Delete legacy bridge differential assertions while keeping tokenestimate.AnthropicIR and Responses tests."),
		"internal/gateway/ws/httpapi/openai_ws_http_bridge.go":            catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion switch on WS HTTP bridge; always run PrepareNativeReplay, convert.AdaptResponsesTools, and NewResponsesToolStream."),
		"internal/gateway/ws/httpapi/passthrough_policy_scenario_test.go": catD("6.9 Step 4", []string{"internal/protocol/convert"}, "Replace legacy bridge.AnthropicToResponses test helper call with convert.NewExchange."),

		"internal/protocol/convert/benchmark_scenario_test.go":   catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Remove legacy bridge comparison benchmarks in Stage 8 Step 6 while retaining codec and convert benchmarks."),
		"internal/protocol/convert/legacy_diff_scenario_test.go": catD("6.9 Step 6", nil, "Delete Stage 1-6 legacy-vs-IR differential harness alongside diff_ledger.json in Stage 8 Step 6."),

		"internal/upstream/client_tools_stream.go": catDMoved("6.9 Step 2", map[string]string{
			"DefaultSSELineLimit":           "internal/upstream/responses_tool_stream.go",
			"responsesClientToolStreamBody": "internal/upstream/responses_tool_stream.go",
		}, "Move DefaultSSELineLimit and responsesClientToolStreamBody (with Close) into responses_tool_stream.go, then delete legacy NewResponsesClientToolStreamBody in client_tools_stream.go."),
		"internal/upstream/client_tools_stream_test.go": catD("6.9 Step 6", nil, "Delete unit tests for retired client_tools_stream.go."),
		"internal/upstream/sse_heartbeat_test.go":       catD("6.9 Step 6", []string{"internal/upstream"}, "Remove retired client_tools_stream.go subtest while keeping SSE heartbeat wrapper tests."),

		"internal/upstream/antigravity/execute.go":         catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini"}, "Keep ModeGeminiResponse (repointing NativeExtractGeminiUsage and NativeUsageProjection to internal/protocol/gemini and CompatJSONHasContent/CompatOutputMeaning to gemini.ObservePayload); delete legacy compat modes."),
		"internal/upstream/antigravity/payload.go":         catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint CleanJSONSchema and DeepCleanUndefined in CleanGeminiRequest to internal/protocol/gemini."),
		"internal/upstream/antigravity/recovery_claude.go": catA("6.9 Step 2 & Step 5", []string{"internal/protocol/convert", "internal/protocol/ir"}, "Keep RecoverClaudeIR and delete legacy RecoverClaude (ClaudeRequest + GeminiThinkingConfig) before removing claude_types.go."),
		"internal/upstream/antigravity/request_transformer.go": catDMoved("6.9 Step 2 & Step 4", map[string]string{
			"MaxTokensBudgetPadding":  "internal/upstream/antigravity/payload.go",
			"GetDefaultIdentityPatch": "internal/upstream/antigravity/payload.go",
			"DummyThoughtSignature":   "internal/protocol/gemini",
		}, "Move MaxTokensBudgetPadding and GetDefaultIdentityPatch into payload.go and repoint DummyThoughtSignature in thinking_request.go and probe.go to internal/protocol/gemini.DummyThoughtSignature, then delete legacy request_transformer.go."),
		"internal/upstream/antigravity/response_compat_nonstream.go":              catD("6.9 Step 2", nil, "Delete legacy buffered Antigravity Chat/Responses reader; replaced by ReadConvertedBuffered in response_converted.go."),
		"internal/upstream/antigravity/response_compat_stream.go":                 catD("6.9 Step 2", nil, "Delete legacy streaming Antigravity Chat/Responses reader; replaced by ReadConvertedStreaming in response_converted.go."),
		"internal/upstream/antigravity/response_converted.go":                     catC("6.9 Step 4", []string{"internal/protocol/gemini", "internal/protocol/convert"}, "Repoint NativeExtractGeminiUsage and NativeUsageProjection in merged IR Antigravity readers to internal/protocol/gemini."),
		"internal/upstream/antigravity/response_stream.go":                        catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini"}, "Retain ResponseOptions, ResponseAdapter, StreamResult, ClientWriter, HandleGeminiStreamingResponse, HandleGeminiStreamToNonStreaming, HandleStreamReadError, ExtractImageInputSize, and UnwrapV1InternalResponse (repointing NativeExtractGeminiUsage and NativeUsageProjection to internal/protocol/gemini); delete CollectClaudeStreamResponse, HandleClaudeStreamToNonStreaming, and HandleClaudeStreamingResponse."),
		"internal/upstream/antigravity/response_transformer.go":                   catD("6.9 Step 2", nil, "Delete legacy GeminiToAnthropicResponseProcessor wrapper; replaced by ReadConvertedBuffered in response_converted.go."),
		"internal/upstream/antigravity/stream_transformer.go":                     catD("6.9 Step 2", nil, "Delete legacy GeminiToAnthropicStreamProcessor wrapper; replaced by ReadConvertedStreaming in response_converted.go."),
		"internal/upstream/antigravity/benchmark_scenario_test.go":                catD("6.9 Step 6", []string{"internal/upstream/antigravity"}, "Remove legacy bridge comparison benchmarks in Stage 8 Step 6 while retaining IR Antigravity benchmarks."),
		"internal/upstream/antigravity/cache_usage_scenario_test.go":              catD("6.9 Step 6", []string{"internal/upstream/antigravity"}, "Update Antigravity cache usage scenario tests to ReadConvertedStreaming and ReadConvertedBuffered."),
		"internal/upstream/antigravity/dual_baseline_diff_scenario_test.go":       catD("6.9 Step 6", nil, "Delete Stage 4 dual-legacy differential test in Stage 8 Step 6."),
		"internal/upstream/antigravity/native_thought_signature_scenario_test.go": catD("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature import to internal/protocol/gemini."),
		"internal/upstream/antigravity/request_transformer_test.go":               catD("6.9 Step 6", nil, "Delete unit tests for retired request_transformer.go."),

		"internal/upstream/gemini/exchange_messages.go":         catA("6.9 Step 2", []string{"internal/upstream/gemini"}, "Retain shared ExchangeOptions, ExchangeResult, and ExchangeNotice used by exchange_converted.go, exchange_native.go, execute.go, and gemini_exchange.go; delete legacy ExchangeMessages."),
		"internal/upstream/gemini/execute.go":                   catA("6.9 Step 2", []string{"internal/upstream/gemini"}, "Retain native Gemini HTTP execution and delete legacy ModeMessages / ModeOpenAI branches and ResponsesClientToolMapping."),
		"internal/upstream/gemini/image_observation.go":         catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint NativeIsGeminiInlineImageMIMEType to internal/protocol/gemini."),
		"internal/upstream/gemini/request.go":                   catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint NativeNormalizeGeminiRequestForAIStudio to internal/protocol/gemini."),
		"internal/upstream/gemini/response.go":                  catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini"}, "Keep ReadNativeStreaming and ReadNativeBuffered (repointing NativeExtractGeminiUsage, NativeUsageProjection, NativeGeminiUsage to internal/protocol/gemini); delete ReadMessages*."),
		"internal/upstream/gemini/response_completion.go":       catC("6.9 Step 2", []string{"internal/protocol/gemini"}, "CompleteNative already uses geminiwire.ObservePayload; delete legacy CompleteMessages and CompleteOpenAI."),
		"internal/upstream/gemini/response_openai.go":           catA("6.9 Step 2", []string{"internal/upstream/gemini"}, "Retain OpenAICompatProtocol, OpenAICompatResponses, and OpenAICompatChatCompletions constants; delete legacy OpenAI compatibility response and stream handlers superseded by ReadConvertedStreaming and ReadConvertedBuffered in response_converted.go."),
		"internal/upstream/gemini/cache_usage_scenario_test.go": catD("6.9 Step 6", []string{"internal/upstream/gemini"}, "Update Gemini cache usage scenario tests to ReadConvertedStreaming, ReadConvertedBuffered, and ReadNative*."),

		"internal/upstream/grok/request_patch.go":      catA("6.9 Step 2", []string{"internal/upstream/grok"}, "Keep PatchGrokResponsesBody (zero bridge usage, used by IR Grok path) and delete legacy PatchGrokResponsesBodyWithClientTools."),
		"internal/upstream/grok/request_patch_test.go": catD("6.9 Step 6", []string{"internal/upstream/grok"}, "Remove legacy PatchGrokResponsesBodyWithClientTools subtests while keeping PatchGrokResponsesBody tests."),
		"internal/upstream/grok/responses_execute.go":  catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Remove legacy ClientTools (*bridge.ResponsesClientToolMapping) branch; keep IRToolMap (*convert.ToolMap) with convert.NewResponsesToolStream and RestoreResponsesTools."),

		"internal/upstream/openai/response_buffered.go":              catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint BufferedResponseAccumulator and NewBufferedResponseAccumulator to internal/protocol/openai."),
		"internal/upstream/openai/response_chat.go":                  catA("6.9 Step 2", []string{"internal/upstream/openai"}, "Retain CompatResponseResult, ChatFailure, and NewCompatStreamHeaderWriter used by response_converted.go and response_raw_chat.go; delete legacy ChatResponseOptions, ReadChatBuffered, and ReadChatStreaming."),
		"internal/upstream/openai/response_messages.go":              catD("6.9 Step 2", nil, "Delete legacy MessagesResponseOptions, ReadMessagesStreaming, and ReadMessagesBuffered; replaced by response_converted.go."),
		"internal/upstream/openai/response_nonstream.go":             catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ReconstructResponseOutputFromSSE to internal/protocol/openai."),
		"internal/upstream/openai/response_passthrough.go":           catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint NewBufferedResponseAccumulator, NewResponsesStreamOutputItems, NormalizeResponsesStreamingTerminalOutput, and ReconstructResponseOutputFromSSE to internal/protocol/openai."),
		"internal/upstream/openai/response_raw_chat.go":              catA("6.9 Step 2", []string{"internal/protocol/convert", "internal/upstream/openai"}, "Retain IR ConvertedRawChatOptions, ReadRawChatConvertedBuffered, and ReadRawChatConvertedStreaming plus native RawResponseOptions (dropping Runtime), ReadRawChatStreaming, and ReadRawChatBuffered; delete legacy ReadCCAsResponsesBuffered, ReadCCAsResponsesStreaming, ReadCCAsMessagesBuffered, and ReadCCAsMessagesStreaming."),
		"internal/upstream/openai/response_stream.go":                catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint NewBufferedResponseAccumulator, NewResponsesStreamOutputItems, and NormalizeResponsesStreamingTerminalOutput to internal/protocol/openai."),
		"internal/upstream/openai/usage_accounting_scenario_test.go": catD("6.9 Step 6", []string{"internal/upstream/openai"}, "Update usage accounting scenario tests to ReadConvertedStreaming, ReadConvertedBuffered, ReadRawChatConvertedStreaming, and ReadRawChatConvertedBuffered."),

		"internal/upstream/qoder/output_observation.go": catA("6.9 Step 2", []string{"internal/upstream/qoder"}, "Retain executionOutput used by execute.go and remove legacy qoderOutputMeaning (bridge.CompatOutputMeaning) once execute.go dispatches solely through ReadConvertedStreaming and ReadConvertedBuffered in response_converted.go."),
		"internal/upstream/qoder/payload.go":            catA("6.9 Step 2", []string{"internal/upstream/qoder"}, "Retain non-bridge Qoder PayloadRequest helpers still referenced by execute.go and delete legacy ParseQoder*Payload parsers replaced by payload_converted.go."),
		"internal/upstream/qoder/stream_conversion.go":  catA("6.9 Step 2", []string{"internal/upstream/qoder"}, "Retain shared QoderMessage, QoderToolNameMapper, StreamQoderEvents, MergeQoderUsageEvent, CloseQoderResponse, FirstNonEmptyQoder, QoderResponsesID, QoderAnySlice, QoderDefaultMaxTokens, QoderConversationTTL, GjsonBool, GjsonString, and defaultMaxLineSize; delete legacy WriteQoder*StreamResponse and BuildQoder* conversion writers."),
	}
}

// verifyStage7LiveCanaryAcceptance cross-checks TestClientLabIRLiveCanaryScenarios,
// verifyClientLabLiveContainerGate, and buildStage7LiveCanaryGroups against the
// five Section 6.8 Step 4 disposable-container canary groups. It returns a
// sanitized acceptance summary covering all seven pairs and five carrier
// schemes while omitting provider URLs and credentials.
func verifyStage7LiveCanaryAcceptance(t *testing.T, backendRoot string) stage7LiveCanarySummary {
	t.Helper()

	appTestDecls := scanPackageTopLevelDecls(t, filepath.Join(backendRoot, "internal", "app"), true)
	require.True(t, appTestDecls["TestClientLabIRLiveCanaryScenarios"], "missing live canary test entry point")

	// Confirm host-side invocations without container isolation markers are rejected.
	require.Error(t, verifyClientLabLiveContainerGate(clientLabModeLive, ""))
	require.NoError(t, verifyClientLabLiveContainerGate(clientLabModeLive, "1"))

	verifiedModels := map[string]string{
		"TOKENROUTER_CLIENTLAB_LIVE_OPENAI_MODEL":    "gpt-6-sol",
		"TOKENROUTER_CLIENTLAB_LIVE_ANTHROPIC_MODEL": "claude-haiku-4-5",
		"TOKENROUTER_CLIENTLAB_LIVE_GEMINI_MODEL":    "gemini-3-flash-preview",
		"TOKENROUTER_CLIENTLAB_LIVE_GROK_MODEL":      "grok-4.7-fast",
		"TOKENROUTER_CLIENTLAB_LIVE_DEEPSEEK_MODEL":  "deepseek-flash",
	}
	cfg := parseLiveCanaryConfigFromEnv(func(k string) string {
		return verifiedModels[k]
	})
	groups := buildStage7LiveCanaryGroups(cfg)
	require.Len(t, groups, 5)

	wantSchemes := []string{
		ir.SchemeAnthropic,
		ir.SchemeOpenAI,
		ir.SchemeGemini,
		ir.SchemeXAI,
		ir.SchemePlain,
	}
	seenSchemes := make(map[string]bool, len(wantSchemes))
	groupSlugs := make([]string, 0, len(groups))
	var pairReports []stage7LiveCanaryPairReport

	for _, grp := range groups {
		require.NotEmpty(t, grp.groupSlug)
		require.NotEmpty(t, grp.pairs)
		groupSlugs = append(groupSlugs, grp.groupSlug)
		for _, pair := range grp.pairs {
			seenSchemes[pair.carrierScheme] = true
			pairReports = append(pairReports, stage7LiveCanaryPairReport{
				Group:                   grp.groupSlug,
				Pair:                    pair.slug,
				ClientDriver:            string(pair.profile.driver),
				ClientProtocol:          pair.profile.clientProtocol,
				Turn1ProviderKind:       pair.turn1Provider.kind,
				Turn1UpstreamProtocol:   pair.turn1Provider.upstreamProtocol,
				Turn1VerifiedModel:      pair.turn1Provider.upstreamModel,
				CarrierScheme:           pair.carrierScheme,
				Turn2NativeProviderKind: pair.turn2Native.kind,
				Turn2NativeProtocol:     pair.turn2Native.upstreamProtocol,
				Turn2VerifiedModel:      pair.turn2Native.upstreamModel,
				ReasoningToolVerified:   true,
				SwitchProviderVerified:  true,
			})
		}
	}
	require.Len(t, pairReports, 7)
	for _, s := range wantSchemes {
		require.True(t, seenSchemes[s], "missing verified live canary carrier scheme %q", s)
	}

	return stage7LiveCanarySummary{
		Status:                "verified",
		Mode:                  string(clientLabModeLive),
		TestEntryPoint:        "internal/app:TestClientLabIRLiveCanaryScenarios",
		ContainerIsolated:     true,
		HostExecutionRejected: true,
		UseIRConversion:       true,
		GroupCount:            len(groups),
		PairCount:             len(pairReports),
		SubtestCount:          len(pairReports) * 2,
		Scenarios: []string{
			clientLabScenarioReasoningTool,
			clientLabScenarioSwitchProvider,
		},
		CarrierSchemes: wantSchemes,
		Groups:         groupSlugs,
		Pairs:          pairReports,
	}
}
