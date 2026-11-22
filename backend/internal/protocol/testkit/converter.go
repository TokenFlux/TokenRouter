package testkit

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// converter.go defines the engine-neutral Converter and StreamConverter harness
// contracts together with the LegacyBaseline snapshot schema shared by legacy
// protocol/bridge matrix tests, gateway route suites, client laboratory suites,
// and the new IR conversion engine until stage 8 retires bridge. Keeping
// per-exchange state, prefix truncation execution, and baseline validation
// behind one narrow testkit contract lets identical matrix laws execute against
// both conversion engines.
//
// Because separate go test runs in protocol/bridge and internal/app update pure
// conversion matrix entries, gateway_routes entries, and client_lab entries
// inside one shared legacy_baseline.json file, golden updates coordinate
// through an exclusive directory lockfile and sibling temporary-file rename.
// Each section writer merges existing sibling sections before validating and
// atomically replacing the file so concurrent or single-package updates
// preserve unrelated baseline cells without exposing partial snapshots.

const (
	// BaselineStatusPass, BaselineStatusFail, and BaselineStatusSkip classify each
	// evaluated cell inside legacy_baseline.json and govern whether
	// ValidateLegacyBaseline requires failure rules and a single-line reason.
	BaselineStatusPass = "pass" // law passed with zero violations
	BaselineStatusFail = "fail" // known legacy defect with a single-line reason
	BaselineStatusSkip = "skip" // scenario lacks wire fixtures for this direction

	// LegacyBaselineFile names the golden baseline file beneath testkit/testdata/
	// that tracks legacy conversion pass/fail outcomes through stage 7.
	LegacyBaselineFile = "legacy_baseline.json"

	// legacyBaselineLockTimeout bounds cross-process lock acquisition when bridge
	// and gateway suites update sections of legacy_baseline.json concurrently.
	legacyBaselineLockTimeout = 10 * time.Second
)

// SSEFrame aliases sse.Frame so legacy protocol/bridge test adapters can
// implement StreamConverter through testkit without importing protocol/sse directly.
type SSEFrame = sse.Frame

// ConversionLoss aliases ir.Loss so legacy protocol/bridge test adapters can
// implement Converter through testkit without importing protocol/ir directly.
type ConversionLoss = ir.Loss

// ConvertRoute describes one client-to-upstream conversion attempt in matrix tests.
type ConvertRoute struct {
	Client        protocol.ProtocolID // client-facing wire protocol
	Upstream      protocol.ProtocolID // upstream-facing wire protocol
	ClientModel   string              // model identifier echoed back to the client
	UpstreamModel string              // model identifier sent to the upstream
	Dialect       string              // optional dialect name such as "deepseek" or "gemini"
	DialectRules  []string            // optional strict request validator dialect rules
	IncludeUsage  *bool               // optional Chat stream_options.include_usage override
}

// ConvertedRequest holds the encoded upstream request bytes, reported Loss
// entries, and any opaque per-exchange state needed when converting the reply.
type ConvertedRequest struct {
	Body   []byte    // upstream wire request JSON bytes
	Losses []ir.Loss // encoder losses reported during request conversion
	State  any       // adapter-private per-request state such as tool mappings
}

// ConvertedResponse holds converted buffered response bytes and reported Losses.
type ConvertedResponse struct {
	Body   []byte    // client wire response JSON bytes
	Losses []ir.Loss // encoder losses reported during response conversion
}

// StreamConverter incrementally converts upstream SSE frames into client SSE frames.
type StreamConverter interface {
	// Write converts one upstream SSE frame into zero or more client SSE frames
	// and reports any conversion losses emitted for that step. A non-nil error
	// aborts further frame writes on this stream session.
	Write(frame sse.Frame) ([]sse.Frame, []ir.Loss, error)
	// Close flushes remaining client SSE frames at normal upstream EOF when
	// cause is nil. When cause is non-nil, Close closes open blocks and emits a
	// protocol-appropriate terminal error event.
	Close(cause error) ([]sse.Frame, []ir.Loss, error)
}

// Converter abstracts a request/response/stream conversion engine so matrix law
// suites can drive both legacy bridge adapters and convert.Exchange identically.
type Converter interface {
	// ConvertRequest converts clientBody from the client wire protocol into the
	// upstream wire protocol for route. Malformed client requests or unsupported
	// route settings return an error.
	ConvertRequest(route ConvertRoute, clientBody []byte) (ConvertedRequest, error)
	// ConvertResponse converts a buffered upstream response body back into the
	// client wire protocol using request context from req. Malformed upstream
	// payloads or unconvertible responses return an error.
	ConvertResponse(route ConvertRoute, req ConvertedRequest, upstreamBody []byte) (ConvertedResponse, error)
	// NewStream opens a stateful streaming converter bound to route and req for
	// one upstream SSE attempt. Callers must allocate an independent
	// StreamConverter per stream and invoke Close once at termination.
	NewStream(route ConvertRoute, req ConvertedRequest) (StreamConverter, error)
}

// StreamRunResult records all client frames and losses produced across a stream run.
type StreamRunResult struct {
	Frames []sse.Frame // emitted client SSE frames in emission order
	Losses []ir.Loss   // cumulative conversion losses
}

// TruncationStep records the outcome of cutting an upstream stream after CutAt
// frames, invoking Close(truncErr), and validating abnormal termination grammar.
type TruncationStep struct {
	CutAt             int         // number of upstream frames fed before Close(truncErr)
	Frames            []sse.Frame // emitted client frames across Write and Close
	Err               error       // error returned by NewStream, Write, or Close
	Panicked          bool        // whether Write or Close panicked
	PanicDetail       string      // formatted panic value when Panicked is true
	GrammarViolations []Violation // stream grammar violations under AllowAbnormal mode
}

// LegacyBaselineSummary aggregates total, pass, fail, and skip cell counts across
// Entries inside a LegacyBaseline document.
type LegacyBaselineSummary struct {
	Total   int `json:"total"`   // total evaluated scenario-route-law cells
	Passed  int `json:"passed"`  // cells with status "pass"
	Failed  int `json:"failed"`  // cells with status "fail"
	Skipped int `json:"skipped"` // cells with status "skip"
}

// LegacyBaselineEntry records the outcome of one (Route, Scenario, Law) cell in
// legacy_baseline.json.
type LegacyBaselineEntry struct {
	Route      string              `json:"route"`                // stable route slug such as "messages_to_responses"
	Client     protocol.ProtocolID `json:"client"`               // client-facing wire protocol
	Upstream   protocol.ProtocolID `json:"upstream"`             // upstream-facing wire protocol
	Scenario   string              `json:"scenario"`             // section 5.5 scenario slug
	Law        string              `json:"law"`                  // "Q3", "S3", or "S7"
	Status     string              `json:"status"`               // "pass", "fail", or "skip"
	Rules      []string            `json:"rules,omitzero"`       // deduplicated violated rule IDs when status is "fail"
	FailedCuts []int               `json:"failed_cuts,omitzero"` // failing S7 truncation prefix lengths when status is "fail"
	// Reason states the verified single-line root cause when Status is "fail".
	// Passing and skipped entries must leave Reason empty.
	Reason string `json:"reason,omitzero"`
}

// LegacyGatewayBaseline records T5 gateway route matrix and fault, failover,
// usage, and replay outcomes stored alongside the pure conversion matrix inside
// legacy_baseline.json.
type LegacyGatewayBaseline struct {
	Summary LegacyBaselineSummary `json:"summary"` // aggregate pass, fail, and skip counts for gateway route cells
	Entries []LegacyBaselineEntry `json:"entries"` // ordered gateway route scenario-law records
}

// LegacyClientLabBaseline records T6 real CLI client scenario outcomes across
// native control and conversion routes inside legacy_baseline.json.
type LegacyClientLabBaseline struct {
	Summary LegacyBaselineSummary `json:"summary"` // aggregate pass, fail, and skip counts for client lab cells
	Entries []LegacyBaselineEntry `json:"entries"` // ordered client lab route-scenario records
}

// LegacyBaseline represents the serialized testdata/legacy_baseline.json snapshot
// consumed by legacy bridge matrix tests, gateway route suites, and client lab
// suites until stage 8.
type LegacyBaseline struct {
	Version int                   `json:"version"` // schema version (currently 1)
	Summary LegacyBaselineSummary `json:"summary"` // aggregate pass, fail, and skip counts
	Entries []LegacyBaselineEntry `json:"entries"` // ordered scenario-route-law records
	// GatewayRoutes holds optional T5 gateway route baseline cells; nil omits
	// the section when marshaling, while AssertLegacyBaseline preserves any
	// existing on-disk section during pure matrix updates.
	GatewayRoutes *LegacyGatewayBaseline `json:"gateway_routes,omitzero"` // optional T5 gateway route baseline section
	// ClientLab holds optional T6 real-client baseline cells; nil omits the
	// section when marshaling, while AssertLegacyBaseline and
	// AssertLegacyGatewayBaseline preserve any existing on-disk section.
	ClientLab *LegacyClientLabBaseline `json:"client_lab,omitzero"` // optional T6 client laboratory baseline section
}

// AssertLegacyBaseline validates got for structural invariants and required
// single-line failure reasons, then compares or updates the pure conversion
// matrix inside <baselineDir>/legacy_baseline.json. In default read mode, any
// divergence from the recorded pure conversion matrix summary or entries fails
// t immediately while ignoring unrelated gateway_routes and client_lab cells.
//
// When TOKENROUTER_UPDATE_GOLDEN=1 is set, AssertLegacyBaseline acquires the
// directory lockfile, preserves any existing on-disk GatewayRoutes and
// ClientLab sections when those fields on got are nil, and writes the merged
// snapshot atomically so T5 and T6 baselines survive pure matrix regeneration.
func AssertLegacyBaseline(t testing.TB, baselineDir string, got LegacyBaseline) {
	t.Helper()
	if err := ValidateLegacyBaseline(got); err != nil {
		t.Fatalf("invalid legacy baseline: %v", err)
	}
	targetPath, err := resolveGoldenPath(baselineDir, LegacyBaselineFile)
	if err != nil {
		t.Fatalf("invalid baseline path: %v", err)
	}

	if GoldenUpdateEnabled() {
		unlock := acquireBaselineLock(t, baselineDir)
		defer unlock()
		if got.GatewayRoutes == nil || got.ClientLab == nil {
			if existing, ok := readOptionalBaselineFile(t, targetPath); ok {
				if got.GatewayRoutes == nil && existing.GatewayRoutes != nil {
					got.GatewayRoutes = existing.GatewayRoutes
				}
				if got.ClientLab == nil && existing.ClientLab != nil {
					got.ClientLab = existing.ClientLab
				}
			}
		}
		writeAtomicBaselineFile(t, targetPath, got)
		return
	}

	if got.GatewayRoutes == nil || got.ClientLab == nil {
		if existing, ok := readOptionalBaselineFile(t, targetPath); ok {
			if got.GatewayRoutes == nil && existing.GatewayRoutes != nil {
				got.GatewayRoutes = existing.GatewayRoutes
			}
			if got.ClientLab == nil && existing.ClientLab != nil {
				got.ClientLab = existing.ClientLab
			}
		}
	}
	raw, err := MarshalDeterministicIndent(got)
	if err != nil {
		t.Fatalf("marshal legacy baseline: %v", err)
	}
	GoldenInDir(t, baselineDir, LegacyBaselineFile, raw)
}

// AssertLegacyGatewayBaseline validates got for structural invariants and
// required single-line failure reasons, then compares or updates the
// gateway_routes section of <baselineDir>/legacy_baseline.json. Missing files,
// absent gateway_routes sections, or cell divergences in default read mode fail
// t immediately without altering recorded pure matrix or client_lab sections.
//
// When TOKENROUTER_UPDATE_GOLDEN=1 is set, AssertLegacyGatewayBaseline acquires
// the directory lockfile, merges got onto any existing pure conversion matrix
// and client_lab sections on disk, and replaces the file atomically so
// concurrent or partial suite updates never clobber sibling sections.
func AssertLegacyGatewayBaseline(t testing.TB, baselineDir string, got LegacyGatewayBaseline) {
	t.Helper()
	if err := ValidateLegacyGatewayBaseline(got); err != nil {
		t.Fatalf("invalid legacy gateway baseline: %v", err)
	}
	targetPath, err := resolveGoldenPath(baselineDir, LegacyBaselineFile)
	if err != nil {
		t.Fatalf("invalid baseline path: %v", err)
	}

	if GoldenUpdateEnabled() {
		unlock := acquireBaselineLock(t, baselineDir)
		defer unlock()
		merged := LegacyBaseline{Version: 1}
		if existing, ok := readOptionalBaselineFile(t, targetPath); ok {
			merged = existing
		}
		merged.GatewayRoutes = &got
		writeAtomicBaselineFile(t, targetPath, merged)
		return
	}

	existing, ok := readOptionalBaselineFile(t, targetPath)
	if !ok {
		t.Fatalf("golden file %s does not exist; run with %s=1 to create it", targetPath, GoldenUpdateEnv)
	}
	if existing.GatewayRoutes == nil {
		t.Fatalf("golden file %s has no gateway_routes section; run with %s=1 to populate it", targetPath, GoldenUpdateEnv)
	}
	merged := existing
	merged.GatewayRoutes = &got
	raw, err := MarshalDeterministicIndent(merged)
	if err != nil {
		t.Fatalf("marshal legacy gateway baseline: %v", err)
	}
	GoldenInDir(t, baselineDir, LegacyBaselineFile, raw)
}

// AssertLegacyClientLabBaseline validates got for structural invariants and
// required single-line failure reasons, then compares or updates the client_lab
// section of <baselineDir>/legacy_baseline.json. Missing files, absent
// client_lab sections, or cell divergences in default read mode fail t
// immediately without altering recorded pure matrix or gateway_routes sections.
//
// When TOKENROUTER_UPDATE_GOLDEN=1 is set, AssertLegacyClientLabBaseline
// acquires the directory lockfile, merges got onto any existing pure conversion
// matrix and gateway_routes sections on disk, and replaces the file atomically
// so T6 baseline updates leave T3 and T5 sections intact.
func AssertLegacyClientLabBaseline(t testing.TB, baselineDir string, got LegacyClientLabBaseline) {
	t.Helper()
	if err := ValidateLegacyClientLabBaseline(got); err != nil {
		t.Fatalf("invalid legacy client lab baseline: %v", err)
	}
	targetPath, err := resolveGoldenPath(baselineDir, LegacyBaselineFile)
	if err != nil {
		t.Fatalf("invalid baseline path: %v", err)
	}

	if GoldenUpdateEnabled() {
		unlock := acquireBaselineLock(t, baselineDir)
		defer unlock()
		merged := LegacyBaseline{Version: 1}
		if existing, ok := readOptionalBaselineFile(t, targetPath); ok {
			merged = existing
		}
		merged.ClientLab = &got
		writeAtomicBaselineFile(t, targetPath, merged)
		return
	}

	existing, ok := readOptionalBaselineFile(t, targetPath)
	if !ok {
		t.Fatalf("golden file %s does not exist; run with %s=1 to create it", targetPath, GoldenUpdateEnv)
	}
	if existing.ClientLab == nil {
		t.Fatalf("golden file %s has no client_lab section; run with %s=1 to populate it", targetPath, GoldenUpdateEnv)
	}
	merged := existing
	merged.ClientLab = &got
	raw, err := MarshalDeterministicIndent(merged)
	if err != nil {
		t.Fatalf("marshal legacy client lab baseline: %v", err)
	}
	GoldenInDir(t, baselineDir, LegacyBaselineFile, raw)
}

// ReadEmbeddedLegacyBaseline loads and validates testdata/legacy_baseline.json
// from DefaultCorpus so downstream suites can inspect recorded legacy outcomes
// without relative filesystem paths. It returns an error when the embedded file
// is missing, malformed JSON, or violates ValidateLegacyBaseline invariants.
func ReadEmbeddedLegacyBaseline() (LegacyBaseline, error) {
	raw, err := ReadTestdataFile(LegacyBaselineFile)
	if err != nil {
		return LegacyBaseline{}, err
	}
	var out LegacyBaseline
	if err := json.Unmarshal(raw, &out); err != nil {
		return LegacyBaseline{}, fmt.Errorf("parse %s: %w", LegacyBaselineFile, err)
	}
	if err := ValidateLegacyBaseline(out); err != nil {
		return LegacyBaseline{}, err
	}
	return out, nil
}

// ValidateLegacyBaseline checks version, summary arithmetic, cell uniqueness,
// and mandatory single-line failure explanations across b and its optional
// GatewayRoutes and ClientLab sections. Every "fail" entry must supply a
// non-empty single-line Reason and at least one violated rule or conversion
// error code, while "pass" and "skip" entries must omit failure fields.
func ValidateLegacyBaseline(b LegacyBaseline) error {
	if b.Version != 1 {
		return fmt.Errorf("unsupported legacy baseline version %d, want 1", b.Version)
	}
	if err := validateLegacyBaselineSection("entries", b.Summary, b.Entries); err != nil {
		return err
	}
	if b.GatewayRoutes != nil {
		if err := ValidateLegacyGatewayBaseline(*b.GatewayRoutes); err != nil {
			return err
		}
	}
	if b.ClientLab != nil {
		if err := ValidateLegacyClientLabBaseline(*b.ClientLab); err != nil {
			return err
		}
	}
	return nil
}

// ValidateLegacyGatewayBaseline checks summary arithmetic, cell uniqueness, and
// mandatory single-line failure explanations across a T5 gateway route baseline.
// Any count mismatch, duplicate cell, or missing failure reason returns an error.
func ValidateLegacyGatewayBaseline(g LegacyGatewayBaseline) error {
	return validateLegacyBaselineSection("gateway_routes.entries", g.Summary, g.Entries)
}

// ValidateLegacyClientLabBaseline checks summary arithmetic, cell uniqueness,
// and mandatory single-line failure explanations across a T6 client lab baseline.
// Any count mismatch, duplicate cell, or missing failure reason returns an error.
func ValidateLegacyClientLabBaseline(c LegacyClientLabBaseline) error {
	return validateLegacyBaselineSection("client_lab.entries", c.Summary, c.Entries)
}

// validateLegacyBaselineSection checks summary counts, non-empty cell keys,
// duplicate cell absence, and mandatory single-line failure reasons for one
// slice of LegacyBaselineEntry records identified by label. Passing and skipped
// cells must omit failure fields, whereas failing cells require both Rules and Reason.
func validateLegacyBaselineSection(label string, summary LegacyBaselineSummary, entries []LegacyBaselineEntry) error {
	var passed, failed, skipped int
	seen := make(map[string]bool, len(entries))
	for i, e := range entries {
		if e.Route == "" || e.Client == "" || e.Upstream == "" || e.Scenario == "" || e.Law == "" {
			return fmt.Errorf("%s[%d] has empty key field: %+v", label, i, e)
		}
		key := e.Route + "|" + e.Scenario + "|" + e.Law
		if seen[key] {
			return fmt.Errorf("duplicate baseline cell %q at %s[%d]", key, label, i)
		}
		seen[key] = true

		switch e.Status {
		case BaselineStatusPass:
			passed++
			if e.Reason != "" || len(e.Rules) > 0 || len(e.FailedCuts) > 0 {
				return fmt.Errorf("pass cell %s in %s must omit reason, rules, and failed_cuts", key, label)
			}
		case BaselineStatusSkip:
			skipped++
			if e.Reason != "" || len(e.Rules) > 0 || len(e.FailedCuts) > 0 {
				return fmt.Errorf("skip cell %s in %s must omit reason, rules, and failed_cuts", key, label)
			}
		case BaselineStatusFail:
			failed++
			trimmed := strings.TrimSpace(e.Reason)
			if trimmed == "" {
				return fmt.Errorf("fail cell %s in %s (rules=%v) is missing a required reason", key, label, e.Rules)
			}
			if strings.ContainsAny(e.Reason, "\r\n") {
				return fmt.Errorf("fail cell %s in %s reason must be a single line", key, label)
			}
			if len(e.Rules) == 0 {
				return fmt.Errorf("fail cell %s in %s must record at least one violated rule or error code", key, label)
			}
		default:
			return fmt.Errorf("%s[%d] (%s) has unrecognized status %q", label, i, key, e.Status)
		}
	}
	if summary.Total != len(entries) || summary.Passed != passed || summary.Failed != failed || summary.Skipped != skipped {
		return fmt.Errorf(
			"%s summary %+v disagrees with entries (total=%d passed=%d failed=%d skipped=%d)",
			label, summary, len(entries), passed, failed, skipped,
		)
	}
	return nil
}

// acquireBaselineLock creates an exclusive directory lockfile inside baselineDir
// so concurrent go test binaries updating legacy_baseline.json serialize their
// read-modify-write steps cleanly. Failed acquisition within
// legacyBaselineLockTimeout fails t immediately, and callers must invoke the
// returned unlock callback to remove the lockfile.
func acquireBaselineLock(t testing.TB, baselineDir string) func() {
	t.Helper()
	if err := os.MkdirAll(baselineDir, 0o755); err != nil {
		t.Fatalf("create baseline directory %s: %v", baselineDir, err)
	}
	lockPath := filepath.Join(baselineDir, ".legacy_baseline.lock")
	deadline := time.Now().Add(legacyBaselineLockTimeout)
	// Poll exclusive lockfile creation until the sibling test process removes
	// its lock or legacyBaselineLockTimeout expires so updates never interleave.
	for {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lockPath) }
		}
		if !errors.Is(err, os.ErrExist) {
			t.Fatalf("open baseline lock %s: %v", lockPath, err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for baseline lock %s", lockPath)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readOptionalBaselineFile parses and validates an existing legacy_baseline.json
// at targetPath when present. Missing files return false without failing t,
// whereas read errors, malformed JSON, or schema violations fail t immediately.
func readOptionalBaselineFile(t testing.TB, targetPath string) (LegacyBaseline, bool) {
	t.Helper()
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		// Treat a missing baseline file as an uninitialized state so golden
		// creation can bootstrap a fresh snapshot while surfacing real I/O errors.
		if errors.Is(err, os.ErrNotExist) {
			return LegacyBaseline{}, false
		}
		t.Fatalf("read baseline file %s: %v", targetPath, err)
	}
	var parsed LegacyBaseline
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("parse baseline file %s: %v", targetPath, err)
	}
	if err := ValidateLegacyBaseline(parsed); err != nil {
		t.Fatalf("existing baseline file %s is invalid: %v", targetPath, err)
	}
	return parsed, true
}

// writeAtomicBaselineFile validates b, formats deterministic JSON, writes a
// sibling temporary file, and renames it onto targetPath. Concurrent readers
// never observe a partially written snapshot, and any validation or filesystem
// failure removes temporary artifacts before failing t.
func writeAtomicBaselineFile(t testing.TB, targetPath string, b LegacyBaseline) {
	t.Helper()
	if err := ValidateLegacyBaseline(b); err != nil {
		t.Fatalf("invalid merged legacy baseline: %v", err)
	}
	raw, err := MarshalDeterministicIndent(b)
	if err != nil {
		t.Fatalf("marshal legacy baseline: %v", err)
	}
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".legacy_baseline.tmp.*")
	if err != nil {
		t.Fatalf("create temporary baseline file in %s: %v", dir, err)
	}
	tmpPath := tmp.Name()
	// Close and unlink the sibling temporary file before failing so aborted
	// updates do not leave stale temporary files inside testdata.
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		t.Fatalf("write temporary baseline file %s: %v", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		t.Fatalf("close temporary baseline file %s: %v", tmpPath, err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		t.Fatalf("rename temporary baseline file %s -> %s: %v", tmpPath, targetPath, err)
	}
}

// RunStream feeds all upstreamFrames into sc followed by Close(cause) and
// returns the combined client frames and losses. If Write or Close fails,
// RunStream returns the partial frames emitted so far alongside the error.
func RunStream(sc StreamConverter, upstreamFrames []sse.Frame, cause error) (StreamRunResult, error) {
	var out StreamRunResult
	for i, f := range upstreamFrames {
		emitted, losses, err := sc.Write(f)
		out.Frames = append(out.Frames, emitted...)
		out.Losses = append(out.Losses, losses...)
		if err != nil {
			return out, fmt.Errorf("write upstream frame %d: %w", i, err)
		}
	}
	tail, losses, err := sc.Close(cause)
	out.Frames = append(out.Frames, tail...)
	out.Losses = append(out.Losses, losses...)
	if err != nil {
		return out, fmt.Errorf("close stream: %w", err)
	}
	return out, nil
}

// RunTruncatedStreams executes law S7 across every prefix length from zero up
// to len(upstreamFrames)-1 and validates abnormal-termination stream grammar.
// Adapter panics are recovered into TruncationStep.Panicked so legacy baseline
// suites can catalog crashes without aborting the test binary, and a nil
// truncErr defaults to a synthetic truncation error.
func RunTruncatedStreams(conv Converter, route ConvertRoute, req ConvertedRequest, upstreamFrames []sse.Frame, truncErr error) []TruncationStep {
	if truncErr == nil {
		truncErr = fmt.Errorf("simulated upstream stream truncation")
	}
	steps := make([]TruncationStep, 0, max(len(upstreamFrames), 1))
	limit := len(upstreamFrames)
	if limit == 0 {
		limit = 1
	}
	for cut := range limit {
		var prefix []sse.Frame
		if cut <= len(upstreamFrames) {
			prefix = upstreamFrames[:cut]
		}
		step := executeSingleTruncation(conv, route, req, prefix, cut, truncErr)
		steps = append(steps, step)
	}
	return steps
}

// executeSingleTruncation runs one prefix cut with panic recovery and validates
// emitted frames against the client protocol's abnormal-termination grammar.
// Any panic raised inside NewStream, Write, or Close is captured on step
// instead of aborting the caller's test run.
func executeSingleTruncation(conv Converter, route ConvertRoute, req ConvertedRequest, prefix []sse.Frame, cut int, truncErr error) (step TruncationStep) {
	step.CutAt = cut
	defer func() {
		// Recover adapter panics into TruncationStep.Panicked so legacy baseline
		// recording can catalog S7 failures instead of crashing go test.
		if r := recover(); r != nil {
			step.Panicked = true
			step.PanicDetail = fmt.Sprint(r)
		}
	}()

	sc, err := conv.NewStream(route, req)
	if err != nil {
		step.Err = err
		return step
	}
	res, runErr := RunStream(sc, prefix, truncErr)
	step.Frames = res.Frames
	step.Err = runErr
	step.GrammarViolations = ValidateStreamGrammar(route.Client, step.Frames, GrammarOptions{
		AllowAbnormal: true,
	})
	return step
}
