package testkit

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
)

// diff_ledger.go defines the DiffLedger schema, D1-through-D14 acceptance
// categories, structural validator, and golden assertion helpers for
// testkit/testdata/diff_ledger.json. Every intentional divergence between
// legacy protocol/bridge conversions and the IR conversion engine must map to a
// registered DiffCategory with a concrete single-line summary and verified
// acceptance checks before stage 7 switches traffic.
//
// Because Stages 1, 3, 4, 5, and 6 populate separate protocol scopes and
// direction slices inside one shared diff_ledger.json snapshot,
// AssertDiffLedgerScope and AssertDiffLedgerScopeDirections coordinate updates
// under TOKENROUTER_UPDATE_GOLDEN=1 using an exclusive directory lockfile and
// atomic sibling rename. Merging unrelated scopes and unowned directions before
// writing preserves entries recorded by other packages while read-only test
// runs verify both full ledger invariants and exact slice equality.

const (
	// DiffLedgerVersion identifies the current JSON schema version required on
	// serialized diff_ledger.json acceptance snapshots across all test stages.
	DiffLedgerVersion = 1 // current schema version for DiffLedger snapshots

	// DiffLedgerFile names the canonical acceptance ledger file stored beneath
	// testkit/testdata/ and verified by AssertDiffLedgerScope and
	// AssertDiffLedgerScopeDirections.
	DiffLedgerFile = "diff_ledger.json" // canonical ledger filename inside testkit/testdata

	// diffLedgerLockTimeout bounds exclusive lockfile polling when concurrent
	// test packages update scoped entries inside diff_ledger.json.
	diffLedgerLockTimeout = 10 * time.Second // maximum wait for .diff_ledger.lock

	// DiffD1 through DiffD14 enumerate the intentional legacy-to-IR difference
	// categories defined in section 6.2.4 of the protocol conversion plan.
	DiffD1  DiffCategory = "D1"  // part order preserved instead of legacy regrouping
	DiffD2  DiffCategory = "D2"  // legal target fields or blocks preserved instead of lost in legacy chaining or subset structs
	DiffD3  DiffCategory = "D3"  // new output conforms to strict validators, specs, flags, or IncludeUsage
	DiffD4  DiffCategory = "D4"  // content-derived deterministic request IDs instead of random IDs
	DiffD5  DiffCategory = "D5"  // origin-only opaque request or stream items dropped with Loss records
	DiffD6  DiffCategory = "D6"  // client-bound continuity tokens wrapped in trc1 carrier envelopes
	DiffD7  DiffCategory = "D7"  // upstream-bound tokens selected or dropped per section 3.10 rules
	DiffD8  DiffCategory = "D8"  // lowered upstream tool names differ while preserving client names
	DiffD9  DiffCategory = "D9"  // Responses-to-Chat recalls plaintext reasoning from trc1:plain carrier
	DiffD10 DiffCategory = "D10" // PrepareNativeReplay unpacks or strips trc1 carriers on native routes
	DiffD11 DiffCategory = "D11" // capability-guarded disabled thinking fallback and HistoryNone plaintext reasoning drop
	DiffD12 DiffCategory = "D12" // non-D3 streaming chunking, carrier frames, Sequencer closure, and D2/D5 frame shifts
	DiffD13 DiffCategory = "D13" // cross-protocol client-only telemetry markers stripped with client_marker_dropped
	DiffD14 DiffCategory = "D14" // Antigravity unified single-hop v1internal conversion rules (AG1..AG11 Option A)

	// DiffDirRequest through DiffDirNativeReplay classify the comparison surface
	// where a recorded legacy-vs-new difference was observed.
	DiffDirRequest      = "request"       // converted upstream JSON request comparison
	DiffDirStream       = "stream"        // converted client SSE stream content comparison
	DiffDirStreamFlags  = "stream_flags"  // per-frame Semantic and Terminal flag sequence comparison
	DiffDirToolNames    = "tool_names"    // lowered upstream tool declaration and call name comparison
	DiffDirNativeReplay = "native_replay" // same-protocol PrepareNativeReplay carrier comparison
)

// allDiffCategories lists all fourteen valid section 6.2.4 acceptance
// categories in canonical D1-through-D14 sort order for validation and summary ranking.
var allDiffCategories = []DiffCategory{
	DiffD1,
	DiffD2,
	DiffD3,
	DiffD4,
	DiffD5,
	DiffD6,
	DiffD7,
	DiffD8,
	DiffD9,
	DiffD10,
	DiffD11,
	DiffD12,
	DiffD13,
	DiffD14,
}

// DiffCategory identifies one intentional acceptance category (D1 through D14)
// inside diff_ledger.json.
type DiffCategory string

// DiffLedgerSummary aggregates total entry counts and per-category breakdowns
// across a DiffLedger snapshot.
type DiffLedgerSummary struct {
	Total      int                  `json:"total"`       // total entries across Entries
	ByCategory map[DiffCategory]int `json:"by_category"` // non-zero counts keyed by DiffCategory
}

// DiffLedgerEntry records one categorized difference between legacy conversion
// behavior and the IR conversion engine on a specific route and fixture.
type DiffLedgerEntry struct {
	Scope     string              `json:"scope"`     // stage scope such as "stage1_text"
	Category  DiffCategory        `json:"category"`  // acceptance category D1 through D14
	Route     string              `json:"route"`     // stable route slug such as "messages_to_responses"
	Client    protocol.ProtocolID `json:"client"`    // client-facing wire protocol
	Upstream  protocol.ProtocolID `json:"upstream"`  // upstream-facing wire protocol
	Direction string              `json:"direction"` // request, stream, stream_flags, tool_names, or native_replay
	Fixture   string              `json:"fixture"`   // relative fixture path inside testkit/testdata
	Summary   string              `json:"summary"`   // single-line concrete summary of the observed difference
	// Reference cites the validator RuleID or official protocol specification
	// backing Category D3 entries; optional for other categories.
	Reference string `json:"reference,omitzero"`
}

// DiffLedger represents the complete serialized diff_ledger.json acceptance
// document across all recorded conversion scopes.
type DiffLedger struct {
	Version int               `json:"version"` // schema version (DiffLedgerVersion)
	Summary DiffLedgerSummary `json:"summary"` // aggregate counts across Entries
	Entries []DiffLedgerEntry `json:"entries"` // canonically sorted ledger entries
}

// diffLedgerUniqueKey identifies a unique ledger entry slot for duplicate detection.
type diffLedgerUniqueKey struct {
	scope     string       // stage scope identifier
	category  DiffCategory // acceptance category D1..D14
	route     string       // route slug identifier
	direction string       // comparison surface name
	fixture   string       // relative fixture path
}

// AllDiffCategories returns a detached copy of all fourteen valid DiffCategory
// values in canonical D1-through-D14 order. Callers may modify the returned
// slice without affecting internal validation or sorting tables.
func AllDiffCategories() []DiffCategory {
	return slices.Clone(allDiffCategories)
}

// IsValid reports whether c is one of the fourteen registered D1-through-D14 categories.
func (c DiffCategory) IsValid() bool {
	return slices.Contains(allDiffCategories, c)
}

// BuildDiffLedger sorts a cloned copy of entries into canonical order and
// computes the matching DiffLedgerSummary. Nil entry slices normalize to an
// empty non-nil slice so JSON marshaling always emits "entries": [].
func BuildDiffLedger(entries []DiffLedgerEntry) DiffLedger {
	sorted := slices.Clone(entries)
	sortDiffLedgerEntries(sorted)
	if sorted == nil {
		sorted = []DiffLedgerEntry{}
	}
	return DiffLedger{
		Version: DiffLedgerVersion,
		Summary: SummarizeDiffLedgerEntries(sorted),
		Entries: sorted,
	}
}

// SummarizeDiffLedgerEntries computes Total and non-zero ByCategory counts over entries.
func SummarizeDiffLedgerEntries(entries []DiffLedgerEntry) DiffLedgerSummary {
	byCat := make(map[DiffCategory]int)
	for _, e := range entries {
		byCat[e.Category]++
	}
	return DiffLedgerSummary{
		Total:      len(entries),
		ByCategory: byCat,
	}
}

// ValidateDiffLedger checks structural invariants, D1-through-D14 membership,
// single-line summaries, mandatory D3 rule/spec citations, D12/D13/D14 surface
// constraints, uniqueness, and summary count consistency across ledger. Any
// schema violation returns an error.
func ValidateDiffLedger(ledger DiffLedger) error {
	if ledger.Version != DiffLedgerVersion {
		return fmt.Errorf("diff ledger version = %d, want %d", ledger.Version, DiffLedgerVersion)
	}
	if err := validateDiffLedgerEntries(ledger.Entries); err != nil {
		return err
	}
	want := SummarizeDiffLedgerEntries(ledger.Entries)
	if ledger.Summary.Total != want.Total {
		return fmt.Errorf("diff ledger summary.total = %d, want %d", ledger.Summary.Total, want.Total)
	}
	if len(ledger.Summary.ByCategory) != len(want.ByCategory) {
		return fmt.Errorf("diff ledger summary.by_category has %d keys, want %d", len(ledger.Summary.ByCategory), len(want.ByCategory))
	}
	for cat, wantCount := range want.ByCategory {
		if gotCount, ok := ledger.Summary.ByCategory[cat]; !ok || gotCount != wantCount {
			return fmt.Errorf("diff ledger summary.by_category[%q] = %d, want %d", cat, gotCount, wantCount)
		}
	}
	return nil
}

// ReadEmbeddedDiffLedger parses and validates the compiled-in
// testdata/diff_ledger.json snapshot from embeddedTestdata and returns the
// decoded DiffLedger value. Missing files, malformed JSON syntax, or schema
// validation failures return a descriptive error to the caller.
func ReadEmbeddedDiffLedger() (DiffLedger, error) {
	raw, err := embeddedTestdata.ReadFile("testdata/" + DiffLedgerFile)
	if err != nil {
		return DiffLedger{}, fmt.Errorf("read embedded %s: %w", DiffLedgerFile, err)
	}
	var ledger DiffLedger
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return DiffLedger{}, fmt.Errorf("unmarshal embedded %s: %w", DiffLedgerFile, err)
	}
	if err := ValidateDiffLedger(ledger); err != nil {
		return DiffLedger{}, fmt.Errorf("validate embedded %s: %w", DiffLedgerFile, err)
	}
	return ledger, nil
}

// AssertDiffLedgerScope verifies or updates all entries belonging to scope
// inside filepath.Join(ledgerDir, DiffLedgerFile) by delegating to
// AssertDiffLedgerScopeDirections with an unrestricted direction slice. Empty
// scope strings, schema errors, or read-only diffs fail t immediately.
func AssertDiffLedgerScope(t testing.TB, ledgerDir, scope string, entries []DiffLedgerEntry) {
	t.Helper()
	AssertDiffLedgerScopeDirections(t, ledgerDir, scope, nil, entries)
}

// AssertDiffLedgerScopeDirections verifies or updates the entries belonging to
// scope (and restricted to directions when directions is non-empty) inside
// filepath.Join(ledgerDir, DiffLedgerFile).
//
// When TOKENROUTER_UPDATE_GOLDEN=1 is set, AssertDiffLedgerScopeDirections
// acquires an exclusive directory lockfile, merges entries with any existing
// entries from other scopes or unowned directions on disk, validates the
// resulting DiffLedger, and atomically writes diff_ledger.json. In default
// read-only mode it reads and validates the full diff_ledger.json from
// ledgerDir and asserts that the owned (scope, directions) subset matches
// entries byte-for-byte.
func AssertDiffLedgerScopeDirections(
	t testing.TB,
	ledgerDir, scope string,
	directions []string,
	entries []DiffLedgerEntry,
) {
	t.Helper()
	trimmedScope := strings.TrimSpace(scope)
	if trimmedScope == "" {
		t.Fatalf("diff ledger scope must be non-empty")
	}
	ownedDirection := func(dir string) bool {
		if len(directions) == 0 {
			return true
		}
		return slices.Contains(directions, dir)
	}
	for _, dir := range directions {
		if !isValidDiffDirection(dir) {
			t.Fatalf("unsupported diff ledger direction filter %q", dir)
		}
	}
	for i, e := range entries {
		if e.Scope != trimmedScope {
			t.Fatalf("entries[%d].scope = %q, want %q", i, e.Scope, trimmedScope)
		}
		if !ownedDirection(e.Direction) {
			t.Fatalf("entries[%d].direction = %q is outside owned directions %v for scope %q", i, e.Direction, directions, trimmedScope)
		}
	}

	scopedGot := BuildDiffLedger(entries)
	if err := ValidateDiffLedger(scopedGot); err != nil {
		t.Fatalf("invalid diff ledger entries for scope %q: %v", trimmedScope, err)
	}

	targetPath := filepath.Join(ledgerDir, DiffLedgerFile)
	if GoldenUpdateEnabled() {
		unlock := acquireDiffLedgerLock(t, ledgerDir)
		defer unlock()

		existing, exists := readOptionalDiffLedgerFile(t, targetPath)
		var merged []DiffLedgerEntry
		if exists {
			for _, e := range existing.Entries {
				if e.Scope != trimmedScope || !ownedDirection(e.Direction) {
					merged = append(merged, e)
				}
			}
		}
		merged = append(merged, scopedGot.Entries...)
		full := BuildDiffLedger(merged)
		writeAtomicDiffLedgerFile(t, targetPath, full)
		return
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing diff ledger %s (rerun with %s=1 to generate)", targetPath, GoldenUpdateEnv)
		}
		t.Fatalf("read diff ledger %s: %v", targetPath, err)
	}
	var diskLedger DiffLedger
	if err := json.Unmarshal(raw, &diskLedger); err != nil {
		t.Fatalf("parse diff ledger %s: %v", targetPath, err)
	}
	if err := ValidateDiffLedger(diskLedger); err != nil {
		t.Fatalf("invalid diff ledger %s: %v", targetPath, err)
	}

	var wantScopeEntries []DiffLedgerEntry
	for _, e := range diskLedger.Entries {
		if e.Scope == trimmedScope && ownedDirection(e.Direction) {
			wantScopeEntries = append(wantScopeEntries, e)
		}
	}
	scopedWant := BuildDiffLedger(wantScopeEntries)

	wantBytes, err := MarshalDeterministicIndent(scopedWant)
	if err != nil {
		t.Fatalf("marshal expected scoped diff ledger: %v", err)
	}
	gotBytes, err := MarshalDeterministicIndent(scopedGot)
	if err != nil {
		t.Fatalf("marshal actual scoped diff ledger: %v", err)
	}
	diffs, err := JSONDiff(wantBytes, gotBytes)
	if err != nil {
		t.Fatalf("diff scoped ledger %s (%s): %v", targetPath, trimmedScope, err)
	}
	if len(diffs) > 0 {
		t.Fatalf("diff ledger mismatch in %s for scope %q directions %v (rerun with %s=1 to update):\n%s",
			targetPath, trimmedScope, directions, GoldenUpdateEnv, FormatJSONDiff(diffs))
	}
}

// validateDiffLedgerEntries validates field completeness, single-line text,
// D3 reference presence, D12/D13/D14 direction constraints, and tuple
// uniqueness across entries. Any malformed or duplicate entry returns a
// descriptive indexed error, whereas a valid or empty slice returns nil.
func validateDiffLedgerEntries(entries []DiffLedgerEntry) error {
	seen := make(map[diffLedgerUniqueKey]int, len(entries))
	for i, e := range entries {
		if strings.TrimSpace(e.Scope) == "" {
			return fmt.Errorf("entries[%d]: scope must be non-empty", i)
		}
		if !e.Category.IsValid() {
			return fmt.Errorf("entries[%d]: unknown category %q (must be D1..D14)", i, e.Category)
		}
		if strings.TrimSpace(e.Route) == "" {
			return fmt.Errorf("entries[%d]: route must be non-empty", i)
		}
		if strings.TrimSpace(string(e.Client)) == "" {
			return fmt.Errorf("entries[%d]: client protocol must be non-empty", i)
		}
		if strings.TrimSpace(string(e.Upstream)) == "" {
			return fmt.Errorf("entries[%d]: upstream protocol must be non-empty", i)
		}
		if !isValidDiffDirection(e.Direction) {
			return fmt.Errorf("entries[%d]: unsupported direction %q", i, e.Direction)
		}
		if e.Category == DiffD12 && e.Direction != DiffDirStreamFlags {
			return fmt.Errorf("entries[%d] (D12): direction = %q, want %q", i, e.Direction, DiffDirStreamFlags)
		}
		if e.Direction == DiffDirStreamFlags && e.Category != DiffD3 && e.Category != DiffD12 {
			return fmt.Errorf("entries[%d]: stream_flags category = %q, want D3 or D12", i, e.Category)
		}
		if e.Category == DiffD13 && e.Direction != DiffDirRequest {
			return fmt.Errorf("entries[%d] (D13): direction = %q, want %q", i, e.Direction, DiffDirRequest)
		}
		if e.Category == DiffD14 && e.Direction != DiffDirRequest {
			return fmt.Errorf("entries[%d] (D14): direction = %q, want %q", i, e.Direction, DiffDirRequest)
		}
		if strings.TrimSpace(e.Fixture) == "" {
			return fmt.Errorf("entries[%d]: fixture must be non-empty", i)
		}
		if err := requireSingleLineText(e.Summary, "summary"); err != nil {
			return fmt.Errorf("entries[%d]: %w", i, err)
		}
		if e.Category == DiffD3 {
			if err := requireSingleLineText(e.Reference, "reference"); err != nil {
				return fmt.Errorf("entries[%d] (D3): %w", i, err)
			}
		} else if e.Reference != "" {
			if err := requireSingleLineText(e.Reference, "reference"); err != nil {
				return fmt.Errorf("entries[%d]: %w", i, err)
			}
		}

		key := diffLedgerUniqueKey{
			scope:     e.Scope,
			category:  e.Category,
			route:     e.Route,
			direction: e.Direction,
			fixture:   e.Fixture,
		}
		if prevIdx, dup := seen[key]; dup {
			return fmt.Errorf("entries[%d]: duplicate (%s, %s, %s, %s, %s) already recorded at entries[%d]",
				i, e.Scope, e.Category, e.Route, e.Direction, e.Fixture, prevIdx)
		}
		seen[key] = i
	}
	return nil
}

// isValidDiffDirection reports whether dir is a supported DiffLedgerEntry direction.
func isValidDiffDirection(dir string) bool {
	switch dir {
	case DiffDirRequest, DiffDirStream, DiffDirStreamFlags, DiffDirToolNames, DiffDirNativeReplay:
		return true
	default:
		return false
	}
}

// requireSingleLineText verifies that s is non-empty and contains no CR or LF characters.
func requireSingleLineText(s, fieldName string) error {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return fmt.Errorf("%s must be non-empty", fieldName)
	}
	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("%s must be a single line", fieldName)
	}
	return nil
}

// sortDiffLedgerEntries orders entries deterministically by Scope, Route,
// Direction, Fixture, and Category.
func sortDiffLedgerEntries(entries []DiffLedgerEntry) {
	slices.SortFunc(entries, func(a, b DiffLedgerEntry) int {
		if c := strings.Compare(a.Scope, b.Scope); c != 0 {
			return c
		}
		if c := strings.Compare(a.Route, b.Route); c != 0 {
			return c
		}
		if c := strings.Compare(a.Direction, b.Direction); c != 0 {
			return c
		}
		if c := strings.Compare(a.Fixture, b.Fixture); c != 0 {
			return c
		}
		return diffCategoryRank(a.Category) - diffCategoryRank(b.Category)
	})
}

// diffCategoryRank returns the zero-based sort position of cat in canonical
// D1..D14 order for deterministic ledger sorting. Unregistered category
// strings return len(allDiffCategories) so unknown values sort after every
// valid category.
func diffCategoryRank(cat DiffCategory) int {
	idx := slices.Index(allDiffCategories, cat)
	if idx < 0 {
		return len(allDiffCategories)
	}
	return idx
}

// acquireDiffLedgerLock creates ledgerDir when absent, opens an exclusive
// .diff_ledger.lock file inside it, and returns the release callback that
// deletes the lockfile. Callers must invoke the returned function once their
// scoped read-merge-write sequence finishes; lock contention past
// diffLedgerLockTimeout fails t fatally.
func acquireDiffLedgerLock(t testing.TB, ledgerDir string) func() {
	t.Helper()
	if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
		t.Fatalf("create diff ledger directory %s: %v", ledgerDir, err)
	}
	lockPath := filepath.Join(ledgerDir, ".diff_ledger.lock")
	deadline := time.Now().Add(diffLedgerLockTimeout)
	// Poll exclusive lockfile creation until any sibling updater releases it or
	// diffLedgerLockTimeout expires so scope merges never interleave.
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }
		}
		if !errors.Is(err, os.ErrExist) {
			t.Fatalf("open diff ledger lock %s: %v", lockPath, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for diff ledger lock %s", lockPath)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readOptionalDiffLedgerFile reads, unmarshals, and validates an existing
// DiffLedger at targetPath before a scoped golden merge. When targetPath does
// not exist yet on disk it returns (DiffLedger{}, false), whereas I/O errors,
// malformed JSON, or schema-invalid snapshots fail t fatally.
func readOptionalDiffLedgerFile(t testing.TB, targetPath string) (DiffLedger, bool) {
	t.Helper()
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DiffLedger{}, false
		}
		t.Fatalf("read diff ledger %s: %v", targetPath, err)
	}
	var parsed DiffLedger
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse diff ledger %s: %v", targetPath, err)
	}
	if err := ValidateDiffLedger(parsed); err != nil {
		t.Fatalf("existing diff ledger %s is invalid: %v", targetPath, err)
	}
	return parsed, true
}

// writeAtomicDiffLedgerFile validates ledger, serializes deterministic indented
// JSON into a sibling temporary file in targetPath's directory, and atomically
// renames it over targetPath. Validation, write, close, or rename failures
// unlink any temporary file and fail t fatally so partial snapshots never leak.
func writeAtomicDiffLedgerFile(t testing.TB, targetPath string, ledger DiffLedger) {
	t.Helper()
	if err := ValidateDiffLedger(ledger); err != nil {
		t.Fatalf("invalid merged diff ledger: %v", err)
	}
	raw, err := MarshalDeterministicIndent(ledger)
	if err != nil {
		t.Fatalf("marshal diff ledger: %v", err)
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".diff_ledger.tmp.*")
	if err != nil {
		t.Fatalf("create temporary diff ledger in %s: %v", dir, err)
	}
	tmpPath := tmp.Name()
	// Flush and close the temporary descriptor before renaming so buffered
	// writes land on disk, and unlink tmpPath on any error to avoid stale artifacts.
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		t.Fatalf("write temporary diff ledger %s: %v", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		t.Fatalf("close temporary diff ledger %s: %v", tmpPath, err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		t.Fatalf("rename temporary diff ledger %s -> %s: %v", tmpPath, targetPath, err)
	}
}
