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
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// stage7_verification_scenario_test.go locks Stage 7 pre-cutover verification
// across http_routes.go, gateway_openai_text_execution.go,
// gateway_messages_execution.go, gateway_google.go, gateway_grok_execution.go,
// gateway_openai_ws_http.go, qoder_runtime.go, gateway_count_tokens.go,
// gateway_openai_tokens.go, provider_antigravity.go, and provider_qoder.go.
// Single-release cutover in Stage 8 deletes internal/protocol/bridge without a
// runtime fallback flag, so every direct and indirect bridge dependency and
// every conversion route must be verified in code before cutover begins.
//
// AST-driven source audits scan backend/internal to confirm that every
// internal/protocol/bridge importer, indirect caller, and retained native
// helper symbol has an existing or mapped Stage 8 destination in
// stage7_bridge_importers.json. Route matrix verification executes every
// [route_table] and [off_table] line from testdata/golden/routes.txt with
// UseIRConversion enabled and binds all 77 lines to AST-verified T3, T5, and T6
// test entry points inside stage7_routes_coverage.json.

const (
	// Import path and Stage 7 golden filenames anchor programmatic bridge and
	// route coverage audits under backend/internal/app/testdata/golden.
	bridgeImportPath         = "github.com/TokenFlux/TokenRouter/internal/protocol/bridge" // legacy bridge package import path
	stage7BridgeImportersOut = "stage7_bridge_importers.json"                              // golden manifest of bridge importers and destinations
	stage7RoutesCoverageOut  = "stage7_routes_coverage.json"                               // golden line-by-line T3/T5/T6 coverage manifest

	// Stage 8 file disposition categories classify each bridge importer by its
	// Section 6.9 cutover action.
	stage8CategorySwitchGated       = "category_a_switch_gated_cutover"       // wired behind UseIRConversion; Stage 8 removes switch and legacy branch
	stage8CategorySwitchlessReady   = "category_b_switchless_counterpart_set" // switchless helper with *IR counterpart ready for Stage 8 Step 1 cutover
	stage8CategoryNativeMigration   = "category_c_native_symbol_migration"    // retained native/shared file whose bridge symbols move to protocol/*
	stage8CategoryDeletedOrMigrated = "category_d_deleted_or_test_migrated"   // legacy conversion file deleted or test updated/removed in Stage 8

	// Stage 7 T6 coverage status values distinguish real CLI subprocess coverage
	// from documented non-CLI exemptions in stage7_routes_coverage.json.
	stage7T6Covered = "covered" // exercised by real CLI subprocesses in scripted T6
	stage7T6Exempt  = "exempt"  // exempted by Section 6.8 Step 2 or non-CLI wire mechanism
)

// stage7BridgeImporterEntry records one Go file importing internal/protocol/bridge
// together with its referenced bridge symbols and verified Stage 8 destination.
type stage7BridgeImporterEntry struct {
	File             string   `json:"file"`              // slash-normalized path relative to backend/
	IsTest           bool     `json:"is_test"`           // whether File is a *_test.go file
	Category         string   `json:"category"`          // Stage 8 disposition category (a, b, c, or d)
	Stage8Step       string   `json:"stage8_step"`       // Section 6.9 step executing the cutover or removal
	Symbols          []string `json:"symbols"`           // sorted bridge.<Ident> selectors referenced in File
	TargetPackages   []string `json:"target_packages"`   // replacement packages used in Stage 8 (empty when deleted)
	ReplacementNotes string   `json:"replacement_notes"` // concrete Stage 8 cutover or symbol retention note
}

// stage7IndirectCallerEntry records a non-bridge-importing caller whose upstream
// or helper dependency changes during Stage 8 Steps 1 through 5.
type stage7IndirectCallerEntry struct {
	File                string `json:"file"`                 // slash-normalized path relative to backend/
	Stage8Step          string `json:"stage8_step"`          // Section 6.9 step switching this caller
	ReadyPackage        string `json:"ready_package"`        // package holding the ready Stage 8 replacement symbol
	ReadySymbol         string `json:"ready_symbol"`         // AST-verified replacement function or method name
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
	TotalImporters       int                           `json:"total_importers"`       // total .go files outside bridge importing internal/protocol/bridge
	ProductionImporters  int                           `json:"production_importers"`  // count of non-test importer files
	TestImporters        int                           `json:"test_importers"`        // count of *_test.go importer files
	Importers            []stage7BridgeImporterEntry   `json:"importers"`             // sorted per-file importer audit entries
	IndirectCallers      []stage7IndirectCallerEntry   `json:"indirect_callers"`      // verified indirect callers from Sections 6.9 and 10.4
	NativeSymbolMoves    []stage7NativeSymbolMigration `json:"native_symbol_moves"`   // complete Stage 8 Step 4 native symbol migration map
	ArchitectureCatalogs []string                      `json:"architecture_catalogs"` // tools/architecture files dropping bridge allowlists in Step 7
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
	Category         string   // Stage 8 disposition category
	Stage8Step       string   // Section 6.9 step executing cutover or removal
	TargetPackages   []string // replacement packages after Stage 8 (nil when deleted)
	ReplacementNotes string   // concrete Stage 8 action description
}

// TestStage7BridgeImporterInventoryAndDestinations scans every Go file under
// backend/internal outside internal/protocol/bridge, verifies that every direct
// importer, indirect caller, and retained native bridge.* symbol has a ready
// Stage 8 destination, and snapshots testdata/golden/stage7_bridge_importers.json.
// Any newly added or uncategorized protocol/bridge dependency fails immediately.
func TestStage7BridgeImporterInventoryAndDestinations(t *testing.T) {
	backendRoot := resolveStage7BackendRoot(t)
	repoRoot := filepath.Dir(backendRoot)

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
		if meta.Category != stage8CategoryDeletedOrMigrated {
			require.NotEmpty(t, meta.TargetPackages, "non-deleted importer %s must declare target packages", file)
			for _, pkgRel := range meta.TargetPackages {
				require.DirExists(t, filepath.Join(backendRoot, filepath.FromSlash(pkgRel)), "target package %s missing for %s", pkgRel, file)
			}
		}

		entries = append(entries, stage7BridgeImporterEntry{
			File:             file,
			IsTest:           isTest,
			Category:         meta.Category,
			Stage8Step:       meta.Stage8Step,
			Symbols:          syms,
			TargetPackages:   meta.TargetPackages,
			ReplacementNotes: meta.ReplacementNotes,
		})
	}

	indirect := stage7ExpectedIndirectCallers()
	for _, caller := range indirect {
		fullCallerPath := filepath.Join(backendRoot, filepath.FromSlash(caller.File))
		require.FileExists(t, fullCallerPath, "indirect caller %s missing", caller.File)
		_, importsBridge := observed[caller.File]
		require.False(t, importsBridge, "indirect caller %s unexpectedly imports bridge directly", caller.File)

		readyDecls := scanPackageTopLevelDecls(t, filepath.Join(backendRoot, filepath.FromSlash(caller.ReadyPackage)), false)
		require.True(t, readyDecls[caller.ReadySymbol],
			"Stage 8 ready counterpart %s.%s required by indirect caller %s was not found",
			caller.ReadyPackage, caller.ReadySymbol, caller.File)
	}

	// Verify switchless Category B production importers already have their *IR
	// counterparts compiled in the same package before Stage 8 Step 1 begins.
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
		for _, consumer := range m.RetainedConsumers {
			syms, ok := observed[consumer]
			require.True(t, ok, "retained consumer %s for bridge.%s is not a bridge importer", consumer, m.Symbol)
			require.Contains(t, syms, m.Symbol, "retained consumer %s does not reference bridge.%s", consumer, m.Symbol)
		}
		moveBySymbol[m.Symbol] = m
	}

	// Every symbol referenced by a pure Category C retained-native file must be
	// registered in nativeMoves (unless it belongs to a legacy conversion branch
	// inside a mixed file that is deleted in Stage 8 Step 2).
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

	report := stage7BridgeAuditReport{
		TotalImporters:       len(entries),
		ProductionImporters:  prodCount,
		TestImporters:        testCount,
		Importers:            entries,
		IndirectCallers:      indirect,
		NativeSymbolMoves:    nativeMoves,
		ArchitectureCatalogs: archCatalogFiles,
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
// testdata/golden/routes.txt, verifies that all 77 lines map to AST-verified T3
// law tests, T5 gateway scenario tests, and T6 scripted clientlab tests (or
// documented Antigravity, Qoder, and non-CLI off-table exemptions), and writes
// testdata/golden/stage7_routes_coverage.json.
func TestStage7RoutesLineByLineCoverage(t *testing.T) {
	backendRoot := resolveStage7BackendRoot(t)
	rawBytes, err := os.ReadFile(filepath.Join(backendRoot, "internal", "app", "testdata", "golden", "routes.txt"))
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

	t6ScriptedKeys := collectAllScriptedClientLabRouteKeys()

	var (
		entries        = make([]stage7RouteCoverageEntry, 0, len(parsedLines))
		routeLineCount int
		offLineCount   int
		t6CoveredCount int
		t6ExemptCount  int
	)
	for _, pl := range parsedLines {
		cov := buildStage7CoverageForLine(t, pl, t6ScriptedKeys)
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

// scanBridgeImportersInInternal walks backend/internal (excluding
// internal/protocol/bridge itself) and returns a map from slash-normalized file
// path to the sorted slice of bridge.<Ident> symbols referenced in that file.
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
// row from testdata/golden/routes.txt, validating both outbound upstream bytes
// and inbound client SSE grammar plus UsageLog settlement.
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
// scope listed on routes.txt [off_table] lines 75 through 79 by sending a
// Responses request declaring an apply_patch custom tool and verifying
// function-only lowering upstream and custom_tool_call restoration downstream.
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
// UseIRConversion enabled.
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

// expandStage7PlatformTypeScopes parses scope strings such as
// "openai:oauth;anthropic:oauth,setup-token,apikey" into ordered pairs.
// Malformed segments without a colon or empty provider_type tokens fail tb immediately.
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

// stage7ClientSpecForProtocol looks up the canonical labClientSpec matching
// clientProto in protocolLabClients. Unsupported client protocol identifiers
// panic immediately so unregistered test client protocols fail fast.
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

// buildStage7CoverageForLine maps one parsed routes.txt line to its T3, T5, and
// T6 test entry points and validates scripted T6 membership when covered.
// Unhandled off-table categories or missing T6 route keys fail tb immediately.
func buildStage7CoverageForLine(
	tb testing.TB,
	pl stage7ParsedRouteLine,
	t6ScriptedKeys map[string]bool,
) stage7RouteCoverageEntry {
	tb.Helper()
	if pl.Section == routesSectionRouteTable {
		clientProto := protocol.ProtocolID(pl.Columns[0])
		platform := pl.Columns[1]
		providerType := pl.Columns[2]
		upstreamProto := protocol.ProtocolID(pl.Columns[3])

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

		t5 := []string{
			"internal/app:TestProtocolLabStage7RouteMatrixComplete",
		}
		switch {
		case platform == capability.PlatformAntigravity:
			t5 = append(t5, "internal/app:TestProtocolLabIRAntigravityUpstreamMatrix")
		case platform == capability.PlatformQoder:
			t5 = append(t5, "internal/app:TestProtocolLabIRQoderUpstreamMatrix")
		case platform == capability.PlatformGrok && upstreamProto == protocol.ProtocolOpenAIResponses:
			t5 = append(t5, "internal/app:TestProtocolLabIRGrokChatResponsesMatrix")
		case upstreamProto == protocol.ProtocolGeminiGenerateContent:
			t5 = append(t5, "internal/app:TestProtocolLabIRGeminiUpstreamMatrix")
		case upstreamProto == protocol.ProtocolOpenAIResponses:
			t5 = append(t5, "internal/app:TestProtocolLabIRResponsesUpstreamMatrix")
		case upstreamProto == protocol.ProtocolOpenAIChatCompletions:
			t5 = append(t5, "internal/app:TestProtocolLabIRChatUpstreamMatrix")
		case upstreamProto == protocol.ProtocolAnthropicMessages:
			t5 = append(t5,
				"internal/app:TestProtocolLabIRMessagesUpstreamMatrix",
				"internal/app:TestProtocolLabIRStage2MixedGroupAndOpenCodeMatrix",
			)
		}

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

		routeKey := formatStage7RouteKey(clientProto, platform, providerType, upstreamProto)
		require.True(tb, t6ScriptedKeys[routeKey], "routes.txt line %d (%s) missing from scripted T6 route set", pl.LineNumber, routeKey)

		t6 := stage7SelectT6TestsForRouteRow(platform, providerType, upstreamProto)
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

	// [off_table] coverage bindings (lines 75 through 87).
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
				"internal/app:TestProtocolLabIRGrokChatResponsesMatrix",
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

// stage7SelectT6TestsForRouteRow returns the scripted T6 test functions that
// execute real CLI subprocesses for a non-exempt [route_table] row.
func stage7SelectT6TestsForRouteRow(platform, providerType string, upstreamProto protocol.ProtocolID) []string {
	switch {
	case platform == capability.PlatformAnthropic && providerType == capability.ProviderTypeAPIKey:
		return []string{
			"internal/app:TestClientLabIRMessagesUpstreamScenarios",
			"internal/app:TestClientLabIRStage2ExtendedScenarios",
		}
	case platform == capability.PlatformOpenAI && providerType == capability.ProviderTypeAPIKey && upstreamProto == protocol.ProtocolOpenAIResponses:
		return []string{
			"internal/app:TestClientLabIRResponsesUpstreamScenarios",
			"internal/app:TestClientLabIRStage2ExtendedScenarios",
		}
	case platform == capability.PlatformOpenAI && providerType == capability.ProviderTypeAPIKey && upstreamProto == protocol.ProtocolOpenAIChatCompletions:
		return []string{
			"internal/app:TestClientLabIRChatUpstreamScenarios",
			"internal/app:TestClientLabIRStage2ExtendedScenarios",
		}
	case platform == capability.PlatformGemini && providerType == capability.ProviderTypeAPIKey:
		return []string{
			"internal/app:TestClientLabIRGeminiUpstreamScenarios",
			"internal/app:TestClientLabIRStage3GeminiExtendedScenarios",
		}
	case platform == capability.PlatformGemini && providerType == capability.ProviderTypeServiceAccount:
		return []string{
			"internal/app:TestClientLabIRGeminiUpstreamScenarios",
			"internal/app:TestClientLabIRStage7RouteMatrixScenarios",
		}
	case platform == capability.PlatformGrok && upstreamProto == protocol.ProtocolOpenAIResponses:
		return []string{
			"internal/app:TestClientLabIRGrokResponsesUpstreamScenarios",
			"internal/app:TestClientLabIRStage2ExtendedScenarios",
		}
	case platform == capability.PlatformOpenCode && upstreamProto == protocol.ProtocolGeminiGenerateContent:
		return []string{
			"internal/app:TestClientLabIRGeminiUpstreamScenarios",
			"internal/app:TestClientLabIRStage3GeminiExtendedScenarios",
		}
	default:
		return []string{
			"internal/app:TestClientLabIRStage7RouteMatrixScenarios",
		}
	}
}

// stage7ExpectedIndirectCallers returns the indirect non-bridge-importing
// callers audited under Sections 6.9 and 10.4 along with their AST-verified
// Stage 8 replacement symbols.
func stage7ExpectedIndirectCallers() []stage7IndirectCallerEntry {
	return []stage7IndirectCallerEntry{
		{
			File:                "internal/upstream/antigravity/probe.go",
			Stage8Step:          "6.9 Step 1 & Step 5",
			ReadyPackage:        "internal/upstream/antigravity",
			ReadySymbol:         "BuildClaudeTestRequestIR",
			DestinationBehavior: "Replace BuildClaudeTestRequest (protocolanthropic.ClaudeRequest + TransformClaudeToGeminiWithOptions) with BuildClaudeTestRequestIR before deleting claude_types.go.",
		},
		{
			File:                "internal/provider/provider/antigravity_probe.go",
			Stage8Step:          "6.9 Step 1",
			ReadyPackage:        "internal/upstream/antigravity",
			ReadySymbol:         "BuildClaudeTestRequestIR",
			DestinationBehavior: "Antigravity connectivity probe calls antigravity.BuildClaudeTestRequest, which switches to BuildClaudeTestRequestIR in Step 1.",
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
			DestinationBehavior: "NormalizeOpenAIResponsesWebsocketIngress delegates to NormalizeOpenAIResponsesLegacyIngress, which switches to NormalizeOpenAIResponsesLegacyIngressIR in Step 1.",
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
			MigrationNotes: "Move skip_thought_signature_validator constant to internal/protocol/gemini for both native Gemini/Antigravity attempts and ConversionDialect.",
		},
		{
			Symbol:           "NativeExtractGeminiUsage",
			TargetPackage:    "internal/protocol/gemini",
			InSection69Step4: true,
			RetainedConsumers: []string{
				"internal/upstream/antigravity/execute.go",
				"internal/upstream/antigravity/response_converted.go",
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
				"internal/upstream/gemini/response.go",
			},
			MigrationNotes: "Move disjoint prompt/cached/thought/output usage projection helper to internal/protocol/gemini.",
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

// stage7ExpectedBridgeImporterCatalog returns the complete 100-entry Stage 8
// disposition catalog (71 production files and 29 test files) for every Go file
// outside internal/protocol/bridge that currently imports internal/protocol/bridge.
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

	return map[string]stage7ImporterMeta{
		// --- gateway/forward (3 prod + 2 test) ---
		"internal/gateway/forward/conversion.go":             catD("6.9 Step 2", nil, "Delete legacy forward.AsAnthropic and forward.AsResponses request conversion helpers; replaced by forward.AsConverted (conversion_ir.go)."),
		"internal/gateway/forward/conversion_output.go":      catD("6.9 Step 2", nil, "Delete legacy Anthropic/Responses/Chat SSE output state machines; replaced by openaiforward/anthropic_converted.go and upstream/openai/response_converted.go."),
		"internal/gateway/forward/output.go":                 catD("6.9 Step 2", nil, "Delete forward.Output interface after migrating writeTextResponsesError out of openai_native_anthropic_ports.go."),
		"internal/gateway/forward/conversion_output_test.go": catD("6.9 Step 6", nil, "Delete unit tests for retired forward/conversion_output.go."),
		"internal/gateway/forward/conversion_test.go":        catD("6.9 Step 6", nil, "Delete unit tests for retired forward/conversion.go."),

		// --- gateway/httpapi (15 prod + 7 test) ---
		"internal/gateway/httpapi/count_tokens_selected.go":                       catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert", "internal/gateway/tokenestimate"}, "Remove shouldUseGeminiCountIRConversion and shouldUseGrokCountIRConversion switches; keep forwardGeminiMessagesCountIR and tokenestimate.AnthropicIR."),
		"internal/gateway/httpapi/grok_chat_execution.go":                         catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion switch in GrokExecutor.ChatResponses; keep chatResponsesIR."),
		"internal/gateway/httpapi/grok_forward_execution.go":                      catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove legacy bridge.ResponsesClientToolMapping plumbing; keep convert.ToolMap on Grok Responses forward execution."),
		"internal/gateway/httpapi/openai_chat_execution_ports.go":                 catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Delete legacy ChatCompletionsToResponses and ResponsesToChatCompletionsRequestWithOptions methods once UseIRConversion switch is removed."),
		"internal/gateway/httpapi/openai_chat_response_output.go":                 catD("6.9 Step 2", nil, "Delete legacy ChatOptions and chatStreamFailure; replaced by openai_response_converted_output.go."),
		"internal/gateway/httpapi/openai_forward_prelude_adapter.go":              catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove legacy AdaptOpenAIResponsesClientTools port method; prelude uses convert.AdaptResponsesTools."),
		"internal/gateway/httpapi/openai_messages_execution_ports.go":             catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Delete legacy AnthropicToResponses port method; openaiforward/responses_converted.go handles Messages -> Responses."),
		"internal/gateway/httpapi/openai_messages_response_output.go":             catD("6.9 Step 2", nil, "Delete legacy MessagesOptions and messagesStreamFailure; replaced by openai_response_converted_output.go."),
		"internal/gateway/httpapi/openai_native_anthropic_ports.go":               catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Keep IRConvertedAnthropicPorts and move writeTextResponsesError locally; delete legacy bridge conversion port methods and ForwardConversionOutput."),
		"internal/gateway/httpapi/openai_passthrough_execution_ports.go":          catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove legacy AdaptOpenAIResponsesClientTools port method; passthrough uses convert.AdaptResponsesTools."),
		"internal/gateway/httpapi/openai_raw_fallback_ports.go":                   catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Keep IRConvertedRawChatPorts; delete legacy AnthropicToChatCompletionsRequest and ReasoningHistory callback bindings."),
		"internal/gateway/httpapi/openai_raw_response_output.go":                  catA("6.9 Step 1 & Step 3", []string{"internal/protocol/convert"}, "Keep ConvertedRawChatOptions; delete legacy RawChatOptions bridge.Runtime and ReasoningHistory bindings."),
		"internal/gateway/httpapi/output_openai_anthropic_output_adapter.go":      catD("6.9 Step 2", nil, "Delete ForwardConversionOutput adapter alongside forward.Output after migrating writeTextResponsesError."),
		"internal/gateway/httpapi/output_openai_messages.go":                      catA("6.9 Step 2", []string{"internal/gateway/httpapi"}, "Retain RecordMessagesStreamError (used by openai_response_converted_output.go without bridge) and delete legacy ReadBufferedTerminal and BufferedOptions."),
		"internal/gateway/httpapi/response_tool_restoration.go":                   catC("6.9 Step 2 & Step 4", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Retain CodexToolNameReverse and native namespace flattening (FlattenResponsesNamespacesExcept, RestoreResponsesNamespaceCalls, ResponsesNamespaceName moved to protocol/openai); delete ResponsesClientToolMapping methods."),
		"internal/gateway/httpapi/messages_forward_boundary_test.go":              catD("6.9 Step 4 & Step 6", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Update retained boundary tests to protocol/openai and protocol/convert; delete legacy ForwardConversionOutput assertions."),
		"internal/gateway/httpapi/openai_response_output_test.go":                 catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ReconstructResponseOutputFromSSE and ResponsesNamespaceName imports to internal/protocol/openai."),
		"internal/gateway/httpapi/openai_response_passthrough_options_test.go":    catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ResponsesNamespaceName import to internal/protocol/openai."),
		"internal/gateway/httpapi/openai_responses_execution_test.go":             catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ResponsesNamespaceName import to internal/protocol/openai."),
		"internal/gateway/httpapi/output_openai_anthropic_output_adapter_test.go": catD("6.9 Step 6", nil, "Delete unit tests for retired ForwardConversionOutput adapter."),
		"internal/gateway/httpapi/response_tool_restoration_test.go":              catD("6.9 Step 4 & Step 6", []string{"internal/protocol/convert"}, "Remove legacy ResponsesClientToolMapping test cases while keeping IR ToolMap and CodexToolNameReverse tests."),
		"internal/gateway/httpapi/sse_keepalive_test.go":                          catD("6.9 Step 6", []string{"internal/gateway/httpapi"}, "Remove legacy ForwardConversionOutput keepalive subtests while retaining IR and native keepalive tests."),

		// --- gateway/httpapi/textattempt (1 prod) ---
		"internal/gateway/httpapi/textattempt/native_gemini_attempts.go": catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature to internal/protocol/gemini."),

		// --- gateway/provider & subpackages (17 prod + 6 test) ---
		"internal/gateway/provider/googleforward/antigravity_attempt.go":                catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature to internal/protocol/gemini."),
		"internal/gateway/provider/googleforward/antigravity_converted.go":              catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature in IR Antigravity fallback helper to internal/protocol/gemini."),
		"internal/gateway/provider/googleforward/antigravity_openai.go":                 catD("6.9 Step 2", nil, "Delete legacy Antigravity Chat/Responses conversion entry points; replaced by antigravity_converted.go."),
		"internal/gateway/provider/googleforward/antigravity_response_external_test.go": catD("6.9 Step 6", nil, "Delete or update legacy Antigravity response external tests once antigravity_converted.go is sole path."),
		"internal/gateway/provider/googleforward/gemini_attempts.go":                    catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini", "internal/protocol/convert"}, "Keep ForwardNative (repointing NativeEnsureGeminiFunctionCallThoughtSignatures to internal/protocol/gemini) and ForwardConvertedGemini; delete legacy ForwardMessages."),
		"internal/gateway/provider/googleforward/gemini_openai.go":                      catD("6.9 Step 2", nil, "Delete legacy Gemini Chat/Responses conversion entry points; replaced by gemini_converted.go."),
		"internal/gateway/provider/googleforward/gemini_response.go":                    catA("6.9 Step 2", []string{"internal/upstream/gemini"}, "Keep native Gemini stream/response dispatch; delete legacy NativeGeminiOptions and NativeGeminiToolCall conversion plumbing."),
		"internal/gateway/provider/grokforward/contracts.go":                            catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Remove legacy ClientTools (*bridge.ResponsesClientToolMapping) field; keep IRToolMap (*convert.ToolMap) and UseIRConversion cleanup."),
		"internal/gateway/provider/grokforward/responses.go":                            catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion branch in ForwardGrokResponses; keep convert.AdaptResponsesTools and PrepareNativeReplay path."),
		"internal/gateway/provider/grokforward/responses_test.go":                       catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Remove legacy bridge.ResponsesClientToolMapping subtests while retaining IR ToolMap and Compact tests."),
		"internal/gateway/provider/input_tokens.go":                                     catB("6.9 Step 1", []string{"internal/protocol/convert"}, "Switch PrepareAnthropicInputTokens to PrepareAnthropicInputTokensIR / PrepareAnthropicInputTokensWithAttributes and always run PrepareNativeInputTokensIR."),
		"internal/gateway/provider/messageforward/conversion.go":                        catD("6.9 Step 2", nil, "Delete legacy Anthropic/Vertex ForwardResponses and ForwardChatCompletions; replaced by messageforward/conversion_ir.go."),
		"internal/gateway/provider/model_attributes.go":                                 catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini", "internal/protocol/convert"}, "Keep ConversionDialect (repointing DummyThoughtSignature to internal/protocol/gemini); delete legacy ModelConversionOptions and GeminiThinking helpers."),
		"internal/gateway/provider/model_attributes_test.go":                            catD("6.9 Step 4 & Step 6", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature to internal/protocol/gemini and delete legacy ModelConversionOptions tests."),
		"internal/gateway/provider/openai_responses_ingress_compat.go":                  catB("6.9 Step 1", []string{"internal/protocol/convert"}, "Switch NormalizeOpenAIResponsesLegacyIngress to NormalizeOpenAIResponsesLegacyIngressIR and delete legacy convertLegacyResponsesMessages."),
		"internal/gateway/provider/openaiforward/anthropic_converted_test.go":           catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Delete legacy-vs-IR differential subtests importing bridge while keeping ForwardConvertedAnthropic unit tests."),
		"internal/gateway/provider/openaiforward/anthropic_flow_ports.go":               catD("6.9 Step 2", nil, "Delete legacy AnthropicFlowPorts interface; replaced by ConvertedAnthropicPorts in anthropic_converted.go."),
		"internal/gateway/provider/openaiforward/anthropic_flows_test.go":               catD("6.9 Step 6", nil, "Delete unit tests for retired legacy openaiforward/messages.go flows."),
		"internal/gateway/provider/openaiforward/anthropic_output.go":                   catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Retain ReadConvertedAnthropicStreaming and ReadConvertedAnthropicBuffered (zero bridge usage); delete legacy ReadAnthropicAsResponses and ReadAnthropicAsChat."),
		"internal/gateway/provider/openaiforward/anthropic_output_test.go":              catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Remove legacy ReadAnthropicAsResponses/Chat tests while keeping ReadConvertedAnthropic* tests."),
		"internal/gateway/provider/openaiforward/messages.go":                           catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert", "internal/protocol/openai", "internal/protocol/anthropic"}, "Dispatch directly to ForwardConvertedAnthropic (which uses protocol/openai and protocol/anthropic byte-level continuation/replay guards) and delete legacy bridge flows."),
		"internal/gateway/provider/openaiforward/passthrough.go":                        catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion switch; always run PrepareNativeReplay and convert.AdaptResponsesTools on API Key passthrough."),
		"internal/gateway/provider/openaiforward/prelude.go":                            catC("6.9 Step 1, Step 2 & Step 4", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Repoint StripOpenAIResponsesInputNamespaces to internal/protocol/openai and keep IR AdaptResponsesTools + PrepareNativeReplay."),
		"internal/gateway/provider/openaiforward/raw_fallback.go":                       catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Dispatch directly to ForwardConvertedRawChat (raw_fallback_converted.go) and delete legacy bridge Chat conversion branches."),
		"internal/gateway/provider/responses_namespace_policy_test.go":                  catD("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint StripOpenAIResponsesInputNamespaces import to internal/protocol/openai."),

		// --- gateway/requeststate, session, tokenestimate, ws (4 prod + 2 test) ---
		"internal/gateway/requeststate/response_tools.go":                 catC("6.9 Step 2 & Step 4", []string{"internal/protocol/openai", "internal/protocol/convert"}, "Keep CodexToolNameReverse, IRToolMap, and native ResponsesNamespaceName (moved to internal/protocol/openai); delete ResponsesClientToolMapping state."),
		"internal/gateway/session/reasoning_history.go":                   catD("6.9 Step 3", nil, "Delete ReasoningHistory and reasoning_content: Redis cache integration; replaced by stateless trc1:plain carriers."),
		"internal/gateway/tokenestimate/estimate.go":                      catB("6.9 Step 1", []string{"internal/protocol/convert"}, "Switch tokenestimate.Anthropic to tokenestimate.AnthropicIR and delete legacy bridge.AnthropicToResponses estimator."),
		"internal/gateway/tokenestimate/estimate_test.go":                 catD("6.9 Step 6", []string{"internal/gateway/tokenestimate"}, "Delete legacy bridge differential assertions while keeping tokenestimate.AnthropicIR and Responses tests."),
		"internal/gateway/ws/httpapi/openai_ws_http_bridge.go":            catA("6.9 Step 1 & Step 2", []string{"internal/protocol/convert"}, "Remove UseIRConversion switch on WS HTTP bridge; always run PrepareNativeReplay, convert.AdaptResponsesTools, and NewResponsesToolStream."),
		"internal/gateway/ws/httpapi/passthrough_policy_scenario_test.go": catD("6.9 Step 4", []string{"internal/protocol/convert"}, "Replace legacy bridge.AnthropicToResponses test helper call with convert.NewExchange."),

		// --- protocol/convert differential & benchmark tests (2 test) ---
		"internal/protocol/convert/benchmark_scenario_test.go":   catD("6.9 Step 6", []string{"internal/protocol/convert"}, "Remove legacy bridge comparison benchmarks in Stage 8 Step 6 while retaining codec and convert benchmarks."),
		"internal/protocol/convert/legacy_diff_scenario_test.go": catD("6.9 Step 6", nil, "Delete Stage 1-6 legacy-vs-IR differential harness alongside diff_ledger.json in Stage 8 Step 6."),

		// --- upstream root (1 prod + 2 test) ---
		"internal/upstream/client_tools_stream.go":      catD("6.9 Step 2", nil, "Delete legacy NewResponsesClientToolStreamBody; replaced by convert.NewResponsesToolStream."),
		"internal/upstream/client_tools_stream_test.go": catD("6.9 Step 6", nil, "Delete unit tests for retired upstream/client_tools_stream.go."),
		"internal/upstream/sse_heartbeat_test.go":       catD("6.9 Step 6", []string{"internal/upstream"}, "Remove retired client_tools_stream subtest while keeping SSE heartbeat wrapper tests."),

		// --- upstream/antigravity (10 prod + 4 test) ---
		"internal/upstream/antigravity/execute.go":                                catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini"}, "Keep ModeGeminiResponse (repointing NativeExtractGeminiUsage and NativeUsageProjection to internal/protocol/gemini and CompatJSONHasContent/CompatOutputMeaning to gemini.ObservePayload); delete legacy compat modes."),
		"internal/upstream/antigravity/payload.go":                                catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint CleanJSONSchema and DeepCleanUndefined in CleanGeminiRequest to internal/protocol/gemini."),
		"internal/upstream/antigravity/recovery_claude.go":                        catA("6.9 Step 2 & Step 5", []string{"internal/protocol/convert", "internal/protocol/ir"}, "Keep RecoverClaudeIR and delete legacy RecoverClaude (ClaudeRequest + GeminiThinkingConfig) before removing claude_types.go."),
		"internal/upstream/antigravity/request_transformer.go":                    catD("6.9 Step 2", nil, "Delete legacy TransformClaudeToGeminiWithOptions request transformer; replaced by codec/generatecontent + antigravity_converted.go."),
		"internal/upstream/antigravity/response_compat_nonstream.go":              catD("6.9 Step 2", nil, "Delete legacy buffered Antigravity Chat/Responses reader; replaced by ReadConvertedBuffered in response_converted.go."),
		"internal/upstream/antigravity/response_compat_stream.go":                 catD("6.9 Step 2", nil, "Delete legacy streaming Antigravity Chat/Responses reader; replaced by ReadConvertedStream in response_converted.go."),
		"internal/upstream/antigravity/response_converted.go":                     catC("6.9 Step 4", []string{"internal/protocol/gemini", "internal/protocol/convert"}, "Repoint NativeExtractGeminiUsage and NativeUsageProjection in merged IR Antigravity readers to internal/protocol/gemini."),
		"internal/upstream/antigravity/response_stream.go":                        catD("6.9 Step 2", nil, "Delete legacy Antigravity Messages stream reader; replaced by ReadConvertedStream in response_converted.go."),
		"internal/upstream/antigravity/response_transformer.go":                   catD("6.9 Step 2", nil, "Delete legacy GeminiToAnthropicResponseProcessor wrapper; replaced by response_converted.go."),
		"internal/upstream/antigravity/stream_transformer.go":                     catD("6.9 Step 2", nil, "Delete legacy GeminiToAnthropicStreamProcessor wrapper; replaced by response_converted.go."),
		"internal/upstream/antigravity/cache_usage_scenario_test.go":              catD("6.9 Step 6", []string{"internal/upstream/antigravity"}, "Update Antigravity cache usage scenario tests to ReadConvertedStream / ReadConvertedBuffered."),
		"internal/upstream/antigravity/dual_baseline_diff_scenario_test.go":       catD("6.9 Step 6", nil, "Delete Stage 4 dual-legacy differential test in Stage 8 Step 6."),
		"internal/upstream/antigravity/native_thought_signature_scenario_test.go": catD("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint DummyThoughtSignature import to internal/protocol/gemini."),
		"internal/upstream/antigravity/request_transformer_test.go":               catD("6.9 Step 6", nil, "Delete unit tests for retired request_transformer.go."),

		// --- upstream/gemini (7 prod + 1 test) ---
		"internal/upstream/gemini/exchange_messages.go":         catD("6.9 Step 2", nil, "Delete legacy PrepareMessagesRequest; replaced by googleforward/gemini_converted.go."),
		"internal/upstream/gemini/execute.go":                   catA("6.9 Step 2", []string{"internal/upstream/gemini"}, "Retain native Gemini HTTP execution and delete legacy ModeMessages / ModeOpenAI branches and ResponsesClientToolMapping."),
		"internal/upstream/gemini/image_observation.go":         catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint NativeIsGeminiInlineImageMIMEType to internal/protocol/gemini."),
		"internal/upstream/gemini/request.go":                   catC("6.9 Step 4", []string{"internal/protocol/gemini"}, "Repoint NativeNormalizeGeminiRequestForAIStudio to internal/protocol/gemini."),
		"internal/upstream/gemini/response.go":                  catC("6.9 Step 2 & Step 4", []string{"internal/protocol/gemini"}, "Keep ReadNativeStreaming and ReadNativeBuffered (repointing NativeExtractGeminiUsage, NativeUsageProjection, NativeGeminiUsage to internal/protocol/gemini); delete ReadMessages*."),
		"internal/upstream/gemini/response_completion.go":       catC("6.9 Step 2", []string{"internal/protocol/gemini"}, "CompleteNative already uses geminiwire.ObservePayload; delete legacy CompleteMessages and CompleteOpenAI."),
		"internal/upstream/gemini/response_openai.go":           catD("6.9 Step 2", nil, "Delete legacy ReadOpenAIStreaming and ReadOpenAIBuffered; replaced by ReadConvertedStream and ReadConvertedBuffered in response_converted.go."),
		"internal/upstream/gemini/cache_usage_scenario_test.go": catD("6.9 Step 6", []string{"internal/upstream/gemini"}, "Update Gemini cache usage scenario tests to ReadConvertedStream / ReadConvertedBuffered and ReadNative*."),

		// --- upstream/grok (2 prod + 1 test) ---
		"internal/upstream/grok/request_patch.go":      catA("6.9 Step 2", []string{"internal/upstream/grok"}, "Keep PatchGrokResponsesBody (zero bridge usage, used by IR Grok path) and delete legacy PatchGrokResponsesBodyWithClientTools."),
		"internal/upstream/grok/request_patch_test.go": catD("6.9 Step 6", []string{"internal/upstream/grok"}, "Remove legacy PatchGrokResponsesBodyWithClientTools subtests while keeping PatchGrokResponsesBody tests."),
		"internal/upstream/grok/responses_execute.go":  catA("6.9 Step 2", []string{"internal/protocol/convert"}, "Remove legacy ClientTools (*bridge.ResponsesClientToolMapping) branch; keep IRToolMap (*convert.ToolMap) with convert.NewResponsesToolStream and RestoreResponsesTools."),

		// --- upstream/openai (7 prod + 1 test) ---
		"internal/upstream/openai/response_buffered.go":              catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint BufferedResponseAccumulator and NewBufferedResponseAccumulator to internal/protocol/openai."),
		"internal/upstream/openai/response_chat.go":                  catD("6.9 Step 2", nil, "Delete legacy ReadChatStreaming and ReadChatBuffered; replaced by response_converted.go."),
		"internal/upstream/openai/response_messages.go":              catD("6.9 Step 2", nil, "Delete legacy ReadMessagesStreaming and ReadMessagesBuffered; replaced by response_converted.go."),
		"internal/upstream/openai/response_nonstream.go":             catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint ReconstructResponseOutputFromSSE to internal/protocol/openai."),
		"internal/upstream/openai/response_passthrough.go":           catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint NewBufferedResponseAccumulator, NewResponsesStreamOutputItems, NormalizeResponsesStreamingTerminalOutput, and ReconstructResponseOutputFromSSE to internal/protocol/openai."),
		"internal/upstream/openai/response_raw_chat.go":              catD("6.9 Step 2", nil, "Delete legacy ReadRawChatStreaming and ReadRawChatBuffered; replaced by response_raw_chat_converted.go."),
		"internal/upstream/openai/response_stream.go":                catC("6.9 Step 4", []string{"internal/protocol/openai"}, "Repoint NewBufferedResponseAccumulator, NewResponsesStreamOutputItems, and NormalizeResponsesStreamingTerminalOutput to internal/protocol/openai."),
		"internal/upstream/openai/usage_accounting_scenario_test.go": catD("6.9 Step 6", []string{"internal/upstream/openai"}, "Update usage accounting scenario tests to ReadConvertedStreaming/Buffered and ReadConvertedRawChat*."),

		// --- upstream/qoder (3 prod) ---
		"internal/upstream/qoder/output_observation.go": catD("6.9 Step 2", nil, "Delete legacy qoderCompatOutputMeaning wrapper once Qoder execute.go uses ReadConvertedStream and ReadConvertedBuffered exclusively."),
		"internal/upstream/qoder/payload.go":            catA("6.9 Step 2", []string{"internal/upstream/qoder"}, "Retain non-bridge Qoder PayloadRequest helpers if still referenced or delete legacy ParseQoder*Payload parsers replaced by codec/qoderchat."),
		"internal/upstream/qoder/stream_conversion.go":  catD("6.9 Step 2", nil, "Delete legacy WriteQoder*StreamResponse and buffered builders; replaced by response_converted.go."),
	}
}
